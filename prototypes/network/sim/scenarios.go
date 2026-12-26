package main

import (
	"bytes"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type scenario struct {
	name   string
	run    func(*world)
	manual bool // only runs when asked for
}

const (
	home1, home2 = "198.51.100.1", "198.51.100.2"

	// How long traffic may stop when a path fails. The agents need 4 s to
	// notice, and more if an address changed.
	switchLimit = 8 * time.Second
)

var scenarios = []scenario{
	{name: "same home", run: func(w *world) {
		vm := w.vm("vm", 1)
		w.router(router{name: "router", v4: home1})
		home, pi := w.lan("home", "router", 10, 0), w.lan("pi", "router", 11, 0)
		w.connect()
		w.expect(home, pi, "direct", "192.168.1.", 10)
		w.expect(vm, home, "direct", home1, 10)
		w.expect(vm, pi, "direct", home1, 10)
		w.steady(5)
	}},
	{name: "two homes", run: func(w *world) {
		vm, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.expect(pi, home, "direct", home1, 15)
		w.expect(vm, pi, "direct", home2, 10)
		w.steady(5)
	}},
	{name: "symmetric router", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{symmetric: true})
		w.connect()
		w.expect(home, pi, "relay", "203.0.113.1", 15)
		relay, own := w.sniff("vm"), w.sniff("home")
		w.steady(10)
		if own.Load() == 0 {
			w.fail("the check for readable traffic does not work")
		}
		if n := relay.Load(); n > 0 {
			w.fail("the relay could read %d packets", n)
		}
	}},
	{name: "both symmetric with IPv6", run: func(w *world) {
		_, home, pi := w.twoHomes(router{symmetric: true, v6: 1}, router{symmetric: true, v6: 2})
		w.connect()
		w.expect(home, pi, "direct", "[2001:db8:2:", 15)
		w.steady(5)
	}},
	{name: "open routers", run: func(w *world) {
		// Direct or relay are both fine here, as long as it is stable.
		_, home, pi := w.twoHomes(router{open: true}, router{open: true})
		w.connect()
		time.Sleep(15 * time.Second)
		w.steady(10)
		w.fact("%s", home.status()["pi"].Kind)
		if n := home.status()["pi"].Switches + pi.status()["home"].Switches; n > 4 {
			w.fail("the path changed %d times", n)
		}
	}},
	{name: "provider NAT", run: func(w *world) {
		w.vm("vm", 1)
		w.router(router{name: "isp", v4: home1})
		w.router(router{name: "router1", v4: "100.64.0.7", provider: "isp"})
		w.router(router{name: "router2", v4: home2})
		home, pi := w.lan("home", "router1", 10, 0), w.lan("pi", "router2", 10, 0)
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.steady(5)
	}},
	{name: "two servers behind one router", run: func(w *world) {
		w.vm("vm", 1)
		w.router(router{name: "router1", v4: home1})
		w.router(router{name: "router2", v4: home2})
		home, pi, far := w.lan("home", "router1", 10, 0), w.lan("pi", "router1", 11, 0), w.lan("far", "router2", 10, 0)
		w.connect()
		w.expect(home, pi, "direct", "192.168.1.", 15)
		w.expect(home, far, "direct", home2, 15)
		w.expect(pi, far, "direct", home2, 15)
		w.steady(5)
	}},
	{name: "small packets only", run: func(w *world) {
		// DSL and IPv6-only connections do not carry packets of full size.
		_, home, pi := w.twoHomes(router{mtu: 1460, v6: 1, symmetric: true}, router{mtu: 1492, v6: 2, symmetric: true})
		w.connect()
		w.expect(home, pi, "direct", "[2001:", 15)
		w.steady(5)
	}},
	{name: "IPv6 only and IPv4 only", run: func(w *world) {
		_, home, pi := w.twoHomes(router{v6: 1, noV4: true}, router{})
		w.connect()
		w.expect(home, pi, "relay", "[2001:db8:1001:", 15)
		w.expect(pi, home, "relay", "203.0.113.1", 15)
		w.steady(5)
	}},
	{name: "UDP blocked", run: func(w *world) {
		// Not supported. It must be visible and must not affect others.
		vm, home, pi := w.twoHomes(router{}, router{noUDP: true})
		w.startAgents()
		w.expect(vm, home, "direct", "", 10)
		time.Sleep(10 * time.Second)
		w.expect(vm, pi, "none", "", 1)
		w.expect(home, pi, "none", "", 1)
		w.measure(vm, home)
		w.steady(3)
	}},
	{name: "router restarts with new IP", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.faultFor("new IP address", switchLimit, func() {
			w.sh("router2", "conntrack -F 2>/dev/null")
			w.setAddress("router2", "inet", "198.51.100.77")
		})
		w.expect(home, pi, "direct", "198.51.100.77", 30)
		w.steady(5)
	}},
	{name: "direct path blocked", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.faultFor("direct path blocked", switchLimit, func() {
			w.sh("inet", `nft -f - <<EOF
table ip block { chain f { type filter hook forward priority 0;
  ip saddr `+home1+` ip daddr `+home2+` drop;
  ip saddr `+home2+` ip daddr `+home1+` drop;
}; }
EOF`)
		})
		w.expect(home, pi, "relay", "203.0.113.1", 10)
		w.faultFor("direct path back", time.Second, func() { w.sh("inet", "nft delete table ip block") })
		w.expect(home, pi, "direct", home2, 40)
		w.steady(5)
	}},
	{name: "blocked in one direction", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.faultFor("one direction blocked", switchLimit, func() {
			w.sh("inet", `nft -f - <<EOF
table ip block { chain f { type filter hook forward priority 0;
  ip saddr `+home2+` ip daddr `+home1+` drop;
}; }
EOF`)
		})
		w.expect(home, pi, "relay", "203.0.113.1", 10)
		w.steady(10)
	}},
	{name: "relay fails", run: func(w *world) {
		vm1 := w.vm("vm1", 1)
		w.vm("vm2", 2)
		w.router(router{name: "router1", v4: home1, symmetric: true})
		w.router(router{name: "router2", v4: home2, symmetric: true})
		home, pi := w.lan("home", "router1", 10, 0), w.lan("pi", "router2", 10, 0)
		w.startAgents()
		w.expect(home, pi, "relay", "", 15)
		w.expectAll(15)
		w.measure(home, pi)
		w.bigPackets(home, pi)
		time.Sleep(12 * time.Second) // both relays are known by now
		for i := range 2 {
			used := w.nodes[0]
			if home.status()["pi"].Path.Addr() != vm1.public[0] {
				used = w.nodes[1]
			}
			w.faultFor(used.name+" fails", switchLimit, func() {
				used.killAgent()
				w.sh(used.name, "ip link del wg0; ip link set up0 down")
			})
			w.expect(home, pi, "relay", "203.0.113.", 10)
			w.sh(used.name, `ip addr replace fe80::2/64 dev up0 nodad; ip link set up0 up
ip route replace default via 169.254.1.1 dev up0 onlink
ip addr replace `+used.public[1].String()+`/128 dev up0 nodad; ip -6 route replace default via fe80::1 dev up0`)
			used.startAgent()
			if i == 0 {
				time.Sleep(15 * time.Second) // time to register again
			}
		}
		w.expectAll(20)
		w.steady(5)
	}},
	{name: "relay agent restarts", run: func(w *world) {
		vm, home, pi := w.twoHomes(router{}, router{symmetric: true})
		w.connect()
		w.expect(home, pi, "relay", "", 15)
		w.faultFor("relay agent restarted", switchLimit, func() { vm.killAgent(); vm.startAgent() })
		w.expect(home, pi, "relay", "", 10)
		w.steady(5)
	}},
	{name: "restart without the VM", run: func(w *world) {
		// After a power cut at home, the servers there must find each other
		// without the internet, with the addresses they have stored.
		vm := w.vm("vm", 1)
		w.router(router{name: "router", v4: home1})
		home, pi := w.lan("home", "router", 10, 0), w.lan("pi", "router", 11, 0)
		w.connect()
		w.expect(home, pi, "direct", "192.168.1.", 10)
		w.faultFor("VM fails", time.Second, func() {
			vm.killAgent()
			w.sh("vm", "ip link set up0 down")
			w.meters = w.dropMeters(vm)
		})
		w.dropAll()
		time.Sleep(2 * time.Second)
		home.reboot()
		pi.reboot()
		start := time.Now()
		w.expect(home, pi, "direct", "192.168.1.", 15)
		w.fact("connected %.1fs after both restarted", time.Since(start).Seconds())
		w.measure(home, pi)
		w.steady(3)
	}},
	{name: "server restarts", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		for _, m := range w.meters {
			if m.to == pi {
				m.udpOnly() // no TCP connection survives a restart
			}
		}
		w.faultFor("pi restarts", switchLimit, pi.reboot)
		w.expect(home, pi, "direct", home2, 20)
		w.steady(5)
	}},
	{name: "agents stop", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.faultFor("one agent stopped for 15s", 500*time.Millisecond, func() { pi.killAgent(); time.Sleep(15 * time.Second) })
		w.faultFor("all agents stopped for 10s", 500*time.Millisecond, func() {
			for _, n := range w.nodes[:2] {
				n.killAgent()
			}
			time.Sleep(10 * time.Second)
			for _, n := range w.nodes {
				n.startAgent()
			}
		})
		w.expect(home, pi, "direct", home2, 15)
		w.steady(5)
	}},
	{name: "bad connection", run: func(w *world) {
		// The path must not change all the time only because it is bad.
		_, home, pi := w.twoHomes(router{}, router{})
		w.connect()
		w.expect(home, pi, "direct", home2, 15)
		w.sh("router2", "tc qdisc replace dev up0 root netem delay 80ms 20ms loss 10% limit 10000")
		w.sh("inet", "tc qdisc replace dev router2 root netem delay 80ms 20ms loss 10% limit 10000")
		before := home.status()["pi"].Switches + pi.status()["home"].Switches
		w.resetMeters()
		time.Sleep(45 * time.Second)
		w.expect(home, pi, "direct", home2, 5)
		if n := home.status()["pi"].Switches + pi.status()["home"].Switches - before; n > 0 {
			w.fail("the path changed %d times", n)
		}
		w.fact("10%% loss each way for 45s, no path change")
	}},
	{name: "quiet connection", run: func(w *world) {
		// Routers forget quiet connections. This one does after 12 s.
		_, home, pi := w.twoHomes(router{}, router{symmetric: true})
		for _, r := range []string{"router1", "router2"} {
			w.sh(r, "sysctl -qw net.netfilter.nf_conntrack_udp_timeout=12 net.netfilter.nf_conntrack_udp_timeout_stream=12")
		}
		w.startAgents()
		w.expect(home, pi, "relay", "", 15)
		w.expectAll(10)
		w.bigPackets(home, pi)
		before := w.traffic("home")
		time.Sleep(40 * time.Second)
		w.fact("idle traffic %.0f B/s for 2 peers", float64(w.traffic("home")-before)/40)
		m := w.measure(pi, home)
		time.Sleep(2 * time.Second)
		if udp, _ := m.longest(); udp > 300*time.Millisecond {
			w.fail("first packet after the pause took %v", udp)
		}
	}},
	{name: "stranger", run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{symmetric: true})
		w.addNS("stranger")
		w.uplink("stranger", "inet", "203.0.113.66", "", 1500)
		recorded := make(chan []byte, 1000)
		w.capture("vm", func(p []byte) {
			if i := bytes.Index(p, []byte("HGN1")); i >= 8 && len(recorded) < cap(recorded) {
				recorded <- append([]byte(nil), p[i-8:]...) // with the UDP header
			}
		})
		w.connect()
		w.expect(home, pi, "relay", "", 15)
		w.resetMeters()
		// Send every recorded probe again from the stranger's address, plus
		// packets that look like WireGuard's.
		var c net.PacketConn
		w.inNS("stranger", func() (err error) { c, err = net.ListenPacket("udp4", ":51820"); return err })
		defer c.Close()
		var traffic atomic.Int64
		go func() {
			buf := make([]byte, 2000)
			for {
				n, _, err := c.ReadFrom(buf)
				if err != nil {
					return
				}
				if n > 0 && buf[0] >= 1 && buf[0] <= 4 {
					traffic.Add(1)
				}
			}
		}()
		vm := net.ParseIP("203.0.113.1")
		n := 0
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); n++ {
			select {
			case p := <-recorded:
				port := int(p[2])<<8 | int(p[3])
				_, _ = c.WriteTo(p[8:], &net.UDPAddr{IP: vm, Port: port})
			default:
			}
			for port := 52000; port <= 52003; port++ {
				_, _ = c.WriteTo(append([]byte{4, 0, 0, 0}, make([]byte, 60)...), &net.UDPAddr{IP: vm, Port: port})
			}
			time.Sleep(20 * time.Millisecond)
		}
		if t := traffic.Load(); t > 0 {
			w.fail("the stranger received %d packets of the garden", t)
		}
		w.steady(3)
		w.fact("no effect of %d rounds of forged and repeated packets", n)
	}},
	{name: "speed", manual: true, run: func(w *world) {
		_, home, pi := w.twoHomes(router{}, router{})
		w.startAgents()
		w.expect(home, pi, "direct", home2, 15)
		time.Sleep(time.Second)
		w.fact("direct %.2f Gbit/s", w.speed(home, pi))
		w.sh("inet", `nft add table ip block; nft add chain ip block f '{ type filter hook forward priority 0; }'
nft add rule ip block f ip saddr `+home1+` ip daddr `+home2+` drop`)
		w.expect(home, pi, "relay", "", 15)
		time.Sleep(time.Second)
		w.fact("through the relay %.2f Gbit/s", w.speed(home, pi))
	}},
}

func (w *world) twoHomes(r1, r2 router) (vm, home, pi *node) {
	vm = w.vm("vm", 1)
	r1.name, r1.v4, r2.name, r2.v4 = "router1", home1, "router2", home2
	w.router(r1)
	w.router(r2)
	return vm, w.lan("home", "router1", 10, r1.v6), w.lan("pi", "router2", 10, r2.v6)
}

func (w *world) startAgents() {
	for _, n := range w.nodes {
		n.echo()
		n.startAgent()
	}
}

// connect starts all agents, waits until everyone reaches everyone, sends a
// file between each pair and keeps traffic running from then on.
func (w *world) connect() {
	w.startAgents()
	start := time.Now()
	w.expectAll(15)
	for i, a := range w.nodes {
		for _, b := range w.nodes[i+1:] {
			w.reach(a, b)
		}
	}
	took := time.Since(start)
	w.fact("connected in %.1fs", took.Seconds())
	if took > 4500*time.Millisecond {
		w.fail("connecting took so long that WireGuard's first handshake must have failed")
	}
	for i, a := range w.nodes {
		for _, b := range w.nodes[i+1:] {
			w.bigPackets(a, b)
			w.measure(a, b)
		}
	}
}

func (w *world) expectAll(seconds int) {
	for i, a := range w.nodes {
		for _, b := range w.nodes[i+1:] {
			w.expect(a, b, "", "", seconds)
		}
	}
}

// expect waits until both servers use the kind of path, and the first one an
// address with the prefix. An empty kind accepts any working path.
func (w *world) expect(a, b *node, kind, prefix string, seconds int) {
	ok := func(s status, prefix string) bool {
		return s.Kind != "" && (s.Kind == kind || kind == "" && (s.Kind == "direct" || s.Kind == "relay")) && strings.HasPrefix(s.Path.String(), prefix)
	}
	start := time.Now()
	for time.Since(start) < time.Duration(seconds)*time.Second {
		if ok(a.status()[b.name], prefix) && ok(b.status()[a.name], "") {
			w.logf("%s and %s: %s through %v and %v after %.1fs", a.name, b.name, kind, a.status()[b.name].Path, b.status()[a.name].Path, time.Since(start).Seconds())
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	w.fail("%s and %s: expected %q through %q, got %+v and %+v", a.name, b.name, kind, prefix, a.status()[b.name], b.status()[a.name])
}

func (w *world) resetMeters() {
	for _, m := range w.meters {
		m.reset()
	}
}

// steady checks that traffic flows without a pause.
func (w *world) steady(seconds int) {
	w.resetMeters()
	time.Sleep(time.Duration(seconds) * time.Second)
	for _, m := range w.meters {
		if udp, tcp := m.longest(); udp > time.Second || tcp > 2*time.Second {
			w.fail("%s to %s: traffic paused for %v (UDP) and %v (TCP) without a reason", m.from.name, m.to.name, udp, tcp)
		}
	}
}

// faultFor causes a fault, waits until traffic flows again and checks how long
// it stopped.
func (w *world) faultFor(name string, limit time.Duration, fault func()) {
	w.logf("fault: %s", name)
	w.resetMeters()
	fault()
	time.Sleep(limit + 3*time.Second)
	var udp, tcp time.Duration
	for _, m := range w.meters {
		u, t := m.longest()
		w.logf("%s to %s: UDP stopped %v, TCP %v", m.from.name, m.to.name, u, t)
		udp, tcp = max(udp, u), max(tcp, t)
		if u > limit {
			w.fail("%s: %s to %s stopped for %v", name, m.from.name, m.to.name, u)
		}
	}
	w.fact("%s: pause %.1fs", name, udp.Seconds())
	// TCP waits up to twice as long before it tries again.
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		ok := true
		for _, m := range w.meters {
			m.mu.Lock()
			ok = ok && (m.noTCP || time.Since(m.tcpAt) < time.Second)
			m.mu.Unlock()
		}
		if ok {
			return
		}
	}
	w.fail("%s: TCP does not continue", name)
}

// dropMeters stops the traffic of a server that is meant to stay away.
func (w *world) dropMeters(n *node) []*meter {
	var keep []*meter
	for _, m := range w.meters {
		if m.from == n || m.to == n {
			m.close()
		} else {
			keep = append(keep, m)
		}
	}
	return keep
}

func (w *world) dropAll() {
	for _, m := range w.meters {
		if m.tcpErr != nil {
			w.fail("%s to %s: TCP connection broke: %v", m.from.name, m.to.name, m.tcpErr)
		}
		m.close()
	}
	w.meters = nil
}

// capture shows f every packet on all interfaces of a server.
func (w *world) capture(ns string, f func([]byte)) {
	w.inNS(ns, func() error {
		all := uint16(syscall.ETH_P_ALL>>8 | syscall.ETH_P_ALL&0xff<<8)
		fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(all))
		if err != nil {
			return err
		}
		go func() {
			buf := make([]byte, 65536)
			for {
				n, _, err := syscall.Recvfrom(fd, buf, 0)
				if err == nil {
					f(buf[:n])
				} else if err != syscall.EINTR {
					return
				}
			}
		}()
		return nil
	})
}

// sniff counts packets between home and pi whose content is readable.
func (w *world) sniff(ns string) *atomic.Int64 {
	var n atomic.Int64
	home, pi := netip.MustParseAddr("10.90.2.1").As4(), netip.MustParseAddr("10.90.3.1").As4()
	w.capture(ns, func(p []byte) {
		if bytes.Contains(p, []byte("PLAINTEXT-MARKER")) && bytes.Contains(p, home[:]) && bytes.Contains(p, pi[:]) {
			n.Add(1)
		}
	})
	return &n
}

// traffic returns how many bytes a server has sent and received.
func (w *world) traffic(ns string) (n int64) {
	var c atomic.Int64
	w.inNS(ns, func() error {
		i, err := readCounters("eth0")
		c.Store(i)
		return err
	})
	return c.Load()
}
