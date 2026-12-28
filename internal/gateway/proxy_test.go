package gateway

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"homegrown.tech/internal/garden"
)

func address(s *httptest.Server) netip.AddrPort {
	return netip.MustParseAddrPort(s.Listener.Addr().String())
}

func endpoint(a netip.AddrPort) garden.Endpoint {
	return garden.Endpoint{Project: "shop", App: "web", Address: a.Addr(), Port: int(a.Port()), Ready: true}
}

// closed is an address where nothing listens.
func closed(t *testing.T) netip.AddrPort {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return netip.MustParseAddrPort(l.Addr().String())
}

func view(all ...garden.Endpoint) garden.View {
	v := garden.View{Endpoints: all, Routes: []garden.Route{{Domain: "shop.example.com", Project: "shop", App: "web"}}}
	v.Settings.Domain = "garden.example.com"
	return v
}

func TestProxy(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s %s %s body=%s for=%s proto=%s", r.Method, r.Host, r.URL.RequestURI(), b, r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Forwarded-Proto"))
	}))
	defer app.Close()
	control := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "control %s certificates=%d", r.URL.Path, len(r.TLS.PeerCertificates))
	}))
	defer control.Close()
	table := newTable(func() []netip.AddrPort { return []netip.AddrPort{closed(t), address(control)} }, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // a test
	front := httptest.NewTLSServer(table)
	defer front.Close()
	do := func(method, host, path, body string) (int, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, front.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = host
		r.Header.Set("X-Forwarded-For", "6.6.6.6")
		resp, err := front.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	table.set(view(endpoint(address(app))))
	if code, text := do("GET", "Shop.example.com:443", "/a%2Fb?q=1", ""); code != 200 || !strings.Contains(text, "/a%2Fb?q=1") || !strings.HasSuffix(text, "for=127.0.0.1 proto=https") {
		t.Errorf("%d %s", code, text)
	}
	if code, _ := do("GET", "other.example.com", "/", ""); code != 404 {
		t.Errorf("an unknown domain: %d", code)
	}

	// Requests with content reach the working container, whatever comes first.
	table.set(view(endpoint(closed(t)), endpoint(closed(t)), endpoint(address(app))))
	for range 20 {
		if code, text := do("POST", "shop.example.com", "/", "content"); code != 200 || !strings.Contains(text, "body=content") {
			t.Fatalf("with dead containers: %d %s", code, text)
		}
	}
	table.set(view(endpoint(closed(t))))
	if code, _ := do("GET", "shop.example.com", "/", ""); code != 502 {
		t.Errorf("only dead containers: %d", code)
	}
	sick := endpoint(address(app))
	sick.Ready = false
	table.set(view(sick))
	if code, _ := do("GET", "shop.example.com", "/", ""); code != 503 {
		t.Errorf("no ready container: %d", code)
	}

	// The garden's own domain only leads to the API for people.
	if code, text := do("GET", "garden.example.com", "/api/v1/me", ""); code != 200 || text != "control /api/v1/me certificates=0" {
		t.Errorf("%d %s", code, text)
	}
	for _, path := range []string{"/v1/report", "/", "/api/../v1/report", "/api/%2e%2e/v1/report", "//api/v1/../../v1/status"} {
		if _, text := do("GET", "garden.example.com", path, ""); strings.HasPrefix(text, "control") && !strings.HasPrefix(text, "control /api/") {
			t.Errorf("%s reaches %s", path, text)
		}
	}
}

func TestUpgrade(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		_, _ = rw.WriteString("echo " + line)
		_ = rw.Flush()
	}))
	defer app.Close()
	table := newTable(nil, nil)
	table.set(view(endpoint(address(app))))
	front := httptest.NewServer(table)
	defer front.Close()
	c, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: shop.example.com\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("%v %v", resp, err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "hello\n")
	if line, _ := r.ReadString('\n'); line != "echo hello\n" {
		t.Errorf("got %q", line)
	}
}
