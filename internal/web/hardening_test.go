package web

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestFailuresKeepOperatorInsideThePanelAndKeepTheirInput(t *testing.T) {
	server, store := newPanelFixture(t, fixtureHost)
	if err := store.Setup(fixturePassword); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(seedPanel); err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	grant := httptest.NewRecorder()
	server.createSession(grant, true)
	cookie := grant.Result().Cookies()[0]
	csrf := server.sessions[cookie.Value].csrf
	do := func(method, path string, form url.Values, want int) string {
		t.Helper()
		if form != nil {
			form.Set("csrf", csrf)
		}
		r := httptest.NewRequest(method, "https://"+fixtureHost+path, strings.NewReader(form.Encode()))
		r.RemoteAddr = "127.0.0.1:3200"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got HTTP %d, want %d: %.200s", method, path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}

	// Errors are pages with a way out, not bare text.
	for _, path := range []string{"/item/missing", "/nao-existe"} {
		body := do("GET", path, nil, 404)
		if !strings.Contains(body, "Página não encontrada") || !strings.Contains(body, `href="/"`) {
			t.Errorf("%s: 404 has no recovery path: %.200s", path, body)
		}
	}
	if body := do("POST", "/item/review", url.Values{"action": {"resolve"}}, 400); !strings.Contains(body, "Abrir a mensagem atualizada") {
		t.Errorf("stale action does not lead back to the record: %.200s", body)
	}

	// Limits count characters like the textarea does: accents and CRLF must not trip the server.
	accented := strings.Repeat("ação\r\n", 1000) // 5000 characters, well over 6000 bytes with CRLF
	do("POST", "/item/review", url.Values{"action": {"draft"}, "draft": {accented}}, 303)
	state, _ := store.Snapshot()
	if got := state.Items["review"].Draft; strings.Contains(got, "\r") || !strings.HasPrefix(got, "ação\nação") {
		t.Errorf("draft was not stored with LF line breaks: %.30q", got)
	}
	tooLong := strings.Repeat("ç", maxDraft+1)
	body := do("POST", "/item/review", url.Values{"action": {"draft"}, "draft": {tooLong}}, 400)
	if !strings.Contains(body, "passa de 6.000 caracteres") || !strings.Contains(body, tooLong) {
		t.Error("an oversized draft was rejected without keeping the typed text")
	}
	do("POST", "/item/review", url.Values{"action": {"correct"}, "kind": {"task"}, "category": {strings.Repeat("é", maxCategory)}}, 303)

	body = do("POST", "/item/review", url.Values{"action": {"correct"}, "kind": {"junk"}, "category": {strings.Repeat("é", maxCategory+1)}}, 400)
	if !strings.Contains(body, "até 80 caracteres") || !strings.Contains(body, `value="`+strings.Repeat("é", maxCategory+1)+`"`) ||
		!strings.Contains(body, `value="junk" selected`) {
		t.Error("a rejected correction did not keep the submitted type and category")
	}

	// A rejected settings form shows what was typed, not the saved values.
	body = do("POST", "/settings/hours", url.Values{"start": {"18:00"}, "end": {"08:00"}}, 400)
	if !strings.Contains(body, `name="start" value="18:00"`) || !strings.Contains(body, `name="end" value="08:00"`) {
		t.Error("rejected hours were replaced by the saved ones")
	}
	body = do("POST", "/settings/ai", url.Values{"model": {"sem-barra"}, "limit": {"999"}}, 400)
	if !strings.Contains(body, `value="sem-barra"`) || !strings.Contains(body, `value="999"`) {
		t.Error("rejected AI settings were replaced by the saved ones")
	}
	body = do("POST", "/settings", url.Values{"login": {"gtec@example.org"}, "secret": {"x"}, "exclude": {"Pasta\x00ruim\nOutra"}}, 400)
	if !strings.Contains(body, "Outra") || !strings.Contains(body, "data-focus-on-load") {
		t.Error("rejected settings lost the exclusion list or the focus target")
	}
}

func TestMonogramAndPlural(t *testing.T) {
	for in, want := range map[string]string{"": "?", "<>": "?", "joao.silva@x.org": "JS", "ana": "A", "_ élio-paz": "ÉP", "مريم@x": "مX"} {
		if got := monogram(in); got != want {
			t.Errorf("monogram(%q) = %q, want %q", in, got, want)
		}
	}
	if plural(1, "um", "vários") != "um" || plural(0, "um", "vários") != "vários" || plural(2, "um", "vários") != "vários" {
		t.Error("plural chose the wrong Portuguese form")
	}
}
