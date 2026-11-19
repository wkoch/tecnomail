package expresso

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"strings"
	"unicode"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"tecnomail/internal/triage"
)

var messageIDPattern = regexp.MustCompile(`^[a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9.-]+$`)

func validMessageID(s string) bool { return len(s) <= 512 && messageIDPattern.MatchString(s) }

func draftFolder(folders []*imap.ListData) *imap.ListData {
	var marked, named *imap.ListData
	loose := 0
	for _, box := range folders {
		if quarantineTree(box) || hasAttr(box, imap.MailboxAttrSent) || hasAttr(box, imap.MailboxAttrJunk) ||
			hasAttr(box, imap.MailboxAttrArchive) || strings.EqualFold(box.Mailbox, "INBOX") {
			continue
		}
		switch folderLeaf(box) {
		case "enviados", "sent", "sent items", "outbox", "caixa de saída":
			continue
		}
		if hasAttr(box, imap.MailboxAttrDrafts) {
			if marked != nil {
				return nil
			}
			marked = box
		}
		if dedicatedName(box, "Rascunhos") || dedicatedName(box, "Drafts") {
			loose++
			named = box
		}
	}
	if marked != nil {
		return marked
	}
	if loose == 1 {
		return named
	}
	return nil
}

func appendDraft(ctx context.Context, client *imapclient.Client, folders []*imap.ListData, cfg triage.Config,
	op triage.MailOperation, item triage.Item, arm func(triage.MailRef) error) (triage.MailRef, error) {
	box := draftFolder(folders)
	if box == nil {
		return triage.MailRef{}, errors.New("O Expresso não apresentou uma pasta de rascunhos inequívoca.")
	}
	raw, err := draftBytes(cfg.Login, op, item)
	if err != nil {
		return triage.MailRef{}, err
	}
	selected, err := client.Select(box.Mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil || selected.UIDValidity == 0 {
		return triage.MailRef{}, errors.New("A pasta de rascunhos está indisponível.")
	}
	ref := triage.MailRef{Folder: box.Mailbox, Validity: selected.UIDValidity}
	if err := arm(ref); err != nil {
		return triage.MailRef{}, err
	}
	if err := ctx.Err(); err != nil {
		return triage.MailRef{}, err
	}
	command := client.Append(box.Mailbox, int64(len(raw)), &imap.AppendOptions{Flags: []imap.Flag{imap.FlagDraft}})
	size, writeErr := command.Write(raw)
	closeErr := command.Close()
	data, err := command.Wait()
	if writeErr != nil || size != len(raw) || closeErr != nil || err != nil || data == nil || data.UIDValidity != ref.Validity || data.UID == 0 {
		return triage.MailRef{}, errUnconfirmed
	}
	ref.UID = uint32(data.UID)
	return ref, nil
}

func draftBytes(login string, op triage.MailOperation, item triage.Item) ([]byte, error) {
	from, okFrom := bareAddress(login)
	to, okTo := bareAddress(item.Sender)
	if !okFrom || !okTo || item.Draft == "" || len(item.Draft) > 6000 {
		return nil, errors.New("Revise o endereço do remetente e o texto do rascunho.")
	}
	subject := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, item.Subject))
	if subject == "" {
		subject = "(Sem assunto)"
	}
	subject = clip(subject, 500)
	if !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	var buffer bytes.Buffer
	fmt.Fprintf(&buffer, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s>\r\n",
		from, to, mime.BEncoding.Encode("UTF-8", subject), op.Started.Format("Mon, 02 Jan 2006 15:04:05 -0700"), op.DraftMessageID())
	if validMessageID(item.MessageID) {
		fmt.Fprintf(&buffer, "In-Reply-To: <%s>\r\nReferences: <%s>\r\n", item.MessageID, item.MessageID)
	}
	buffer.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	writer := quotedprintable.NewWriter(&buffer)
	if _, err := writer.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(item.Draft, "\r\n", "\n"), "\r", "\n"))); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func bareAddress(value string) (string, bool) {
	if len(value) > 254 || strings.IndexFunc(value, func(r rune) bool { return r <= ' ' || r >= 127 }) >= 0 {
		return "", false
	}
	parsed, err := mail.ParseAddress(value)
	if err != nil || parsed.Address != value || !strings.Contains(value, "@") {
		return "", false
	}
	return parsed.String(), true
}
