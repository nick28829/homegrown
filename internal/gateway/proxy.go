package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"homegrown.tech/internal/garden"
)

const (
	dialTimeout = 2 * time.Second
	// restFor is how long a container is avoided that did not answer.
	restFor     = 5 * time.Second
	maxAttempts = 3
)

// backend is one container, or one server for the garden's own domain.
type backend struct {
	transport *http.Transport
	active    atomic.Int64 // requests in progress
	restUntil atomic.Int64 // Unix time in nanoseconds
}

type table struct {
	api   func() []netip.AddrPort
	tls   *tls.Config
	proxy *httputil.ReverseProxy

	mu       sync.RWMutex
	domain   string                      // of the garden itself
	routes   map[string][]netip.AddrPort // ready containers for each domain
	backends map[string]*backend         // by scheme and address
}

func newTable(api func() []netip.AddrPort, t *tls.Config) *table {
	b := &table{api: api, tls: t, backends: map[string]*backend{}}
	b.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "app" // choose decides
			r.Out.Host = r.In.Host
			r.SetXForwarded()
		},
		Transport:    b,
		ErrorHandler: b.failed,
		ErrorLog:     log.New(io.Discard, "", 0),
	}
	return b
}

func (t *table) set(v garden.View) {
	ready := map[string][]netip.AddrPort{}
	for _, e := range v.Endpoints {
		if e.Ready && e.Port > 0 {
			k := e.Project + "/" + e.App
			ready[k] = append(ready[k], netip.AddrPortFrom(e.Address, uint16(e.Port))) //nolint:gosec // checked on deploy
		}
	}
	routes := map[string][]netip.AddrPort{}
	used := map[string]bool{}
	for _, r := range v.Routes {
		list := ready[r.Project+"/"+r.App]
		routes[r.Domain] = list
		for _, a := range list {
			used["http://"+a.String()] = true
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.domain, t.routes = v.Settings.Domain, routes
	for k, b := range t.backends {
		if !used[k] && k[:5] != "https" {
			b.transport.CloseIdleConnections()
			delete(t.backends, k)
		}
	}
}

// has reports whether a domain belongs to this garden.
func (t *table) has(host string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, ok := t.routes[host]
	return ok || host != "" && host == t.domain
}

type targetKey struct{}

// target is where a request goes.
type target struct {
	scheme string
	list   []netip.AddrPort
	used   *backend
}

func (t *table) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := hostOf(r)
	t.mu.RLock()
	list, ok := t.routes[host]
	own := host != "" && host == t.domain
	t.mu.RUnlock()
	to := &target{scheme: "http", list: list}
	switch {
	case own:
		// Only the API for people. The one for servers has another path, and
		// this gateway does not show its certificate either.
		m := http.NewServeMux() // also resolves paths like /api/../
		m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "This is a Homegrown garden. Sign in with: homegrown login "+host, http.StatusNotFound)
		})
		m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
			t.pass(w, r, &target{scheme: "https", list: t.api()})
		})
		m.ServeHTTP(w, r)
	case !ok:
		notFound(w)
	default:
		t.pass(w, r, to)
	}
}

func (t *table) pass(w http.ResponseWriter, r *http.Request, to *target) {
	defer func() {
		if to.used != nil {
			to.used.active.Add(-1)
		}
	}()
	t.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), targetKey{}, to)))
}

var errNoContainer = errors.New("no container is ready")

func (t *table) failed(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // the client has gone
	}
	code := http.StatusBadGateway
	if errors.Is(err, errNoContainer) {
		code = http.StatusServiceUnavailable
		w.Header().Set("Retry-After", "5")
	}
	http.Error(w, "The app does not answer at the moment.", code)
}

func (t *table) backend(scheme string, a netip.AddrPort) *backend {
	key := scheme + "://" + a.String()
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.backends[key]
	if b == nil {
		b = &backend{transport: &http.Transport{
			DialContext: dialer().DialContext, TLSClientConfig: t.tls, TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConnsPerHost: 64, IdleConnTimeout: 30 * time.Second,
			DisableCompression: true, // pass on what the app sends
		}}
		t.backends[key] = b
	}
	return b
}

// dialer notices within about 15 s when a server disappears while it owes an
// answer.
func dialer() *net.Dialer {
	return &net.Dialer{
		Timeout:         dialTimeout,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 5 * time.Second, Interval: 3 * time.Second, Count: 3},
		Control:         giveUp,
	}
}

type choice struct {
	address netip.AddrPort
	*backend
}

// choose sorts the containers: first those that answered, then those with the
// fewest requests.
func (t *table) choose(to *target) []choice {
	var all []choice
	for _, a := range to.list {
		all = append(all, choice{a, t.backend(to.scheme, a)})
	}
	rand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	now := time.Now().UnixNano()
	rest := func(c choice) int64 {
		if c.restUntil.Load() > now {
			return 1
		}
		return 0
	}
	type rank struct{ rest, active int64 }
	ranks := map[*backend]rank{} // must not change while sorting
	for _, c := range all {
		ranks[c.backend] = rank{rest(c), c.active.Load()}
	}
	slices.SortStableFunc(all, func(a, b choice) int {
		x, y := ranks[a.backend], ranks[b.backend]
		if x.rest != y.rest {
			return int(x.rest - y.rest)
		}
		return int(x.active - y.active)
	})
	return all[:min(len(all), maxAttempts)]
}

// RoundTrip sends a request to a container. If that one cannot be reached, it
// tries another one.
func (t *table) RoundTrip(r *http.Request) (*http.Response, error) {
	to := r.Context().Value(targetKey{}).(*target)
	err := errNoContainer
	for _, c := range t.choose(to) {
		out := r.Clone(r.Context())
		out.URL.Scheme, out.URL.Host = to.scheme, net.JoinHostPort(c.address.Addr().String(), strconv.Itoa(int(c.address.Port())))
		if r.Body != nil && r.Body != http.NoBody {
			out.Body = keepOpen{r.Body}
		}
		c.active.Add(1)
		to.used = c.backend
		var resp *http.Response
		if resp, err = c.transport.RoundTrip(out); err == nil {
			return resp, nil
		}
		if r.Context().Err() != nil {
			return nil, err
		}
		c.restUntil.Store(time.Now().Add(restFor).UnixNano())
		if !again(r, err) {
			return nil, err
		}
		c.active.Add(-1)
		to.used = nil
	}
	return nil, err
}

// again reports whether another container may get the request, because this one
// has not received it or because it does not change anything.
func again(r *http.Request, err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	return safe && (r.Body == nil || r.Body == http.NoBody)
}

// keepOpen lets a body be sent to another container after a failed attempt,
// which would otherwise close it. The server closes it in the end.
type keepOpen struct{ io.Reader }

func (keepOpen) Close() error { return nil }
