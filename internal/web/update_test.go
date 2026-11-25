package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type fakeUpdates struct {
	version             string
	err                 error
	installed, restarts int
}

func (f *fakeUpdates) Available() string             { return f.version }
func (f *fakeUpdates) Install(context.Context) error { f.installed++; return f.err }
func (f *fakeUpdates) RequestRestart()               { f.restarts++ }

func TestUpdateIsOfferedOnlyToTheLocalMachine(t *testing.T) {
	server, store := newPanelFixture(t, fixtureHost)
	if err := store.Setup(fixturePassword); err != nil {
		t.Fatal(err)
	}
	fake := &fakeUpdates{version: "9.8.7"}
	server.EnableUpdates(fake)
	h := server.Handler()
	grant := httptest.NewRecorder()
	server.createSession(grant, true)
	cookie := grant.Result().Cookies()[0]
	csrf := server.sessions[cookie.Value].csrf
	do := func(method, path, peer, token string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+fixtureHost+path, strings.NewReader(url.Values{"csrf": {token}}.Encode()))
		r.RemoteAddr = peer
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s from %s got HTTP %d, want %d: %.200s", method, path, peer, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	const local, remote = "127.0.0.1:3200", "192.168.1.8:3200"
	for _, path := range []string{"/", "/settings"} {
		if !strings.Contains(do("GET", path, local, csrf, 200), "Tecnomail 9.8.7 disponível") {
			t.Errorf("%s does not announce the update", path)
		}
		if strings.Contains(do("GET", path, remote, csrf, 200), `action="/update"`) {
			t.Errorf("%s offers the restart to another computer", path)
		}
	}
	do("POST", "/update", remote, csrf, 403)
	do("POST", "/update", local, "forged", 403)
	if fake.installed != 0 {
		t.Fatal("a refused request installed the update")
	}
	fake.err = errors.New("sem rede")
	if body := do("POST", "/update", local, csrf, 503); !strings.Contains(body, "sem rede") || fake.restarts != 0 {
		t.Fatal("a failed installation restarted or hid its cause")
	}
	fake.err = nil
	if body := do("POST", "/update", local, csrf, 200); !strings.Contains(body, "9.8.7 está reiniciando") || fake.restarts != 1 {
		t.Fatal("installation did not request a restart")
	}
	fake.version = ""
	do("POST", "/update", local, csrf, 303)
	if fake.installed != 2 {
		t.Fatal("installed without an available version")
	}
}
