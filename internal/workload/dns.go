package workload

import (
	"context"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// Domain is the end of the names of apps. Containers may leave it out.
const Domain = "internal"

// ServeDNS answers the containers of this server until the context ends. An
// app finds the others of its project by name. Other names go to the resolver
// of the server.
func (m *Manager) ServeDNS(ctx context.Context, address netip.Addr) error {
	addr := netip.AddrPortFrom(address, 53).String()
	h := dns.HandlerFunc(m.answer)
	udp := &dns.Server{Addr: addr, Net: "udp", Handler: h}
	tcp := &dns.Server{Addr: addr, Net: "tcp", Handler: h}
	done := make(chan error, 2)
	for _, s := range []*dns.Server{udp, tcp} {
		go func() { done <- s.ListenAndServe() }()
	}
	var err error
	select {
	case <-ctx.Done():
	case err = <-done:
	}
	_, _ = udp.Shutdown(), tcp.Shutdown() // fails for one that did not start
	return err
}

func (m *Manager) answer(w dns.ResponseWriter, q *dns.Msg) {
	host, _, _ := net.SplitHostPort(w.RemoteAddr().String())
	caller, _ := netip.ParseAddr(host)
	a := new(dns.Msg)
	a.SetReply(q)
	if len(q.Question) != 1 {
		a.Rcode = dns.RcodeFormatError
		_ = w.WriteMsg(a)
		return
	}
	name := strings.TrimSuffix(strings.ToLower(q.Question[0].Name), ".")
	app, inside := strings.CutSuffix(name, "."+Domain)
	found, exists, known := m.Find(caller.Unmap(), app)
	switch {
	case !known:
		a.Rcode = dns.RcodeRefused
	case inside || !strings.Contains(name, "."):
		a.Authoritative = true
		if !exists {
			a.Rcode = dns.RcodeNameError
		} else if q.Question[0].Qtype == dns.TypeA {
			rand.Shuffle(len(found), func(i, j int) { found[i], found[j] = found[j], found[i] })
			for _, ip := range found {
				a.Answer = append(a.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 2},
					A:   ip.AsSlice(),
				})
			}
		}
	default:
		a = forward(q, w.RemoteAddr().Network())
	}
	_ = w.WriteMsg(a)
}

func forward(q *dns.Msg, network string) *dns.Msg {
	c := &dns.Client{Net: network, Timeout: 3 * time.Second}
	conf, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err == nil {
		for _, s := range conf.Servers {
			if a, _, err := c.Exchange(q, net.JoinHostPort(s, conf.Port)); err == nil {
				return a
			}
		}
	}
	a := new(dns.Msg)
	a.SetRcode(q, dns.RcodeServerFailure)
	return a
}
