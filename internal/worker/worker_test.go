package worker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"tecnomail/internal/expresso"
	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

type scanFunc func(context.Context, triage.Config, map[string]triage.Cursor, int, expresso.Commit) error

func (f scanFunc) Scan(ctx context.Context, config triage.Config, cursors map[string]triage.Cursor, offset int, commit expresso.Commit) error {
	return f(ctx, config, cursors, offset, commit)
}

type classifyFunc func(context.Context, triage.AIConfig, string, string) (triage.Suggestion, error)

func (f classifyFunc) Classify(ctx context.Context, cfg triage.AIConfig, subject, body string) (triage.Suggestion, error) {
	return f(ctx, cfg, subject, body)
}

func TestLocalScheduleAndPause(t *testing.T) {
	monday := time.Date(2026, 11, 16, 0, 0, 0, 0, time.FixedZone("local", -3*3600))
	cases := []struct {
		when time.Time
		want bool
	}{
		{monday.Add(7*time.Hour + 59*time.Minute), false},
		{monday.Add(8 * time.Hour), true},
		{monday.Add(18*time.Hour - time.Second), true},
		{monday.Add(18 * time.Hour), false},
		{monday.AddDate(0, 0, 5).Add(11 * time.Hour), false},
	}
	for _, c := range cases {
		if (triage.Hours{}).Effective().InHours(c.when) != c.want {
			t.Errorf("wrong hours check at %s", c.when)
		}
	}

	initial := triage.NewState()
	initial.Config = triage.Config{Login: "test@example.org", Secret: "synthetic"}
	store, err := vault.Demo(initial)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	started, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	scanner := scanFunc(func(ctx context.Context, _ triage.Config, _ map[string]triage.Cursor, _ int, _ expresso.Commit) error {
		started <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		return ctx.Err()
	})
	var now atomic.Value
	now.Store(monday.Add(8 * time.Hour))
	w := NewWithClock(store, scanner, nil, func() time.Time { return now.Load().(time.Time) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	w.signal()
	select {
	case <-started:
		t.Fatal("scanner ran without activation")
	case <-time.After(25 * time.Millisecond):
	}
	if err := w.Activate(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("scanner did not start")
	}
	now.Store(monday.Add(18 * time.Hour))
	w.signal()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("scanner did not cancel when local clock reached cutoff")
	}
	now.Store(monday.AddDate(0, 0, 1).Add(8 * time.Hour))
	if w.Status().Active {
		t.Fatal("activation survived the day boundary")
	}
}

func TestQuotaAndAIClassificationOnlyDuringActiveDay(t *testing.T) {
	initial := triage.NewState()
	initial.AI = triage.AIConfig{Enabled: true, DailyLimit: 1}
	initial.Ingest([]triage.Message{{UID: 1, Subject: "Projetor do auditório"}, {UID: 2, Subject: "Proposta para análise"}})
	store, err := vault.Demo(initial)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	calls := 0
	classifier := classifyFunc(func(_ context.Context, cfg triage.AIConfig, _, _ string) (triage.Suggestion, error) {
		if cfg.Model != triage.DefaultAIModel {
			t.Fatalf("expected default model in analysis, got %q", cfg.Model)
		}
		calls++
		return triage.Suggestion{Kind: triage.Task, Category: "Audiovisual", Priority: 1}, nil
	})
	w := NewWithClock(store, nil, classifier, func() time.Time { return now })
	_ = w.process(context.Background())
	if calls != 0 {
		t.Fatal("OpenRouter called while inactive")
	}
	if err := w.Activate(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := w.process(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	state, err := store.Snapshot()
	if err != nil || calls != 1 || state.AIUsage[today(now)] != 1 {
		t.Fatalf("budget not persisted or respected: calls=%d, error=%v", calls, err)
	}
	applied := 0
	for _, item := range state.Items {
		if item.Category == "Audiovisual" && item.AnalyzedBy == triage.DefaultAIModel {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("applied to %d items", applied)
	}
}

func TestOperatorAssistRespectsQuotaAndLeavesCorrections(t *testing.T) {
	initial := triage.NewState()
	initial.AI = triage.AIConfig{Enabled: true, Key: "sk-or-synthetic-test-key-1234567890", DailyLimit: 2}
	initial.Ingest([]triage.Message{
		{UID: 1, Subject: "Conferir cadastro externo", Body: "Texto da mensagem."},
		{UID: 2, Subject: "Outro cadastro externo", Body: "Texto da mensagem."},
		{UID: 3, Subject: "Terceiro cadastro externo", Body: "Texto da mensagem."},
		{UID: 4, Subject: "Quarto cadastro externo", Body: "Texto da mensagem."},
	})
	ids := []string{}
	for _, message := range []triage.Message{
		{UID: 1, Subject: "Conferir cadastro externo", Body: "Texto da mensagem."},
		{UID: 2, Subject: "Outro cadastro externo", Body: "Texto da mensagem."},
		{UID: 3, Subject: "Terceiro cadastro externo", Body: "Texto da mensagem."},
		{UID: 4, Subject: "Quarto cadastro externo", Body: "Texto da mensagem."},
	} {
		ids = append(ids, message.Key())
	}
	store, err := vault.Demo(initial)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	calls := 0
	classifier := classifyFunc(func(_ context.Context, _ triage.AIConfig, _, _ string) (triage.Suggestion, error) {
		calls++
		return triage.Suggestion{Kind: triage.Task, Category: "Cadastro", Priority: 1}, nil
	})
	w := NewWithClock(store, nil, classifier, func() time.Time { return now })
	if got := w.AssistOne(context.Background(), ids[0]); !got.Valid() {
		t.Fatalf("single assist failed: %+v", got)
	}
	if err := store.Update(func(state *triage.State) error {
		state.Correct(ids[1], triage.Task, "Cadastro")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The batch sees one corrected review (no longer assistable) and three
	// untouched reviews, but the quota only has room for one more.
	summary := w.AssistReview(context.Background())
	if summary.Err != nil || summary.Updated != 1 || !summary.QuotaReached {
		t.Fatalf("unexpected batch summary: %+v", summary)
	}
	state, err := store.Snapshot()
	if err != nil || calls != 2 || state.AIUsage[today(now)] != 2 {
		t.Fatalf("quota not persisted: calls=%d, error=%v", calls, err)
	}
	first, corrected := state.Items[ids[0]], state.Items[ids[1]]
	if first.Kind != triage.Task || first.AnalyzedBy == "" {
		t.Fatalf("single assist not stored: %+v", first)
	}
	if !corrected.Manual || corrected.AnalyzedBy != "" {
		t.Fatalf("correction was overwritten by assist: %+v", corrected)
	}
	classified := 0
	for _, id := range []string{ids[2], ids[3]} {
		if item := state.Items[id]; item.Kind == triage.Task {
			classified++
		}
	}
	if classified != 1 {
		t.Fatalf("batch classified %d messages within quota, want 1", classified)
	}
}

func TestInboxZeroRunsOnlyDuringActivatedWorkday(t *testing.T) {
	state := triage.NewState()
	state.InboxZero = true
	store, err := vault.Demo(state)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	w := NewWithClock(store, nil, nil, func() time.Time { return now })
	calls := 0
	w.organize = func(context.Context, time.Time) error { calls++; return nil }
	_ = w.process(context.Background())
	if calls != 0 {
		t.Fatal("organizer ran before activation")
	}
	if err := w.Activate(); err != nil {
		t.Fatal(err)
	}
	if err := w.process(context.Background()); err != nil || calls != 1 {
		t.Fatalf("active organizer failed: %v, calls %d", err, calls)
	}
	now = now.Add(6 * time.Hour)
	_ = w.process(context.Background())
	if calls != 1 {
		t.Fatal("organizer ran after cut-off")
	}
}

func TestConfiguredHoursApplyToRunningCycle(t *testing.T) {
	monday := time.Date(2026, 11, 16, 7, 25, 0, 0, time.FixedZone("local", -3*3600))
	initial := triage.NewState()
	initial.Config = triage.Config{Login: "test@example.org", Secret: "synthetic"}
	initial.Hours = triage.Hours{StartMinute: 7*60 + 25, EndMinute: 20*60 + 10}
	store, err := vault.Demo(initial)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var now atomic.Value
	now.Store(monday.Add(-time.Minute))
	started, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	scanner := scanFunc(func(ctx context.Context, _ triage.Config, _ map[string]triage.Cursor, _ int, _ expresso.Commit) error {
		started <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		return ctx.Err()
	})
	w := NewWithClock(store, scanner, nil, func() time.Time { return now.Load().(time.Time) })
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()

	if err := w.Activate(); err != nil {
		t.Fatal(err)
	}
	if status := w.Status(); !status.Active || status.InHours {
		t.Fatalf("expected today's activation to wait until 07:25: %+v", status)
	}
	select {
	case <-started:
		t.Fatal("scanner started before the configured time")
	case <-time.After(25 * time.Millisecond):
	}
	now.Store(monday)
	w.signal()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("scanner did not start at 07:25")
	}

	shorter := triage.Hours{StartMinute: 0, EndMinute: 7*60 + 24}
	if err := w.SetHours(shorter); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("scanner kept running after the new cutoff")
	}
	saved, err := store.Snapshot()
	if err != nil || saved.Hours != shorter {
		t.Fatalf("new window was not saved: %+v, %v", saved.Hours, err)
	}
	if status := w.Status(); status.Active || status.InHours || status.Running {
		t.Fatalf("analysis still active after cutoff: %+v", status)
	}
	if err := w.Activate(); err == nil {
		t.Fatal("activation permitted after the new cutoff")
	}
}
