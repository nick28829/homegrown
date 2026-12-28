package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/mholt/acmez/v3/acme"
	"go.uber.org/zap"

	"homegrown.tech/internal/garden"
)

const (
	// lookEvery is how often a gateway looks whether a certificate exists by
	// now or whether the DNS record is right.
	lookEvery = 10 * time.Second
	// headStart is what a gateway leaves to each one before it, so that they do
	// not use up the authority's limits together.
	headStart   = 40 * time.Second
	issueLimit  = 2 * time.Minute
	maxIssuing  = 4 // at the same time
	probeLimit  = 5 * time.Second
	loadLimit   = 3 * time.Second // for connections that come while a gateway starts
	renewalText = "the certificate could not be renewed yet: "
)

// issueAgain is how long to wait after failed attempts. Let's Encrypt allows
// five of them per hour.
var issueAgain = []time.Duration{5 * time.Minute, 30 * time.Minute, time.Hour}

// certs gets certificates for all domains and renews them.
type certs struct {
	id     int
	garden string
	config *certmagic.Config
	cache  *certmagic.Cache
	issuer *certmagic.ACMEIssuer
	slots  chan struct{}

	mu      sync.Mutex
	domains map[string]*domain
}

type domain struct {
	ready    bool
	message  string
	busy     bool
	next     time.Time // when to look again
	issueAt  time.Time // when to request a certificate at the earliest
	failures int
	// cancel ends the current request after its first failure.
	cancel context.CancelFunc
	err    error
}

func newCerts(cfg Config) *certs {
	c := &certs{id: cfg.ID, garden: cfg.Garden, domains: map[string]*domain{}, slots: make(chan struct{}, maxIssuing)}
	look := time.Minute
	if cfg.Authority.ShortLived {
		look = 10 * time.Second
	}
	c.cache = certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert:   func(certmagic.Certificate) (*certmagic.Config, error) { return c.config, nil },
		RenewCheckInterval: look,
		Logger:             zap.NewNop(),
	})
	c.config = certmagic.New(c.cache, certmagic.Config{Storage: newStorage(cfg), OnEvent: c.event, DisableARI: cfg.Authority.ShortLived, Logger: zap.NewNop()})
	url := cfg.Authority.URL
	if url == "" {
		url = certmagic.LetsEncryptProductionCA
	}
	c.issuer = certmagic.NewACMEIssuer(c.config, certmagic.ACMEIssuer{
		CA: url, TestCA: url, TrustedRoots: cfg.Authority.Roots,
		Agreed:                  true, // whoever adds a gateway is told
		DisableTLSALPNChallenge: true,
		Logger:                  zap.NewNop(),
	})
	c.config.Issuers = []certmagic.Issuer{c.issuer}
	return c
}

// event learns about failures, which the library otherwise only logs.
func (c *certs) event(_ context.Context, name string, data map[string]any) error {
	if name != "cert_failed" && name != "cert_obtained" {
		return nil
	}
	id, _ := data["identifier"].(string)
	err, _ := data["error"].(error)
	renewal, _ := data["renewal"].(bool)
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.domains[id]
	switch {
	case d == nil:
	case name == "cert_obtained":
		log.Printf("gateway: got a certificate for %s", id)
		if renewal {
			d.message = ""
		}
	case renewal:
		d.message = renewalText + reason(err)
		log.Printf("gateway: %s: %s", id, d.message)
	case d.cancel != nil:
		d.err = err
		d.cancel() // retry according to issueAgain
	}
	return nil
}

// reason shortens an error to what helps people.
func reason(err error) string {
	var p acme.Problem
	if errors.As(err, &p) {
		if len(p.Subproblems) > 0 {
			return p.Subproblems[0].Detail
		}
		return p.Detail
	}
	if err == nil {
		return "unknown reason"
	}
	return err.Error()
}

func (c *certs) get(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
	name := strings.TrimSuffix(strings.ToLower(h.ServerName), ".")
	for end := time.Now().Add(loadLimit); ; time.Sleep(50 * time.Millisecond) {
		c.mu.Lock()
		d := c.domains[name]
		ready, loading := d != nil && d.ready, d != nil && d.busy && d.next.IsZero()
		c.mu.Unlock()
		if ready {
			return c.config.GetCertificate(h)
		}
		if !loading || time.Now().After(end) {
			return nil, errors.New("no certificate")
		}
	}
}

func (c *certs) challenge(w http.ResponseWriter, r *http.Request) bool {
	return c.issuer.HandleHTTPChallenge(w, r)
}

func (c *certs) report() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := map[string]string{}
	for name, d := range c.domains {
		all[name] = d.message
		if d.ready && !strings.HasPrefix(d.message, renewalText) {
			all[name] = ""
		}
	}
	return all
}

// forget stops working on all domains.
func (c *certs) forget() { c.step(context.Background(), garden.View{}) }

// step starts whatever is due. It does not wait for it.
func (c *certs) step(ctx context.Context, v garden.View) {
	var names []string
	if v.Settings.Domain != "" {
		names = append(names, v.Settings.Domain)
	}
	for _, r := range v.Routes {
		names = append(names, r.Domain)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, d := range c.domains {
		if !slices.Contains(names, name) {
			if d.cancel != nil {
				d.cancel()
			}
			c.cache.RemoveManaged([]certmagic.SubjectIssuer{{Subject: name}})
			delete(c.domains, name)
		}
	}
	now := time.Now()
	for _, name := range names {
		d := c.domains[name]
		if d == nil {
			d = &domain{message: "getting a certificate"}
			c.domains[name] = d
		}
		if d.ready || d.busy || now.Before(d.next) {
			continue
		}
		select {
		case c.slots <- struct{}{}:
		default:
			return
		}
		d.busy = true
		go func() {
			c.obtain(ctx, v, name, d)
			<-c.slots
		}()
	}
}

// obtain takes the certificate from the other gateways, or requests one.
func (c *certs) obtain(ctx context.Context, v garden.View, name string, d *domain) {
	ctx, cancel := context.WithTimeout(ctx, issueLimit)
	defer cancel()
	message := ""
	_, err := c.config.CacheManagedCertificate(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		message, err = c.request(ctx, v, name, d)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	d.busy, d.cancel = false, nil
	d.next = time.Now().Add(lookEvery)
	switch {
	case c.domains[name] != d:
		c.cache.RemoveManaged([]certmagic.SubjectIssuer{{Subject: name}})
		return
	case message == "" && err == nil:
		d.ready, d.message = true, ""
		return
	case err != nil:
		message = "no certificate yet: " + reason(err)
	}
	if d.message != message {
		log.Printf("gateway: %s: %s", name, message)
	}
	d.message = message
}

// request asks the authority for a certificate. The first result says what to
// wait for.
func (c *certs) request(ctx context.Context, v garden.View, name string, d *domain) (string, error) {
	if text := c.reachable(ctx, v, name); text != "" {
		c.mu.Lock()
		d.failures, d.issueAt = 0, time.Time{} // it is worth a new attempt
		c.mu.Unlock()
		return text, nil
	}
	c.mu.Lock()
	if d.issueAt.IsZero() {
		rank := max(slices.Index(v.Gateways, c.id), 0)
		d.issueAt = time.Now().Add(time.Duration(rank) * headStart)
	}
	if time.Now().Before(d.issueAt) {
		defer c.mu.Unlock()
		return d.message, nil
	}
	ctx, d.cancel = context.WithCancel(ctx)
	defer d.cancel()
	d.err = nil
	c.mu.Unlock()

	err := c.config.ObtainCertAsync(ctx, name)
	if err == nil {
		_, err = c.config.CacheManagedCertificate(ctx, name)
	}
	if err == nil {
		return "", nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d.err != nil {
		err = d.err
	}
	wait := issueAgain[min(d.failures, len(issueAgain)-1)]
	d.failures++
	d.issueAt = time.Now().Add(wait)
	return "", fmt.Errorf("%s (next attempt in %d minutes)", reason(err), int(wait.Minutes()))
}

// reachable returns why the authority could not reach a gateway under this
// domain, as far as that is certain.
func (c *certs) reachable(ctx context.Context, v garden.View, name string) string {
	ctx, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	var public []netip.Addr
	hidden := false // behind a router, so its address is not known
	for _, id := range v.Gateways {
		n, _ := v.Node(id)
		public = append(public, n.Public...)
		hidden = hidden || len(n.Public) == 0
	}
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	var missing *net.DNSError
	if errors.As(err, &missing) && missing.IsNotFound || err == nil && len(found) == 0 {
		return "waiting for a DNS record for " + name + goal(public)
	}
	if err != nil {
		return fmt.Sprintf("the DNS lookup of %s fails: %v", name, err)
	}
	if hidden || slices.ContainsFunc(found, func(a netip.Addr) bool { return slices.Contains(public, a.Unmap()) }) {
		return ""
	}
	// The record may lead here through something else, such as a proxy.
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+name+probePath, nil)
	if err != nil {
		return err.Error()
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := client.Do(r); err == nil {
		defer func() { _ = resp.Body.Close() }()
		if b, _ := io.ReadAll(io.LimitReader(resp.Body, 100)); string(b) == c.garden {
			return ""
		}
	}
	return fmt.Sprintf("the DNS record of %s leads to %v, which is not a gateway%s", name, found[0].Unmap(), goal(public))
}

func goal(public []netip.Addr) string {
	if len(public) == 0 {
		return ""
	}
	var all []string
	for _, a := range public {
		all = append(all, a.String())
	}
	return ". It must lead to " + strings.Join(all, " and ")
}
