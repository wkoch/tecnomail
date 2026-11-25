package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"tecnomail/internal/triage"
)

func TestOperatorActionsAndOrganization(t *testing.T) {
	server, store := newPanelFixture(t, fixtureHost)
	if err := store.Setup(fixturePassword); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(seedPanel); err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		if form != nil && csrf != "" {
			form.Set("csrf", csrf)
		}
		r := httptest.NewRequest(method, "https://"+fixtureHost+path, strings.NewReader(form.Encode()))
		r.RemoteAddr = "127.0.0.1:3200"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got HTTP %d, want %d: %.250s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	form := func(action string) url.Values { return url.Values{"action": {action}} }
	request("POST", "/login", url.Values{"password": {"wrong"}}, 401)
	request("POST", "/login", url.Values{"password": {fixturePassword}}, 429)
	server.nextAttempt = time.Time{}
	login := request("POST", "/login", url.Values{"password": {fixturePassword}}, 303)
	cookie = login.Result().Cookies()[0]
	csrf = server.sessions[cookie.Value].csrf
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("unexpected security flags on session cookie")
	}

	request("POST", "/activate", url.Values{}, 303)
	request("POST", "/settings", url.Values{"login": {"bad"}}, 400)
	request("POST", "/settings", url.Values{"login": {"gtec@example.org"}}, 400)
	request("POST", "/settings", url.Values{"login": {"gtec@example.org"}, "secret": {"synthetic"}, "exclude": {"bad\x00folder"}}, 400)
	request("POST", "/settings", url.Values{"login": {"gtec@example.org"}, "secret": {"synthetic"}, "exclude": {"\n INBOX/Lixeira\n"}, "remote_writes": {"on"}, "inbox_zero": {"on"}}, 303)
	request("POST", "/settings", url.Values{"login": {"someone@else.org"}, "secret": {"synthetic"}}, 400)
	request("POST", "/activate", url.Values{}, 303)
	if status := server.worker.Status(); !status.Active || !status.InHours {
		t.Fatalf("worker was not activated: %+v", status)
	}
	request("POST", "/pause", url.Values{}, 303)
	if server.worker.Status().Active {
		t.Fatal("worker stayed active after pause")
	}

	dashboard := request("GET", "/", nil, 200).Body.String()
	urgentAt := strings.Index(dashboard, "Rede do cais fora do ar")
	normalAt := strings.Index(dashboard, "Redefinir senha da estação")
	if urgentAt < 0 || normalAt < urgentAt || strings.Contains(dashboard, "Atendimento anterior") {
		t.Fatal("queue priority or supersession was ignored")
	}
	folders := request("GET", "/?view=organize", nil, 200).Body.String()
	for _, want := range []string{"INBOX/Ambiente &amp; rede", "INBOX/Vazia", "Descarte sugerido"} {
		if !strings.Contains(folders, want) {
			t.Errorf("organizer missing %q", want)
		}
	}
	folderURL := "/?view=folder&folder=" + url.QueryEscape("INBOX/Ambiente & rede")
	filtered := request("GET", folderURL, nil, 200).Body.String()
	if !strings.Contains(filtered, "VPN do setor financeiro") || strings.Contains(filtered, "Rede do cais fora do ar") {
		t.Fatal("folder filtering mixed messages from different folders")
	}
	request("GET", "/?view=history", nil, 200)
	request("GET", "/?view=retire", nil, 200)
	request("GET", "/item/missing", nil, 404)
	request("POST", "/item/missing", form("resolve"), 404)
	request("POST", "/item/review", form("resolve"), 400)
	request("POST", "/item/password", form("keep_inbox"), 303)
	request("POST", "/item/password", form("resume_inbox"), 303)
	request("POST", "/item/vpn", form("keep_inbox"), 400)
	request("POST", "/item/password", form("resolve"), 303)
	request("POST", "/item/password", form("reopen"), 303)
	request("POST", "/item/password", form("reopen"), 400)
	request("POST", "/item/old", form("keep"), 303)
	request("POST", "/item/review", url.Values{"action": {"correct"}, "kind": {"invalid"}, "category": {"Acesso"}}, 400)
	request("POST", "/item/review", url.Values{"action": {"correct"}, "kind": {"task"}, "category": {"Acesso"}}, 303)
	request("POST", "/item/review", url.Values{"action": {"draft"}, "draft": {strings.Repeat("a", 6001)}}, 400)
	request("POST", "/item/review", url.Values{"action": {"draft"}, "draft": {" rascunho local "}}, 303)
	request("POST", "/item/review/expresso", form("export_draft"), 303)
	request("POST", "/item/offer/expresso", form("quarantine"), 303)
	request("POST", "/item/offer", form("archive"), 400)
	request("POST", "/item/offer/expresso", form("verify"), 409)
	got, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	next := form("verify")
	next.Set("operation", got.Items["offer"].LastRemote)
	request("POST", "/item/offer/expresso", next, 303)
	request("POST", "/item/missing/expresso", form("verify"), 404)

	request("POST", "/learning/missing", url.Values{"decision": {"accepted"}}, 404)
	request("POST", "/learning/equipment", url.Values{"decision": {"unknown"}}, 400)
	request("POST", "/learning/equipment", url.Values{"decision": {"accepted"}}, 303)
	request("POST", "/learning/promotion", url.Values{"decision": {"rejected"}}, 303)
	request("POST", "/learning/promotion", url.Values{"decision": {"accepted"}}, 400)

	// Teaching from the panel creates an active rule right away.
	request("POST", "/learning", url.Values{"term": {"código de login"}, "kind": {"junk"}, "category": {"Revisão de descarte"}}, 303)
	request("POST", "/learning", url.Values{"term": {"xy"}, "kind": {"junk"}, "category": {"Revisão de descarte"}}, 303)
	taught, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	manual := false
	for _, rule := range taught.Rules {
		if rule.Manual && rule.Term == "codigo de login" && rule.Status == "accepted" {
			manual = true
		}
	}
	if !manual {
		t.Fatalf("taught rule was not stored: %+v", taught.Rules)
	}
	// The forms always send a priority: it counts for tasks and is ignored otherwise.
	request("POST", "/learning", url.Values{"term": {"oferta relampago"}, "kind": {"junk"}, "category": {"Revisão de descarte"}, "priority": {"2"}}, 303)
	request("POST", "/learning", url.Values{"term": {"impressora parada"}, "kind": {"task"}, "category": {"Suporte geral"}, "priority": {"3"}}, 303)
	if after, err := store.Snapshot(); err != nil || len(after.Rules) != len(taught.Rules)+2 {
		t.Fatalf("rules with a priority field were refused: %+v, %v", after.Rules, err)
	}
	learning := request("GET", "/?view=learning", nil, 200).Body.String()
	if !strings.Contains(learning, `name="priority"`) {
		t.Fatal("the learning form cannot teach a task")
	}
	if !strings.Contains(learning, "codigo de login") || !strings.Contains(learning, "Em uso") {
		t.Fatal("taught rule missing from learning view")
	}
	final, err := store.Snapshot()
	if err != nil || !final.Items["offer"].Quarantined || final.Items["review"].Draft != "rascunho local" ||
		!final.Items["review"].DraftOnExpresso.Valid() || !final.Items["review"].Manual || final.Items["review"].Kind != triage.Task ||
		final.Rules["equipment"].Status != "accepted" || final.Rules["promotion"].Status != "rejected" {
		t.Fatalf("unexpected persisted result: %v", err)
	}
}

func TestDashboardPaginationWithTies(t *testing.T) {
	server, store := newPanelFixture(t, fixtureHost)
	if err := store.Setup(fixturePassword); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *triage.State) error {
		now := time.Now()
		for i := 1; i <= 54; i++ {
			id := fmt.Sprintf("item-%02d", i)
			state.Items[id] = triage.Item{Priority: 2, Category: "Sistemas", Kind: triage.Task,
				Message: triage.Message{ID: id, Subject: id, Received: now}}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	grant := httptest.NewRecorder()
	server.createSession(grant, true)
	cookie := grant.Result().Cookies()[0]
	for _, c := range []struct{ anchor, want, without string }{
		{"", "/item/item-01", "/item/item-26"},
		{"item-25", "/item/item-26", "/item/item-01"},
		{"item-50", "/item/item-51", "/item/item-26"},
		{"missing", "/item/item-01", "/item/item-26"},
	} {
		r := httptest.NewRequest("GET", "https://"+fixtureHost+"/?view=tasks&before="+c.anchor, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), c.want) || strings.Contains(w.Body.String(), c.without) {
			t.Errorf("bad page for boundary %q", c.anchor)
		}
	}
}

func TestReceivedLabelUsesLocalCalendarDays(t *testing.T) {
	local := time.FixedZone("UTC-3", -3*60*60)
	now := time.Date(2026, time.January, 1, 0, 5, 0, 0, local)
	for _, tc := range []struct {
		name     string
		received time.Time
		want     string
	}{
		{"today", time.Date(2026, time.January, 1, 3, 0, 0, 0, time.UTC), "Hoje"},
		{"yesterday", time.Date(2026, time.January, 1, 2, 59, 0, 0, time.UTC), "Ontem"},
		{"older than yesterday within 48 hours", time.Date(2025, time.December, 31, 2, 59, 0, 0, time.UTC), "30/12 às 23:59"},
		{"future", now.AddDate(0, 0, 1), "02/01 às 00:05"},
		{"missing", time.Time{}, "—"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := receivedLabel(tc.received, now); got != tc.want {
				t.Errorf("receivedLabel(%v, %v) = %q, want %q", tc.received, now, got, tc.want)
			}
		})
	}
}
