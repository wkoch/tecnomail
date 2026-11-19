package expresso

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"
	"golang.org/x/net/html"

	"tecnomail/internal/triage"
)

const bodyLimit = 6000
const wireLimit = 4*bodyLimit + 1024

func loadRange(ctx context.Context, client *imapclient.Client, box *imap.ListData, validity uint32, r uidRange) ([]triage.Message, error) {
	var uids imap.UIDSet
	uids.AddRange(imap.UID(r.first), imap.UID(r.last))
	fetch := client.Fetch(uids, &imap.FetchOptions{UID: true, Envelope: true, InternalDate: true, Flags: true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true}})
	var meta []*imapclient.FetchMessageBuffer
	for response := fetch.Next(); response != nil; response = fetch.Next() {
		msg, err := response.Collect()
		if err != nil || len(meta) >= int(r.last-r.first+1) || msg.UID < imap.UID(r.first) || msg.UID > imap.UID(r.last) {
			return nil, errors.New("metadados IMAP inválidos")
		}
		meta = append(meta, msg)
	}
	if fetch.Close() != nil {
		return nil, errors.New("não foi possível ler metadados IMAP")
	}
	var result []triage.Message
	for _, msg := range meta {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if slices.Contains(msg.Flags, imap.FlagDeleted) {
			continue
		}
		leaf := folderLeaf(box)
		item := triage.Message{UID: uint32(msg.UID), Validity: validity, Folder: box.Mailbox, Received: msg.InternalDate,
			SentFolder:  hasAttr(box, imap.MailboxAttrSent) || dedicatedName(box, "Enviados") || dedicatedName(box, "Sent") || dedicatedName(box, "Sent Items"),
			Outgoing:    hasAttr(box, imap.MailboxAttrSent) || leaf == "enviados" || leaf == "sent" || leaf == "sent items",
			DraftFolder: hasAttr(box, imap.MailboxAttrDrafts) || leaf == "rascunhos" || leaf == "drafts" || slices.Contains(msg.Flags, imap.FlagDraft),
			SpamFolder:  hasAttr(box, imap.MailboxAttrJunk) || leaf == "spam" || leaf == "junk",
		}
		if msg.Envelope != nil {
			envelope := msg.Envelope
			item.Subject, item.MessageID = clip(envelope.Subject, 500), clip(strings.Trim(envelope.MessageID, "<>"), 512)
			if len(envelope.From) != 0 {
				item.Sender = clip(envelope.From[0].Addr(), 320)
			}
			if item.Outgoing && !item.DraftFolder {
				for _, list := range [][]imap.Address{envelope.To, envelope.Cc} {
					for _, address := range list[:min(20, len(list))] {
						if addr := address.Addr(); addr != "" {
							item.Recipients = append(item.Recipients, clip(addr, 320))
						}
					}
				}
			}
			for _, reply := range envelope.InReplyTo[:min(10, len(envelope.InReplyTo))] {
				item.RepliesTo = append(item.RepliesTo, clip(reply, 512))
			}
			if !envelope.Date.IsZero() && item.Received.IsZero() {
				item.Received = envelope.Date
			}
		}
		part := chooseText(msg.BodyStructure)
		if part != nil && !item.Outgoing && !item.DraftFolder {
			raw, err := readText(client, msg.UID, part.path)
			if err != nil {
				return nil, err
			}
			item.Body, item.BodyLimited = decodeText(raw, part.body)
		} else if part == nil && !item.Outgoing && !item.DraftFolder {
			item.BodyLimited = true
		}
		result = append(result, item)
	}
	return result, nil
}

type textPart struct {
	path []int
	body *imap.BodyStructureSinglePart
}

func chooseText(tree imap.BodyStructure) *textPart {
	var chosen *textPart
	visited := 0
	var visit func(imap.BodyStructure, []int)
	visit = func(node imap.BodyStructure, path []int) {
		if node == nil || len(path) > 20 || visited >= 200 || (chosen != nil && chosen.body.MediaType() == "text/plain") {
			return
		}
		visited++
		if d := node.Disposition(); d != nil && strings.EqualFold(d.Value, "attachment") {
			return
		}
		switch part := node.(type) {
		case *imap.BodyStructureMultiPart:
			if part.Extended != nil && part.Extended.Params["name"] != "" {
				return
			}
			for i, child := range part.Children {
				next := append(slices.Clone(path), i+1)
				visit(child, next)
				if visited >= 200 {
					break
				}
			}
		case *imap.BodyStructureSinglePart:
			if part.Filename() != "" || part.Params["name"] != "" {
				return
			}
			if part.MediaType() == "text/plain" || (part.MediaType() == "text/html" && chosen == nil) {
				if len(path) == 0 {
					path = []int{1}
				}
				chosen = &textPart{path: path, body: part}
			}
		}
	}
	visit(tree, nil)
	return chosen
}

func readText(client *imapclient.Client, uid imap.UID, part []int) ([]byte, error) {
	section := &imap.FetchItemBodySection{Part: part, Peek: true, Partial: &imap.SectionPartial{Size: wireLimit}}
	cmd := client.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}})
	var result []byte
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		var receivedUID imap.UID
		var data []byte
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch v := item.(type) {
			case imapclient.FetchItemDataUID:
				receivedUID = v.UID
			case imapclient.FetchItemDataBodySection:
				if v.Literal == nil || !v.MatchCommand(section) {
					continue
				}
				if v.Literal.Size() > wireLimit {
					return nil, errors.New("limite de corpo IMAP excedido")
				}
				raw, err := io.ReadAll(io.LimitReader(v.Literal, wireLimit+1))
				if err != nil || len(raw) > wireLimit {
					return nil, errors.New("não foi possível ler a parte de texto")
				}
				data = raw
			}
		}
		if receivedUID == uid {
			result = data
		}
	}
	if cmd.Close() != nil {
		return nil, errors.New("não foi possível buscar texto no Expresso")
	}
	return result, nil
}

func decodeText(raw []byte, body *imap.BodyStructureSinglePart) (string, bool) {
	if raw == nil {
		return "", true
	}
	truncated := uint32(len(raw)) < body.Size
	if truncated && strings.EqualFold(body.Encoding, "base64") {
		raw = bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte("\r"), nil), []byte("\n"), nil)
		raw = raw[:len(raw)/4*4]
	}
	if truncated && strings.EqualFold(body.Encoding, "quoted-printable") {
		if last := bytes.LastIndexByte(raw, '='); last >= 0 && len(raw)-last < 3 {
			raw = raw[:last]
		}
	}
	var header message.Header
	params := map[string]string{}
	if charset := body.Params["charset"]; charset != "" {
		params["charset"] = charset
	}
	header.SetContentType(body.MediaType(), params)
	header.Set("Content-Transfer-Encoding", body.Encoding)
	entity, err := message.New(header, bytes.NewReader(raw))
	if err != nil {
		return "", true
	}
	data, err := io.ReadAll(io.LimitReader(entity.Body, wireLimit+1))
	if err != nil {
		return "", true
	}
	text := string(data)
	if body.MediaType() == "text/html" {
		text = plainHTML(data)
	}
	return strings.TrimSpace(clip(text, bodyLimit)), truncated || len(data) > wireLimit || len(text) > bodyLimit
}

func plainHTML(data []byte) string {
	tokenizer := html.NewTokenizer(bytes.NewReader(data))
	var out strings.Builder
	var hidden string
	for {
		token := tokenizer.Next()
		switch token {
		case html.ErrorToken:
			return out.String()
		case html.StartTagToken, html.EndTagToken:
			tag, _ := tokenizer.TagName()
			name := string(tag)
			if hidden != "" {
				if token == html.EndTagToken && hidden == name {
					hidden = ""
				}
				continue
			}
			switch name {
			case "head", "style", "script", "template", "svg", "iframe", "noscript":
				if token == html.StartTagToken {
					hidden = name
				}
			case "br", "p", "li", "div", "tr", "blockquote":
				out.WriteByte('\n')
			}
		case html.TextToken:
			if hidden == "" {
				out.Write(tokenizer.Text())
			}
		}
	}
}

func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) > n {
		s = s[:n]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}
