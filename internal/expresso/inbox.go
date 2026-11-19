package expresso

import (
	"cmp"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"tecnomail/internal/triage"
)

// OrganizeInbox revisits flags on previously indexed messages. Moving requires
// either a live Answered flag at mutation time or a direct reply from Sent.
func (w *Writer) OrganizeInbox(ctx context.Context, now time.Time) error {
	state, err := w.store.Snapshot()
	if err != nil {
		return errors.New("não foi possível consultar o Inbox Zero")
	}
	if !state.InboxZero || w.observe == nil {
		return nil
	}
	var currentEpoch uint32
	for name, cursor := range state.Cursors {
		if strings.EqualFold(name, "INBOX") {
			currentEpoch = cursor.Validity
			break
		}
	}
	var pending []triage.Item
	for _, item := range state.Items {
		if (currentEpoch == 0 || item.Location().Validity == currentEpoch) &&
			item.ReadyForInboxCheck(state.MailOperations[item.LastRemote], now) && validMessageID(item.MessageID) {
			pending = append(pending, item)
		}
	}
	newest := func(a, b triage.Item) int {
		return cmp.Or(b.Received.Compare(a.Received), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(pending, newest)
	// Keep the latest messages responsive while sweeping older flags in turn.
	slices.SortFunc(pending[min(len(pending), 20):], func(a, b triage.Item) int {
		return cmp.Or(a.InboxChecked.Compare(b.InboxChecked), newest(a, b))
	})
	pending = pending[:min(len(pending), 120)]
	if len(pending) == 0 {
		return nil
	}
	refs := make([]triage.MailRef, len(pending))
	for i, item := range pending {
		refs[i] = item.Location()
	}
	found, err := w.observe(ctx, state.Config, refs)
	if err != nil {
		return err
	}
	err = w.store.Update(func(current *triage.State) error {
		for i, previous := range pending {
			if item, ok := current.Items[previous.ID]; ok && item.Location() == refs[i] {
				item.InboxChecked = now
				current.Items[previous.ID] = item
			}
		}
		return nil
	})
	if err != nil {
		return errors.New("não foi possível registrar a verificação do Inbox Zero")
	}

	replies := state.SentReplies()
	moves := 0
	for i, item := range pending {
		ref := refs[i]
		answered, present := found[ref]
		useSent := !answered && item.HasSentReply(replies)
		if !present || (!answered && !useSent) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err := w.apply(ctx, item.ID, item.LastRemote, triage.Quarantine, &autoEvidence{location: ref, useSent: useSent})
		if errors.Is(err, ErrRemoteDisabled) {
			return nil
		}
		if errors.Is(err, ErrRemoteConflict) || errors.Is(err, ErrRemoteIneligible) {
			continue
		}
		if err != nil {
			return err
		}
		latest, err := w.store.Snapshot()
		if err != nil {
			return errors.New("não foi possível registrar a movimentação do Inbox Zero")
		}
		result := latest.MailOperations[latest.Items[item.ID].LastRemote]
		if result.Status == triage.MailBlocked && result.Note != "" {
			return errors.New("Inbox Zero: " + result.Note)
		}
		moves++
		if moves == 8 {
			break
		}
	}
	return nil
}

func (s *Scanner) answered(ctx context.Context, cfg triage.Config, refs []triage.MailRef) (map[triage.MailRef]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	return answeredConnection(ctx, conn, cfg, refs)
}

func answeredConnection(ctx context.Context, conn net.Conn, cfg triage.Config, refs []triage.MailRef) (map[triage.MailRef]bool, error) {
	result := map[triage.MailRef]bool{}
	err := withClient(ctx, conn, cfg, func(client *imapclient.Client, caps imap.CapSet) error {
		if !supportsNativeMove(caps) {
			return errors.New("Inbox Zero requer MOVE nativo e UIDPLUS no Expresso.")
		}
		folders, err := listFolders(client, caps)
		if err != nil {
			return err
		}
		inbox := boxNamed(eligibleFolders(folders, cfg.Exclude), "INBOX")
		if inbox == nil {
			return nil
		}
		box, err := client.Select(inbox.Mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil || box.UIDValidity == 0 {
			return errors.New("não foi possível verificar as respostas na Caixa de entrada")
		}
		var set imap.UIDSet
		index := map[imap.UID]triage.MailRef{}
		for _, ref := range refs {
			if ref.Valid() && ref.Validity == box.UIDValidity && boxNamed([]*imap.ListData{inbox}, ref.Folder) != nil {
				index[imap.UID(ref.UID)] = ref
				set.AddNum(imap.UID(ref.UID))
			}
		}
		if len(index) == 0 {
			return nil
		}
		cmd := client.Fetch(set, &imap.FetchOptions{UID: true, Flags: true})
		for response := cmd.Next(); response != nil; response = cmd.Next() {
			message, err := response.Collect()
			if err != nil {
				return errUnconfirmed
			}
			if ref, ok := index[message.UID]; ok && !slices.Contains(message.Flags, imap.FlagDeleted) {
				result[ref] = slices.Contains(message.Flags, imap.FlagAnswered)
			}
		}
		if cmd.Close() != nil {
			return errUnconfirmed
		}
		return ctx.Err()
	})
	return result, err
}
