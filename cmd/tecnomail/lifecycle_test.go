package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tecnomail/internal/vault"
)

type oneConnection struct {
	net.Conn
	finished <-chan struct{}
}

func (l *oneConnection) Accept() (net.Conn, error) {
	if l.Conn != nil {
		c := l.Conn
		l.Conn = nil
		return c, nil
	}
	<-l.finished
	return nil, http.ErrServerClosed
}

func (l *oneConnection) Close() error   { return nil }
func (l *oneConnection) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8090} }

func TestApplicationServesSetupAndDemo(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		path, text string
	}{
		{"demo", []string{"-demo"}, "/", "/"},
		{"fresh vault", []string{"-data-dir", filepath.Join(t.TempDir(), "vault")}, "/login", "Configurar o painel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			finished := make(chan struct{})
			defer close(finished)
			done := make(chan error, 1)
			go func() {
				done <- runWithListener(tc.args, func(network, addr string) (net.Listener, error) {
					if network != "tcp" || addr != "127.0.0.1:8090" {
						return nil, fmt.Errorf("unexpected listener %s: %s", network, addr)
					}
					return &oneConnection{Conn: server, finished: finished}, nil
				})
			}()
			_ = client.SetDeadline(time.Now().Add(3 * time.Second))
			_, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: 127.0.0.1:8090\r\nConnection: close\r\n\r\n", tc.path)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(client), nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "demo" {
				if resp.StatusCode != 303 || resp.Header.Get("Location") != tc.text || len(resp.Cookies()) != 1 {
					t.Fatalf("demo did not establish a session: %d, %v", resp.StatusCode, resp.Header)
				}
			} else if resp.StatusCode != 200 || !strings.Contains(string(body), tc.text) {
				t.Fatal("application did not serve the fresh setup page")
			}
			// Stop Accept once the request and response have actually completed.
			finished <- struct{}{}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("application did not shut down")
			}
		})
	}
}

func TestStartupAndResetFailuresDoNotRunTheServer(t *testing.T) {
	dir := t.TempDir()
	bindError := errors.New("test bind failure")
	listens := 0
	listen := func(string, string) (net.Listener, error) { listens++; return nil, bindError }
	for _, args := range [][]string{
		{"-bad-flag"}, {"unexpected"}, {"-listen", "127.0.0.1:0"}, {"reset", "-bad-flag"},
		{"reset", "-data-dir", dir}, {"reset", "-confirmar", "unexpected"},
	} {
		if err := runWithListener(args, listen); err == nil {
			t.Errorf("unexpected success for %v", args)
		}
	}
	if err := run([]string{"-h"}); err != nil {
		t.Fatal(err)
	}
	if err := runWithListener([]string{"-demo"}, listen); !errors.Is(err, bindError) || listens != 1 {
		t.Fatalf("expected one bind failure, got %v with %d binds", err, listens)
	}
	store, err := vault.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Setup("test password for reset"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runWithListener([]string{"reset", "-data-dir", dir, "-confirmar"}, listen); err != nil {
		t.Fatal(err)
	}
	store, err = vault.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if present, err := store.Initialized(); err != nil || present {
		t.Fatalf("vault was not reset: %v %v", present, err)
	}
}
