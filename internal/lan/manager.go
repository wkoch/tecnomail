// Package lan serves the authenticated dashboard on one private IP with TLS.
// Its separate listener leaves the loopback setup and login available.
package lan

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"tecnomail/internal/triage"
	"tecnomail/internal/vault"
)

const port = "8443"

type Info struct {
	Enabled, Running              bool
	IP, URL, Fingerprint, Message string
	Choices                       []string
}

type Manager struct {
	store            *vault.Store
	handler          func(string) http.Handler
	addresses        func() []string
	listen           func(string, string) (net.Listener, error)
	mu               sync.Mutex
	server           *http.Server
	address, message string
}

func New(store *vault.Store, handler func(string) http.Handler) *Manager {
	return &Manager{store: store, handler: handler, addresses: localAddresses, listen: net.Listen}
}

func (m *Manager) Info(cfg triage.LocalNetwork) Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := Info{Enabled: cfg.Enabled, IP: cfg.IP, Fingerprint: fingerprint(cfg.Certificate), Running: m.server != nil,
		Choices: m.addresses(), Message: m.message}
	if m.server != nil {
		info.URL = "https://" + m.address
	}
	return info
}

func (m *Manager) StartSaved() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server != nil {
		return
	}
	state, err := m.store.Snapshot()
	if err != nil || !state.Network.Enabled {
		return
	}
	server, listener, address, err := m.prepare(state.Network)
	if err != nil {
		m.message = err.Error()
		return
	}
	m.start(server, listener, address)
}

func (m *Manager) Apply(enabled bool, address string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, err := m.store.Snapshot()
	if err != nil {
		return err
	}
	cfg := state.Network
	var server *http.Server
	var listener net.Listener
	var host string
	if enabled {
		addressIP := net.ParseIP(address)
		if addressIP == nil || addressIP.To4() == nil || !addressIP.IsPrivate() ||
			!slices.Contains(m.addresses(), addressIP.String()) {
			return errors.New("Selecione um endereço IPv4 privado desta máquina.")
		}
		cfg.IP = addressIP.String()
		if m.address == net.JoinHostPort(cfg.IP, port) && m.server != nil {
			return nil
		}
		if !validAuthority(cfg.Certificate, time.Now()) || len(cfg.Key) == 0 {
			cfg.Certificate, cfg.Key, err = createAuthority(time.Now())
			if err != nil {
				return errors.New("Não foi possível gerar o certificado da rede local.")
			}
		}
		server, listener, host, err = m.prepare(cfg)
		if err != nil {
			return err
		}
	}
	cfg.Enabled = enabled
	if err := m.store.Update(func(current *triage.State) error {
		current.Network = cfg
		return nil
	}); err != nil {
		if listener != nil {
			listener.Close()
		}
		return errors.New("Não foi possível salvar a configuração de rede.")
	}
	m.closeLocked()
	m.message = ""
	if enabled {
		m.start(server, listener, host)
	}
	return nil
}

func (m *Manager) prepare(cfg triage.LocalNetwork) (*http.Server, net.Listener, string, error) {
	if !slices.Contains(m.addresses(), cfg.IP) {
		return nil, nil, "", errors.New("O endereço salvo não está nesta máquina. Selecione o endereço atual.")
	}
	certificate, err := issue(cfg.Certificate, cfg.Key, net.ParseIP(cfg.IP), time.Now())
	if err != nil {
		return nil, nil, "", errors.New("Não foi possível usar o certificado da rede local.")
	}
	address := net.JoinHostPort(cfg.IP, port)
	listener, err := m.listen("tcp4", address)
	if err != nil {
		return nil, nil, "", errors.New("Não foi possível abrir a porta HTTPS 8443 neste endereço.")
	}
	service := newHTTPServer(m.handler(address), certificate)
	return service, listener, address, nil
}

func (m *Manager) start(server *http.Server, listener net.Listener, address string) {
	m.server, m.address, m.message = server, address, ""
	go func() {
		err := server.ServeTLS(listener, "", "")
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.server == server {
			m.server, m.address = nil, ""
			if !errors.Is(err, http.ErrServerClosed) {
				m.message = "O acesso pela rede foi interrompido."
			}
		}
	}()
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closeLocked()
}

func (m *Manager) closeLocked() {
	if m.server != nil {
		server := m.server
		m.server, m.address = nil, ""
		_ = server.Close()
	}
}

func localAddresses() []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ips []string
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addresses {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.To4() != nil && ip.IsPrivate() {
				ips = append(ips, ip.String())
			}
		}
	}
	slices.Sort(ips)
	return slices.Compact(ips)
}

func newHTTPServer(handler http.Handler, certificate tls.Certificate) *http.Server {
	return &http.Server{Handler: handler, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}},
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 32 << 10}
}
