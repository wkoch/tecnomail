package expresso

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"tecnomail/internal/triage"
)

const quarantineName = "Tecnomail-Quarentena"

var errUnconfirmed = errors.New("O Expresso não confirmou o resultado. Use Verificar no Expresso.")

func (s *Scanner) execute(ctx context.Context, cfg triage.Config, op triage.MailOperation, item triage.Item, arm func(triage.MailRef) error) (triage.MailRef, error) {
	conn, err := s.dial(ctx)
	if err != nil {
		return triage.MailRef{}, err
	}
	return executeConnection(ctx, conn, cfg, op, item, arm)
}

func executeConnection(ctx context.Context, conn net.Conn, cfg triage.Config, op triage.MailOperation, item triage.Item, arm func(triage.MailRef) error) (triage.MailRef, error) {
	fence := &moveFence{Conn: conn}
	var result triage.MailRef
	err := withClient(ctx, fence, cfg, func(client *imapclient.Client, caps imap.CapSet) error {
		all, err := listFolders(client, caps)
		if err != nil {
			return err
		}
		folders := eligibleFolders(all, cfg.Exclude)
		switch op.Action {
		case triage.ExportDraft:
			result, err = appendDraft(ctx, client, folders, cfg, op, item, arm)
		case triage.Quarantine, triage.Restore:
			if op.Action == triage.Quarantine && supportsNativeMove(client.Caps()) && knownQuarantine(folders) == nil {
				folders, err = createQuarantine(ctx, client, caps, all, cfg.Exclude)
				if err != nil {
					return err
				}
			}
			result, err = moveMessage(ctx, client, fence, folders, op, item, arm)
		default:
			err = ErrRemoteIneligible
		}
		return err
	})
	return result, err
}

func (s *Scanner) verify(ctx context.Context, cfg triage.Config, op triage.MailOperation, item triage.Item) (triage.MailRef, error) {
	conn, err := s.dial(ctx)
	if err != nil {
		return triage.MailRef{}, err
	}
	return verifyConnection(ctx, conn, cfg, op, item)
}

func verifyConnection(ctx context.Context, conn net.Conn, cfg triage.Config, op triage.MailOperation, item triage.Item) (triage.MailRef, error) {
	var result triage.MailRef
	err := withClient(ctx, conn, cfg, func(client *imapclient.Client, caps imap.CapSet) error {
		all, err := listFolders(client, caps)
		if err != nil {
			return err
		}
		folders := eligibleFolders(all, cfg.Exclude)
		target := boxNamed(folders, op.Target.Folder)
		if target == nil || op.Target.Validity == 0 {
			return errUnconfirmed
		}
		marker := item.MessageID
		switch op.Action {
		case triage.ExportDraft:
			drafts := draftFolder(folders)
			if drafts == nil || target != drafts {
				return errUnconfirmed
			}
			marker = op.DraftMessageID()
		case triage.Quarantine, triage.Restore:
			source, dest, err := moveFolders(folders, op, item)
			if err != nil || dest != target {
				return errUnconfirmed
			}
			if err := selectRef(client, source, op.Source.Validity, true); err != nil {
				return err
			}
			msg, err := fetchOne(client, op.Source.UID)
			if err != nil || msg != nil {
				return errUnconfirmed
			}
		default:
			return ErrRemoteIneligible
		}
		if err := selectRef(client, target, op.Target.Validity, true); err != nil {
			return err
		}
		candidates, err := searchMarker(client, marker)
		if err != nil {
			return err
		}
		for _, uid := range candidates {
			msg, err := fetchOne(client, uid)
			if err != nil {
				return err
			}
			if msg == nil || msg.Envelope == nil || strings.Trim(msg.Envelope.MessageID, "<>") != marker ||
				slices.Contains(msg.Flags, imap.FlagDeleted) {
				continue
			}
			if op.Action == triage.ExportDraft {
				if !slices.Contains(msg.Flags, imap.FlagDraft) {
					continue
				}
			} else if !matchesOriginal(msg, item) {
				continue
			}
			if result.Valid() {
				result = triage.MailRef{}
				return errUnconfirmed
			}
			result = triage.MailRef{Folder: target.Mailbox, Validity: op.Target.Validity, UID: uid}
		}
		if !result.Valid() {
			return errUnconfirmed
		}
		return ctx.Err()
	})
	if err != nil {
		return triage.MailRef{}, err
	}
	return result, nil
}

func moveMessage(ctx context.Context, client *imapclient.Client, fence *moveFence, folders []*imap.ListData, op triage.MailOperation, item triage.Item, arm func(triage.MailRef) error) (triage.MailRef, error) {
	if !supportsNativeMove(client.Caps()) {
		return triage.MailRef{}, errors.New("O Expresso precisa oferecer MOVE nativo e UIDPLUS para mover mensagens com recuperação.")
	}
	from, to, err := moveFolders(folders, op, item)
	if err != nil {
		return triage.MailRef{}, err
	}
	if !validMessageID(item.MessageID) {
		return triage.MailRef{}, ErrRemoteIneligible
	}

	target, err := client.Select(to.Mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil || target.UIDValidity == 0 || (op.Action == triage.Restore && target.UIDValidity != item.Validity) {
		return triage.MailRef{}, errors.New("A pasta de destino não está disponível ou foi recriada.")
	}
	if err := selectRef(client, from, op.Source.Validity, false); err != nil {
		return triage.MailRef{}, err
	}
	msg, err := fetchOne(client, op.Source.UID)
	if err != nil || !matchesOriginal(msg, item) {
		return triage.MailRef{}, errors.New("A mensagem original não está mais disponível com a identidade registrada.")
	}
	if op.Automatic && (!item.CanAutoQuarantine() || (!op.SentEvidence && !slices.Contains(msg.Flags, imap.FlagAnswered))) {
		return triage.MailRef{}, errors.New("O Expresso já não confirma que a mensagem foi respondida.")
	}
	if !supportsNativeMove(client.Caps()) {
		return triage.MailRef{}, errors.New("O Expresso deixou de anunciar a capacidade de movimentação.")
	}
	ref := triage.MailRef{Folder: to.Mailbox, Validity: target.UIDValidity}
	if err := arm(ref); err != nil {
		return triage.MailRef{}, err
	}
	if err := ctx.Err(); err != nil {
		return triage.MailRef{}, err
	}

	// The go-imap client may otherwise fall back to COPY/STORE/EXPUNGE
	// if capabilities change after the check. Arm the wire before Move.
	fence.uid.Store(op.Source.UID)
	moved, err := client.Move(imap.UIDSetNum(imap.UID(op.Source.UID)), to.Mailbox).Wait()
	if err != nil || moved == nil || !fence.wrote.Load() || moved.UIDValidity != ref.Validity ||
		singleUID(moved.SourceUIDs) != op.Source.UID {
		return triage.MailRef{}, errUnconfirmed
	}
	ref.UID = singleUID(moved.DestUIDs)
	if !ref.Valid() {
		return triage.MailRef{}, errUnconfirmed
	}
	return ref, nil
}

func supportsNativeMove(caps imap.CapSet) bool {
	// MOVE must be explicit. The dependency's implied cap set has changed
	// across versions, and the wire fence independently enforces it.
	_, move := caps[imap.CapMove]
	return move && caps.Has(imap.CapUIDPlus)
}

type moveFence struct {
	net.Conn
	uid   atomic.Uint32
	wrote atomic.Bool
}

func (f *moveFence) Write(p []byte) (int, error) {
	if uid := f.uid.Load(); uid != 0 {
		line, end := strings.CutSuffix(string(p), "\r\n")
		tag, command, tagged := strings.Cut(line, " ")
		prefix := "UID MOVE " + strconv.FormatUint(uint64(uid), 10) + " "
		if !end || !tagged || tag == "" || strings.ContainsAny(line, "\r\n\x00") ||
			!strings.HasPrefix(command, prefix) || len(command) == len(prefix) ||
			strings.HasSuffix(command, "}") || !f.wrote.CompareAndSwap(false, true) {
			f.Conn.Close()
			return 0, errors.New("comando fora da movimentação IMAP autorizada")
		}
	}
	return f.Conn.Write(p)
}

func boxNamed(folders []*imap.ListData, name string) *imap.ListData {
	for _, box := range folders {
		if box.Mailbox == name || (strings.EqualFold(name, "INBOX") && strings.EqualFold(box.Mailbox, "INBOX")) {
			return box
		}
	}
	return nil
}

func quarantineTree(box *imap.ListData) bool {
	for _, part := range strings.FieldsFunc(box.Mailbox, func(r rune) bool { return r == box.Delim || r == '/' }) {
		if strings.EqualFold(part, quarantineName) {
			return true
		}
	}
	return false
}

func reservedFolder(box *imap.ListData) bool {
	switch folderLeaf(box) {
	case "enviados", "sent", "sent items", "rascunhos", "drafts", "outbox", "caixa de saída":
		return true
	}
	for _, attr := range []imap.MailboxAttr{imap.MailboxAttrDrafts, imap.MailboxAttrSent, imap.MailboxAttrTrash, imap.MailboxAttrAll} {
		if hasAttr(box, attr) {
			return true
		}
	}
	return false
}

func knownQuarantine(folders []*imap.ListData) *imap.ListData {
	var match *imap.ListData
	for _, box := range folders {
		if !dedicatedName(box, quarantineName) || reservedFolder(box) ||
			hasAttr(box, imap.MailboxAttrJunk) || hasAttr(box, imap.MailboxAttrArchive) {
			continue
		}
		if match != nil {
			return nil
		}
		match = box
	}
	return match
}

func createQuarantine(ctx context.Context, client *imapclient.Client, caps imap.CapSet, all []*imap.ListData, exclude []string) ([]*imap.ListData, error) {
	for _, box := range all {
		if dedicatedName(box, quarantineName) {
			return nil, errors.New("A pasta Tecnomail-Quarentena existe, mas está excluída, indisponível ou ambígua.")
		}
	}
	inbox := boxNamed(eligibleFolders(all, exclude), "INBOX")
	if inbox == nil {
		return nil, errors.New("A Caixa de entrada precisa estar disponível para criar a quarentena.")
	}
	name := quarantineName
	if inbox.Delim != 0 {
		name = "INBOX" + string(inbox.Delim) + name
	}
	if excludedFolder(&imap.ListData{Mailbox: name, Delim: inbox.Delim}, exclude) {
		return nil, errors.New("A quarentena está entre as pastas excluídas.")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// LIST after CREATE also handles a concurrent creation by another client.
	_ = client.Create(name, nil).Wait()
	all, err := listFolders(client, caps)
	if err != nil {
		return nil, err
	}
	folders := eligibleFolders(all, exclude)
	if knownQuarantine(folders) == nil {
		return nil, errors.New("O Expresso não disponibilizou a pasta Tecnomail-Quarentena.")
	}
	return folders, nil
}

func dedicatedName(box *imap.ListData, name string) bool {
	return strings.EqualFold(box.Mailbox, name) ||
		(box.Delim != 0 && strings.EqualFold(box.Mailbox, "INBOX"+string(box.Delim)+name))
}

func moveFolders(folders []*imap.ListData, op triage.MailOperation, item triage.Item) (from, to *imap.ListData, err error) {
	quarantine := knownQuarantine(folders)
	if quarantine == nil {
		return nil, nil, errors.New("É necessária uma única pasta Tecnomail-Quarentena, na raiz ou dentro da Caixa de entrada.")
	}
	from = boxNamed(folders, op.Source.Folder)
	if op.Action == triage.Restore {
		to = boxNamed(folders, item.Folder)
		if from != quarantine || to == nil || quarantineTree(to) || reservedFolder(to) {
			return nil, nil, errors.New("A pasta original ou a pasta de quarentena não está disponível.")
		}
	} else {
		to = quarantine
		if from == nil || quarantineTree(from) || reservedFolder(from) {
			return nil, nil, errors.New("A pasta de origem não permite quarentena.")
		}
	}
	if from == to {
		return nil, nil, ErrRemoteIneligible
	}
	return from, to, nil
}

func selectRef(client *imapclient.Client, box *imap.ListData, validity uint32, readOnly bool) error {
	selected, err := client.Select(box.Mailbox, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	if err != nil || selected.UIDValidity == 0 || selected.UIDValidity != validity {
		return errors.New("A pasta está indisponível ou foi recriada. Confira no Expresso.")
	}
	return nil
}

func fetchOne(client *imapclient.Client, uid uint32) (*imapclient.FetchMessageBuffer, error) {
	cmd := client.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, Flags: true, Envelope: true, InternalDate: true})
	var message *imapclient.FetchMessageBuffer
	for data := cmd.Next(); data != nil; data = cmd.Next() {
		msg, err := data.Collect()
		if err != nil || msg.UID != imap.UID(uid) || message != nil {
			return nil, errUnconfirmed
		}
		message = msg
	}
	if cmd.Close() != nil {
		return nil, errUnconfirmed
	}
	return message, nil
}

func matchesOriginal(msg *imapclient.FetchMessageBuffer, item triage.Item) bool {
	if msg == nil || msg.Envelope == nil || slices.Contains(msg.Flags, imap.FlagDeleted) ||
		strings.Trim(msg.Envelope.MessageID, "<>") != item.MessageID || clip(msg.Envelope.Subject, 500) != item.Subject ||
		msg.InternalDate.IsZero() || !msg.InternalDate.Equal(item.Received) {
		return false
	}
	sender := ""
	if len(msg.Envelope.From) != 0 {
		sender = clip(msg.Envelope.From[0].Addr(), 320)
	}
	return sender == item.Sender
}

func singleUID(set imap.NumSet) uint32 {
	uids, ok := set.(imap.UIDSet)
	if !ok || len(uids) != 1 || uids[0].Start != uids[0].Stop {
		return 0
	}
	return uint32(uids[0].Start)
}

func searchMarker(client *imapclient.Client, marker string) ([]uint32, error) {
	if !validMessageID(marker) {
		return nil, errUnconfirmed
	}
	data, err := client.UIDSearch(&imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: "<" + marker + ">"}},
	}, nil).Wait()
	if err != nil {
		return nil, errUnconfirmed
	}
	all, ok := data.All.(imap.UIDSet)
	if !ok {
		return nil, errUnconfirmed
	}
	const maxHits = 12
	var ids []uint32
	for _, r := range all {
		if r.Start == 0 || r.Stop < r.Start || uint64(r.Stop-r.Start)+1 > uint64(maxHits-len(ids)) {
			return nil, errUnconfirmed
		}
		for i := uint64(r.Start); i <= uint64(r.Stop); i++ {
			ids = append(ids, uint32(i))
		}
	}
	return ids, nil
}
