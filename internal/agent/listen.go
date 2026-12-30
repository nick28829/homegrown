package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"crypto/tls"

	"homegrown.tech/internal/control"
	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
)

// Local is what a server knows without the control plane.
type Local struct {
	ID    int
	Name  string
	View  garden.View
	Paths map[int]network.Status
}

// listen opens the API for other servers and the one for the administrator.
func (a *Agent) listen() (func(), error) {
	if err := os.Remove(a.cfg.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	local, err := net.Listen("unix", a.cfg.Socket)
	if err != nil {
		return nil, err
	}
	// Only root may use it. Its directory protects it until here.
	if err := os.Chmod(a.cfg.Socket, 0o600); err != nil {
		return nil, err
	}
	public, err := net.Listen("tcp", fmt.Sprintf(":%d", garden.Port))
	if err != nil {
		return nil, err
	}
	own := &queue{conns: make(chan net.Conn), done: make(chan struct{}), addr: public.Addr()}
	go a.accept(public, own)
	api := &http.Server{
		Handler:           a.handler(false),
		TLSConfig:         a.tls.Server(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(io.Discard, "", 0), // strangers cause many errors
	}
	admin := &http.Server{Handler: a.handler(true), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = api.Serve(tls.NewListener(own, api.TLSConfig)) }()
	go func() { _ = admin.Serve(local) }()
	return func() { _ = public.Close(); _ = api.Close(); _ = admin.Close() }, nil
}

// queue is a listener for connections that this server answers itself.
type queue struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	addr  net.Addr
}

func (q *queue) Accept() (net.Conn, error) {
	select {
	case c := <-q.conns:
		return c, nil
	case <-q.done:
		return nil, net.ErrClosed
	}
}
func (q *queue) Close() error   { q.once.Do(func() { close(q.done) }); return nil }
func (q *queue) Addr() net.Addr { return q.addr }

// accept passes connections on if this server is not part of the control
// plane, so that a new server can join through any public server.
func (a *Agent) accept(l net.Listener, own *queue) {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond) // for example too many open files
			continue
		}
		from := c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
		a.mu.Lock()
		inside := a.view.Settings.Range.Contains(from)
		a.mu.Unlock()
		// Requests from inside already chose this server. Passing them on
		// could send them in circles.
		if inside || a.serving() != nil {
			go func() {
				select {
				case own.conns <- c:
				case <-own.done:
					_ = c.Close()
				}
			}()
			continue
		}
		go a.passOn(c)
	}
}

func (a *Agent) passOn(c net.Conn) {
	defer func() { _ = c.Close() }()
	for _, addr := range a.endpoints() {
		to, err := net.DialTimeout("tcp", addr.String(), 3*time.Second)
		if err != nil {
			continue
		}
		defer func() { _ = to.Close() }()
		deadline := time.Now().Add(time.Minute)
		_ = c.SetDeadline(deadline)
		_ = to.SetDeadline(deadline)
		go func() { _, _ = io.Copy(to, c); _ = to.(*net.TCPConn).CloseWrite() }()
		_, _ = io.Copy(c, to)
		return
	}
}

// handler answers other servers and people who signed in, or root on this
// server.
func (a *Agent) handler(root bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		people := strings.HasPrefix(r.URL.Path, "/api/")
		if root && r.Method == "GET" && r.URL.Path == "/v1/local" {
			a.mu.Lock()
			l := Local{ID: a.id.ID, Name: a.id.Name, View: a.view}
			a.mu.Unlock()
			l.Paths = a.net.Status()
			control.WriteResult(w, l, nil)
			return
		}
		if root && r.Method == "POST" && r.URL.Path == "/v1/recover" {
			control.WriteResult(w, nil, a.recover(r.Context()))
			return
		}
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/logs/"); ok && r.Method == "GET" && !root {
			a.mu.Lock()
			view := a.view
			a.mu.Unlock()
			var b []byte
			err := control.FromControlPlane(r, view)
			if err == nil {
				b, err = a.work.Logs(id, maxLogs)
				err = control.NotFound(err)
			}
			control.WriteResult(w, string(b), err)
			return
		}
		if s := a.serving(); s != nil {
			switch {
			case people:
				s.People(root).ServeHTTP(w, r)
			case root:
				http.NotFound(w, r)
			default:
				s.Nodes().ServeHTTP(w, r)
			}
			return
		}
		if root && r.Method == "GET" && r.URL.Path == "/api/v1/status" {
			var st garden.Status
			err := a.http.Load().call(r.Context(), a.endpoints(), "GET", "/v1/status", nil, &st)
			if err != nil {
				err = control.Unreachable(err)
			}
			control.WriteResult(w, st, err)
			return
		}
		control.WriteResult(w, nil, control.Unavailable(a.voters()))
	})
}

const maxLogs = 1 << 20

// logs returns the output of a container, from the server it runs on.
func (a *Agent) logs(ctx context.Context, c garden.Replica) (string, error) {
	if c.Node == a.id.ID {
		b, err := a.work.Logs(c.ID, maxLogs)
		return string(b), control.NotFound(err)
	}
	a.mu.Lock()
	r := a.view.Settings.Range
	a.mu.Unlock()
	var text string
	to := netip.AddrPortFrom(network.Address(r, c.Node), garden.Port)
	if err := a.http.Load().call(ctx, []netip.AddrPort{to}, "GET", "/v1/logs/"+c.ID, nil, &text); err != nil {
		return "", control.Unreachable(err)
	}
	return text, nil
}

// voters names the servers that can change the garden.
func (a *Agent) voters() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var names []string
	for _, m := range a.view.Members {
		if n, ok := a.view.Node(m.ID); ok && !m.Learner && m.ID != a.id.ID {
			names = append(names, n.Name)
		}
	}
	return strings.Join(names, ", ")
}

// Call sends a request to the agent on this server.
func Call(ctx context.Context, socket, method, path string, in, out any) error {
	c := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	err := request(ctx, c, "http://homegrown"+path, method, in, out)
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		if errors.Is(err, os.ErrPermission) {
			return errors.New("run this as root, for example with sudo")
		}
		return errors.New("homegrown does not run on this server. Look at: systemctl status homegrown")
	}
	return err
}

func addrs(list []string) []netip.AddrPort {
	var all []netip.AddrPort
	for _, s := range list {
		if a, err := netip.ParseAddrPort(s); err == nil {
			all = append(all, a)
		}
	}
	return all
}
