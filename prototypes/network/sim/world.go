package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vishvananda/netns"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// All servers use the same port, also two of them behind one router.
const wgPort = 51820

// A world is a small internet: every server and router is a network namespace.
// All links to the internet delay packets by 5 ms in each direction.
type world struct {
	id     string
	dir    string
	unsafe string
	fast   bool // links without delay
	log    *os.File
	start  time.Time

	nodes  []*node
	meters []*meter
	facts  []string

	mu     sync.Mutex
	failed []string
}

type node struct {
	w       *world
	name    string
	slot    int
	private wgtypes.Key
	public  []netip.Addr
	agent   *exec.Cmd
	exited  chan struct{}
}

type stop struct{ error }

// must stops the scenario. It is for errors of the simulation itself.
func must(err error) {
	if err != nil {
		panic(stop{err})
	}
}

func (w *world) logf(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fmt.Fprintf(w.log, "%7.2f "+format+"\n", append([]any{time.Since(w.start).Seconds()}, args...)...)
}

func (w *world) fail(format string, args ...any) {
	w.logf("FAIL "+format, args...)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failed = append(w.failed, fmt.Sprintf(format, args...))
}

func (w *world) fact(format string, args ...any) {
	w.logf(format, args...)
	w.facts = append(w.facts, fmt.Sprintf(format, args...))
}

func (w *world) ns(name string) string { return w.id + "-" + name }

// sh runs a script in a namespace.
func (w *world) sh(ns, script string) {
	out, err := exec.Command("ip", "netns", "exec", w.ns(ns), "sh", "-ec", script).CombinedOutput()
	if err != nil {
		must(fmt.Errorf("in %s: %w: %s\n%s", ns, err, out, script))
	}
}

func (w *world) addNS(name string) {
	out, err := exec.Command("ip", "netns", "add", w.ns(name)).CombinedOutput()
	if err != nil {
		must(fmt.Errorf("%w: %s", err, out))
	}
	w.sh(name, `ip link set lo up
sysctl -qw net.ipv4.ip_forward=1 net.ipv6.conf.all.forwarding=1 net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0`)
}

// uplink connects ns to its provider, with an IPv4 address and perhaps an
// IPv6 network.
func (w *world) uplink(ns, provider, v4, v6 string, mtu int) {
	link, err := exec.Command("ip", "link", "add", "up0", "mtu", fmt.Sprint(mtu), "netns", w.ns(ns), "type", "veth",
		"peer", "name", ns, "mtu", fmt.Sprint(mtu), "netns", w.ns(provider)).CombinedOutput()
	if err != nil {
		must(fmt.Errorf("%w: %s", err, link))
	}
	delay := "true"
	if !w.fast {
		delay = "tc qdisc add dev %s root netem delay 5ms limit 10000"
	}
	w.sh(provider, fmt.Sprintf(`ip addr add 169.254.1.1/32 dev %[1]s
ip addr add fe80::1/64 dev %[1]s nodad
ip link set %[1]s up
`+strings.ReplaceAll(delay, "%s", ns), ns))
	w.sh(ns, `ip addr add fe80::2/64 dev up0 nodad
ip link set up0 up
`+strings.ReplaceAll(delay, "%s", "up0"))
	w.setAddress(ns, provider, v4)
	if v6 != "" {
		w.sh(provider, fmt.Sprintf("ip -6 route add %s via fe80::2 dev %s", v6, ns))
		w.sh(ns, "ip -6 route add default via fe80::1 dev up0")
	}
}

func (w *world) setAddress(ns, provider, v4 string) {
	w.sh(provider, fmt.Sprintf(`ip route flush dev %[1]s scope link proto static
ip route add %[2]s/32 dev %[1]s proto static`, ns, v4))
	w.sh(ns, fmt.Sprintf(`ip -4 addr flush dev up0
ip addr add %s/32 dev up0
ip route replace default via 169.254.1.1 dev up0 onlink`, v4))
}

type router struct {
	name string
	v4   string // address on the internet
	v6   int    // number of the IPv6 network, 0 for none
	// symmetric routers show a different port to every destination.
	symmetric   bool
	provider    string
	mtu         int
	noUDP, noV4 bool
	// open routers do not drop unknown packets from the internet, but take
	// them for themselves. That can occupy the port a server needs.
	open bool
}

func (w *world) router(r router) {
	w.addNS(r.name)
	provider, mtu, v6 := "inet", 1500, ""
	if r.provider != "" {
		provider = r.provider
	}
	if r.mtu != 0 {
		mtu = r.mtu
	}
	if r.v6 != 0 {
		v6 = fmt.Sprintf("2001:db8:%d::/64", r.v6)
	}
	w.uplink(r.name, provider, r.v4, v6, mtu)
	random, block, input := "", "", `iifname "up0" ct state new meta l4proto { tcp, udp } drop`
	if r.symmetric {
		random = "random,fully-random"
	}
	if r.noUDP {
		block = "meta l4proto udp drop"
	}
	if r.open {
		input = ""
	}
	if r.noV4 {
		block = "meta nfproto ipv4 drop"
	}
	// All homes use the same private addresses, as in real life.
	w.sh(r.name, fmt.Sprintf(`ip link add lan0 type bridge
ip addr add 192.168.1.1/24 dev lan0
ip addr add fe80::1/64 dev lan0 nodad
ip link set lan0 up
%s
nft -f - <<EOF
table inet filter {
  chain forward {
    type filter hook forward priority filter; policy drop;
    %s
    tcp flags syn tcp option maxseg size set rt mtu
    ct state established,related accept
    iifname != "up0" accept
  }
  chain input {
    type filter hook input priority filter; policy accept;
    %s
  }
}
table ip nat {
  chain post {
    type nat hook postrouting priority srcnat;
    oifname "up0" masquerade %s
  }
}
EOF`, v6Route(v6), block, input, random))
}

func v6Route(v6 string) string {
	if v6 == "" {
		return ""
	}
	return "ip -6 route add " + v6 + " dev lan0"
}

// lan adds a server to a router's network.
func (w *world) lan(name string, r string, number, v6 int) *node {
	n := w.node(name)
	out, err := exec.Command("ip", "link", "add", "eth0", "netns", w.ns(name), "type", "veth",
		"peer", "name", name, "netns", w.ns(r)).CombinedOutput()
	if err != nil {
		must(fmt.Errorf("%w: %s", err, out))
	}
	w.sh(r, fmt.Sprintf("ip link set %[1]s master lan0; ip link set %[1]s up", name))
	w.sh(name, fmt.Sprintf(`ip addr add 192.168.1.%d/24 dev eth0
ip link set eth0 up
ip route add default via 192.168.1.1`, number))
	if v6 != 0 {
		w.sh(name, fmt.Sprintf("ip addr add 2001:db8:%d::%d/64 dev eth0 nodad\nip -6 route add default via fe80::1 dev eth0", v6, number))
	}
	return n
}

// vm adds a server with a public address.
func (w *world) vm(name string, number int) *node {
	n := w.node(name)
	v4, v6 := fmt.Sprintf("203.0.113.%d", number), fmt.Sprintf("2001:db8:%d::1", 1000+number)
	w.uplink(name, "inet", v4, v6+"/128", 1500)
	w.sh(name, fmt.Sprintf("ip addr add %s/128 dev up0 nodad", v6))
	n.public = []netip.Addr{netip.MustParseAddr(v4), netip.MustParseAddr(v6)}
	return n
}

func (w *world) node(name string) *node {
	w.addNS(name)
	// Every Docker host has this address. It must not cause confusion.
	w.sh(name, "ip link add docker0 type dummy; ip addr add 172.17.0.1/16 dev docker0; ip link set docker0 up")
	key, err := wgtypes.GeneratePrivateKey()
	must(err)
	n := &node{w: w, name: name, slot: len(w.nodes) + 1, private: key}
	w.nodes = append(w.nodes, n)
	return n
}

func (n *node) ip() string { return fmt.Sprintf("10.90.%d.1", n.slot) }

func (n *node) file(kind string) string { return filepath.Join(n.w.dir, n.name+"."+kind) }

// startAgent starts or restarts the agent.
func (n *node) startAgent() {
	type peer struct {
		Name, PublicKey string
		Slot, Port      int
		Public          []netip.Addr
	}
	cfg := struct {
		Slot, Port                        int
		PrivateKey, StateFile, StatusFile string
		Peers                             []peer
	}{n.slot, wgPort, n.private.String(), n.file("state"), n.file("status"), nil}
	for _, p := range n.w.nodes {
		cfg.Peers = append(cfg.Peers, peer{p.name, p.private.PublicKey().String(), p.slot, wgPort, p.public})
	}
	raw, err := json.Marshal(cfg)
	must(err)
	must(os.WriteFile(n.file("json"), raw, 0o600))
	_ = os.Remove(n.file("status"))
	out, err := os.OpenFile(n.file("log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(err)
	n.agent = exec.Command("ip", "netns", "exec", n.w.ns(n.name), "/agent", n.file("json"))
	n.agent.Env = append(os.Environ(), "UNSAFE="+n.w.unsafe)
	n.agent.Stdout, n.agent.Stderr = out, out
	n.agent.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	must(n.agent.Start())
	_ = out.Close()
	n.exited = make(chan struct{})
	go func(c *exec.Cmd, done chan struct{}) { _ = c.Wait(); close(done) }(n.agent, n.exited)
}

func (n *node) killAgent() {
	_ = n.agent.Process.Kill()
	<-n.exited
}

// reboot is what a restart does to the network.
func (n *node) reboot() {
	n.killAgent()
	n.w.sh(n.name, "ip link del wg0")
	n.startAgent()
}

type status struct {
	Kind     string
	Path     netip.AddrPort
	Millis   float64
	Switches int
}

func (n *node) status() map[string]status {
	var s map[string]status
	raw, err := os.ReadFile(n.file("status"))
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// inNS runs f in the namespace. Sockets that f opens stay in it.
func (w *world) inNS(ns string, f func() error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	old, err := netns.Get()
	must(err)
	defer old.Close()
	h, err := netns.GetFromName(w.ns(ns))
	must(err)
	defer h.Close()
	must(netns.Set(h))
	err = f()
	if e := netns.Set(old); e != nil {
		panic(e) // the thread must not be used again
	}
	must(err)
}
