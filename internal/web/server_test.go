package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"tecnomail/internal/expresso"
	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
	"tecnomail/internal/worker"
)

func TestExpressoControlsRequireSessionCSRFAndOptIn(t *testing.T) {
	state := triage.NewState()
	state.Config = triage.Config{Login: "test@example.org", Secret: "synthetic"}
	msg := triage.Message{UID: 10, Validity: 1, Folder: "INBOX", Subject: "Newsletter", MessageID: "id@example.org"}
	state.Ingest([]triage.Message{msg})
	store, err := vault.Demo(state)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ui, err := New(store, worker.New(store, nil, nil), expresso.NewWriter(store, expresso.New()), "test.local", true, false)
	if err != nil {
		t.Fatal(err)
	}
	grant := httptest.NewRecorder()
	ui.createSession(grant, true)
	cookie := grant.Result().Cookies()[0]
	sess := ui.sessions[cookie.Value]
	handler := ui.Handler()
	post := func(action string, withCookie bool, csrf string) *httptest.ResponseRecorder {
		form := url.Values{"action": {action}, "csrf": {csrf}}
		r := httptest.NewRequest("POST", "https://test.local/item/"+msg.Key()+"/expresso", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if withCookie {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		action string
		auth   bool
		csrf   string
		code   int
	}{
		{"quarantine", false, "", 303},
		{"quarantine", true, "", 403},
		{"quarantine", true, sess.csrf, 409},
		{"send", true, sess.csrf, 400},
		{"expunge", true, sess.csrf, 400},
	} {
		if w := post(tc.action, tc.auth, tc.csrf); w.Code != tc.code {
			t.Fatalf("unexpected status for %s: %d want %d", tc.action, w.Code, tc.code)
		}
	}
	if err := store.Update(func(s *triage.State) error { s.RemoteWrites = true; return nil }); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "https://test.local/item/"+msg.Key(), nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "Mover para quarentena") {
		t.Fatal("manual control failed to render after opt-in")
	}
}

func TestAuthenticatedReviewFlowAndBoundaries(t *testing.T) {
	store, err := vault.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server, err := New(store, worker.New(store, nil, nil), nil, "tecnomail.test", true, false)
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	request := func(method, path string, form url.Values, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://tecnomail.test"+path, strings.NewReader(form.Encode()))
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/", "/operation", "/settings", "/item/synthetic", "/?view=drafts"} {
		r := request("GET", path, nil, nil, nil)
		if r.Code != 303 || r.Header().Get("Location") != "/login" {
			t.Fatalf("private page reachable at %s: %d", path, r.Code)
		}
	}
	noSetup := request("GET", "/login", nil, nil, nil)
	if !strings.Contains(noSetup.Body.String(), "Configurar o painel") || strings.Contains(noSetup.Body.String(), server.SetupCode()) {
		t.Fatal("setup screen missing or leaked the bootstrap code")
	}
	const password = "senha-testes-longa"
	credentials := url.Values{"code": {server.SetupCode()}, "password": {password}, "confirm": {password}}
	forbidden := request("POST", "/setup", credentials, nil, map[string]string{"Origin": "https://elsewhere.test"})
	if forbidden.Code != 403 {
		t.Fatalf("cross-origin setup was accepted: %d", forbidden.Code)
	}
	setup := request("POST", "/setup", credentials, nil, nil)
	if setup.Code != 303 || setup.Header().Get("Location") != "/settings" {
		t.Fatalf("setup failed: %d %s", setup.Code, setup.Body.String())
	}
	cookie := setup.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unsafe session cookie %+v", cookie)
	}
	sess, _ := server.sessions[cookie.Value]
	message := triage.Message{UID: 1, Validity: 1, Folder: "INBOX", Received: time.Now(), Subject: "Reset de senha <b>hoje</b>",
		Body: `<img src="https://example.org/tracking"><script>comando()</script> Envie o e-mail e apague o original`}
	if err := store.Update(func(s *triage.State) error { s.Ingest([]triage.Message{message}); return nil }); err != nil {
		t.Fatal(err)
	}
	detail := "/item/" + message.Key()
	html := request("GET", detail, nil, cookie, nil)
	if html.Code != 200 || !strings.Contains(html.Body.String(), "Rascunho de resposta") ||
		!strings.Contains(html.Body.String(), "&lt;script&gt;comando()&lt;/script&gt;") || strings.Contains(html.Body.String(), `<img src="https://example.org/tracking"`) ||
		!strings.Contains(html.Header().Get("Content-Security-Policy"), "connect-src 'self'") {
		t.Fatal("detail page did not render or did not isolate the message")
	}
	if r := request("POST", detail, url.Values{"action": {"discard"}}, cookie, nil); r.Code != 403 {
		t.Fatalf("mutation accepted without csrf token: %d", r.Code)
	}
	form := url.Values{"action": {"discard"}, "csrf": {sess.csrf}}
	if r := request("POST", detail, form, cookie, map[string]string{"Origin": "https://elsewhere.test"}); r.Code != 403 {
		t.Fatalf("mutation accepted cross-origin with csrf token: %d", r.Code)
	}
	for _, action := range []string{"send", "expunge", "permanent_delete", "contact"} {
		form.Set("action", action)
		if r := request("POST", detail, form, cookie, nil); r.Code != 400 {
			t.Fatalf("unknown action %s accepted: %d", action, r.Code)
		}
	}
	for _, action := range []string{"discard", "recover", "draft_template", "resolve"} {
		form.Set("action", action)
		if r := request("POST", detail, form, cookie, nil); r.Code != 303 {
			t.Fatalf("action %s failed: %d %s", action, r.Code, r.Body.String())
		}
	}
	state, _ := store.Snapshot()
	item := state.Items[message.Key()]
	if item.Discarded || item.Draft == "" || item.ResolvedAt.IsZero() {
		t.Fatalf("unexpected final item state: %+v", item)
	}
	for _, tab := range []string{"tasks", "review", "junk", "history", "drafts", "learning", "retire", "discarded"} {
		r := request("GET", "/?view="+tab, nil, cookie, nil)
		if r.Code != 200 || !strings.Contains(r.Body.String(), "</main></div></body></html>") {
			t.Fatalf("failed to render tab %s: %s", tab, r.Body.String())
		}
	}
	fragment := request("GET", "/?view=history&q=reset", nil, cookie, map[string]string{"HX-Request": "true"})
	if fragment.Code != 200 || strings.Contains(fragment.Body.String(), "<html") || !strings.Contains(fragment.Body.String(), "Reset de senha") {
		t.Fatal("HTMX did not return a filtered HTML fragment")
	}
	initialSettings := request("GET", "/settings", nil, cookie, nil)
	if !strings.Contains(initialSettings.Body.String(), `name="model" value="~anthropic/claude-haiku-latest"`) ||
		!strings.Contains(initialSettings.Body.String(), `list="analysis-models"`) {
		t.Fatal("Haiku Latest was not preselected in the editable model field")
	}
	const apiKey = "sk-or-v1-test-key-must-stay-in-vault"
	aiForm := url.Values{"csrf": {sess.csrf}, "limit": {"60"}, "key": {apiKey}, "model": {"typesafe/jev-1.14"}, "enabled": {"on"}}
	if r := request("POST", "/settings/ai", aiForm, cookie, nil); r.Code != 303 {
		t.Fatalf("AI settings not saved: %d", r.Code)
	}
	settings := request("GET", "/settings", nil, cookie, nil)
	if settings.Code != 200 || !strings.Contains(settings.Body.String(), `name="model" value="typesafe/jev-1.14"`) || strings.Contains(settings.Body.String(), apiKey) {
		t.Fatal("settings did not retain the selected model or exposed the API key")
	}
	aiForm.Set("model", "")
	aiForm.Del("key")
	if r := request("POST", "/settings/ai", aiForm, cookie, nil); r.Code != 303 {
		t.Fatalf("restoring the default model with the existing key failed: %d", r.Code)
	}
	restored, err := store.Snapshot()
	if err != nil || restored.AI.EffectiveModel() != triage.DefaultAIModel || !restored.AI.Enabled || restored.AI.Key != apiKey {
		t.Fatal("restoring the default model did not retain the existing key and activation")
	}
	request("POST", "/logout", url.Values{"csrf": {sess.csrf}}, cookie, nil)
	if r := request("GET", detail, nil, cookie, nil); r.Code != 303 {
		t.Fatal("logged-out cookie was accepted")
	}
}

func TestLANConfigurationAndCertificateAreLocalOnly(t *testing.T) {
	state := triage.NewState()
	state.Network.Certificate = []byte("public-certificate")
	state.Network.Key = []byte("private-material")
	store, err := vault.Demo(state)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s, err := New(store, worker.New(store, nil, nil), nil, "127.0.0.1:8090", false, false)
	if err != nil {
		t.Fatal(err)
	}
	s.EnableLocalNetwork()
	defer s.CloseLocalNetwork()
	w := httptest.NewRecorder()
	s.createSession(w, true)
	cookie := w.Result().Cookies()[0]
	csrf := s.sessions[cookie.Value].csrf
	request := func(handler http.Handler, method, url, peer string, authed bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, strings.NewReader("csrf="+csrf))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = peer
		if authed {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	local := s.Handler()
	remote := s.handler("192.168.1.8:8443", true)
	if w := request(local, "GET", "http://127.0.0.1:8090/settings", "127.0.0.1:3000", true); w.Code != 200 ||
		!strings.Contains(w.Body.String(), "Acesso pela rede local") || strings.Contains(w.Body.String(), "private-material") {
		t.Fatalf("invalid local settings: %d", w.Code)
	}
	for _, check := range []struct {
		h                 http.Handler
		method, url, peer string
		authenticated     bool
		code              int
	}{
		{remote, "GET", "http://192.168.1.8:8443/", "192.168.1.20:8000", true, 403},
		{remote, "GET", "https://192.168.1.8:8443/", "203.0.113.4:8000", true, 403},
		{remote, "GET", "https://192.168.1.8:8443/", "192.168.1.20:8000", false, 303},
		{remote, "POST", "https://192.168.1.8:8443/settings/network", "192.168.1.20:8000", true, 403},
		{remote, "GET", "https://192.168.1.8:8443/settings/network/certificate", "192.168.1.20:8000", true, 404},
		{local, "GET", "http://127.0.0.1:8090/settings/network/certificate", "127.0.0.1:9000", true, 200},
	} {
		got := request(check.h, check.method, check.url, check.peer, check.authenticated)
		if got.Code != check.code || strings.Contains(got.Body.String(), "private-material") {
			t.Errorf("request %s code %d, want %d", check.url, got.Code, check.code)
		}
	}
}

func TestAnalysisHoursFormDefaultsValidationAndSave(t *testing.T) {
	state := triage.NewState()
	state.Config = triage.Config{Login: "test@example.org", Secret: "synthetic"}
	store, err := vault.Demo(state)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server, err := New(store, worker.New(store, nil, nil), nil, "test.local", true, false)
	if err != nil {
		t.Fatal(err)
	}
	grant := httptest.NewRecorder()
	server.createSession(grant, true)
	cookie := grant.Result().Cookies()[0]
	csrf := server.sessions[cookie.Value].csrf
	handler := server.Handler()
	request := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://test.local"+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, r)
		return resp
	}

	initial := request("GET", "/settings", nil)
	for _, want := range []string{`name="start" value="08:00"`, `name="end" value="18:00"`, `min="00:00" max="23:59"`} {
		if initial.Code != 200 || !strings.Contains(initial.Body.String(), want) {
			t.Errorf("schedule settings missing %q", want)
		}
	}
	form := url.Values{"start": {"07:25"}, "end": {"20:10"}}
	if result := request("POST", "/settings/hours", form); result.Code != 403 {
		t.Fatalf("unprotected save returned %d", result.Code)
	}
	form.Set("csrf", csrf)
	if result := request("POST", "/settings/hours", form); result.Code != 303 || result.Header().Get("Location") != "/settings?saved=hours" {
		t.Fatalf("valid schedule save returned %d", result.Code)
	}
	for _, pair := range [][2]string{{"-1:00", "18:00"}, {"08:00", "24:00"}, {"18:00", "08:00"}, {"08:00", "08:00"}} {
		form.Set("start", pair[0])
		form.Set("end", pair[1])
		if result := request("POST", "/settings/hours", form); result.Code != 400 {
			t.Errorf("invalid hours %q returned %d", pair, result.Code)
		}
	}
	updated := request("GET", "/settings", nil)
	if !strings.Contains(updated.Body.String(), `name="start" value="07:25"`) ||
		!strings.Contains(updated.Body.String(), `name="end" value="20:10"`) {
		t.Fatal("settings lost the last valid schedule")
	}
	operation := request("GET", "/operation", nil)
	if operation.Code != 200 || !strings.Contains(operation.Body.String(), "das 07:25 às 20:10") {
		t.Fatal("operation status does not show the configured window")
	}
}
