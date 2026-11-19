package expresso

import (
	"context"
	"testing"
	"time"

	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

type inboxBackend struct {
	actions []triage.MailOperation
}

func (b *inboxBackend) execute(_ context.Context, _ triage.Config, op triage.MailOperation, _ triage.Item, arm func(triage.MailRef) error) (triage.MailRef, error) {
	b.actions = append(b.actions, op)
	ref := triage.MailRef{Folder: isolated, Validity: 11}
	if op.Action == triage.Restore {
		ref = triage.MailRef{Folder: inbox, Validity: 9}
	}
	if err := arm(ref); err != nil {
		return triage.MailRef{}, err
	}
	ref.UID = 40 + uint32(len(b.actions))
	return ref, nil
}

func (b *inboxBackend) verify(context.Context, triage.Config, triage.MailOperation, triage.Item) (triage.MailRef, error) {
	return triage.MailRef{}, errUnconfirmed
}

func TestInboxZeroMovesOnlyConfirmedAndRestoreKeepsMessage(t *testing.T) {
	initial := triage.NewState()
	initial.Config = fixtureConfig
	initial.RemoteWrites = false
	initial.InboxZero = true
	answered := fixtureItem()
	answered.Kind = triage.Task
	unanswered := fixtureItem()
	unanswered.ID, unanswered.UID, unanswered.MessageID = "unanswered", 2, "new@example.org"
	other := fixtureItem()
	other.ID, other.Folder, other.UID = "another-folder", "INBOX/Arquivo", 4
	initial.Items[answered.ID], initial.Items[unanswered.ID], initial.Items[other.ID] = answered, unanswered, other
	store, err := vault.Demo(initial)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend := &inboxBackend{}
	w := &Writer{store: store, backend: backend, slot: make(chan struct{}, 1),
		observe: func(_ context.Context, _ triage.Config, refs []triage.MailRef) (map[triage.MailRef]bool, error) {
			out := map[triage.MailRef]bool{}
			for _, ref := range refs {
				if ref.Folder != "INBOX" {
					t.Fatal("folder outside inbox checked for automatic move")
				}
				out[ref] = ref.UID != unanswered.UID
			}
			return out, nil
		}}
	ctx := context.Background()
	if err := w.OrganizeInbox(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	state, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	got := state.Items[answered.ID]
	if !got.Quarantined || !got.AutoMoved || got.ResolvedAt.IsZero() || len(backend.actions) != 1 || !backend.actions[0].Automatic ||
		state.Items[unanswered.ID].Quarantined || state.Items[other.ID].Quarantined {
		t.Fatalf("unexpected inbox outcome: %+v; actions %+v", got, backend.actions)
	}
	if err := w.Apply(ctx, answered.ID, got.LastRemote, triage.Restore); err != nil {
		t.Fatalf("cannot undo automatic move with manual writes off: %v", err)
	}
	if err := w.OrganizeInbox(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	state, err = store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	got = state.Items[answered.ID]
	if !got.KeepInbox || got.Quarantined || len(backend.actions) != 2 {
		t.Fatalf("restored message was moved again: %+v; actions %+v", got, backend.actions)
	}
}
