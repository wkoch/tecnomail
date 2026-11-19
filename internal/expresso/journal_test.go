package expresso

import (
	"context"
	"errors"
	"testing"

	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

type stubBackend struct {
	executed, verified int
	armBeforeFailure   bool
}

func (b *stubBackend) execute(_ context.Context, _ triage.Config, _ triage.MailOperation, _ triage.Item, arm func(triage.MailRef) error) (triage.MailRef, error) {
	b.executed++
	if b.armBeforeFailure {
		if err := arm(triage.MailRef{Folder: isolated, Validity: 11}); err != nil {
			return triage.MailRef{}, err
		}
	}
	return triage.MailRef{}, errUnconfirmed
}

func (b *stubBackend) verify(_ context.Context, _ triage.Config, op triage.MailOperation, _ triage.Item) (triage.MailRef, error) {
	b.verified++
	if op.Status != triage.MailUncertain || op.Target.Folder != isolated {
		return triage.MailRef{}, errors.New("checkpoint missing")
	}
	return triage.MailRef{Folder: isolated, Validity: 11, UID: 45}, nil
}

func TestJournalSurvivesReopenAndPreventsReplay(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir()
	store, err := vault.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const password = "strong synthetic password"
	if err := store.Setup(password); err != nil {
		t.Fatal(err)
	}
	item := fixtureItem()
	if err := store.Update(func(s *triage.State) error { s.Config = fixtureConfig; s.Items[item.ID] = item; return nil }); err != nil {
		t.Fatal(err)
	}
	backend := &stubBackend{armBeforeFailure: true}
	writer := &Writer{store: store, backend: backend, slot: make(chan struct{}, 1)}
	if err := writer.Apply(ctx, item.ID, "", triage.Quarantine); err != nil {
		t.Fatal(err)
	}
	state, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	last := state.Items[item.ID].LastRemote
	if state.MailOperations[last].Status != triage.MailUncertain || state.Items[item.ID].Quarantined {
		t.Fatal("unknown write was treated as success")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = vault.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Unlock(password); err != nil {
		t.Fatal(err)
	}
	writer.store = store
	if err := writer.Apply(ctx, item.ID, last, triage.Quarantine); !errors.Is(err, ErrRemoteConflict) {
		t.Fatalf("write replay: %v", err)
	}
	if err := writer.Apply(ctx, item.ID, "", triage.Quarantine); !errors.Is(err, ErrRemoteConflict) {
		t.Fatalf("stale replay: %v", err)
	}
	if err := writer.Apply(ctx, item.ID, last, "verify"); err != nil {
		t.Fatal(err)
	}
	state, err = store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	got := state.Items[item.ID]
	if !got.Quarantined || !got.Discarded || got.Location().UID != 45 || state.MailOperations[last].Status != triage.MailDone ||
		backend.executed != 1 || backend.verified != 1 {
		t.Fatalf("bad durable outcome: %+v, %+v", got, state.MailOperations[last])
	}
}

func TestJournalBlocksDisabledAndCanRetryBeforeWireMutation(t *testing.T) {
	item := fixtureItem()
	state := triage.NewState()
	state.Items[item.ID] = item
	state.Config = fixtureConfig
	state.RemoteWrites = false
	store, err := vault.Demo(state)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend := &stubBackend{}
	writer := &Writer{store: store, backend: backend, slot: make(chan struct{}, 1)}
	ctx := context.Background()
	if err := writer.Apply(ctx, item.ID, "", triage.Quarantine); !errors.Is(err, ErrRemoteDisabled) || backend.executed != 0 {
		t.Fatalf("disabled remote command: %v", err)
	}
	if err := store.Update(func(s *triage.State) error { s.RemoteWrites = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := writer.Apply(ctx, item.ID, "", triage.Quarantine); err != nil {
		t.Fatal(err)
	}
	s, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	last := s.Items[item.ID].LastRemote
	if s.MailOperations[last].Status != triage.MailBlocked {
		t.Fatal("preflight failure treated as attempted initial write")
	}
	if err := writer.Apply(ctx, item.ID, last, triage.Quarantine); err != nil || backend.executed != 2 {
		t.Fatalf("safe retry blocked: %v", err)
	}
}
