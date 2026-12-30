// Package gateway accepts traffic from the internet and passes it on to apps.
// It works from the last known view, so apps stay reachable without the
// control plane.
package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/system"
)

type Config struct {
	ID  int
	Dir string // copies of the certificates
	// Garden identifies the garden when a gateway tests a domain.
	Garden string
	// Certs calls the control plane, which shares the certificates.
	Certs func(ctx context.Context, q garden.CertRequest) (garden.CertResponse, error)
	// API returns the servers that answer the garden's own domain, and TLS how
	// to talk to them.
	API func() []netip.AddrPort
	TLS *tls.Config
	// Authority issues the certificates. It is Let's Encrypt if empty.
	Authority Authority
	// Sockets stay open while the agent restarts.
	Sockets *system.Sockets
}

// Authority is an ACME server.
type Authority struct {
	URL   string
	Roots *x509.CertPool // to trust, or nil for the usual ones
	// ShortLived is for tests with certificates that only live for minutes. It
	// looks for renewals more often, and ignores when the authority suggests
	// them, because test servers assume longer lives.
	ShortLived bool
}

type Manager struct {
	cfg   Config
	table *table
	certs *certs

	mu      sync.Mutex
	view    garden.View
	wanted  bool
	known   bool // view comes from the control plane, not from the disk
	problem string
	running bool
}

func New(cfg Config) *Manager {
	m := &Manager{cfg: cfg, table: newTable(cfg.API, cfg.TLS)}
	m.certs = newCerts(cfg)
	return m
}

// Set takes over a new view. current is false for one from the disk.
func (m *Manager) Set(v garden.View, current bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.view, m.known = v, current
	m.wanted = slices.Contains(v.Gateways, m.cfg.ID)
	m.table.set(v)
}

// Report describes the gateway, or is nil if this server is none.
func (m *Manager) Report() *garden.GatewayState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.wanted || !m.running && m.problem == "" {
		return nil
	}
	return &garden.GatewayState{Problem: m.problem, Domains: m.certs.report()}
}

// Run works until the context ends and requests in progress are done.
func (m *Manager) Run(ctx context.Context) {
	var stop func()
	released := false
	for {
		m.mu.Lock()
		wanted, known, view := m.wanted, m.known, m.view
		m.mu.Unlock()
		if wanted && stop == nil {
			m.certs.step(ctx, view) // so that connections can wait for certificates
			var err error
			if stop, err = m.listen(); err != nil {
				stop = nil
				log.Printf("gateway: %v", err)
			} else {
				log.Print("gateway: accepts connections on ports 80 and 443")
			}
			m.mu.Lock()
			m.problem, m.running = "", err == nil
			if err != nil {
				m.problem = err.Error()
			}
			m.mu.Unlock()
		}
		if !wanted && stop != nil {
			m.mu.Lock()
			m.running = false
			m.mu.Unlock()
			m.release()
			stop()
			stop = nil
			log.Print("gateway: stopped")
		}
		switch {
		case stop != nil:
			m.certs.step(ctx, view)
		case !wanted && known:
			m.certs.forget()
			if !released { // it may have been a gateway before the restart
				m.release()
				released = true
			}
			// Private keys must not stay on a server that does not need them.
			if err := os.RemoveAll(m.cfg.Dir); err != nil {
				log.Printf("gateway: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			if stop != nil {
				stop()
			}
			return
		case <-time.After(time.Second):
		}
	}
}

const (
	socketPlain  = "http"
	socketSecure = "https"
)

// release closes the ports for good, also for the time after a restart.
func (m *Manager) release() {
	m.cfg.Sockets.Forget(socketPlain)
	m.cfg.Sockets.Forget(socketSecure)
}

// listen opens the ports. The returned function closes them, and waits a
// moment for requests in progress.
func (m *Manager) listen() (func(), error) {
	plain, err := m.cfg.Sockets.Listen(socketPlain, ":80")
	if err != nil {
		return nil, portError(err)
	}
	secure, err := m.cfg.Sockets.Listen(socketSecure, ":443")
	if err != nil {
		_ = plain.Close()
		return nil, portError(err)
	}
	quiet := log.New(io.Discard, "", 0) // strangers cause many errors
	a := &http.Server{
		Handler: http.HandlerFunc(m.redirect), ErrorLog: quiet, MaxHeaderBytes: 32 << 10,
		ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second,
	}
	// Uploads and downloads may take long, so only the headers have a limit.
	b := &http.Server{
		Handler: m.table, ErrorLog: quiet, MaxHeaderBytes: 64 << 10,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: m.certs.get},
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	go func() { _ = a.Serve(plain) }()
	go func() { _ = b.ServeTLS(secure, "", "") }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second) // new ones wait for so long
		defer cancel()
		_ = a.Close()
		if b.Shutdown(ctx) != nil {
			_ = b.Close()
		}
	}, nil
}

func portError(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Addr != nil {
		return errors.New("port " + op.Addr.String()[strings.LastIndex(op.Addr.String(), ":")+1:] + " cannot be used: " + op.Err.Error())
	}
	return err
}

const probePath = "/.well-known/homegrown"

// redirect answers on port 80: tests of domains, and otherwise the way to
// HTTPS.
func (m *Manager) redirect(w http.ResponseWriter, r *http.Request) {
	host := hostOf(r)
	if r.URL.Path == probePath {
		_, _ = io.WriteString(w, m.cfg.Garden)
		return
	}
	if !m.table.has(host) {
		notFound(w)
		return
	}
	if m.certs.challenge(w, r) {
		return
	}
	http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
}

func hostOf(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func notFound(w http.ResponseWriter) {
	http.Error(w, "There is no app at this address.", http.StatusNotFound)
}
