package expresso

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"testing"
	"time"

	"tecnomail/internal/triage"
)

const inbox = "INBOX"
const isolated = "INBOX/Tecnomail-Quarentena"
const drafts = "INBOX/Rascunhos"

type mailFixture struct {
	move, noReceipt, loseConnection, stale bool
	absentQuarantine, answered             bool
	created                                int
	original, quarantined                  uint32
	draftID                                uint32
	literal                                []byte
	writes                                 int
}

func (f *mailFixture) connect(t *testing.T) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() {
		defer server.Close()
		done <- f.serve(server)
	}()
	t.Cleanup(func() {
		client.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return client
}

func (f *mailFixture) serve(server net.Conn) error {
	base := "IMAP4rev1 UIDPLUS SPECIAL-USE"
	if f.move {
		base += " MOVE"
	}
	fmt.Fprintf(server, "* OK [CAPABILITY %s] hello\r\n", base)
	reader := bufio.NewReader(server)
	var selected string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil
		}
		tag, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch {
		case strings.HasPrefix(command, "LOGIN "):
			fmt.Fprintf(server, "%s OK [CAPABILITY %s] login\r\n", tag, base)
		case command == "CAPABILITY":
			fmt.Fprintf(server, "* CAPABILITY %s\r\n%s OK caps\r\n", base, tag)
		case strings.HasPrefix(command, "LIST "):
			if !f.absentQuarantine {
				fmt.Fprintf(server, "* LIST () \"/\" \"%s\"\r\n", isolated)
			}
			fmt.Fprintf(server, "* LIST () \"/\" INBOX\r\n* LIST (\\Drafts) \"/\" \"%s\"\r\n"+
				"* LIST (\\Trash) \"/\" \"INBOX/Lixeira\"\r\n* LIST (\\Sent) \"/\" \"INBOX/Enviados\"\r\n%s OK list\r\n", drafts, tag)
		case strings.HasPrefix(command, "CREATE "):
			if !f.absentQuarantine || strings.Trim(strings.TrimPrefix(command, "CREATE "), "\"") != isolated {
				return fmt.Errorf("unexpected creation: %s", command)
			}
			f.absentQuarantine = false
			f.created++
			fmt.Fprintf(server, "%s OK created\r\n", tag)
		case strings.HasPrefix(command, "SELECT ") || strings.HasPrefix(command, "EXAMINE "):
			mode, dest, _ := strings.Cut(command, " ")
			selected = strings.Trim(dest, "\"")
			validity := map[string]uint32{inbox: 9, isolated: 11, drafts: 15}[selected]
			if validity == 0 {
				return fmt.Errorf("unexpected selected folder %q", selected)
			}
			if f.stale && selected == inbox {
				validity = 26
			}
			access := "READ-ONLY"
			if mode == "SELECT" {
				access = "READ-WRITE"
			}
			fmt.Fprintf(server, "* 1 EXISTS\r\n* OK [UIDVALIDITY %d] valid\r\n* OK [UIDNEXT 200] next\r\n%s OK [%s] selected\r\n", validity, tag, access)
		case strings.HasPrefix(command, "UID FETCH "):
			fields := strings.Fields(command)
			uid, _ := strconv.ParseUint(fields[2], 10, 32)
			storedUID := map[string]uint32{inbox: f.original, isolated: f.quarantined, drafts: f.draftID}[selected]
			if uint32(uid) == storedUID && storedUID != 0 {
				id, flags := "source@example.org", ""
				if selected == inbox && f.answered {
					flags = "\\Answered"
				}
				if selected == drafts {
					h, err := mail.ReadMessage(bytes.NewReader(f.literal))
					if err != nil {
						return err
					}
					id, flags = strings.Trim(h.Header.Get("Message-ID"), "<>"), "\\Draft"
				}
				fmt.Fprintf(server, "* 1 FETCH (UID %d FLAGS (%s) INTERNALDATE \"18-Nov-2026 10:22:00 -0300\" "+
					"ENVELOPE (NIL \"Newsletter\" ((NIL NIL \"pessoa\" \"example.org\")) NIL NIL NIL NIL NIL NIL \"<%s>\"))\r\n",
					uid, flags, id)
			}
			fmt.Fprintf(server, "%s OK fetch\r\n", tag)
		case strings.HasPrefix(command, "UID SEARCH "):
			uid := map[string]uint32{isolated: f.quarantined, inbox: f.original, drafts: f.draftID}[selected]
			if !strings.Contains(strings.ToLower(command), "message-id") {
				return fmt.Errorf("unexpected search %q", command)
			}
			if uid != 0 {
				fmt.Fprintf(server, "* SEARCH %d\r\n", uid)
			} else {
				fmt.Fprint(server, "* SEARCH\r\n")
			}
			fmt.Fprintf(server, "%s OK search\r\n", tag)
		case strings.HasPrefix(command, "UID MOVE "):
			f.writes++
			var validity, oldUID, newUID uint32
			switch {
			case selected == inbox && strings.HasSuffix(command, " "+strconv.Quote(isolated)):
				validity, oldUID, newUID = 11, f.original, 40
				f.original, f.quarantined = 0, newUID
			case selected == isolated && strings.HasSuffix(command, " "+inbox):
				validity, oldUID, newUID = 9, f.quarantined, 88
				f.quarantined, f.original = 0, newUID
			default:
				return fmt.Errorf("unexpected move from %q: %s", selected, command)
			}
			if !strings.HasPrefix(command, fmt.Sprintf("UID MOVE %d ", oldUID)) {
				return fmt.Errorf("wrong source uid: %q", command)
			}
			if f.loseConnection {
				return nil
			}
			if !f.noReceipt {
				fmt.Fprintf(server, "* OK [COPYUID %d %d %d] mapped\r\n", validity, oldUID, newUID)
			}
			fmt.Fprintf(server, "* 1 EXPUNGE\r\n%s OK move\r\n", tag)
		case strings.HasPrefix(command, "APPEND "):
			f.writes++
			if !strings.HasPrefix(command, "APPEND "+strconv.Quote(drafts)+" (\\Draft) {") {
				return fmt.Errorf("unexpected draft destination or flags: %q", command)
			}
			_, count, _ := strings.Cut(command, "{")
			size, err := strconv.Atoi(strings.TrimSuffix(count, "}"))
			if err != nil || size <= 0 || size > 12000 {
				return fmt.Errorf("bad literal size")
			}
			fmt.Fprintf(server, "+ go ahead\r\n")
			f.literal = make([]byte, size)
			if _, err := io.ReadFull(reader, f.literal); err != nil {
				return err
			}
			if last, err := reader.ReadString('\n'); last != "\r\n" || err != nil {
				return fmt.Errorf("unterminated literal")
			}
			f.draftID = 63
			if f.loseConnection {
				return nil
			}
			if f.noReceipt {
				fmt.Fprintf(server, "%s OK append\r\n", tag)
			} else {
				fmt.Fprintf(server, "%s OK [APPENDUID 15 63] append\r\n", tag)
			}
		default:
			return fmt.Errorf("forbidden or unexpected IMAP command: %s", command)
		}
	}
}

var fixtureConfig = triage.Config{Login: "gtec@example.org", Secret: "fake-login", RemoteWrites: true}

func fixtureItem() triage.Item {
	when := time.Date(2026, 11, 18, 13, 22, 0, 0, time.UTC)
	return triage.Item{Kind: triage.Junk, Message: triage.Message{
		ID: "synthetic", Folder: inbox, UID: 1, Validity: 9, MessageID: "source@example.org",
		Subject: "Newsletter", Sender: "pessoa@example.org", Received: when,
	}}
}

func TestNativeMoveAndRestoreWithUIDMapping(t *testing.T) {
	f := mailFixture{move: true, original: 1}
	item := fixtureItem()
	want := triage.MailRef{Folder: isolated, Validity: 11, UID: 40}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	checkpoint := false
	result, err := executeConnection(ctx, f.connect(t), fixtureConfig,
		triage.MailOperation{Action: triage.Quarantine, Source: item.Location()}, item, func(target triage.MailRef) error {
			if f.writes != 0 || target.Folder != isolated || target.Validity != 11 || target.UID != 0 {
				t.Fatalf("incorrect checkpoint before MOVE: %+v", target)
			}
			checkpoint = true
			return nil
		})
	if err != nil || result != want || !checkpoint {
		t.Fatalf("move = %+v, %v", result, err)
	}
	item.RemoteLocation, item.Quarantined = result, true
	result, err = executeConnection(ctx, f.connect(t), fixtureConfig,
		triage.MailOperation{Action: triage.Restore, Source: item.Location()}, item, func(target triage.MailRef) error {
			if target.Folder != inbox || target.Validity != 9 {
				t.Fatal("incorrect restore target")
			}
			return nil
		})
	if err != nil || result != (triage.MailRef{Folder: inbox, Validity: 9, UID: 88}) || f.writes != 2 {
		t.Fatalf("restore = %+v, %v, writes %d", result, err, f.writes)
	}
}

func TestNoMoveWithoutNativeCapabilityOrMatchingFolderEpoch(t *testing.T) {
	for _, data := range []mailFixture{{original: 1}, {original: 1, move: true, stale: true}} {
		t.Run(fmt.Sprintf("move=%v", data.move), func(t *testing.T) {
			item := fixtureItem()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ref, err := executeConnection(ctx, data.connect(t), fixtureConfig,
				triage.MailOperation{Action: triage.Quarantine, Source: item.Location()}, item, func(triage.MailRef) error {
					t.Fatal("unsafe move armed")
					return nil
				})
			if err == nil || ref.Valid() || data.writes != 0 {
				t.Fatalf("unsafe move attempted: %+v %v, writes %d", ref, err, data.writes)
			}
		})
	}
}

func TestMoveWireFenceBlocksLibraryFallback(t *testing.T) {
	for _, command := range []string{
		"T2 UID COPY 7 Tecnomail-Quarentena\r\n", "T3 UID STORE 7 +FLAGS.SILENT (\\Deleted)\r\n",
		"T4 EXPUNGE\r\n", "T5 UID EXPUNGE 7\r\n", "T6 UID MOVE 8 Tecnomail-Quarentena\r\n",
		"T7 UID MOVE 7 Tecnomail-Quarentena\r\nT8 EXPUNGE\r\n",
	} {
		client, server := net.Pipe()
		fence := moveFence{Conn: client}
		fence.uid.Store(7)
		result := make(chan []byte, 1)
		go func() { data, _ := io.ReadAll(server); server.Close(); result <- data }()
		n, err := fence.Write([]byte(command))
		if err == nil || n != 0 || len(<-result) != 0 {
			t.Fatalf("unexpected bytes for %q: %d %v", command, n, err)
		}
	}
}

func TestVerifyUnknownMoveAndDraftWithoutReplay(t *testing.T) {
	for _, action := range []triage.MailAction{triage.Quarantine, triage.ExportDraft} {
		t.Run(string(action), func(t *testing.T) {
			f := mailFixture{move: true, original: 1, loseConnection: true}
			item := fixtureItem()
			item.Draft = "Olá, segue o retorno.\n\nObrigado."
			op := triage.MailOperation{ID: "token", Action: action, Source: item.Location(), Started: item.Received}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ref, err := executeConnection(ctx, f.connect(t), fixtureConfig, op, item, func(target triage.MailRef) error { op.Target = target; return nil })
			if err == nil || ref.Valid() {
				t.Fatalf("disconnect was treated as success: %+v %v", ref, err)
			}
			ref, err = verifyConnection(ctx, f.connect(t), fixtureConfig, op, item)
			if err != nil || !ref.Valid() || f.writes != 1 {
				t.Fatalf("verification failed: %+v %v writes %d", ref, err, f.writes)
			}
			if action == triage.ExportDraft {
				h, err := mail.ReadMessage(bytes.NewReader(f.literal))
				if err != nil || h.Header.Get("To") != "<pessoa@example.org>" ||
					h.Header.Get("In-Reply-To") != "<source@example.org>" ||
					h.Header.Get("Content-Type") != "text/plain; charset=UTF-8" {
					t.Fatalf("invalid draft envelope: %v %v", h, err)
				}
			}
		})
	}
}

func TestDraftHeaderInjectionBecomesText(t *testing.T) {
	item := fixtureItem()
	item.Subject = "Original\r\nBcc: terceiro@example.org"
	item.Draft = "Mensagem\r\n\r\nBcc: terceiro@example.org"
	raw, err := draftBytes(fixtureConfig.Login, triage.MailOperation{ID: "random", Started: item.Received}, item)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil || parsed.Header.Get("Bcc") != "" || !strings.Contains(parsed.Header.Get("Subject"), "Bcc:") {
		t.Fatalf("unexpected headers: %v %v", parsed, err)
	}
	item.Sender = "x@y.example\r\nBcc: terceiro@example.org"
	if _, err := draftBytes(fixtureConfig.Login, triage.MailOperation{}, item); err == nil {
		t.Fatal("unsafe address accepted")
	}
}

func TestDraftAppendUIDAndUnknownReceipt(t *testing.T) {
	for _, noReceipt := range []bool{false, true} {
		t.Run(fmt.Sprintf("no_receipt=%t", noReceipt), func(t *testing.T) {
			f := mailFixture{noReceipt: noReceipt}
			item := fixtureItem()
			item.Draft = "Retorno para revisão"
			op := triage.MailOperation{ID: "fixture", Action: triage.ExportDraft, Source: item.Location(), Started: item.Received}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ref, err := executeConnection(ctx, f.connect(t), fixtureConfig, op, item, func(target triage.MailRef) error {
				op.Target = target
				return nil
			})
			if noReceipt {
				if err == nil || ref.Valid() {
					t.Fatalf("did not require verification without APPENDUID: %+v %v", ref, err)
				}
				ref, err = verifyConnection(ctx, f.connect(t), fixtureConfig, op, item)
			}
			if err != nil || ref != (triage.MailRef{Folder: drafts, Validity: 15, UID: 63}) || f.writes != 1 {
				t.Fatalf("draft result: %+v %v, writes %d", ref, err, f.writes)
			}
		})
	}
}

func TestMoveVerificationRequiresOriginalAbsent(t *testing.T) {
	f := mailFixture{original: 1, quarantined: 40}
	item := fixtureItem()
	op := triage.MailOperation{Action: triage.Quarantine, Source: item.Location(), Target: triage.MailRef{Folder: isolated, Validity: 11}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ref, err := verifyConnection(ctx, f.connect(t), fixtureConfig, op, item)
	if err == nil || ref.Valid() || f.writes != 0 {
		t.Fatalf("verification accepted a copy while the original remains: %+v %v", ref, err)
	}
}

func TestInboxFlagsAndAutomaticQuarantineCreation(t *testing.T) {
	f := mailFixture{move: true, original: 1, absentQuarantine: true, answered: true}
	item := fixtureItem()
	ref := item.Location()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	found, err := answeredConnection(ctx, f.connect(t), fixtureConfig, []triage.MailRef{ref})
	if err != nil || !found[ref] || f.created != 0 {
		t.Fatalf("wrong read-only observation: %v %v; created=%d", found, err, f.created)
	}
	op := triage.MailOperation{Action: triage.Quarantine, Source: ref, Automatic: true}
	moved, err := executeConnection(ctx, f.connect(t), fixtureConfig, op, item, func(target triage.MailRef) error {
		if target.Folder != isolated || f.created != 1 {
			t.Fatalf("quarantine not safely discovered after creation: %+v", target)
		}
		return nil
	})
	if err != nil || moved.Folder != isolated || f.created != 1 || f.writes != 1 {
		t.Fatalf("movement failed: %+v %v, create %d move %d", moved, err, f.created, f.writes)
	}
}

func TestAutomaticMoveRequiresAnsweredAtMomentOfMove(t *testing.T) {
	f := mailFixture{move: true, original: 1}
	item := fixtureItem()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	op := triage.MailOperation{Action: triage.Quarantine, Source: item.Location(), Automatic: true}
	moved, err := executeConnection(ctx, f.connect(t), fixtureConfig, op, item, func(triage.MailRef) error {
		t.Fatal("unanswered message reached the journal checkpoint")
		return nil
	})
	if err == nil || moved.Valid() || f.writes != 0 || f.original != 1 {
		t.Fatalf("unanswered message moved: %+v %v", moved, err)
	}
}
