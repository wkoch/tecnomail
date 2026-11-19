package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"tecnomail/internal/triage"
)

const pageSize = 25

type queueLocation struct {
	View, Category, Folder, Query, Before string
	ByPriority                            bool
}

func readQueue(values url.Values) queueLocation {
	view := values.Get("view")
	if _, ok := tabs[view]; !ok {
		view = "tasks"
	}
	q := queueLocation{View: view, Category: limited(values.Get("category"), 80), Query: limited(values.Get("q"), 160),
		Before: limited(values.Get("before"), 64), ByPriority: (view == "tasks" || view == "folder") && values.Get("sort") != "date"}
	if folder := values.Get("folder"); view == "folder" && len(folder) <= 1024 && utf8.ValidString(folder) {
		q.Folder = folder
	}
	return q
}

func (q queueLocation) values() url.Values {
	v := url.Values{"view": {q.View}}
	for key, value := range map[string]string{"category": q.Category, "folder": q.Folder, "q": q.Query, "before": q.Before} {
		if value != "" {
			v.Set(key, value)
		}
	}
	if !q.ByPriority && (q.View == "tasks" || q.View == "folder") {
		v.Set("sort", "date")
	}
	return v
}

func (q queueLocation) SortURL(byPriority bool) string {
	q.ByPriority, q.Before = byPriority, ""
	return q.PageURL("")
}

func (q queueLocation) CategoryURL(category string) string {
	q.Category, q.Query = category, ""
	return q.PageURL("")
}

func (q queueLocation) PageURL(before string) string {
	q.Before = before
	return "/?" + q.values().Encode()
}

func (q queueLocation) BatchURL() string { return "/batch?" + q.values().Encode() }

func (q queueLocation) matches(state triage.State, item triage.Item, now time.Time) bool {
	return inView(item, q.View, now, state.IsSuperseded(item), state.MailOperations[item.LastRemote].NeedsCheck()) &&
		(q.Category == "" || q.Category == item.Category) && (q.View != "folder" || item.Location().Folder == q.Folder) &&
		(q.Query == "" || strings.Contains(strings.ToLower(item.Subject+" "+item.Sender+" "+item.Folder), strings.ToLower(q.Query)))
}

func (q queueLocation) items(state triage.State, now time.Time) []triage.Item {
	var items []triage.Item
	for _, item := range state.Items {
		if q.matches(state, item, now) {
			items = append(items, item)
		}
	}
	return items
}

type queueRow struct {
	triage.Item
	ReceivedLabel string
	Actions       []string
}

func (row queueRow) ActionList() string { return strings.Join(row.Actions, " ") }

type batchAction struct {
	Code, Label string
	Change      itemChange
	Remote      triage.MailAction
}

var (
	batchHigh       = batchAction{Code: "high", Label: "Prioridade alta", Change: itemChange{Action: "priority", Priority: 3}}
	batchMedium     = batchAction{Code: "medium", Label: "Prioridade média", Change: itemChange{Action: "priority", Priority: 2}}
	batchNormal     = batchAction{Code: "normal", Label: "Prioridade normal", Change: itemChange{Action: "priority", Priority: 1}}
	batchResolve    = batchAction{Code: "resolve", Label: "Marcar como concluídas", Change: itemChange{Action: "resolve"}}
	batchReopen     = batchAction{Code: "reopen", Label: "Reabrir pendências", Change: itemChange{Action: "reopen"}}
	batchKeep       = batchAction{Code: "keep", Label: "Manter no histórico", Change: itemChange{Action: "keep"}}
	batchArchive    = batchAction{Code: "archive", Label: "Arquivar no histórico", Change: itemChange{Action: "archive"}}
	batchTask       = batchAction{Code: "task", Label: "Classificar como pendência", Change: itemChange{Action: "correct", Kind: triage.Task, Category: "Suporte geral"}}
	batchReview     = batchAction{Code: "review", Label: "Enviar à triagem manual", Change: itemChange{Action: "correct", Kind: triage.Review, Category: "Triagem manual"}}
	batchQuarantine = batchAction{Code: "quarantine", Label: "Mover para quarentena", Remote: triage.Quarantine}
	batchRestore    = batchAction{Code: "restore", Label: "Restaurar pastas originais", Remote: triage.Restore}
	batchExport     = batchAction{Code: "export", Label: "Copiar rascunhos para o Expresso", Remote: triage.ExportDraft}
	batchVerify     = batchAction{Code: "verify", Label: "Verificar no Expresso", Remote: "verify"}

	batchActions = map[string][]batchAction{
		"tasks":      {batchHigh, batchMedium, batchNormal, batchResolve, batchArchive},
		"review":     {batchTask, batchArchive},
		"junk":       {batchArchive, batchReview, batchQuarantine},
		"history":    {batchReopen, batchHigh, batchMedium, batchNormal, batchTask, batchReview},
		"drafts":     {batchExport},
		"retire":     {batchKeep, batchQuarantine},
		"quarantine": {batchRestore},
		"verify":     {batchVerify},
		"folder":     {batchHigh, batchMedium, batchNormal, batchResolve, batchReopen, batchTask, batchReview, batchArchive, batchQuarantine},
	}
)

func (s *Server) batchAllowed(state triage.State, item triage.Item, action batchAction, now time.Time) bool {
	if action.Remote == "" {
		return (action.Change.Kind == "" || action.Change.Kind != item.Kind) && action.Change.allowed(state, item)
	}
	if s.demo || s.mail == nil || state.Login == "" || state.Secret == "" {
		return false
	}
	needsCheck := state.MailOperations[item.LastRemote].NeedsCheck()
	if action.Remote == "verify" || needsCheck {
		return action.Remote == "verify" && needsCheck
	}
	switch action.Remote {
	case triage.Quarantine:
		return state.RemoteWrites && item.CanMove(now)
	case triage.Restore:
		return (state.RemoteWrites || item.AutoMoved) && item.Quarantined && item.RemoteLocation.Valid()
	case triage.ExportDraft:
		return state.RemoteWrites && item.CanExportDraft()
	default:
		return false
	}
}

func (s *Server) batch(w http.ResponseWriter, r *http.Request, sess session) {
	q := readQueue(r.URL.Query())
	ids := r.PostForm["message"]
	actions := batchActions[q.View]
	idx := slices.IndexFunc(actions, func(action batchAction) bool { return action.Code == r.PostForm.Get("action") })
	invalid := func() {
		s.renderDashboard(w, r, sess, q, http.StatusOK, "", "A seleção ou a ação não está mais disponível. Revise a fila e tente novamente.")
	}
	if idx < 0 || len(ids) == 0 || len(ids) > pageSize {
		invalid()
		return
	}
	action := actions[idx]
	if category := strings.TrimSpace(r.PostForm.Get("batch_category")); action.Change.Kind != "" && category != "" {
		action.Change.Category = category
	}
	now := time.Now()
	validate := func(state triage.State) bool {
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			item, ok := state.Items[id]
			if !ok || seen[id] || !q.matches(state, item, now) || !s.batchAllowed(state, item, action, now) ||
				(action.Remote != "" && item.LastRemote != r.PostForm.Get("op_"+id)) {
				return false
			}
			seen[id] = true
		}
		return true
	}
	if action.Remote != "" {
		state, err := s.store.Snapshot()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if !validate(state) {
			invalid()
			return
		}
		s.remoteBatch(w, r, sess, q, ids, action.Remote)
		return
	}
	err := s.store.Update(func(state *triage.State) error {
		if !validate(*state) {
			return errAction
		}
		for _, id := range ids {
			if err := action.Change.apply(state, state.Items[id], now); err != nil {
				return err
			}
		}
		if action.Change.Kind != "" || action.Change.Priority != 0 {
			state.Discover()
		}
		return nil
	})
	if err == errAction {
		invalid()
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.renderDashboard(w, r, sess, q, http.StatusOK, fmt.Sprintf("Mensagens atualizadas: %d.", len(ids)), "")
}

func (s *Server) remoteBatch(w http.ResponseWriter, r *http.Request, sess session, q queueLocation, ids []string, action triage.MailAction) {
	// Leave time to render the outcomes before the HTTP server's write deadline.
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
	defer cancel()
	var attempted []string
	failed, completed, pending := 0, 0, 0
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		if err := s.mail.Apply(ctx, id, r.PostForm.Get("op_"+id), action); err != nil {
			failed++
			continue
		}
		attempted = append(attempted, id)
	}
	state, err := s.store.Snapshot()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, id := range attempted {
		op := state.MailOperations[state.Items[id].LastRemote]
		switch {
		case op.Status == triage.MailDone:
			completed++
		case op.NeedsCheck():
			pending++
		default:
			failed++
		}
	}
	remaining := len(ids) - completed - pending - failed
	notice := fmt.Sprintf("Concluídas: %d. A conferir: %d. Com falha: %d. Não iniciadas: %d.", completed, pending, failed, remaining)
	s.renderDashboard(w, r, sess, q, http.StatusOK, notice, "")
}
