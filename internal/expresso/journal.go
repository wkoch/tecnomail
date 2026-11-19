package expresso

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

var (
	ErrRemoteItem       = errors.New("mensagem não encontrada")
	ErrRemoteConflict   = errors.New("a operação mudou ou está em andamento. Atualize a página")
	ErrRemoteDisabled   = errors.New("habilite as operações IMAP nas configurações do Expresso")
	ErrRemoteIneligible = errors.New("a mensagem não está disponível para esta operação")
)

type operationBackend interface {
	execute(context.Context, triage.Config, triage.MailOperation, triage.Item, func(triage.MailRef) error) (triage.MailRef, error)
	verify(context.Context, triage.Config, triage.MailOperation, triage.Item) (triage.MailRef, error)
}

type Writer struct {
	store   *vault.Store
	backend operationBackend
	slot    chan struct{}
	observe func(context.Context, triage.Config, []triage.MailRef) (map[triage.MailRef]bool, error)
}

func NewWriter(store *vault.Store, source *Scanner) *Writer {
	return &Writer{store: store, backend: source, slot: make(chan struct{}, 1), observe: source.answered}
}

func (w *Writer) Apply(ctx context.Context, id, expected string, action triage.MailAction) error {
	return w.apply(ctx, id, expected, action, nil)
}

type autoEvidence struct {
	location triage.MailRef
	useSent  bool
}

func (w *Writer) apply(ctx context.Context, id, expected string, action triage.MailAction, auto *autoEvidence) error {
	select {
	case w.slot <- struct{}{}:
		defer func() { <-w.slot }()
	default:
		return ErrRemoteConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 23*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}

	var item triage.Item
	var cfg triage.Config
	var op triage.MailOperation
	verify := action == "verify"
	err := w.store.Update(func(state *triage.State) error {
		var ok bool
		item, ok = state.Items[id]
		if !ok {
			return ErrRemoteItem
		}
		if item.LastRemote != expected {
			return ErrRemoteConflict
		}
		cfg = state.Config
		if cfg.Login == "" || cfg.Secret == "" {
			return ErrRemoteDisabled
		}
		op = state.MailOperations[item.LastRemote]
		if verify {
			if !op.NeedsCheck() {
				return ErrRemoteConflict
			}
			return nil
		}
		if op.NeedsCheck() {
			return ErrRemoteConflict
		}
		if !canUseRemote(cfg, item, action, auto) {
			return ErrRemoteDisabled
		}

		now := time.Now()
		switch action {
		case triage.Quarantine:
			if !canQuarantine(item, now, auto) {
				return ErrRemoteIneligible
			}
		case triage.Restore:
			if !item.Quarantined || !item.RemoteLocation.Valid() {
				return ErrRemoteIneligible
			}
		case triage.ExportDraft:
			if !item.CanExportDraft() {
				return ErrRemoteIneligible
			}
		default:
			return ErrRemoteIneligible
		}

		var random [16]byte
		rand.Read(random[:])
		op = triage.MailOperation{ID: hex.EncodeToString(random[:]), ItemID: id, Action: action,
			Source: item.Location(), Status: triage.MailPending, Started: now, Automatic: auto != nil}
		if auto != nil {
			op.SentEvidence = auto.useSent
		}
		if state.MailOperations == nil {
			state.MailOperations = map[string]triage.MailOperation{}
		}
		item.LastRemote = op.ID
		state.Items[id], state.MailOperations[op.ID] = item, op
		return nil
	})
	if err != nil {
		return err
	}
	if verify {
		if op.Status == triage.MailPending {
			// The modifying command can only start after the durable checkpoint.
			return w.finish(op.ID, triage.MailRef{}, "O processo foi interrompido antes de alterar a mensagem.")
		}
		ref, err := w.backend.verify(ctx, cfg, op, item)
		return w.finish(op.ID, ref, operationNote(err))
	}

	arm := func(target triage.MailRef) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := w.store.Update(func(current *triage.State) error {
			if current.Config.Login != cfg.Login || current.Config.Secret != cfg.Secret ||
				!canUseRemote(current.Config, item, action, auto) ||
				!slices.Equal(current.Config.Exclude, cfg.Exclude) {
				return ErrRemoteConflict
			}
			stored := current.MailOperations[op.ID]
			if stored.Status != triage.MailPending || target.Folder == "" || target.Validity == 0 {
				return ErrRemoteConflict
			}
			currentItem, exists := current.Items[op.ItemID]
			if !exists || currentItem.LastRemote != op.ID ||
				(op.Action == triage.Quarantine && !canQuarantine(currentItem, time.Now(), auto)) ||
				(op.Action == triage.Restore && !currentItem.Quarantined) ||
				(op.Action == triage.ExportDraft && (!currentItem.CanExportDraft() || currentItem.Draft != item.Draft)) {
				return ErrRemoteConflict
			}
			stored.Status, stored.Target = triage.MailUncertain, target
			current.MailOperations[op.ID] = stored
			return nil
		})
		if err != nil {
			return errors.New("Não foi possível preparar a operação com segurança.")
		}
		return ctx.Err()
	}
	ref, err := w.backend.execute(ctx, cfg, op, item, arm)
	return w.finish(op.ID, ref, operationNote(err))
}

func operationNote(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "A conexão terminou antes da confirmação."
	}
	return err.Error()
}

func (w *Writer) finish(id string, ref triage.MailRef, note string) error {
	return w.store.Update(func(state *triage.State) error {
		op := state.MailOperations[id]
		item, ok := state.Items[op.ItemID]
		if !ok || item.LastRemote != id || !op.NeedsCheck() {
			return ErrRemoteConflict
		}
		switch {
		case ref.Valid() && ref.Folder == op.Target.Folder && ref.Validity == op.Target.Validity && op.Status == triage.MailUncertain:
			op.Status, op.Target, op.Note = triage.MailDone, ref, ""
			switch op.Action {
			case triage.Quarantine:
				item.RemoteLocation, item.Quarantined, item.Discarded, item.AutoMoved = ref, true, true, op.Automatic
				if op.Automatic && item.Kind == triage.Task && item.ResolvedAt.IsZero() {
					item.ResolvedAt = op.Started
				}
			case triage.Restore:
				item.RemoteLocation, item.Quarantined, item.Discarded, item.KeepInbox, item.AutoMoved = ref, false, false, true, false
			case triage.ExportDraft:
				item.DraftOnExpresso = ref
			}
		case op.Status == triage.MailPending:
			op.Status, op.Note = triage.MailBlocked, note
		default:
			op.Note = note
		}
		state.Items[op.ItemID], state.MailOperations[id] = item, op
		return nil
	})
}

func canQuarantine(item triage.Item, now time.Time, auto *autoEvidence) bool {
	if auto != nil {
		return item.CanAutoQuarantine() && item.Location() == auto.location
	}
	return item.CanMove(now)
}

func canUseRemote(cfg triage.Config, item triage.Item, action triage.MailAction, auto *autoEvidence) bool {
	if auto != nil {
		return cfg.InboxZero
	}
	return cfg.RemoteWrites || (action == triage.Restore && item.AutoMoved)
}
