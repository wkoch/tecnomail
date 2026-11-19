package web

import (
	"cmp"
	"errors"
	"net/http"
	"net/mail"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"tecnomail/internal/expresso"
	"tecnomail/internal/lan"
	"tecnomail/internal/openrouter"
	"tecnomail/internal/triage"
	"tecnomail/internal/worker"
)

type counter struct {
	Pending, Review, Junk, History, Drafts, Learning, Retire, Discarded int
	High, Quarantined, ToVerify                                         int
}

type category struct {
	Name  string
	Count int
	Icon  string
}

type folderSummary struct {
	Name                                  string
	Pending, Review, History, Junk, Total int
}

type aiView struct {
	Enabled, HasKey     bool
	Model, DefaultModel string
	Limit, Used         int
}

type page struct {
	Hours                                                        triage.Hours
	Folder                                                       string
	Folders                                                      []folderSummary
	InboxZero, ShowNetwork, InInbox                              bool
	Network                                                      lan.Info
	SuggestedIP                                                  string
	AI                                                           aiView
	Page, Filter, Query, CSRF                                    string
	Login, Exclude, Error, Notice                                string
	Date, Title, Description                                     string
	Configured, Demo, Superseded                                 bool
	CanActivate                                                  bool
	Operation                                                    worker.Status
	Counter                                                      counter
	Items                                                        []triage.Item
	Categories                                                   []category
	Rules                                                        []triage.Rule
	Item                                                         triage.Item
	Mail                                                         triage.MailOperation
	RemoteWrites, CanMove, CanRestore, CanExportDraft, CanVerify bool
	LastSync                                                     time.Time
	HasMore                                                      bool
	Offset                                                       int
	Previous, Next                                               string
}

var tabs = map[string][2]string{
	"organize":   {"Organização por pasta", "Revise os e-mails indexados e organize cada pasta no seu ritmo."},
	"folder":     {"Mensagens da pasta", "Revise a classificação e os descartes sugeridos nesta pasta."},
	"tasks":      {"Pendências", "Solicitações de TI que ainda precisam de atendimento."},
	"review":     {"Triagem manual", "Mensagens que precisam de uma classificação."},
	"junk":       {"Descarte sugerido", "Revise as sugestões antes de descartar mensagens no painel."},
	"history":    {"Histórico", "Evidências, correspondência e atendimentos concluídos."},
	"drafts":     {"Rascunhos", "Respostas salvas no painel para revisão."},
	"learning":   {"Aprendizados", "Regras sugeridas a partir das suas correções de triagem."},
	"retire":     {"Revisão após 30 dias", "Atendimentos simples concluídos que podem sair da fila local."},
	"discarded":  {"Descartes locais", "Recupere uma mensagem para trazê-la de volta ao painel."},
	"quarantine": {"Quarentena no Expresso", "Restaure mensagens para a pasta original."},
	"verify":     {"Conferência no Expresso", "Operações que aguardam confirmação do resultado."},
}

func basePage(state triage.State, sess session, status worker.Status, demo bool) page {
	now := status.Now
	hours := state.Hours.Effective()
	p := page{Hours: hours, CSRF: sess.csrf, Login: state.Login, Configured: (state.Login != "" && state.Secret != "") || demo,
		Date: dateLabel(now), Exclude: strings.Join(state.Exclude, "\n"), LastSync: state.LastSync, Operation: status,
		CanActivate: hours.CanActivate(now), Demo: demo, RemoteWrites: state.RemoteWrites, InboxZero: state.InboxZero}
	limit := state.AI.DailyLimit
	if limit == 0 {
		limit = triage.DefaultDailyAI
	}
	p.AI = aiView{Enabled: state.AI.Enabled, HasKey: state.AI.Key != "", Model: state.AI.EffectiveModel(), DefaultModel: triage.DefaultAIModel,
		Limit: limit, Used: state.AIUsage[now.Format("2006-01-02")]}
	categories := map[string]int{}
	for _, item := range state.Items {
		if state.MailOperations[item.LastRemote].NeedsCheck() {
			p.Counter.ToVerify++
		}
		if item.Quarantined {
			p.Counter.Quarantined++
			continue
		}
		if item.Discarded {
			p.Counter.Discarded++
			continue
		}
		if item.Draft != "" && !item.DraftOnExpresso.Valid() {
			p.Counter.Drafts++
		}
		if item.RetireAt(now) {
			p.Counter.Retire++
		}
		switch {
		case item.Kind == triage.Task && item.ResolvedAt.IsZero() && !state.IsSuperseded(item):
			p.Counter.Pending++
			categories[item.Category]++
			if item.Priority == 3 {
				p.Counter.High++
			}
		case item.Kind == triage.Review:
			p.Counter.Review++
		case item.Kind == triage.Junk:
			p.Counter.Junk++
		case item.Kind == triage.History || !item.ResolvedAt.IsZero() || state.IsSuperseded(item):
			p.Counter.History++
		}
	}
	for name, count := range categories {
		icon := "layers"
		switch name {
		case "Acesso e senhas":
			icon = "key"
		case "Sistemas":
			icon = "monitor"
		case "Incidentes":
			icon = "activity"
		case "Suporte geral":
			icon = "headset"
		}
		p.Categories = append(p.Categories, category{Name: name, Count: count, Icon: icon})
	}
	sort.Slice(p.Categories, func(i, j int) bool {
		a, b := p.Categories[i], p.Categories[j]
		return a.Count > b.Count || (a.Count == b.Count && a.Name < b.Name)
	})
	for _, rule := range state.Rules {
		if rule.Status == "pending" {
			p.Counter.Learning++
		}
		p.Rules = append(p.Rules, rule)
	}
	slices.SortFunc(p.Rules, func(a, b triage.Rule) int {
		if (a.Status == "pending") != (b.Status == "pending") {
			if a.Status == "pending" {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(a.Category, b.Category), strings.Compare(a.Term, b.Term))
	})
	return p
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, sess session) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	p := basePage(state, sess, s.worker.Status(), s.demo)
	p.Page = r.URL.Query().Get("view")
	if _, ok := tabs[p.Page]; !ok {
		p.Page = "tasks"
	}
	p.Title, p.Description = tabs[p.Page][0], tabs[p.Page][1]
	p.Filter = limited(r.URL.Query().Get("category"), 80)
	if folder := r.URL.Query().Get("folder"); len(folder) <= 1024 && utf8.ValidString(folder) {
		p.Folder = folder
	}
	if p.Page == "organize" {
		p.Folders = summarizeFolders(state)
	}
	if p.Page == "folder" && p.Folder != "" {
		p.Title = p.Folder
	}
	p.Query = limited(r.URL.Query().Get("q"), 160)
	query := strings.ToLower(strings.TrimSpace(p.Query))
	now := time.Now()
	for _, item := range state.Items {
		if !inView(item, p.Page, now, state.IsSuperseded(item), state.MailOperations[item.LastRemote].NeedsCheck()) ||
			(p.Filter != "" && p.Filter != item.Category) || (p.Page == "folder" && item.Location().Folder != p.Folder) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(item.Subject+" "+item.Sender+" "+item.Folder), query) {
			continue
		}
		p.Items = append(p.Items, item)
	}
	slices.SortFunc(p.Items, func(a, b triage.Item) int {
		if (p.Page == "tasks" || p.Page == "folder") && a.Priority != b.Priority {
			return cmp.Compare(b.Priority, a.Priority)
		}
		return cmp.Or(b.Received.Compare(a.Received), strings.Compare(a.ID, b.ID))
	})
	const pageSize = 25
	start := 0
	if offset := r.URL.Query().Get("before"); offset != "" {
		for i, item := range p.Items {
			if item.ID == offset {
				start = (i + 1) / pageSize * pageSize
				break
			}
		}
	}
	if start >= len(p.Items) {
		start = 0
	}
	end := min(len(p.Items), start+pageSize)
	p.Offset = start
	p.HasMore = end < len(p.Items)
	// Links use a page boundary ID instead of an unbounded user offset.
	if start > pageSize {
		p.Previous = p.Items[start-pageSize-1].ID
	}
	if p.HasMore {
		p.Next = p.Items[end-1].ID
	}
	p.Items = p.Items[start:end]
	name := "dashboard"
	if r.Header.Get("HX-Request") == "true" {
		name = "workspace"
	}
	s.render(w, http.StatusOK, name, p)
}

func summarizeFolders(state triage.State) []folderSummary {
	counts := map[string]folderSummary{}
	for name := range state.Cursors {
		counts[name] = folderSummary{Name: name}
	}
	for _, item := range state.Items {
		if item.Discarded || item.Quarantined || item.Location().Folder == "" {
			continue
		}
		name := item.Location().Folder
		folder := counts[name]
		folder.Name = name
		folder.Total++
		switch {
		case item.Kind == triage.Junk:
			folder.Junk++
		case item.Kind == triage.Review:
			folder.Review++
		case item.Kind == triage.Task && item.ResolvedAt.IsZero() && !state.IsSuperseded(item):
			folder.Pending++
		default:
			folder.History++
		}
		counts[name] = folder
	}
	out := make([]folderSummary, 0, len(counts))
	for _, folder := range counts {
		out = append(out, folder)
	}
	slices.SortFunc(out, func(a, b folderSummary) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name))
	})
	return out
}

func inView(item triage.Item, view string, now time.Time, superseded, verify bool) bool {
	if view == "verify" {
		return verify
	}
	if item.Quarantined || view == "quarantine" {
		return item.Quarantined && view == "quarantine"
	}
	if item.Discarded || view == "discarded" {
		return item.Discarded && view == "discarded"
	}
	switch view {
	case "folder":
		return true
	case "tasks":
		return item.Kind == triage.Task && item.ResolvedAt.IsZero() && !superseded
	case "review", "junk":
		return string(item.Kind) == view
	case "history":
		return item.Kind == triage.History || !item.ResolvedAt.IsZero() || superseded
	case "drafts":
		return item.Draft != ""
	case "retire":
		return item.RetireAt(now)
	default:
		return false
	}
}

func (s *Server) operation(w http.ResponseWriter, r *http.Request, sess session) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	status := s.worker.Status()
	hours := state.Hours.Effective()
	p := page{Hours: hours, CSRF: sess.csrf, Operation: status, Demo: s.demo, LastSync: state.LastSync,
		Configured: (state.Login != "" && state.Secret != "") || s.demo, CanActivate: hours.CanActivate(status.Now)}
	s.render(w, http.StatusOK, "operation", p)
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request, sess session) {
	s.settingsPage(w, r, sess, http.StatusOK, "")
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, sess session, status int, message string) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	p := basePage(state, sess, s.worker.Status(), s.demo)
	p.Page, p.Title, p.Error = "settings", "Configurações", message
	if s.lan != nil && isLocal(r) && !s.demo {
		p.ShowNetwork = true
		p.Network = s.lan.Info(state.Network)
		if slices.Contains(p.Network.Choices, p.Network.IP) {
			p.SuggestedIP = p.Network.IP
		} else if len(p.Network.Choices) > 0 {
			p.SuggestedIP = p.Network.Choices[0]
		}
	}
	if r.URL.Query().Get("saved") == "1" {
		p.Notice = "Configuração do Expresso salva."
	} else if r.URL.Query().Get("saved") == "ai" {
		p.Notice = "Configuração do OpenRouter salva."
	} else if r.URL.Query().Get("saved") == "network" {
		p.Notice = "Configuração de rede salva."
	} else if r.URL.Query().Get("saved") == "hours" {
		p.Notice = "Horário de análise salvo."
	}
	s.render(w, status, "settings", p)
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request, sess session) {
	if s.demo {
		http.Error(w, "A demonstração usa uma caixa fictícia.", http.StatusForbidden)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("login"))
	password := r.PostForm.Get("secret")
	address, err := mail.ParseAddress(username)
	if len(username) > 254 || err != nil || address.Address != username || !strings.Contains(username, "@") ||
		len(password) > 512 || strings.ContainsAny(password, "\r\n\x00") {
		s.settingsPage(w, r, sess, http.StatusBadRequest, "Informe o endereço completo da conta e uma senha válida.")
		return
	}
	var exclude []string
	for _, folder := range strings.Split(r.PostForm.Get("exclude"), "\n") {
		folder = strings.TrimSpace(folder)
		if folder == "" {
			continue
		}
		if len(folder) > 1024 || len(exclude) >= 50 || strings.IndexFunc(folder, unicode.IsControl) >= 0 {
			s.settingsPage(w, r, sess, http.StatusBadRequest, "Informe até 50 nomes de pasta válidos, um por linha.")
			return
		}
		exclude = append(exclude, folder)
	}
	err = s.store.Update(func(state *triage.State) error {
		if state.Login != "" && state.Login != username {
			return errors.New("Este cofre está associado à conta original. Use um diretório de dados separado para outra conta.")
		}
		if password == "" && state.Secret == "" {
			return errors.New("Informe a senha IMAP da conta.")
		}
		state.Login, state.Exclude = username, exclude
		state.RemoteWrites = r.PostForm.Get("remote_writes") == "on"
		state.InboxZero = r.PostForm.Get("inbox_zero") == "on"
		if password != "" {
			state.Secret = password
		}
		return nil
	})
	if err != nil {
		message := "Não foi possível salvar a configuração."
		if err.Error() == "Informe a senha IMAP da conta." || strings.HasPrefix(err.Error(), "Este cofre está associado") {
			message = err.Error()
		}
		s.settingsPage(w, r, sess, http.StatusBadRequest, message)
		return
	}
	s.worker.Refresh()
	s.redirect(w, r, "/settings?saved=1")
}

func (s *Server) saveHours(w http.ResponseWriter, r *http.Request, sess session) {
	hours, err := triage.ParseHours(r.PostForm.Get("start"), r.PostForm.Get("end"))
	if err != nil {
		s.settingsPage(w, r, sess, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.worker.SetHours(hours); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirect(w, r, "/settings?saved=hours")
}

func (s *Server) saveNetwork(w http.ResponseWriter, r *http.Request, sess session) {
	if s.lan == nil || !isLocal(r) || s.demo {
		http.Error(w, "Configure a rede no navegador da máquina que executa o Tecnomail.", http.StatusForbidden)
		return
	}
	if err := s.lan.Apply(r.PostForm.Get("enabled") == "on", r.PostForm.Get("address")); err != nil {
		s.settingsPage(w, r, sess, http.StatusBadRequest, err.Error())
		return
	}
	s.redirect(w, r, "/settings?saved=network")
}

func (s *Server) downloadCertificate(w http.ResponseWriter, r *http.Request, _ session) {
	if s.lan == nil || !isLocal(r) || s.demo {
		http.NotFound(w, r)
		return
	}
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(state.Network.Certificate) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/pkix-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="Tecnomail-Rede.crt"`)
	_, _ = w.Write(state.Network.Certificate)
}

func (s *Server) saveAI(w http.ResponseWriter, r *http.Request, sess session) {
	if s.demo {
		http.Error(w, "A demonstração usa uma caixa fictícia.", http.StatusForbidden)
		return
	}
	form := r.PostForm
	model, key := strings.TrimSpace(form.Get("model")), strings.TrimSpace(form.Get("key"))
	enabled, remove := form.Get("enabled") == "on", form.Get("remove_key") == "on"
	limit, err := strconv.Atoi(form.Get("limit"))
	switch {
	case model != "" && !openrouter.ValidModel(model):
		s.settingsPage(w, r, sess, http.StatusBadRequest, "Informe um identificador de modelo no formato autor/modelo.")
		return
	case key != "" && !openrouter.ValidKey(key):
		s.settingsPage(w, r, sess, http.StatusBadRequest, "Informe uma chave válida do OpenRouter.")
		return
	case err != nil || limit < 1 || limit > triage.MaxDailyAI:
		s.settingsPage(w, r, sess, http.StatusBadRequest, "O limite diário deve ser de 1 a 250 chamadas.")
		return
	}
	missing := errors.New("para habilitar a IA, informe a chave")
	err = s.store.Update(func(state *triage.State) error {
		next := state.AI
		next.Enabled, next.Model, next.DailyLimit = enabled, model, limit
		if key != "" {
			next.Key = key
		}
		if remove {
			next.Key = ""
			next.Enabled = false
		}
		if next.Enabled && next.Key == "" {
			return missing
		}
		state.AI = next
		return nil
	})
	if errors.Is(err, missing) {
		s.settingsPage(w, r, sess, http.StatusBadRequest, "Para habilitar a IA, informe a chave do OpenRouter.")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.worker.Refresh()
	s.redirect(w, r, "/settings?saved=ai")
}

func (s *Server) activate(w http.ResponseWriter, r *http.Request, _ session) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !s.demo && (state.Login == "" || state.Secret == "") {
		s.redirect(w, r, "/settings")
		return
	}
	if err := s.worker.Activate(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.redirect(w, r, "/")
}

func (s *Server) pause(w http.ResponseWriter, r *http.Request, _ session) {
	s.worker.Pause()
	s.redirect(w, r, "/")
}

func (s *Server) itemPage(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderItem(w, r, sess, http.StatusOK, "")
}

func (s *Server) renderItem(w http.ResponseWriter, r *http.Request, sess session, status int, notice string) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	item, ok := state.Items[r.PathValue("id")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	p := basePage(state, sess, s.worker.Status(), s.demo)
	p.Page, p.Title, p.Item, p.Error = "detail", "Mensagem", item, notice
	p.Superseded = state.IsSuperseded(item)
	p.InInbox = strings.EqualFold(item.Location().Folder, "INBOX")
	p.Mail = state.MailOperations[item.LastRemote]
	p.CanVerify = p.Mail.NeedsCheck() && s.mail != nil
	if s.mail != nil && !p.CanVerify {
		p.CanRestore = item.Quarantined && (state.RemoteWrites || item.AutoMoved)
		if state.RemoteWrites {
			p.CanMove = item.CanMove(time.Now())
			p.CanExportDraft = item.CanExportDraft()
		}
	}
	s.render(w, status, "detail", p)
}

func (s *Server) mailAction(w http.ResponseWriter, r *http.Request, sess session) {
	if s.demo || s.mail == nil {
		http.Error(w, "Operação indisponível.", http.StatusForbidden)
		return
	}
	action := triage.MailAction(r.PostForm.Get("action"))
	switch action {
	case triage.Quarantine, triage.Restore, triage.ExportDraft, "verify":
	default:
		s.actionError(w, r, errAction)
		return
	}
	id := r.PathValue("id")
	err := s.mail.Apply(r.Context(), id, r.PostForm.Get("operation"), action)
	switch {
	case err == nil:
		s.redirect(w, r, "/item/"+id)
	case errors.Is(err, expresso.ErrRemoteItem):
		http.NotFound(w, r)
	case errors.Is(err, expresso.ErrRemoteConflict), errors.Is(err, expresso.ErrRemoteIneligible), errors.Is(err, expresso.ErrRemoteDisabled):
		s.renderItem(w, r, sess, http.StatusConflict, err.Error())
	default:
		s.internalError(w, r, err)
	}
}

var errUnknown = errors.New("registro não encontrado")
var errAction = errors.New("ação inválida para este registro")

func (s *Server) changeItem(w http.ResponseWriter, r *http.Request, _ session) {
	id, action := r.PathValue("id"), r.PostForm.Get("action")
	err := s.store.Update(func(state *triage.State) error {
		item, ok := state.Items[id]
		if !ok {
			return errUnknown
		}
		if item.Quarantined || state.MailOperations[item.LastRemote].NeedsCheck() || (item.Discarded && action != "recover") {
			return errAction
		}
		switch action {
		case "keep_inbox", "resume_inbox":
			if !strings.EqualFold(item.Location().Folder, "INBOX") {
				return errAction
			}
			item.KeepInbox = action == "keep_inbox"
		case "resolve":
			if item.Kind != triage.Task || !item.ResolvedAt.IsZero() {
				return errAction
			}
			item.ResolvedAt = time.Now()
		case "reopen":
			if item.Kind != triage.Task || item.ResolvedAt.IsZero() {
				return errAction
			}
			item.ResolvedAt, item.RetireDismissed = time.Time{}, false
		case "discard":
			item.Discarded = true
		case "recover":
			if !item.Discarded {
				return errAction
			}
			item.Discarded = false
		case "keep":
			item.RetireDismissed = true
		case "draft_template":
			if item.Outgoing || item.DraftFolder || item.Draft != "" {
				return errAction
			}
			item.Draft = "Olá,\n\nRecebemos sua solicitação e vamos verificar o ocorrido. Se houver informações adicionais sobre o erro e o horário em que aconteceu, por favor compartilhe esses detalhes.\n\nEquipe GTEC"
		case "draft":
			if item.Outgoing || item.DraftFolder {
				return errAction
			}
			item.Draft = strings.TrimSpace(strings.ToValidUTF8(r.PostForm.Get("draft"), "�"))
			if len(item.Draft) > 6000 {
				return errAction
			}
		case "correct":
			kind := triage.Kind(r.PostForm.Get("kind"))
			category := strings.TrimSpace(r.PostForm.Get("category"))
			if !kind.Valid() || len(category) > 80 || category == "" || !utf8.ValidString(category) ||
				strings.IndexFunc(category, unicode.IsControl) >= 0 || item.Outgoing || item.DraftFolder {
				return errAction
			}
			state.Correct(id, kind, category)
			return nil
		default:
			return errAction
		}
		state.Items[id] = item
		return nil
	})
	if err != nil {
		s.actionError(w, r, err)
		return
	}
	s.redirect(w, r, "/item/"+id)
}

func (s *Server) learning(w http.ResponseWriter, r *http.Request, _ session) {
	decision := r.PostForm.Get("decision")
	id := r.PathValue("id")
	err := s.store.Update(func(state *triage.State) error {
		rule, ok := state.Rules[id]
		if !ok {
			return errUnknown
		}
		if rule.Status != "pending" || (decision != "accepted" && decision != "rejected") {
			return errAction
		}
		rule.Status = decision
		state.Rules[id] = rule
		return nil
	})
	if err != nil {
		s.actionError(w, r, err)
		return
	}
	s.redirect(w, r, "/?view=learning")
}

func (s *Server) actionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errUnknown):
		http.NotFound(w, r)
	case errors.Is(err, errAction):
		http.Error(w, "Ação inválida. Atualize o painel e tente novamente.", http.StatusBadRequest)
	default:
		s.internalError(w, r, err)
	}
}

func dateLabel(now time.Time) string {
	week := [...]string{"Domingo", "Segunda-feira", "Terça-feira", "Quarta-feira", "Quinta-feira", "Sexta-feira", "Sábado"}
	months := [...]string{"jan", "fev", "mar", "abr", "mai", "jun", "jul", "ago", "set", "out", "nov", "dez"}
	return week[now.Weekday()] + ", " + now.Format("2") + " de " + months[now.Month()-1]
}

func limited(s string, length int) string {
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:min(length, len(runes))]))
}

func kindName(kind triage.Kind) string {
	switch kind {
	case triage.Task:
		return "Pendência"
	case triage.History:
		return "Histórico"
	case triage.Junk:
		return "Descarte sugerido"
	default:
		return "Triagem manual"
	}
}

func priorityName(priority int) string {
	switch priority {
	case 3:
		return "Alta"
	case 2:
		return "Média"
	case 1:
		return "Normal"
	default:
		return "—"
	}
}

func monogram(sender string) string {
	parts := strings.FieldsFunc(sender, func(r rune) bool { return r == '.' || r == '@' || r == '-' || r == '_' })
	if len(parts) == 0 {
		return "?"
	}
	first, _ := utf8.DecodeRuneInString(parts[0])
	if len(parts) == 1 {
		return strings.ToUpper(string(first))
	}
	second, _ := utf8.DecodeRuneInString(parts[1])
	return strings.ToUpper(string([]rune{first, second}))
}
