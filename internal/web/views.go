package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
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
	"tecnomail/internal/update"
	"tecnomail/internal/worker"
)

type counter struct {
	Pending, Review, Junk, History, Drafts, Learning, Retire int
	High, Quarantined, ToVerify                              int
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
	Items                                                        []queueRow
	Queue                                                        queueLocation
	BatchActions                                                 []batchAction
	Categories                                                   []category
	Rules                                                        []triage.Rule
	Item                                                         triage.Item
	Mail                                                         triage.MailOperation
	RemoteWrites, CanMove, CanRestore, CanExportDraft, CanVerify bool
	LastSync                                                     time.Time
	HasMore                                                      bool
	Offset                                                       int
	Previous, Next                                               string
	EditDraft, EditKind, EditCategory                            string
	// TeachNotice carries POST-redirect feedback and doubles as the draft for
	// the teaching form: a failed submission keeps what the operator typed.
	TeachNotice, TeachTerm, TeachKind, TeachCategory string
	TeachPriority                                    int
	AssistNotice                                     string
	TeachSuggested                                   string
	// CanAssist gates the per-message AI button, CanAssistBatch the review
	// sweep, and AssistBusy signals a previous attempt already spent today.
	CanAssist, CanAssistBatch, AssistBusy bool
	StartValue, EndValue                  string
	// Update is the newer version this machine may install; Version is running.
	Update, Version string
}

var tabs = map[string][2]string{
	"organize":   {"Organização por pasta", "Revise os e-mails indexados e organize cada pasta no seu ritmo."},
	"folder":     {"Mensagens da pasta", "Revise a classificação e os descartes sugeridos nesta pasta."},
	"tasks":      {"Pendências", "Solicitações de TI que ainda precisam de atendimento."},
	"review":     {"Triagem manual", "Mensagens que precisam de uma classificação."},
	"junk":       {"Descarte sugerido", "Revise as sugestões e arquive o que não é atendimento."},
	"history":    {"Histórico", "Evidências, correspondência e atendimentos concluídos."},
	"drafts":     {"Rascunhos", "Respostas salvas no painel para revisão."},
	"learning":   {"Aprendizados", "Regras sugeridas a partir das suas correções de triagem."},
	"retire":     {"Revisão após 30 dias", "Atendimentos simples concluídos que podem sair da fila local."},
	"quarantine": {"Quarentena no Expresso", "Restaure mensagens para a pasta original."},
	"verify":     {"Conferência no Expresso", "Operações que aguardam confirmação do resultado."},
}

func basePage(state triage.State, sess session, status worker.Status, demo bool) page {
	now := status.Now
	hours := state.Hours.Effective()
	p := page{Hours: hours, CSRF: sess.csrf, Login: state.Login, Configured: (state.Login != "" && state.Secret != "") || demo,
		Date: dateLabel(now), Exclude: strings.Join(state.Exclude, "\n"), LastSync: state.LastSync, Operation: status,
		CanActivate: hours.CanActivate(now), Demo: demo, Version: update.Version, RemoteWrites: state.RemoteWrites, InboxZero: state.InboxZero}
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
	s.renderDashboard(w, r, sess, readQueue(r.URL.Query()), http.StatusOK, "", "")
}

func (s *Server) renderDashboard(w http.ResponseWriter, r *http.Request, sess session, queue queueLocation, status int, notice, problem string) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	p := basePage(state, sess, s.worker.Status(), s.demo)
	p.Update = s.updateOffer(r)
	p.Queue = queue
	p.Page, p.Filter, p.Folder, p.Query = queue.View, queue.Category, queue.Folder, queue.Query
	p.Notice, p.Error = notice, problem
	p.Title, p.Description = tabs[p.Page][0], tabs[p.Page][1]
	now := time.Now()
	p.TeachNotice, p.TeachTerm, p.TeachKind, p.TeachCategory, p.AssistNotice, p.TeachPriority = teachForm(r)
	if p.Page == "learning" {
		p.TeachKind = teachKindOr(p.TeachKind, "junk")
		p.TeachCategory = teachCategoryOr(p.TeachCategory, "Revisão de descarte")
		p.TeachPriority = 0
	}
	p.CanAssistBatch = canAssistBatch(state, now, s.demo)
	if r.URL.Query().Get("taught") != "" {
		p.TeachNotice = "Regra criada e aplicada. Novas mensagens com o termo seguem a nova classificação."
	}
	if p.AssistNotice != "" {
		p.AssistNotice = assistNotice(p.AssistNotice)
	}
	if p.Page == "organize" {
		p.Folders = summarizeFolders(state)
	}
	if p.Page == "folder" && p.Folder != "" {
		p.Title = p.Folder
	}
	items := queue.items(state, now)
	slices.SortFunc(items, func(a, b triage.Item) int {
		if queue.ByPriority && a.Priority != b.Priority {
			return cmp.Compare(b.Priority, a.Priority)
		}
		return cmp.Or(b.Received.Compare(a.Received), strings.Compare(a.ID, b.ID))
	})
	start := 0
	if offset := queue.Before; offset != "" {
		for i, item := range items {
			if item.ID == offset {
				start = (i + 1) / pageSize * pageSize
				break
			}
		}
	}
	if start >= len(items) {
		start = 0
	}
	end := min(len(items), start+pageSize)
	p.Offset = start
	p.HasMore = end < len(items)
	// Links use a page boundary ID instead of an unbounded user offset.
	if start > pageSize {
		p.Previous = items[start-pageSize-1].ID
	}
	if p.HasMore {
		p.Next = items[end-1].ID
	}
	for _, item := range items[start:end] {
		row := queueRow{Item: item, ReceivedLabel: receivedLabel(item.Received, now)}
		for _, action := range batchActions[p.Page] {
			if s.batchAllowed(state, item, action, now) {
				row.Actions = append(row.Actions, action.Code)
				if !slices.Contains(p.BatchActions, action) {
					p.BatchActions = append(p.BatchActions, action)
				}
			}
		}
		p.Items = append(p.Items, row)
	}
	// Keep the action menu in the same order as selections and pages change.
	p.BatchActions = slices.DeleteFunc(slices.Clone(batchActions[p.Page]), func(action batchAction) bool {
		return !slices.Contains(p.BatchActions, action)
	})
	name := "dashboard"
	if r.Header.Get("HX-Request") == "true" {
		name = "workspace"
	}
	s.render(w, status, name, p)
}

func summarizeFolders(state triage.State) []folderSummary {
	counts := map[string]folderSummary{}
	for name := range state.Cursors {
		counts[name] = folderSummary{Name: name}
	}
	for _, item := range state.Items {
		if item.Quarantined || item.Location().Folder == "" {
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
	p.Update = s.updateOffer(r)
	p.Page, p.Title, p.Error = "settings", "Configurações", message
	hours := state.Hours.Effective()
	if s.lan != nil && isLocal(r) && !s.demo {
		p.ShowNetwork = true
		p.Network = s.lan.Info(state.Network)
		if slices.Contains(p.Network.Choices, p.Network.IP) {
			p.SuggestedIP = p.Network.IP
		} else if len(p.Network.Choices) > 0 {
			p.SuggestedIP = p.Network.Choices[0]
		}
	}
	p.StartValue, p.EndValue = hours.StartTime(), hours.EndTime()
	if r.Method == http.MethodPost && status >= 400 {
		keepSubmitted(&p, r)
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

func (s *Server) demoRefused(w http.ResponseWriter, r *http.Request) {
	s.fail(w, r, problem{Status: http.StatusForbidden, Title: "Indisponível na demonstração",
		Message: "A demonstração usa uma caixa fictícia e não grava configurações.", Back: "/settings", BackLabel: "Voltar às configurações"})
}

// keepSubmitted shows the rejected values again, so a validation error costs
// the operator a correction instead of retyping the whole form.
func keepSubmitted(p *page, r *http.Request) {
	form := r.PostForm
	switch r.URL.Path {
	case "/settings":
		p.Exclude = form.Get("exclude")
		p.RemoteWrites, p.InboxZero = form.Get("remote_writes") == "on", form.Get("inbox_zero") == "on"
		if p.Login == "" {
			p.Login = strings.TrimSpace(form.Get("login"))
		}
	case "/settings/ai":
		p.AI.Model, p.AI.Enabled = strings.TrimSpace(form.Get("model")), form.Get("enabled") == "on"
		if limit, err := strconv.Atoi(form.Get("limit")); err == nil {
			p.AI.Limit = limit
		}
	case "/settings/hours":
		p.StartValue, p.EndValue = form.Get("start"), form.Get("end")
	}
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request, sess session) {
	if s.demo {
		s.demoRefused(w, r)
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
		s.fail(w, r, problem{Status: http.StatusForbidden, Title: "Rede só pela estação",
			Message: "Configure o acesso pela rede no navegador da máquina que executa o Tecnomail.", Back: "/settings", BackLabel: "Voltar às configurações"})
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
		s.notFound(w, r)
		return
	}
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(state.Network.Certificate) == 0 {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/pkix-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="Tecnomail-Rede.crt"`)
	_, _ = w.Write(state.Network.Certificate)
}

func (s *Server) saveAI(w http.ResponseWriter, r *http.Request, sess session) {
	if s.demo {
		s.demoRefused(w, r)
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
		s.fail(w, r, problem{Status: http.StatusConflict, Title: "Não foi possível ativar a análise", Message: err.Error()})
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

// itemEdit carries rejected form input back into the detail page.
type itemEdit struct {
	Draft, Kind, Category string
	Correcting            bool
}

func (s *Server) renderItem(w http.ResponseWriter, r *http.Request, sess session, status int, notice string) {
	s.renderItemEdit(w, r, sess, status, notice, nil)
}

func (s *Server) renderItemEdit(w http.ResponseWriter, r *http.Request, sess session, status int, notice string, edit *itemEdit) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	item, ok := state.Items[r.PathValue("id")]
	if !ok {
		s.notFound(w, r)
		return
	}
	p := basePage(state, sess, s.worker.Status(), s.demo)
	p.Update = s.updateOffer(r)
	p.Page, p.Title, p.Item, p.Error = "detail", "Mensagem", item, notice
	p.EditDraft, p.EditKind, p.EditCategory = item.Draft, string(item.Kind), item.Category
	p.TeachSuggested = triage.SuggestTerm(item.Subject)
	p.TeachNotice, p.TeachTerm, p.TeachKind, p.TeachCategory, p.AssistNotice, p.TeachPriority = teachForm(r)
	p.TeachTerm = teachTermOr(p.TeachTerm, p.TeachSuggested)
	p.TeachKind = teachKindOr(p.TeachKind, string(item.Kind))
	if p.TeachKind == "review" {
		p.TeachKind = string(triage.Task)
	}
	p.TeachCategory = teachCategoryOr(p.TeachCategory, item.Category)
	if p.TeachKind == string(triage.Task) && (p.TeachPriority < 1 || p.TeachPriority > 3) {
		p.TeachPriority = max(item.Priority, 1)
	}
	if p.TeachKind != string(triage.Task) {
		p.TeachPriority = 0
	}
	if r.URL.Query().Get("taught") != "" {
		p.TeachNotice = "Regra criada e aplicada. Novas mensagens com o termo seguem a nova classificação."
	}
	if p.AssistNotice != "" {
		p.AssistNotice = assistNotice(p.AssistNotice)
	}
	p.CanAssist = !s.demo && state.AI.Enabled && state.AI.Key != "" && item.AIAssistable()
	p.AssistBusy = item.AIAttemptDay == time.Now().Format("2006-01-02")
	if edit != nil {
		if edit.Correcting {
			p.EditKind, p.EditCategory = edit.Kind, edit.Category
		} else {
			p.EditDraft = edit.Draft
		}
	}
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
		s.fail(w, r, problem{Status: http.StatusForbidden, Title: "Operação indisponível",
			Message: "As operações no Expresso não estão disponíveis neste modo.", Back: "/item/" + r.PathValue("id"), BackLabel: "Voltar à mensagem"})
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
		s.notFound(w, r)
	case errors.Is(err, expresso.ErrRemoteConflict), errors.Is(err, expresso.ErrRemoteIneligible), errors.Is(err, expresso.ErrRemoteDisabled):
		s.renderItem(w, r, sess, http.StatusConflict, err.Error())
	default:
		s.internalError(w, r, err)
	}
}

var errUnknown = errors.New("registro não encontrado")
var errAction = errors.New("ação inválida para este registro")

func (s *Server) changeItem(w http.ResponseWriter, r *http.Request, sess session) {
	id, action := r.PathValue("id"), r.PostForm.Get("action")
	priority, _ := strconv.Atoi(r.PostForm.Get("priority"))
	change := itemChange{Action: action, Kind: triage.Kind(r.PostForm.Get("kind")), Priority: priority,
		Category: strings.TrimSpace(r.PostForm.Get("category")), Draft: cleanDraft(r.PostForm.Get("draft"))}
	// Rejected input keeps what the operator typed instead of discarding it.
	switch {
	case action == "draft" && utf8.RuneCountInString(change.Draft) > maxDraft:
		s.renderItemEdit(w, r, sess, http.StatusBadRequest, "O rascunho passa de 6.000 caracteres. Reduza o texto e salve de novo; o que você digitou foi mantido.", &itemEdit{Draft: change.Draft, Kind: string(change.Kind), Category: change.Category})
		return
	case action == "correct" && (!change.Kind.Valid() || change.Category == "" || utf8.RuneCountInString(change.Category) > maxCategory ||
		!utf8.ValidString(change.Category) || strings.IndexFunc(change.Category, unicode.IsControl) >= 0):
		s.renderItemEdit(w, r, sess, http.StatusBadRequest, "Escolha um tipo e informe uma categoria de até 80 caracteres, sem quebras de linha.", &itemEdit{Draft: change.Draft, Kind: string(change.Kind), Category: change.Category, Correcting: true})
		return
	}
	err := s.store.Update(func(state *triage.State) error {
		item, ok := state.Items[id]
		if !ok {
			return errUnknown
		}
		if err := change.apply(state, item, time.Now()); err != nil {
			return err
		}
		if action == "priority" || action == "correct" {
			state.Discover()
		}
		return nil
	})
	if err != nil {
		s.actionError(w, r, err)
		return
	}
	s.redirect(w, r, "/item/"+id)
}

// The forms count characters (maxlength), so the server must too: accented
// Portuguese text is longer in bytes than in characters.
const (
	maxDraft    = 6000
	maxCategory = 80
)

// cleanDraft trims the text and stores line breaks as LF, which is what the
// textarea counts against its maxlength before the browser submits CRLF.
func cleanDraft(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "�"), "\r\n", "\n")
	return strings.TrimSpace(strings.ReplaceAll(text, "\r", "\n"))
}

type itemChange struct {
	Action, Category, Draft string
	Kind                    triage.Kind
	Priority                int
}

func (c itemChange) allowed(state triage.State, item triage.Item) bool {
	if item.Quarantined || state.MailOperations[item.LastRemote].NeedsCheck() {
		return false
	}
	switch c.Action {
	case "keep_inbox", "resume_inbox":
		return strings.EqualFold(item.Location().Folder, "INBOX")
	case "resolve":
		return item.Kind == triage.Task && item.ResolvedAt.IsZero() && !state.IsSuperseded(item)
	case "reopen":
		return item.Kind == triage.Task && !item.ResolvedAt.IsZero() && !state.IsSuperseded(item)
	case "archive":
		return !item.Outgoing && !item.DraftFolder && !(item.Kind == triage.History && item.ResolvedAt.IsZero())
	case "keep":
		return !item.ResolvedAt.IsZero() && !item.RetireDismissed
	case "draft_template":
		return !item.Outgoing && !item.DraftFolder && item.Draft == ""
	case "draft":
		return !item.Outgoing && !item.DraftFolder && utf8.RuneCountInString(c.Draft) <= maxDraft
	case "correct":
		return !item.Outgoing && !item.DraftFolder && c.Kind.Valid() && c.Category != "" && utf8.RuneCountInString(c.Category) <= maxCategory &&
			utf8.ValidString(c.Category) && strings.IndexFunc(c.Category, unicode.IsControl) < 0
	case "priority":
		return item.Kind == triage.Task && !item.Outgoing && !item.DraftFolder && c.Priority >= 1 && c.Priority <= 3
	default:
		return false
	}
}

func (c itemChange) apply(state *triage.State, item triage.Item, now time.Time) error {
	if !c.allowed(*state, item) {
		return errAction
	}
	switch c.Action {
	case "keep_inbox", "resume_inbox":
		item.KeepInbox = c.Action == "keep_inbox"
	case "resolve":
		item.ResolvedAt = now
	case "reopen":
		item.ResolvedAt, item.RetireDismissed = time.Time{}, false
	case "archive":
		state.Archive(item.ID)
		return nil
	case "keep":
		item.RetireDismissed = true
	case "draft_template":
		item.Draft = "Olá,\n\nRecebemos sua solicitação e vamos verificar o ocorrido. Se houver informações adicionais sobre o erro e o horário em que aconteceu, por favor compartilhe esses detalhes.\n\nEquipe GTEC"
	case "draft":
		item.Draft = c.Draft
	case "correct":
		state.Correct(item.ID, c.Kind, c.Category)
		return nil
	case "priority":
		state.SetPriority(item.ID, c.Priority)
		return nil
	}
	state.Items[item.ID] = item
	return nil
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

func teachForm(r *http.Request) (notice, term, kind, category, assist string, priority int) {
	query := r.URL.Query()
	notice = query.Get("teach")
	term, kind, category, assist = query.Get("term"), query.Get("kind"), query.Get("category"), query.Get("assist")
	if priority, _ = strconv.Atoi(query.Get("priority")); priority < 0 || priority > 3 {
		priority = 0
	}
	return notice, term, kind, category, assist, priority
}

func teachKindOr(kind, fallback string) string {
	if triage.Kind(kind).Valid() {
		return kind
	}
	return fallback
}

func teachCategoryOr(category, fallback string) string {
	if strings.TrimSpace(category) == "" {
		return fallback
	}
	return category
}

func teachTermOr(term, fallback string) string {
	if strings.TrimSpace(term) == "" {
		return fallback
	}
	return term
}

func canAssistBatch(state triage.State, now time.Time, demo bool) bool {
	if demo || !state.AI.Enabled || state.AI.Key == "" {
		return false
	}
	day := now.Format("2006-01-02")
	for _, item := range state.Items {
		if item.Kind == triage.Review && item.AIAssistable() && item.AIAttemptDay != day {
			return true
		}
	}
	return false
}

func assistNotice(code string) string {
	switch code {
	case "ok":
		return "A IA sugeriu uma classificação. Confira e ajuste se precisar."
	case "busy":
		return "Esta mensagem já teve uma tentativa de IA hoje. Tente de novo outro dia."
	case "empty":
		return "A fila de triagem manual não tem mensagens para a IA analisar."
	case "partial":
		return "A IA classificou parte da fila e atingiu o limite diário. O restante fica para outro dia."
	case "done":
		return "A IA analisou a fila de triagem manual. Confira as sugestões."
	case "failed":
		return "A IA não respondeu agora. Confira a chave e o limite diário e tente de novo."
	case "off":
		return "Habilite a IA nas configurações antes de pedir ajuda."
	}
	return ""
}

// teach validates one operator rule, stores it as accepted-on-sight and
// re-evaluates untouched review items. Failures redirect back with the draft
// in the query string so the form keeps what the operator typed.
func (s *Server) teach(w http.ResponseWriter, r *http.Request, _ session) {
	back := "/?view=learning"
	if id := strings.TrimSpace(r.PostForm.Get("item")); id != "" {
		back = "/item/" + id
	}
	keep := func(message string) {
		values := url.Values{"teach": {message}, "term": {r.PostForm.Get("term")},
			"kind": {r.PostForm.Get("kind")}, "category": {r.PostForm.Get("category")}, "priority": {r.PostForm.Get("priority")}}
		separator := "?"
		if strings.Contains(back, "?") {
			separator = "&"
		}
		s.redirect(w, r, back+separator+values.Encode())
	}
	if s.demo {
		keep("O ensinamento não está disponível na demonstração.")
		return
	}
	kind := triage.Kind(r.PostForm.Get("kind"))
	// Only tasks carry a priority; the forms send the field for every type.
	priority := 0
	if kind == triage.Task {
		var err error
		if priority, err = strconv.Atoi(r.PostForm.Get("priority")); err != nil || priority < 1 || priority > 3 {
			keep("Escolha a prioridade Normal, Média ou Alta para pendências.")
			return
		}
	}
	var ruleID string
	if err := s.store.Update(func(state *triage.State) error {
		var teachErr error
		ruleID, teachErr = state.Teach(r.PostForm.Get("term"), kind, r.PostForm.Get("category"), priority)
		return teachErr
	}); err != nil {
		keep("Não foi possível criar a regra. Use um termo de 3 a 60 letras, um tipo válido e uma categoria de 2 a 80 caracteres.")
		return
	}
	s.redirect(w, r, back+"?taught="+ruleID)
}

// assistItem runs one operator-triggered classification for the open message.
// The worker enforces quota and eligibility; here the handler only maps the
// outcome to redirect feedback.
func (s *Server) assistItem(w http.ResponseWriter, r *http.Request, _ session) {
	id := r.PathValue("id")
	back := "/item/" + id
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	item, ok := state.Items[id]
	if !ok {
		s.notFound(w, r)
		return
	}
	switch {
	case s.demo:
		s.redirect(w, r, back+"?assist=off")
		return
	case !state.AI.Enabled || state.AI.Key == "":
		s.redirect(w, r, back+"?assist=off")
		return
	case !item.AIAssistable():
		s.redirect(w, r, back+"?assist=busy")
		return
	}
	if item.AIAttemptDay == time.Now().Format("2006-01-02") {
		s.redirect(w, r, back+"?assist=busy")
		return
	}
	// The model may take longer than the server's usual write deadline.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
	defer cancel()
	if !s.worker.AssistOne(ctx, id).Valid() {
		state, err := s.store.Snapshot()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		next, ok := state.Items[id]
		if !ok {
			s.notFound(w, r)
			return
		}
		if next.AIAttemptDay == time.Now().Format("2006-01-02") && next.AnalyzedBy != "" {
			// The attempt was spent but the model abstained: stay on the
			// message without pretending a classification exists.
			s.redirect(w, r, back+"?assist=busy")
			return
		}
		s.redirect(w, r, back+"?assist=failed")
		return
	}
	s.redirect(w, r, back+"?assist=ok")
}

// batchAssist classifies the oldest assistable messages from the manual
// triage queue in one sweep. It reports how many messages changed, whether
// the daily quota stopped the sweep, and surfaces one shared failure.
func (s *Server) batchAssist(w http.ResponseWriter, r *http.Request, sess session) {
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if s.demo || !state.AI.Enabled || state.AI.Key == "" {
		s.renderDashboard(w, r, sess, readQueue(url.Values{"view": {"review"}}), http.StatusOK, "", assistNotice("off"))
		return
	}
	q := readQueue(url.Values{"view": {"review"}})
	var eligible int
	for _, item := range state.Items {
		if item.Kind == triage.Review && item.AIAssistable() {
			eligible++
		}
	}
	if eligible == 0 {
		s.renderDashboard(w, r, sess, q, http.StatusOK, "", assistNotice("empty"))
		return
	}
	// A sweep may take longer than the server's usual write deadline.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	summary := s.worker.AssistReview(ctx)
	if summary.Err != nil {
		s.renderDashboard(w, r, sess, q, http.StatusOK,
			fmt.Sprintf("A IA classificou %d de %d mensagens antes de falhar. Tente de novo.", summary.Updated, eligible), assistNotice("failed"))
		return
	}
	switch {
	case summary.Updated == 0 && summary.QuotaReached:
		s.renderDashboard(w, r, sess, q, http.StatusOK, "", "O limite diário da IA foi atingido. Tente de novo outro dia.")
	case summary.Remaining > 0:
		s.renderDashboard(w, r, sess, q, http.StatusOK,
			fmt.Sprintf("A IA classificou %d mensagens. Restam %d na triagem manual.", summary.Updated, summary.Remaining), assistNotice("partial"))
	default:
		s.renderDashboard(w, r, sess, q, http.StatusOK,
			fmt.Sprintf("A IA classificou %d mensagens. Confira as sugestões.", summary.Updated), assistNotice("done"))
	}
}

func (s *Server) actionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errUnknown):
		s.notFound(w, r)
	case errors.Is(err, errAction):
		p := problem{Status: http.StatusBadRequest, Title: "A mensagem mudou",
			Message: "Esta ação não vale mais para o estado atual do registro, talvez porque outra aba ou o ciclo de análise o alterou. Nada foi salvo. Abra o registro de novo e confira."}
		if id := r.PathValue("id"); id != "" && strings.HasPrefix(r.URL.Path, "/item/") {
			p.Back, p.BackLabel = "/item/"+id, "Abrir a mensagem atualizada"
		} else if strings.HasPrefix(r.URL.Path, "/learning/") {
			p.Back, p.BackLabel = "/?view=learning", "Voltar aos aprendizados"
		}
		s.fail(w, r, p)
	default:
		s.internalError(w, r, err)
	}
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Format("02/01 às 15:04")
}

func receivedLabel(received, now time.Time) string {
	local := received.In(now.Location())
	if local.IsZero() {
		return formatDate(local)
	}
	switch local.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		return "Hoje"
	case now.AddDate(0, 0, -1).Format(time.DateOnly):
		return "Ontem"
	default:
		return formatDate(local)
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
	var letters []rune
	for _, part := range strings.FieldsFunc(sender, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		first, _ := utf8.DecodeRuneInString(part)
		letters = append(letters, unicode.ToUpper(first))
		if len(letters) == 2 {
			break
		}
	}
	if len(letters) == 0 {
		return "?"
	}
	return string(letters)
}

// plural picks the Portuguese form: only exactly one is singular.
func plural(n int, one, other string) string {
	if n == 1 {
		return one
	}
	return other
}
