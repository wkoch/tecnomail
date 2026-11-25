package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"tecnomail/internal/expresso"
	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

type Scanner interface {
	Scan(context.Context, triage.Config, map[string]triage.Cursor, int, expresso.Commit) error
}

type Classifier interface {
	Classify(context.Context, triage.AIConfig, string, string) (triage.Suggestion, error)
}

type AssistSummary struct {
	Updated, Ineligible, Remaining int
	QuotaReached, ConfigMissing    bool
	Err                            error
}

const assistBatchLimit = 10

// AssistOne reserves one manual assistance call and classifies a single
// message. Quota, AI configuration and item eligibility are enforced under
// one store update; the network call runs outside the lock. A classified
// message consumes one usage for the day even when the model abstains.
func (w *Worker) AssistOne(ctx context.Context, id string) triage.Suggestion {
	state, err := w.store.Snapshot()
	if err != nil || w.classifier == nil {
		return triage.Suggestion{}
	}
	now := w.now()
	item, ok := state.Items[id]
	if !ok || !item.AIAssistable() {
		return triage.Suggestion{}
	}
	cfg := state.AI
	var reserved bool
	if err := w.store.Update(func(current *triage.State) error {
		reserved = current.ReserveAssist(id, now)
		return nil
	}); err != nil || !reserved {
		return triage.Suggestion{}
	}
	call, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	suggestion, err := w.classifier.Classify(call, cfg, item.Subject, item.Body)
	if err != nil {
		return triage.Suggestion{}
	}
	if err := w.store.Update(func(current *triage.State) error {
		current.ApplyAssist(id, cfg.EffectiveModel(), suggestion)
		return nil
	}); err != nil {
		return triage.Suggestion{}
	}
	return suggestion
}

// AssistReview classifies the oldest assistable messages from the manual
// triage queue. The sweep stops at the batch cap, at a failed reservation or
// when a classification errors, so one remote failure cannot swallow the
// remaining daily quota.
func (w *Worker) AssistReview(ctx context.Context) AssistSummary {
	var summary AssistSummary
	state, err := w.store.Snapshot()
	if err != nil {
		summary.Err = err
		return summary
	}
	if w.classifier == nil {
		return summary
	}
	cfg := state.AI
	if !cfg.Enabled || cfg.Key == "" {
		summary.ConfigMissing = true
		return summary
	}
	var candidates []triage.Item
	for _, item := range state.Items {
		if item.Kind == triage.Review && item.AIAssistable() {
			candidates = append(candidates, item)
		}
	}
	slices.SortFunc(candidates, func(a, b triage.Item) int {
		return cmp.Or(a.Received.Compare(b.Received), strings.Compare(a.ID, b.ID))
	})
	if len(candidates) > assistBatchLimit {
		candidates = candidates[:assistBatchLimit]
	}
	for _, candidate := range candidates {
		now := w.now()
		var reserved bool
		if err := w.store.Update(func(current *triage.State) error {
			reserved = current.ReserveAssist(candidate.ID, now)
			return nil
		}); err != nil {
			summary.Err = err
			return summary
		}
		if !reserved {
			// A reservation either needs the daily quota or the message
			// changed between snapshot and lock; in both cases the sweep
			// stops without failing the messages already classified.
			break
		}
		call, cancel := context.WithTimeout(ctx, 45*time.Second)
		suggestion, err := w.classifier.Classify(call, cfg, candidate.Subject, candidate.Body)
		cancel()
		if err != nil {
			summary.Err = err
			return summary
		}
		if err := w.store.Update(func(current *triage.State) error {
			current.ApplyAssist(candidate.ID, cfg.EffectiveModel(), suggestion)
			return nil
		}); err != nil {
			summary.Err = err
			return summary
		}
		summary.Updated++
	}
	summary.Remaining = 0
	state, err = w.store.Snapshot()
	if err != nil {
		summary.Err = err
		return summary
	}
	for _, item := range state.Items {
		if item.Kind == triage.Review && item.AIAssistable() {
			summary.Remaining++
		}
	}
	if summary.QuotaReached {
		return summary
	}
	limit := cfg.DailyLimit
	if limit < 1 || limit > triage.MaxDailyAI {
		limit = triage.DefaultDailyAI
	}
	summary.QuotaReached = state.AIUsage[today(w.now())] >= limit
	return summary
}

type Status struct {
	Active, Running, InHours bool
	Message                  string
	Now                      time.Time
}

type Worker struct {
	mu         sync.Mutex
	store      *vault.Store
	scanner    Scanner
	classifier Classifier
	organize   func(context.Context, time.Time) error
	now        func() time.Time
	wake       chan struct{}

	hours   triage.Hours
	day     string
	running bool
	message string
	next    time.Time
	cancel  context.CancelFunc
}

func New(store *vault.Store, scanner Scanner, classifier Classifier) *Worker {
	return NewWithClock(store, scanner, classifier, time.Now)
}

func NewWithClock(store *vault.Store, scanner Scanner, classifier Classifier, now func() time.Time) *Worker {
	return &Worker{store: store, scanner: scanner, classifier: classifier, now: now, wake: make(chan struct{}, 1), hours: (triage.Hours{}).Effective()}
}

func (w *Worker) SetInboxOrganizer(writer *expresso.Writer) {
	w.organize = writer.OrganizeInbox
}

func today(now time.Time) string { return now.Format("2006-01-02") }

func (w *Worker) Activate() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	state, err := w.store.Snapshot()
	if err != nil {
		return errors.New("Não foi possível consultar o horário de análise.")
	}
	now := w.now()
	hours := state.Hours.Effective()
	if !hours.CanActivate(now) {
		return fmt.Errorf("A ativação de hoje está disponível de segunda a sexta, antes das %s.", hours.EndTime())
	}
	w.hours = hours
	if w.day != today(now) {
		w.next = time.Time{}
		w.message = ""
		w.day = today(now)
	}
	w.signal()
	return nil
}

func (w *Worker) Pause() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.day = ""
	w.message = ""
	if w.cancel != nil {
		w.cancel()
	}
}

// SetHours changes the persisted window and the deadline of the active cycle
// together. A successful edit preserves the operator's activation for today.
func (w *Worker) SetHours(hours triage.Hours) error {
	if !hours.Valid() {
		return errors.New("horário de análise inválido")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.store.Update(func(state *triage.State) error {
		state.Hours = hours
		return nil
	}); err != nil {
		return err
	}
	if w.hours != hours {
		w.hours = hours
		w.refreshLocked()
	}
	return nil
}

func (w *Worker) Refresh() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshLocked()
}

func (w *Worker) refreshLocked() {
	w.next = time.Time{}
	w.message = ""
	if w.cancel != nil {
		w.cancel()
	}
	w.signal()
}

func (w *Worker) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	return Status{Active: w.day == today(now) && w.hours.CanActivate(now),
		Running: w.running && w.allowed(now), InHours: w.hours.InHours(now), Message: w.message, Now: now}
}

func (w *Worker) allowed(now time.Time) bool {
	return w.day == today(now) && w.hours.InHours(now)
}

func (w *Worker) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var jobs sync.WaitGroup
	defer jobs.Wait()
	for {
		select {
		case <-ctx.Done():
			w.Pause()
			return
		case <-w.wake:
		case <-tick.C:
		}
		w.mu.Lock()
		now := w.now()
		if !w.allowed(now) {
			if w.cancel != nil {
				w.cancel()
			}
		} else if !w.running && !now.Before(w.next) {
			end := w.hours.EndAt(now)
			jobCtx, cancel := context.WithTimeout(ctx, min(end.Sub(now), 4*time.Minute))
			w.cancel, w.running = cancel, true
			w.next = now.Add(5 * time.Minute)
			jobs.Go(func() {
				defer cancel()
				w.runOnce(jobCtx)
			})
		}
		w.mu.Unlock()
	}
}

func (w *Worker) runOnce(ctx context.Context) {
	err := w.process(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running, w.cancel = false, nil
	if w.allowed(w.now()) && ctx.Err() != context.Canceled {
		if ctx.Err() == context.DeadlineExceeded {
			w.message = "O ciclo atingiu o limite de tempo. O próximo continua a leitura."
		} else if err != nil {
			w.message = err.Error()
		} else {
			w.message = ""
		}
	}
}

func (w *Worker) process(ctx context.Context) error {
	if err := w.checkActive(ctx); err != nil {
		return err
	}
	state, err := w.store.Snapshot()
	if err != nil {
		return errors.New("não foi possível abrir o cofre para analisar e-mails")
	}
	cfg := state.Config
	if w.scanner != nil && (cfg.Login == "" || cfg.Secret == "") {
		return errors.New("configure o acesso ao Expresso para iniciar a análise")
	}
	write := func(apply func(*triage.State)) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		if ctx.Err() != nil || !w.allowed(w.now()) {
			return context.Canceled
		}
		return w.store.Update(func(current *triage.State) error {
			if current.Login != cfg.Login || current.Secret != cfg.Secret || !slices.Equal(current.Exclude, cfg.Exclude) || current.AI != state.AI {
				return context.Canceled
			}
			apply(current)
			return nil
		})
	}
	if w.scanner != nil {
		if err := w.checkActive(ctx); err != nil {
			return err
		}
		err = w.scanner.Scan(ctx, cfg, state.Cursors, state.ScanOffset, func(folder string, cursor triage.Cursor, messages []triage.Message, next int) error {
			syncErr := write(func(current *triage.State) {
				current.Cursors[folder], current.ScanOffset = cursor, next
				current.Ingest(messages)
			})
			if syncErr != nil {
				return errors.New("não foi possível salvar a leitura no cofre")
			}
			return nil
		})
	}
	saveErr := write(func(current *triage.State) {
		current.Discover()
		if err == nil {
			current.LastSync = w.now()
		}
	})
	if saveErr != nil {
		return errors.New("não foi possível salvar o resultado da análise")
	}
	if w.organize != nil && cfg.InboxZero && w.checkActive(ctx) == nil {
		if inboxErr := w.organize(ctx, w.now()); inboxErr != nil && err == nil {
			err = inboxErr
		}
	}
	if w.classifier != nil && state.AI.Enabled {
		if aiErr := w.enrich(ctx, state.AI, write); aiErr != nil && err == nil {
			err = aiErr
		}
	}
	return err
}

func (w *Worker) checkActive(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !w.allowed(w.now()) {
		return context.Canceled
	}
	return nil
}

func (w *Worker) enrich(ctx context.Context, cfg triage.AIConfig, write func(func(*triage.State)) error) error {
	cfg.Model = cfg.EffectiveModel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	state, err := w.store.Snapshot()
	if err != nil {
		return errors.New("não foi possível abrir a fila do OpenRouter")
	}
	var candidates []triage.Item
	day := today(w.now())
	for _, item := range state.Items {
		if item.AwaitingAI() && item.AIAttemptDay != day {
			candidates = append(candidates, item)
		}
	}
	slices.SortFunc(candidates, func(a, b triage.Item) int {
		return cmp.Or(b.Received.Compare(a.Received), strings.Compare(a.ID, b.ID))
	})
	const requestsPerCycle = 6
	for _, item := range candidates[:min(requestsPerCycle, len(candidates))] {
		var reserved bool
		if err := write(func(current *triage.State) {
			reserved = current.ReserveAI(item.ID, w.now())
		}); err != nil {
			return errors.New("não foi possível reservar a análise do OpenRouter")
		}
		if !reserved {
			continue
		}
		if err := w.checkActive(ctx); err != nil {
			return err
		}
		suggestion, err := w.classifier.Classify(ctx, cfg, item.Subject, item.Body)
		if err != nil {
			return err
		}
		if err := write(func(current *triage.State) {
			current.ApplyAI(item.ID, cfg.Model, suggestion)
		}); err != nil {
			return errors.New("não foi possível salvar a classificação do OpenRouter")
		}
	}
	return nil
}
