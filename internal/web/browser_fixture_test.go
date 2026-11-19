package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"tecnomail/internal/expresso"
	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
	"tecnomail/internal/worker"
)

const fixtureHost = "tecnomail.test"
const fixturePassword = "senha de teste apenas"

func newPanelFixture(t *testing.T, host string) (*Server, *vault.Store) {
	t.Helper()
	store, err := vault.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	monday := time.Date(2026, 11, 16, 10, 30, 0, 0, time.Local)
	work := worker.NewWithClock(store, nil, nil, func() time.Time { return monday })
	server, err := New(store, work, nil, host, true, false)
	if err != nil {
		t.Fatal(err)
	}
	server.mail = fixtureMail{store}
	server.EnableLocalNetwork()
	t.Cleanup(server.CloseLocalNetwork)
	return server, store
}

func seedPanel(state *triage.State) error {
	now := time.Now()
	add := func(id, subject, sender, folder, category string, kind triage.Kind, priority int) {
		state.Items[id] = triage.Item{Kind: kind, Category: category, Priority: priority,
			Message: triage.Message{ID: id, UID: uint32(len(state.Items) + 1), Validity: 9, Subject: subject, Folder: folder, MessageID: id + "@example.org",
				Sender: sender, Received: now, Body: "Mensagem sintética. <script>window.tecnomailInjected = true</script>"}}
	}
	add("urgent", "Rede do cais fora do ar", "tec.admin@example.org", "INBOX", "Incidentes", triage.Task, 3)
	add("password", "Redefinir senha da estação", "atendimento@example.org", "INBOX", "Acesso e senhas", triage.Task, 2)
	add("vpn", "VPN do setor financeiro", "", "INBOX/Ambiente & rede", "Infraestrutura", triage.Task, 1)
	add("review", "Conferir cadastro externo", "externo@example.org", "INBOX", "Cadastro", triage.Review, 0)
	add("offer", "Oferta não solicitada", "loja@example.org", "INBOX", "Promoção", triage.Junk, 0)
	add("old", "Troca antiga de senha", "atendimento@example.org", "INBOX", "Acesso e senhas", triage.Task, 1)
	old := state.Items["old"]
	old.ResolvedAt = now.AddDate(0, 0, -31)
	state.Items["old"] = old
	add("superseded", "Atendimento anterior", "contato@example.org", "INBOX", "Sistemas", triage.Task, 1)
	superseded := state.Items["superseded"]
	superseded.SupersededBy = "urgent"
	state.Items[superseded.ID] = superseded
	state.Cursors["INBOX"] = triage.Cursor{Validity: 9}
	state.Cursors["INBOX/Ambiente & rede"] = triage.Cursor{Validity: 9}
	state.Cursors["INBOX/Vazia"] = triage.Cursor{Validity: 9}
	state.Rules["equipment"] = triage.Rule{ID: "equipment", Term: "equipamento", Category: "Infraestrutura", Kind: triage.Task, Count: 3, Status: "pending"}
	state.Rules["promotion"] = triage.Rule{ID: "promotion", Term: "promoção", Category: "Comercial", Kind: triage.Junk, Count: 2, Status: "pending"}
	state.LastSync = now
	state.MailOperations = map[string]triage.MailOperation{}
	return nil
}

// Only the Expresso transport is substituted for browser scenarios. The
// handlers, templates, sessions, worker, HTMX and encrypted vault are real.
type fixtureMail struct{ store *vault.Store }

func (f fixtureMail) Apply(_ context.Context, id, expected string, action triage.MailAction) error {
	return f.store.Update(func(state *triage.State) error {
		item, ok := state.Items[id]
		if !ok {
			return expresso.ErrRemoteItem
		}
		if item.LastRemote != expected {
			return expresso.ErrRemoteConflict
		}
		if !state.RemoteWrites {
			return expresso.ErrRemoteDisabled
		}
		op := triage.MailOperation{ID: id + "-" + string(action), ItemID: id, Action: action, Status: triage.MailDone}
		switch action {
		case triage.Quarantine:
			op.Status = triage.MailUncertain
			op.Note = "Resultado simulado aguardando confirmação."
		case "verify":
			item.Quarantined, item.Discarded = true, true
			item.RemoteLocation = triage.MailRef{Folder: "INBOX/Tecnomail-Quarentena", UID: 103, Validity: 12}
		case triage.Restore:
			item.Quarantined, item.Discarded, item.KeepInbox = false, false, true
			item.RemoteLocation = triage.MailRef{Folder: item.Folder, UID: 104, Validity: item.Validity}
		case triage.ExportDraft:
			item.DraftOnExpresso = triage.MailRef{Folder: "INBOX/Rascunhos", UID: 105, Validity: 13}
		}
		item.LastRemote = op.ID
		state.Items[id] = item
		state.MailOperations[op.ID] = op
		return nil
	})
}

type bridgeRequest struct {
	Method, URL, Body string
	Headers           map[string]string
}

type bridgeResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
}

// The same fixture supports real HTTPS and an in-memory HTTP adapter for
// environments where the browser and test process cannot open TCP sockets.
func TestBrowserBridge(t *testing.T) {
	if os.Getenv("TECNOMAIL_BROWSER_FIXTURE") != "1" {
		t.Skip("executado pelo Playwright")
	}
	restricted := os.Getenv("TECNOMAIL_E2E_RESTRICTED") == "1"
	host := "127.0.0.1:34567"
	var transport *httptest.Server
	if !restricted {
		transport = httptest.NewUnstartedServer(nil)
		host = transport.Listener.Addr().String()
	}
	server, store := newPanelFixture(t, host)
	actual := server.Handler()
	handle := func(r *http.Request) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		actual.ServeHTTP(out, r)
		if r.Method == http.MethodPost && r.URL.Path == "/setup" && out.Code == 303 {
			if err := store.Update(seedPanel); err != nil {
				panic(err)
			}
		}
		return out
	}
	writer := json.NewEncoder(os.Stdout)
	if transport != nil {
		transport.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			result := handle(r)
			for key, values := range result.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(result.Code)
			_, _ = w.Write(result.Body.Bytes())
		})
		transport.StartTLS()
		defer transport.Close()
	}
	if err := writer.Encode(map[string]string{"setupCode": server.SetupCode(), "url": "https://" + host}); err != nil {
		t.Fatal(err)
	}
	if !restricted {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	reader := json.NewDecoder(os.Stdin)
	for {
		var msg bridgeRequest
		if err := reader.Decode(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			t.Fatal(err)
		}
		r := httptest.NewRequest(msg.Method, msg.URL, strings.NewReader(msg.Body))
		r.RemoteAddr = "127.0.0.1:59001"
		for name, value := range msg.Headers {
			r.Header.Set(name, value)
		}
		out := handle(r)
		if err := writer.Encode(bridgeResponse{Status: out.Code, Headers: out.Header(), Body: out.Body.Bytes()}); err != nil {
			t.Fatal(err)
		}
	}
}
