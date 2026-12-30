// Package agent runs on every server. It keeps the private network up, reports
// to the control plane and runs this server's part of it.
package agent

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"homegrown.tech/internal/control"
	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/gateway"
	"homegrown.tech/internal/network"
	"homegrown.tech/internal/pki"
	"homegrown.tech/internal/system"
	"homegrown.tech/internal/workload"
)

// Files in the agent's directory.
const (
	fileIdentity  = "identity.json"
	fileRoot      = "garden.pem"
	fileCert      = "server.pem"
	fileOldKey    = "server-key.pem"
	fileRecover   = "recover" // this server continues alone
	fileView      = "view.json"
	fileAddresses = "addresses.json"
	fileBootstrap = "bootstrap.json"
	fileVault     = "secrets.key"
	dirEtcd       = "etcd"
	dirContainers = "containers"
	dirCerts      = "certificates"
	dirVolumes    = "volumes"
)

const reportEvery = 3 * time.Second

// Identity is what makes this server a member of the garden.
type Identity struct {
	ID         int
	Name       string
	PrivateKey string // WireGuard
}

type Config struct {
	Dir     string
	Socket  string // for the administrator on this server
	Version string
	Host    Host
}

// Host is what the agent asks of the operating system. Tests replace it.
type Host struct {
	BootID         func() string
	RebootRequired func() bool
	Reboot         func() error
	Runtime        workload.Runtime
	Images         control.Images
	Authority      gateway.Authority
	Renew          func() bool // the certificate, even if it is not time yet
}

type Agent struct {
	cfg     Config
	id      Identity
	tls     *pki.Identity
	net     *network.Manager
	http    atomic.Pointer[client]
	renewed time.Time // last attempt
	work    *workload.Manager
	gate    *gateway.Manager

	mu       sync.Mutex
	view     garden.View // last answer of the control plane, also on disk
	control  *control.Server
	starting bool
	removed  bool // the garden no longer knows this server
	// current is set once the control plane has answered since the start.
	// Before that, view may be outdated.
	current bool
}

func (a *Agent) file(name string) string { return filepath.Join(a.cfg.Dir, name) }

// Run works until the context ends.
func Run(ctx context.Context, cfg Config) error {
	a := &Agent{cfg: cfg}
	if err := system.ReadJSON(a.file(fileIdentity), &a.id); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("this server is not part of a garden. Use homegrown init or homegrown join")
		}
		return err
	}
	if err := system.ReadJSON(a.file(fileView), &a.view); err != nil {
		return err
	}
	var err error
	if a.tls, err = loadIdentity(cfg.Dir); err != nil {
		return err
	}
	self, _ := a.view.Node(a.id.ID)
	a.net, err = network.Start(network.Config{
		ID: a.id.ID, Range: a.view.Settings.Range, PrivateKey: a.id.PrivateKey, StateFile: a.file(fileAddresses),
	}, self.Public, a.view.Peers())
	if err != nil {
		return err
	}
	a.http.Store(newClient(a.tls))
	closeAPI, err := a.listen()
	if err != nil {
		return err
	}
	defer closeAPI()
	a.work = workload.New(cfg.Host.Runtime, a.id.ID, a.file(dirContainers), workload.Delays{})
	a.work.Volumes = a.file(dirVolumes)
	a.work.Set(a.view)
	go a.work.Run(ctx)
	sockets := system.KeptSockets()
	a.gate = gateway.New(gateway.Config{
		Sockets: sockets,
		ID:      a.id.ID, Dir: a.file(dirCerts), Garden: pki.Fingerprint(a.tls.Root), Authority: cfg.Host.Authority,
		API: a.endpoints, TLS: a.tls.Stranger(),
		Certs: func(ctx context.Context, q garden.CertRequest) (r garden.CertResponse, err error) {
			err = a.http.Load().call(ctx, a.endpoints(), "POST", "/v1/certs", q, &r)
			return r, err
		},
	})
	a.gate.Set(a.view, false)
	gateDone := make(chan struct{})
	go func() { a.gate.Run(ctx); close(gateDone) }()
	defer func() { <-gateDone }() // requests in progress
	go a.dns(ctx, network.Address(a.view.Settings.Range, a.id.ID), sockets)
	for {
		a.runControl(ctx)
		a.renew(ctx)
		a.report(ctx)
		select {
		case <-ctx.Done():
			a.mu.Lock()
			c := a.control
			a.mu.Unlock()
			if c != nil {
				c.Close()
			}
			return nil
		case <-time.After(reportEvery):
		}
	}
}

func (a *Agent) dns(ctx context.Context, address netip.Addr, sockets *system.Sockets) {
	for ctx.Err() == nil {
		if err := a.work.ServeDNS(ctx, address, sockets); err != nil {
			log.Printf("DNS: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func loadIdentity(dir string) (*pki.Identity, error) {
	root, err := os.ReadFile(filepath.Join(dir, fileRoot))
	if err != nil {
		return nil, err
	}
	cert, err := os.ReadFile(filepath.Join(dir, fileCert))
	if err != nil {
		return nil, err
	}
	// The key was in its own file at first, but both must change together.
	old := filepath.Join(dir, fileOldKey)
	key, err := os.ReadFile(old)
	if errors.Is(err, fs.ErrNotExist) {
		return pki.ParseIdentity(root, cert, cert)
	}
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(cert, []byte("PRIVATE KEY")) {
		cert = append(cert, key...)
		if err := system.WriteFile(filepath.Join(dir, fileCert), cert); err != nil {
			return nil, err
		}
	}
	if err := os.Remove(old); err != nil {
		return nil, err
	}
	return pki.ParseIdentity(root, cert, cert)
}

// runControl starts or stops this server's part of the control plane.
func (a *Agent) runControl(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.control != nil && a.current && a.control.Outdated(a.view.Members) {
		log.Print("this server is a new part of the control plane, so it deletes its old data")
		a.control.Close()
		a.control = nil
		if err := os.RemoveAll(a.file(dirEtcd)); err != nil {
			log.Print(err)
		}
	}
	if a.control != nil && a.control.Stopped() {
		log.Print("etcd stopped")
		a.control.Close()
		a.control = nil
	}
	var boot *control.Bootstrap
	if err := system.ReadJSON(a.file(fileBootstrap), &boot); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("bootstrap: %v", err)
		return
	}
	member := slices.ContainsFunc(a.view.Members, func(m garden.Member) bool { return m.ID == a.id.ID })
	if boot == nil && (!member || a.removed) {
		if !a.current {
			return // never delete data because of an outdated list
		}
		if a.control != nil {
			a.control.Close()
			a.control = nil
		}
		// Old data would be wrong if this server becomes a member again.
		if err := os.RemoveAll(a.file(dirEtcd)); err != nil {
			log.Print(err)
		}
		return
	}
	if a.control != nil || a.starting {
		return
	}
	cfg := control.Config{
		ID: a.id.ID, Name: a.id.Name, Logs: a.logs, Dir: a.file(dirEtcd), Range: a.view.Settings.Range, Images: a.cfg.Host.Images,
		CertFile: a.file(fileCert), KeyFile: a.file(fileCert), RootFile: a.file(fileRoot),
		Addresses: func() []netip.Addr { return system.Addresses(network.Device) },
		VaultFile: a.file(fileVault),
		FetchKey: func(ctx context.Context) (key []byte, err error) {
			err = a.http.Load().call(ctx, a.others(), "GET", "/v1/key", nil, &key)
			return key, err
		},
	}
	if boot == nil {
		cfg.Members = a.view.Members
		_, err := os.Stat(a.file(fileRecover))
		cfg.Recover = err == nil
	}
	a.starting = true
	go func() {
		s, err := startControl(ctx, cfg, boot)
		a.mu.Lock()
		defer a.mu.Unlock()
		if err == nil && boot != nil {
			err = a.bootstrapped(s)
		}
		if err == nil && cfg.Recover {
			err = a.recovered(s)
		}
		a.starting = false
		if err != nil {
			log.Printf("control plane: %v", err)
			return
		}
		if ctx.Err() != nil {
			s.Close()
			return
		}
		a.control = s
	}()
}

func startControl(ctx context.Context, cfg control.Config, boot *control.Bootstrap) (*control.Server, error) {
	s, err := control.Start(cfg)
	if err != nil || boot == nil && !cfg.Recover {
		return s, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for !s.Started() {
		select {
		case <-ctx.Done():
			s.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if boot == nil {
		return s, nil
	}
	if err := s.Init(ctx, *boot); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// bootstrapped stores that the garden exists, so that a restart continues it.
func (a *Agent) bootstrapped(s *control.Server) error {
	a.view.Members = []garden.Member{s.Self()}
	err := system.WriteJSON(a.file(fileView), a.view)
	if err == nil {
		err = os.Remove(a.file(fileBootstrap)) // it contains the garden's key
	}
	if err != nil {
		s.Close()
	}
	return err
}

// recovered stores that this server is the only one of the control plane.
func (a *Agent) recovered(s *control.Server) error {
	a.view.Members = []garden.Member{s.Self()}
	err := system.WriteJSON(a.file(fileView), a.view)
	if err == nil {
		err = os.Remove(a.file(fileRecover))
	}
	if err != nil {
		s.Close()
		return err
	}
	log.Print("this server continues the control plane alone")
	return nil
}

// recover makes this server continue the garden without the other servers of
// the control plane. They must be lost for good.
func (a *Agent) recover(ctx context.Context) error {
	if a.serving() != nil {
		return control.Conflict("the control plane works. There is nothing to recover")
	}
	others := a.others()
	for _, to := range others {
		if a.http.Load().call(ctx, []netip.AddrPort{to}, "GET", "/v1/status", nil, nil) == nil {
			return control.Conflict("the control plane works on another server (" + to.Addr().String() + ")")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	self := slices.IndexFunc(a.view.Members, func(m garden.Member) bool { return m.ID == a.id.ID })
	switch {
	case a.removed || self < 0:
		return control.Conflict("this server has no copy of the control plane's data. Run this on a server that was part of it")
	case a.view.Members[self].Learner:
		return control.Conflict("this server may not have all data yet. Run this on another server of the control plane")
	case a.starting:
		return control.Conflict("the control plane is starting. Try again in a minute")
	}
	if err := system.WriteFile(a.file(fileRecover), nil); err != nil {
		return err
	}
	if a.control != nil {
		a.control.Close()
		a.control = nil
	}
	return nil
}

// renew replaces the server's certificate long before it ends.
func (a *Agent) renew(ctx context.Context) {
	if time.Since(a.renewed) < 10*time.Minute || time.Now().Before(a.tls.RenewAt()) && (a.cfg.Host.Renew == nil || !a.cfg.Host.Renew()) {
		return
	}
	a.renewed = time.Now()
	if err := a.newCertificate(ctx); err != nil {
		log.Printf("a new certificate for this server: %v", err)
		return
	}
	log.Printf("this server has a new certificate until %s", a.tls.Leaf().NotAfter.Format(time.DateOnly))
}

func (a *Agent) newCertificate(ctx context.Context) error {
	key, csr, err := pki.NewKey()
	if err != nil {
		return err
	}
	var cert []byte
	if err := a.http.Load().call(ctx, a.endpoints(), "POST", "/v1/renew", csr, &cert); err != nil {
		return err
	}
	next, err := pki.ParseIdentity(pki.CertPEM(a.tls.Root.Raw), cert, key)
	if err != nil {
		return err
	}
	// etcd reads this file again for each connection.
	if err := system.WriteFile(a.file(fileCert), slices.Concat(cert, key)); err != nil {
		return err
	}
	a.tls.Replace(next)
	// Connections with the old certificate are refused from now on.
	a.http.Swap(newClient(a.tls)).CloseIdleConnections()
	return nil
}

func (a *Agent) serving() *control.Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.control != nil && a.control.Serving() {
		return a.control
	}
	return nil
}

func (a *Agent) report(ctx context.Context) {
	a.mu.Lock()
	ready := a.control != nil && a.control.Ready()
	a.mu.Unlock()
	r := garden.Report{
		Version: a.cfg.Version, OS: system.OSRelease("PRETTY_NAME"), Kernel: system.Kernel(),
		BootID: a.cfg.Host.BootID(), RebootRequired: a.cfg.Host.RebootRequired(),
		SlowDisk: system.SlowDisk(a.cfg.Dir), ControlReady: ready, Paths: a.net.Status(),
		Arch: runtime.GOARCH, MemoryMB: system.MemoryMB(), DiskFreeMB: system.DiskFreeMB(a.cfg.Dir),
	}
	r.Replicas, r.Runtime = a.work.Report()
	r.Gateway = a.gate.Report()
	var v garden.View
	err := a.http.Load().call(ctx, a.endpoints(), "POST", "/v1/report", r, &v)
	if err != nil {
		var refused *apiError
		if errors.As(err, &refused) && refused.code == 403 {
			a.mu.Lock()
			if !a.removed {
				log.Print("this server was removed from the garden. Use homegrown reset to use it for something else")
			}
			a.removed, a.current = true, true
			left := garden.View{Settings: a.view.Settings}
			a.mu.Unlock()
			a.work.Set(left) // others run its containers
			a.gate.Set(garden.View{}, true)
			return
		}
		if ctx.Err() == nil {
			log.Printf("report: %v", err)
		}
		return
	}
	a.apply(v)
	if v.Reboot {
		log.Print("restarting for updates")
		if err := a.cfg.Host.Reboot(); err != nil {
			log.Print(err)
		}
	}
}

// apply takes over what the control plane says. It is stored, so that the
// server can work without the control plane after a restart.
func (a *Agent) apply(v garden.View) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removed = false
	v.Reboot = false
	if !equal(a.view, v) {
		if err := system.WriteJSON(a.file(fileView), v); err != nil {
			log.Printf("storing the garden: %v", err)
		}
	}
	a.view, a.current = v, true
	a.work.Set(v)
	a.work.KeepVolumes(v.Volumes)
	a.gate.Set(v, true)
	self, _ := v.Node(a.id.ID)
	if err := a.net.SetPeers(self.Public, v.Peers()); err != nil {
		log.Printf("network: %v", err)
	}
}

func (a *Agent) address(id int) netip.AddrPort {
	return netip.AddrPortFrom(network.Address(a.view.Settings.Range, id), garden.Port)
}

// endpoints lists the servers of the control plane, this one first.
func (a *Agent) endpoints() []netip.AddrPort {
	all := a.others()
	if a.serving() != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		all = append([]netip.AddrPort{a.address(a.id.ID)}, all...)
	}
	return all
}

// others lists the other servers of the control plane.
func (a *Agent) others() []netip.AddrPort {
	a.mu.Lock()
	defer a.mu.Unlock()
	var all []netip.AddrPort
	for _, m := range a.view.Members {
		if m.ID != a.id.ID && !m.Learner {
			all = append(all, a.address(m.ID))
		}
	}
	return all
}
