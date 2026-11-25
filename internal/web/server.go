package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"tecnomail/internal/expresso"
	"tecnomail/internal/lan"
	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
	"tecnomail/internal/worker"
)

//go:embed pages.html icons.html assets/*
var files embed.FS

const cookieName = "tecnomail_session"

type session struct {
	csrf    string
	expires time.Time
}

type mailActions interface {
	Apply(context.Context, string, string, triage.MailAction) error
}

type updates interface {
	Available() string
	Install(context.Context) error
	RequestRestart()
}

type Server struct {
	store  *vault.Store
	worker *worker.Worker
	mail   mailActions
	lan    *lan.Manager
	pages  *template.Template
	host   string
	secure bool
	demo   bool
	update updates

	mu          sync.Mutex
	setupCode   string
	sessions    map[string]session
	signIn      chan struct{}
	failures    int
	nextAttempt time.Time
}

func New(store *vault.Store, work *worker.Worker, writer *expresso.Writer, host string, secure, demo bool) (*Server, error) {
	pages, err := template.New("pages").Funcs(template.FuncMap{
		"date":     func(t time.Time) string { return formatDate(t.Local()) },
		"kindName": kindName,
		"priority": priorityName,
		"monogram": monogram,
		"plural":   plural,
	}).ParseFS(files, "pages.html", "icons.html")
	if err != nil {
		return nil, err
	}
	s := &Server{store: store, worker: work, pages: pages, host: host, secure: secure, demo: demo,
		signIn: make(chan struct{}, 1), sessions: map[string]session{}}
	initialized, err := store.Initialized()
	if err != nil {
		return nil, err
	}
	if writer != nil {
		s.mail = writer
	}
	if !initialized {
		s.setupCode = token()
	}
	return s, nil
}

func (s *Server) SetupCode() string { return s.setupCode }

func (s *Server) EnableLocalNetwork() {
	s.lan = lan.New(s.store, func(host string) http.Handler { return s.handler(host, true) })
}

// EnableUpdates offers newer versions on this machine's panel. Call it before
// serving requests.
func (s *Server) EnableUpdates(u updates) { s.update = u }

// updateOffer is the version this request may install. Restarting the program
// is reserved to the machine that runs it.
func (s *Server) updateOffer(r *http.Request) string {
	if s.update == nil || !isLocal(r) {
		return ""
	}
	return s.update.Available()
}

func (s *Server) installUpdate(w http.ResponseWriter, r *http.Request, _ session) {
	if s.update == nil || !isLocal(r) {
		s.fail(w, r, problem{Status: http.StatusForbidden, Title: "Atualização indisponível aqui",
			Message: "Atualize o Tecnomail pelo navegador da máquina que executa o programa."})
		return
	}
	version := s.update.Available()
	if version == "" {
		s.redirect(w, r, "/")
		return
	}
	// The download outlives the server's usual write deadline. Recorders used in
	// tests have no deadline to extend.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4 * time.Minute))
	// A closed tab must not abandon a half-finished installation.
	if err := s.update.Install(context.WithoutCancel(r.Context())); err != nil {
		s.fail(w, r, problem{Status: http.StatusServiceUnavailable, Title: "Atualização não instalada",
			Message: "A versão atual continua em uso: " + err.Error() + "."})
		return
	}
	s.render(w, http.StatusOK, "updated", version)
	// Shutdown waits for this response before the new process starts.
	s.update.RequestRestart()
}

func (s *Server) CloseLocalNetwork() {
	if s.lan != nil {
		s.lan.Close()
	}
}

func (s *Server) Handler() http.Handler {
	return s.handler(s.host, false)
}

func isLocal(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func (s *Server) handler(host string, fromLAN bool) http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(files, "assets")
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /setup", s.setup)
	mux.HandleFunc("POST /logout", s.auth(s.logout))
	mux.HandleFunc("GET /{$}", s.auth(s.dashboard))
	mux.HandleFunc("POST /batch", s.auth(s.batch))
	mux.HandleFunc("GET /operation", s.auth(s.operation))
	mux.HandleFunc("GET /settings", s.auth(s.settings))
	mux.HandleFunc("POST /settings", s.auth(s.saveSettings))
	mux.HandleFunc("POST /settings/ai", s.auth(s.saveAI))
	mux.HandleFunc("POST /settings/hours", s.auth(s.saveHours))
	mux.HandleFunc("POST /settings/network", s.auth(s.saveNetwork))
	mux.HandleFunc("GET /settings/network/certificate", s.auth(s.downloadCertificate))
	mux.HandleFunc("POST /activate", s.auth(s.activate))
	mux.HandleFunc("POST /pause", s.auth(s.pause))
	mux.HandleFunc("POST /update", s.auth(s.installUpdate))
	mux.HandleFunc("GET /item/{id}", s.auth(s.itemPage))
	mux.HandleFunc("POST /item/{id}", s.auth(s.changeItem))
	mux.HandleFunc("POST /item/{id}/assist", s.auth(s.assistItem))
	mux.HandleFunc("POST /item/{id}/expresso", s.auth(s.mailAction))
	mux.HandleFunc("POST /learning", s.auth(s.teach))
	mux.HandleFunc("POST /learning/batch-assist", s.auth(s.batchAssist))
	mux.HandleFunc("POST /learning/{id}", s.auth(s.learning))
	mux.HandleFunc("/", s.auth(func(w http.ResponseWriter, r *http.Request, _ session) { s.notFound(w, r) }))
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Vary", "HX-Request")
		if fromLAN {
			peer, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil || !net.ParseIP(peer).IsPrivate() || r.TLS == nil {
				http.Error(w, "Acesso HTTPS restrito à rede privada.", http.StatusForbidden)
				return
			}
		}
		if r.Host != host {
			http.Error(w, "Endereço do painel inválido.", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPost {
			// A 6.000-character draft of accented or emoji text is up to ~72 KB once URL-encoded.
			r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
			if err := r.ParseForm(); err != nil {
				p := problem{Status: http.StatusBadRequest, Title: "Formulário inválido", Message: "Não foi possível ler os dados enviados. Abra a página de novo e repita a ação."}
				if tooBig := new(http.MaxBytesError); errors.As(err, &tooBig) {
					p.Status, p.Message = http.StatusRequestEntityTooLarge, "O formulário enviado é maior que o permitido. Reduza o texto e tente de novo."
				}
				s.fail(w, r, p)
				return
			}
		}
		protected.ServeHTTP(w, r)
	})
}

func (s *Server) auth(next func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.demo && r.Method == http.MethodGet {
			if _, ok := s.lookup(r); !ok {
				s.createSession(w, r.TLS != nil)
				s.redirect(w, r, "/")
				return
			}
		}
		sess, ok := s.lookup(r)
		if !ok {
			s.redirect(w, r, "/login")
			return
		}
		if r.Method == http.MethodPost && !equalToken(sess.csrf, r.PostForm.Get("csrf")) {
			http.Error(w, "Formulário expirado ou inválido. Reabra a página e tente novamente.", http.StatusForbidden)
			return
		}
		next(w, r, sess)
	}
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.demo {
		s.createSession(w, r.TLS != nil)
		s.redirect(w, r, "/")
		return
	}
	if _, ok := s.lookup(r); ok {
		s.redirect(w, r, "/")
		return
	}
	initialized, err := s.store.Initialized()
	if err != nil {
		http.Error(w, "Cofre indisponível.", http.StatusServiceUnavailable)
		return
	}
	s.render(w, http.StatusOK, "login", loginView{Setup: !initialized})
}

type loginView struct {
	Setup bool
	Error string
}

func (s *Server) startAttempt(w http.ResponseWriter, setup bool) bool {
	if s.demo {
		http.Error(w, "Rota indisponível na demonstração.", http.StatusNotFound)
		return false
	}
	select {
	case s.signIn <- struct{}{}:
		if !time.Now().Before(s.nextAttempt) {
			return true
		}
		<-s.signIn
	default:
	}
	w.Header().Set("Retry-After", "2")
	s.render(w, http.StatusTooManyRequests, "login", loginView{Setup: setup, Error: "Aguarde alguns segundos antes de tentar novamente."})
	return false
}

func (s *Server) unsuccessful() {
	s.failures = min(s.failures+1, 10)
	s.nextAttempt = time.Now().Add(time.Duration(s.failures) * time.Second)
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if !s.startAttempt(w, true) {
		return
	}
	defer func() { <-s.signIn }()
	if s.setupCode == "" {
		s.redirect(w, r, "/login")
		return
	}
	if !equalToken(s.setupCode, r.PostForm.Get("code")) {
		s.unsuccessful()
		s.render(w, http.StatusUnauthorized, "login", loginView{Setup: true, Error: "O código não confere com o exibido no terminal."})
		return
	}
	password := r.PostForm.Get("password")
	if len(password) < 12 || len(password) > 128 || password != r.PostForm.Get("confirm") {
		s.render(w, http.StatusBadRequest, "login", loginView{Setup: true, Error: "Use ao menos 12 caracteres e repita a mesma senha nos dois campos."})
		return
	}
	if err := s.store.Setup(password); err != nil {
		s.render(w, http.StatusServiceUnavailable, "login", loginView{Setup: true, Error: "Não foi possível criar o cofre."})
		return
	}
	s.setupCode = ""
	s.failures = 0
	s.createSession(w, r.TLS != nil)
	s.redirect(w, r, "/settings")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.startAttempt(w, false) {
		return
	}
	defer func() { <-s.signIn }()
	if initialized, err := s.store.Initialized(); err != nil || !initialized {
		s.redirect(w, r, "/login")
		return
	}
	if err := s.store.Unlock(r.PostForm.Get("password")); err != nil {
		s.unsuccessful()
		s.render(w, http.StatusUnauthorized, "login", loginView{Error: "Senha incorreta ou cofre indisponível."})
		return
	}
	s.failures = 0
	if cookie, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		delete(s.sessions, cookie.Value)
		s.mu.Unlock()
	}
	s.createSession(w, r.TLS != nil)
	if s.lan != nil && isLocal(r) {
		s.lan.StartSaved()
	}
	s.redirect(w, r, "/")
}

func (s *Server) createSession(w http.ResponseWriter, secure bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	id := token()
	for key, value := range s.sessions {
		if !now.Before(value.expires) {
			delete(s.sessions, key)
		}
	}
	if len(s.sessions) >= 32 {
		var oldestKey string
		var oldestTime time.Time
		for key, value := range s.sessions {
			if oldestKey == "" || value.expires.Before(oldestTime) {
				oldestKey, oldestTime = key, value.expires
			}
		}
		delete(s.sessions, oldestKey)
	}
	sess := session{csrf: token(), expires: now.Add(10 * time.Hour)}
	s.sessions[id] = sess
	s.setCookie(w, id, int(time.Until(sess.expires).Seconds()), secure)
}

func (s *Server) lookup(r *http.Request) (session, bool) {
	cookie, err := r.Cookie(cookieName)
	if err != nil || len(cookie.Value) != 43 {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[cookie.Value]
	return sess, ok && time.Now().Before(sess.expires)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ session) {
	if cookie, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		delete(s.sessions, cookie.Value)
		s.mu.Unlock()
	}
	s.setCookie(w, "", -1, r.TLS != nil)
	s.redirect(w, r, "/login")
}

func (s *Server) setCookie(w http.ResponseWriter, value string, maxAge int, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: s.secure || secure, MaxAge: maxAge})
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages.ExecuteTemplate(w, name, data); err != nil {
		// Never print template data or raw mail text to logs.
		fmt.Print("Erro ao exibir uma página do Tecnomail.\n")
	}
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, to string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, vault.ErrLocked) {
		s.redirect(w, r, "/login")
		return
	}
	retry := ""
	if r.Method == http.MethodGet {
		retry = r.URL.RequestURI()
	}
	s.fail(w, r, problem{Status: http.StatusServiceUnavailable, Title: "Dados indisponíveis",
		Message: "Não foi possível carregar os dados do painel. Nada foi alterado. Tente novamente em instantes.", Retry: retry})
}

// problem describes a failure page that always leaves the operator a way forward.
type problem struct {
	Status         int
	Title, Message string
	// Retry reloads the same address; Back names a better place to continue from.
	Retry, Back, BackLabel string
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, p problem) {
	if p.Back == "" {
		p.Back, p.BackLabel = "/", "Voltar às pendências"
	}
	if p.BackLabel == "" {
		p.BackLabel = "Voltar"
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, p.Status, "problem", p)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	s.fail(w, r, problem{Status: http.StatusNotFound, Title: "Página não encontrada",
		Message: "O endereço não existe ou o registro foi removido. Use o menu para continuar."})
}

func token() string {
	var data [32]byte
	rand.Read(data[:])
	return base64.RawURLEncoding.EncodeToString(data[:])
}

func equalToken(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
