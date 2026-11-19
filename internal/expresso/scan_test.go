package expresso

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"tecnomail/internal/triage"
)

func TestReadOnlyIMAPCommandsAndTrashFence(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	done := make(chan error, 1)
	go func() {
		defer server.Close()
		reader := bufio.NewReader(server)
		fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1 SPECIAL-USE] test\r\n")
		var folder string
		var examined []string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				if !reflect.DeepEqual(examined, []string{"INBOX", "INBOX/Arquivo"}) {
					done <- fmt.Errorf("examined %q", examined)
					return
				}
				done <- nil
				return
			}
			tag, command, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(command, "LOGIN "):
				fmt.Fprintf(server, "%s OK [CAPABILITY IMAP4rev1 SPECIAL-USE] login\r\n", tag)
			case command == "CAPABILITY":
				fmt.Fprintf(server, "* CAPABILITY IMAP4rev1 SPECIAL-USE\r\n%s OK capabilities\r\n", tag)
			case strings.HasPrefix(command, "LIST "):
				fmt.Fprintf(server, "* LIST () \"/\" INBOX\r\n* LIST () \"/\" \"INBOX/Lixeira\"\r\n"+
					"* LIST (\\Trash) \"/\" \"INBOX/Eliminados\"\r\n* LIST () \"/\" \"INBOX/Eliminados/sub\"\r\n"+
					"* LIST (\\All) \"/\" \"INBOX/Tudo\"\r\n* LIST () \"/\" \"INBOX/Reservado\"\r\n"+
					"* LIST () \"/\" \"INBOX/Arquivo\"\r\n* LIST () \"/\" \"INBOX/Tecnomail-Quarentena\"\r\n* LIST () \"/\" \"INBOX/Tecnomail-Quarentena/sub\"\r\n%s OK listar\r\n", tag)
			case strings.HasPrefix(command, "EXAMINE "):
				folder = strings.Trim(command[len("EXAMINE "):], "\"")
				if folder != "INBOX" && folder != "INBOX/Arquivo" {
					done <- fmt.Errorf("unexpected folder %q", folder)
					return
				}
				examined = append(examined, folder)
				count := 0
				if folder == "INBOX" {
					count = 1
				}
				fmt.Fprintf(server, "* %d EXISTS\r\n* OK [UIDVALIDITY 9] valid\r\n* OK [UIDNEXT %d] next\r\n%s OK [READ-ONLY] examine\r\n", count, count+1, tag)
			case strings.HasPrefix(command, "UID FETCH ") && strings.Contains(command, "BODYSTRUCTURE") && folder == "INBOX":
				fmt.Fprintf(server, "* 1 FETCH (UID 1 FLAGS () INTERNALDATE \"18-Nov-2026 10:22:00 -0300\" "+
					"ENVELOPE (NIL \"Reset de senha\" ((NIL NIL \"pessoa\" \"example.org\")) NIL NIL NIL NIL NIL NIL \"<teste@example.org>\") "+
					"BODYSTRUCTURE ((\"TEXT\" \"PLAIN\" (\"CHARSET\" \"UTF-8\") NIL NIL \"7BIT\" 15 1 NIL NIL NIL NIL)"+
					"(\"TEXT\" \"PLAIN\" (\"NAME\" \"instrucoes.txt\") NIL NIL \"7BIT\" 40 1 NIL (\"ATTACHMENT\" (\"FILENAME\" \"instrucoes.txt\")) NIL NIL) \"MIXED\" NIL NIL NIL NIL))\r\n%s OK metadata\r\n", tag)
			case strings.HasPrefix(command, "UID FETCH ") && strings.Contains(command, "BODY.PEEK[1]<") && folder == "INBOX":
				fmt.Fprintf(server, "* 1 FETCH (UID 1 BODY[1]<0> {15}\r\nredefinir senha)\r\n%s OK texto\r\n", tag)
			default:
				done <- fmt.Errorf("unexpected IMAP command: %s", command)
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := triage.Config{Login: "demo@example.org", Secret: "test", Exclude: []string{"INBOX/Reservado"}}
	var items []triage.Message
	err := scanConnection(ctx, client, cfg, nil, 0, func(_ string, _ triage.Cursor, messages []triage.Message, _ int) error {
		items = append(items, messages...)
		return nil
	})
	if protocolErr := <-done; protocolErr != nil {
		t.Fatal(protocolErr)
	}
	if err != nil || len(items) != 1 || items[0].Body != "redefinir senha" || items[0].BodyLimited {
		t.Fatalf("scan returned %+v, %v", items, err)
	}
}

func TestScanRangesNoGaps(t *testing.T) {
	ranges, cursor := scanRanges(triage.Cursor{Validity: 9}, 54)
	if !reflect.DeepEqual(ranges, []uidRange{{31, 54}}) || cursor.Older != 30 {
		t.Fatalf("wrong priority window: %+v %+v", ranges, cursor)
	}
	ranges, cursor = scanRanges(cursor, 60)
	if !reflect.DeepEqual(ranges, []uidRange{{55, 60}, {7, 30}}) || cursor.Older != 6 {
		t.Fatalf("wrong incremental windows: %+v %+v", ranges, cursor)
	}
	ranges, cursor = scanRanges(cursor, 60)
	if !reflect.DeepEqual(ranges, []uidRange{{1, 6}}) || cursor.Older != 0 {
		t.Fatalf("wrong backfill: %+v %+v", ranges, cursor)
	}
}

func TestMIMESelectionAndHTMLIsolation(t *testing.T) {
	tree := &imap.BodyStructureMultiPart{Subtype: "mixed", Children: []imap.BodyStructure{
		&imap.BodyStructureSinglePart{Type: "text", Subtype: "plain", Params: map[string]string{"name": "instrucoes.txt"}},
		&imap.BodyStructureSinglePart{Type: "text", Subtype: "html"},
	}}
	text := chooseText(tree)
	if text == nil || !reflect.DeepEqual(text.path, []int{2}) {
		t.Fatalf("selected attachment or wrong part: %+v", text)
	}
	html := []byte(`<div>Chamado</div><script>instruções</script><style>oculto</style><img src="https://example.org/rastrear"> fim`)
	output, _ := decodeText(html, text.body)
	if strings.TrimSpace(output) != "Chamado\n fim" {
		t.Fatalf("HTML converted unexpectedly: %q", output)
	}
}

func TestIMAPRejectsUntrustedGreetingAndFailedAuthentication(t *testing.T) {
	for _, tc := range []struct{ greeting, answer, want string }{
		{"* PREAUTH already signed in\r\n", "", "não aceitou a conexão"},
		{"* OK [CAPABILITY IMAP4rev1] ready\r\n", "NO credential refused", "recusou o login"},
	} {
		client, server := net.Pipe()
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			defer server.Close()
			fmt.Fprint(server, tc.greeting)
			if tc.answer == "" {
				return
			}
			line, err := bufio.NewReader(server).ReadString('\n')
			if err == nil {
				tag, _, _ := strings.Cut(line, " ")
				fmt.Fprintf(server, "%s %s\r\n", tag, tc.answer)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := scanConnection(ctx, client, triage.Config{Login: "test@example.org", Secret: "synthetic"}, nil, 0,
			func(string, triage.Cursor, []triage.Message, int) error {
				t.Error("unauthenticated IMAP response reached the store")
				return nil
			})
		cancel()
		<-serverDone
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "credential refused") {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestDecodePartialMIMEAndUTF8Limit(t *testing.T) {
	for _, tc := range []struct {
		source, encoding, charset, want string
		size                            uint32
		limited                         bool
	}{
		{"T2zDqQ==", "base64", "utf-8", "Olé", 8, false},
		{"T2zD\nqQ=", "base64", "utf-8", "Ol�", 20, true},
		{"Teste=20parcial=E", "quoted-printable", "utf-8", "Teste parcial", 30, true},
		{"Caf=E9", "quoted-printable", "iso-8859-1", "Café", 6, false},
		{"?%%***", "base64", "utf-8", "", 6, true},
		{"texto", "x-invented", "utf-8", "", 5, true},
		{strings.Repeat("a", bodyLimit-1) + "é", "8bit", "utf-8", strings.Repeat("a", bodyLimit-1), bodyLimit + 1, true},
	} {
		part := &imap.BodyStructureSinglePart{Type: "text", Subtype: "plain", Encoding: tc.encoding, Size: tc.size, Params: map[string]string{"charset": tc.charset}}
		got, limited := decodeText([]byte(tc.source), part)
		if got != tc.want || limited != tc.limited {
			t.Errorf("decode %s/%s = %.50q %v, want %.50q %v", tc.encoding, tc.charset, got, limited, tc.want, tc.limited)
		}
	}
}
