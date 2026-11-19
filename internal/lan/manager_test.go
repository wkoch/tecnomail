package lan

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

type testListener struct {
	incoming chan net.Conn
	closed   chan struct{}
	once     sync.Once
	addr     *net.TCPAddr
}

func (l *testListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.incoming:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *testListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *testListener) Addr() net.Addr { return l.addr }

func TestNetworkConfigurationStartsRestartsAndStopsTLS(t *testing.T) {
	store, err := vault.Demo(triage.NewState())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const ip = "192.168.9.8"
	address := net.JoinHostPort(ip, port)
	var listener *testListener
	manager := New(store, func(got string) http.Handler {
		if got != address {
			t.Fatalf("unexpected HTTPS host: %q", got)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil || r.Host != address {
				http.Error(w, "wrong peer", 400)
				return
			}
			w.WriteHeader(204)
		})
	})
	defer manager.Close()
	manager.addresses = func() []string { return []string{ip} }
	manager.listen = func(network, addr string) (net.Listener, error) {
		if network != "tcp4" || addr != address {
			return nil, fmt.Errorf("unsafe bind %q %q", network, addr)
		}
		listener = &testListener{incoming: make(chan net.Conn, 1), closed: make(chan struct{}), addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 8443}}
		return listener, nil
	}
	manager.StartSaved()
	if manager.Info(triage.LocalNetwork{}).Running {
		t.Fatal("LAN ran before being enabled")
	}
	for _, bad := range []string{"", "8.8.8.8", "192.168.9.15", "127.0.0.1"} {
		if manager.Apply(true, bad) == nil {
			t.Errorf("accepted unexpected IP %q", bad)
		}
	}
	if err := manager.Apply(true, ip); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	info := manager.Info(saved.Network)
	if !info.Enabled || !info.Running || info.URL != "https://"+address || info.Fingerprint == "" {
		t.Fatalf("wrong network status: %+v", info)
	}
	original := listener
	if err := manager.Apply(true, ip); err != nil || original != listener {
		t.Fatal("saving an active IP should reuse its listener")
	}

	raw, server := net.Pipe()
	defer raw.Close()
	defer server.Close()
	_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(saved.Network.Certificate) {
		t.Fatal("invalid saved authority")
	}
	listener.incoming <- server
	client := tls.Client(raw, &tls.Config{ServerName: ip, RootCAs: pool, MinVersion: tls.VersionTLS12})
	if _, err := fmt.Fprintf(client, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", address); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("wrong HTTPS response: %d", resp.StatusCode)
	}
	// net.Pipe has no write buffer for the TLS close notification.
	raw.Close()

	manager.Close()
	manager.StartSaved()
	if listener == original || !manager.Info(saved.Network).Running {
		t.Fatal("saved HTTPS configuration did not restart")
	}
	if err := manager.Apply(false, ""); err != nil {
		t.Fatal(err)
	}
	manager.StartSaved()
	stopped, err := store.Snapshot()
	if err != nil || stopped.Network.Enabled || manager.Info(stopped.Network).Running ||
		fingerprint(stopped.Network.Certificate) != info.Fingerprint {
		t.Fatal("disabling LAN did not preserve the authority while closing access")
	}
}

func TestLANUnavailableLeavesConfigurationIntact(t *testing.T) {
	state := triage.NewState()
	state.Network.Enabled = true
	state.Network.IP = "192.168.1.2"
	store, err := vault.Demo(state)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := New(store, func(string) http.Handler { return http.NotFoundHandler() })
	defer m.Close()
	m.addresses = func() []string { return nil }
	m.StartSaved()
	if got := m.Info(state.Network); got.Running || !strings.Contains(got.Message, "endereço salvo") {
		t.Fatalf("saved unavailable IP was not reported: %+v", got)
	}
	m.addresses = func() []string { return []string{state.Network.IP} }
	m.StartSaved()
	if got := m.Info(state.Network); got.Running || !strings.Contains(got.Message, "certificado") {
		t.Fatalf("invalid authority was not reported: %+v", got)
	}
	m.listen = func(string, string) (net.Listener, error) { return nil, errors.New("address already in use") }
	if err := m.Apply(true, state.Network.IP); err == nil || !strings.Contains(err.Error(), "porta HTTPS") {
		t.Fatalf("bind failure not reported: %v", err)
	}
	saved, err := store.Snapshot()
	if err != nil || len(saved.Network.Certificate) != 0 || m.Info(saved.Network).Running {
		t.Fatal("partially applied configuration survived a bind failure")
	}
}
