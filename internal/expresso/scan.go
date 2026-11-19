// Package expresso provides read-only synchronization and specific, journaled
// quarantine, restore and draft operations.
package expresso

import (
	"context"
	"crypto/tls"
	"errors"
	"mime"
	"net"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"

	"tecnomail/internal/triage"
)

const Host = "expresso.pr.gov.br"

type Commit func(folder string, cursor triage.Cursor, messages []triage.Message, nextOffset int) error

type Scanner struct {
	address string
	tls     *tls.Config
}

func New() *Scanner {
	return &Scanner{address: net.JoinHostPort(Host, "993"), tls: &tls.Config{
		ServerName: Host, MinVersion: tls.VersionTLS12,
	}}
}

func (s *Scanner) dial(ctx context.Context) (net.Conn, error) {
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 15 * time.Second}, Config: s.tls}
	conn, err := dialer.DialContext(ctx, "tcp", s.address)
	if err != nil {
		return nil, errors.New("falha na conexão TLS com o Expresso")
	}
	return conn, nil
}

func (s *Scanner) Scan(ctx context.Context, cfg triage.Config, cursors map[string]triage.Cursor, offset int, commit Commit) error {
	conn, err := s.dial(ctx)
	if err != nil {
		return err
	}
	return scanConnection(ctx, conn, cfg, cursors, offset, commit)
}

func withClient(ctx context.Context, conn net.Conn, cfg triage.Config, use func(*imapclient.Client, imap.CapSet) error) error {
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { conn.Close() })
	defer stopClose()

	client := imapclient.New(conn, &imapclient.Options{WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader}})
	defer client.Close()
	if client.WaitGreeting() != nil || client.State() != imap.ConnStateNotAuthenticated {
		return errors.New("o servidor IMAP não aceitou a conexão")
	}
	// Expresso authenticates with the mailbox name before the domain.
	username, _, _ := strings.Cut(cfg.Login, "@")
	if client.Login(username, cfg.Secret).Wait() != nil {
		return errors.New("o Expresso recusou o login IMAP")
	}
	caps, err := client.Capability().Wait()
	if err != nil || (!caps.Has(imap.CapIMAP4rev1) && !caps.Has(imap.CapIMAP4rev2)) {
		return errors.New("capacidades do Expresso indisponíveis")
	}
	return use(client, caps)
}

func listFolders(client *imapclient.Client, caps imap.CapSet) ([]*imap.ListData, error) {
	var options *imap.ListOptions
	if caps.Has(imap.CapSpecialUse) {
		options = &imap.ListOptions{ReturnSpecialUse: true}
	}
	command := client.List("", "*", options)
	var all []*imap.ListData
	for box := command.Next(); box != nil; box = command.Next() {
		if len(all) == 2000 || len(box.Mailbox) > 1024 {
			return nil, errors.New("limite de pastas IMAP excedido")
		}
		all = append(all, box)
	}
	if command.Close() != nil {
		return nil, errors.New("não foi possível listar as pastas do Expresso")
	}
	return all, nil
}

func scanConnection(ctx context.Context, conn net.Conn, cfg triage.Config, cursors map[string]triage.Cursor, offset int, commit Commit) error {
	return withClient(ctx, conn, cfg, func(client *imapclient.Client, caps imap.CapSet) error {
		all, err := listFolders(client, caps)
		if err != nil {
			return err
		}
		folders := eligibleFolders(all, cfg.Exclude)
		folders = slices.DeleteFunc(folders, quarantineTree)
		return scanFolders(ctx, client, folders, cursors, offset, commit)
	})
}

func scanFolders(ctx context.Context, client *imapclient.Client, folders []*imap.ListData, cursors map[string]triage.Cursor, offset int, commit Commit) error {
	if len(folders) == 0 {
		return errors.New("nenhuma pasta IMAP disponível para leitura")
	}

	// INBOX gets priority every cycle. Other folders are rotated so that a
	// large mailbox or one broken folder cannot starve the remaining folders.
	rotating := folders
	failed := false
	if strings.EqualFold(folders[0].Mailbox, "INBOX") {
		err := readFolder(ctx, client, folders[0], cursors, offset, commit)
		failed = err != nil
		rotating = folders[1:]
	}
	for i := 0; i < min(12, len(rotating)); i++ {
		index := (offset + i) % len(rotating)
		box := rotating[index]
		if err := readFolder(ctx, client, box, cursors, (index+1)%len(rotating), commit); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed = true
		}
	}
	if failed {
		return errors.New("leitura parcial do Expresso, com nova tentativa no próximo ciclo")
	}
	return ctx.Err()
}

func readFolder(ctx context.Context, client *imapclient.Client, box *imap.ListData, cursors map[string]triage.Cursor, next int, commit Commit) error {
	if excludedFolder(box, nil) || hasAttr(box, imap.MailboxAttrAll) {
		return errors.New("pasta fora do escopo de leitura")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	selected, err := client.Select(box.Mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil || selected.UIDValidity == 0 || selected.UIDNext == 0 {
		return errors.New("pasta sem identificação IMAP válida")
	}
	cursor := cursors[box.Mailbox]
	if cursor.Validity != selected.UIDValidity {
		cursor = triage.Cursor{Validity: selected.UIDValidity}
	}
	ranges, nextCursor := scanRanges(cursor, uint32(selected.UIDNext)-1)
	var messages []triage.Message
	for _, r := range ranges {
		batch, err := loadRange(ctx, client, box, selected.UIDValidity, r)
		if err != nil {
			return err
		}
		messages = append(messages, batch...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return commit(box.Mailbox, nextCursor, messages, next)
}

type uidRange struct{ first, last uint32 }

func scanRanges(cursor triage.Cursor, high uint32) ([]uidRange, triage.Cursor) {
	const window uint32 = 24
	var ranges []uidRange
	if cursor.Newest == 0 && high != 0 {
		first := uint32(1)
		if high >= window {
			first = high - window + 1
		}
		ranges = append(ranges, uidRange{first, high})
		cursor.Newest, cursor.Older = high, first-1
		return ranges, cursor
	}
	if high > cursor.Newest {
		ceiling := cursor.Newest + min(window, high-cursor.Newest)
		ranges = append(ranges, uidRange{cursor.Newest + 1, ceiling})
		cursor.Newest = ceiling
	}
	if cursor.Older != 0 {
		first := cursor.Older - min(window, cursor.Older) + 1
		ranges = append(ranges, uidRange{first, cursor.Older})
		cursor.Older = first - 1
	}
	return ranges, cursor
}

func eligibleFolders(all []*imap.ListData, exclude []string) []*imap.ListData {
	var roots []*imap.ListData
	for _, box := range all {
		if excludedFolder(box, exclude) {
			roots = append(roots, box)
		}
	}
	var out []*imap.ListData
	seen := map[string]bool{}
	for _, box := range all {
		allowed := box.Mailbox != "" && !hasAttr(box, imap.MailboxAttrNoSelect) &&
			!hasAttr(box, imap.MailboxAttrNonExistent) && !hasAttr(box, imap.MailboxAttrAll)
		for _, root := range roots {
			name := strings.ToLower(box.Mailbox)
			prefix := strings.ToLower(root.Mailbox)
			if prefix != "" && (name == prefix || (root.Delim != 0 && strings.HasPrefix(name, prefix+string(root.Delim)))) {
				allowed = false
				break
			}
		}
		if allowed && !seen[box.Mailbox] {
			out = append(out, box)
			seen[box.Mailbox] = true
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Mailbox, out[j].Mailbox
		if strings.EqualFold(a, "INBOX") != strings.EqualFold(b, "INBOX") {
			return strings.EqualFold(a, "INBOX")
		}
		return a < b
	})
	return out
}

func excludedFolder(box *imap.ListData, exclude []string) bool {
	if hasAttr(box, imap.MailboxAttrTrash) {
		return true
	}
	for _, name := range exclude {
		boxName := strings.ToLower(box.Mailbox)
		excluded := strings.ToLower(name)
		if boxName == excluded || (box.Delim != 0 && strings.HasPrefix(boxName, excluded+string(box.Delim))) {
			return true
		}
	}
	for _, part := range strings.FieldsFunc(box.Mailbox, func(r rune) bool { return r == box.Delim || r == '/' }) {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "lixeira", "trash", "deleted", "deleted items", "deleted messages", "itens excluídos", "itens excluidos", "itens apagados", "corbeille", "papelera", "all mail", "todos os e-mails":
			return true
		}
	}
	return false
}

func hasAttr(box *imap.ListData, attr imap.MailboxAttr) bool {
	for _, candidate := range box.Attrs {
		if strings.EqualFold(string(candidate), string(attr)) {
			return true
		}
	}
	return false
}

func folderLeaf(box *imap.ListData) string {
	name := box.Mailbox
	if box.Delim != 0 {
		if last := strings.LastIndex(name, string(box.Delim)); last >= 0 {
			name = name[last+len(string(box.Delim)):]
		}
	}
	return strings.ToLower(strings.TrimSpace(name))
}
