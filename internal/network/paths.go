package network

import (
	"crypto/rand"
	"encoding/json"
	"log"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/nacl/box"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const (
	magic = "HGN1" // WireGuard's own packets start with 1, 2, 3 or 4

	// The path in use counts as broken after this long without an answer.
	// Unanswered probes are repeated quickly, so about 8 must be lost.
	deadAfter = 4 * time.Second
	// Paths that are not in use are checked less often, but often enough
	// to keep a router's mapping open, which closes after 30 s.
	standby = 10 * time.Second
	maxPath = 32
)

// Manager keeps the private network of this server working.
type Manager struct {
	cfg Config
	wg  *wireguard
	raw *rawConn

	mu      sync.Mutex
	public  []netip.Addr // of this server
	relay   *relay       // set on servers with public addresses
	peers   map[int]*peer
	pending map[string]pending
	// Addresses under which others see this server.
	seen               map[seenKey]netip.AddrPort
	mine               []netip.AddrPort
	lastMine, lastSync time.Time
	known              State // stored addresses of the peers
}

type seenKey struct {
	slot int
	v6   bool
}

type peer struct {
	Peer
	public    wgtypes.Key
	key       [32]byte         // shared by both servers, seals the probes
	announced []netip.AddrPort // where the peer says it can be reached
	paths     map[netip.AddrPort]*path
	current   netip.AddrPort
	applied   bool      // whether WireGuard was told about a path
	connected bool      // whether WireGuard has completed a handshake
	hold      time.Time // until when to leave the first handshake to the peer
	switches  int
	fresh     time.Time // when something changed that makes new attempts worthwhile
}

type path struct {
	addr      netip.AddrPort
	relayed   bool
	rtt       time.Duration
	pongs     int // answers in a row
	need      int // answers needed before the path may be used
	lastPong  time.Time
	lastPing  time.Time
	nominated time.Time // when the other side last said it uses this path
	heard     time.Time // when a probe last came from here
	limit     time.Duration
}

func (p *path) alive() bool  { return p.pongs > 0 && time.Since(p.lastPong) < p.limit }
func (p *path) usable() bool { return p.alive() && p.pongs >= p.need }
func (p *path) kind() string {
	if p.relayed {
		return Relay
	}
	return Direct
}

type message struct {
	Type string           // "ping" or "pong"
	ID   string           // random, so an old answer cannot be replayed
	Use  bool             `json:",omitempty"` // ping: the sender uses this path
	Seen netip.AddrPort   `json:",omitzero"`  // pong: where the ping came from
	At   []netip.AddrPort `json:",omitempty"` // pong: where the sender can be reached
}

type pending struct {
	slot int
	addr netip.AddrPort
	sent time.Time
	// Set for the relay's own probes.
	port int
}

func seal(p *peer, from int, m message) []byte {
	raw, _ := json.Marshal(m) // cannot fail for this type
	var nonce [24]byte
	_, _ = rand.Read(nonce[:])
	b := append([]byte(magic), byte(from), byte(p.ID))
	return box.SealAfterPrecomputation(append(b, nonce[:]...), raw, &nonce, &p.key)
}

// open returns the message and its sender if the sender is a known peer and
// the message is for this server.
func (a *Manager) open(b []byte) (*peer, message, bool) {
	var m message
	if len(b) < 30 || string(b[:4]) != magic || int(b[5]) != a.cfg.ID {
		return nil, m, false
	}
	p := a.peers[int(b[4])]
	if p == nil {
		return nil, m, false
	}
	raw, ok := box.OpenAfterPrecomputation(nil, b[30:], (*[24]byte)(b[6:30]), &p.key)
	return p, m, ok && json.Unmarshal(raw, &m) == nil
}

func (a *Manager) ping(to *peer, addr netip.AddrPort, use bool, port int, send sender) {
	m := message{Type: "ping", ID: rand.Text(), Use: use}
	a.pending[m.ID] = pending{to.ID, addr, time.Now(), port}
	send(addr, seal(to, a.cfg.ID, m))
}

func (a *Manager) pong(to *peer, addr netip.AddrPort, id string, send sender) {
	send(addr, seal(to, a.cfg.ID, message{Type: "pong", ID: id, Seen: addr, At: a.mine}))
}

// answered returns the ping that a pong belongs to.
func (a *Manager) answered(p *peer, from netip.AddrPort, id string) (pending, bool) {
	q, ok := a.pending[id]
	if !ok || q.slot != p.ID || q.addr != from {
		return q, false
	}
	delete(a.pending, id)
	return q, true
}

func (a *Manager) receive(from netip.AddrPort, b []byte, reply sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, m, ok := a.open(b)
	if !ok {
		return
	}
	if m.Type == "ping" {
		a.pong(p, from, m.ID, reply)
		if slices.Contains(p.Public, from.Addr()) && from.Port() != uint16(Port) {
			return // the relay on that server, not its WireGuard
		}
		// The peer may come from an address that nobody knew before.
		t := p.path(from)
		if t == nil {
			return
		}
		t.heard = time.Now()
		if m.Use {
			t.nominated = time.Now()
		}
		if t.pongs == 0 && time.Since(t.lastPing) > 200*time.Millisecond {
			t.lastPing = time.Now()
			a.ping(p, from, false, 0, a.raw.send)
		}
		return
	}
	q, ok := a.answered(p, from, m.ID)
	if !ok || q.port != 0 {
		return
	}
	a.learn(p, m, from)
	t := p.paths[from]
	if t == nil {
		return // answer of a relay to a registration
	}
	t.lastPong = time.Now()
	t.pongs++
	rtt := time.Since(q.sent)
	if t.pongs == 1 {
		t.rtt = rtt
	}
	t.rtt += (rtt - t.rtt) / 8
	a.choose(p)
}

// learn takes over addresses from a pong. Pings are not used for this, because
// an attacker could send an old one again.
func (a *Manager) learn(p *peer, m message, from netip.AddrPort) {
	if m.Seen.IsValid() && len(p.Public) > 0 && from.Port() == uint16(Port) {
		k := seenKey{p.ID, m.Seen.Addr().Is6()}
		if a.seen[k] != m.Seen {
			a.seen[k] = m.Seen
			a.lastMine = time.Time{}
		}
	}
	at := sortAddrs(m.At)
	if len(at) == 0 || len(at) > maxPath/2 || slices.Equal(at, p.announced) {
		return
	}
	log.Printf("%s: can be reached at %v", p.Name, at)
	p.announced, p.fresh = at, time.Now()
	a.known[p.ID] = at
	a.saveState()
}

func (p *peer) path(addr netip.AddrPort) *path {
	t := p.paths[addr]
	if t == nil && len(p.paths) < maxPath {
		t = &path{addr: addr, need: 2, limit: standby * 5 / 2}
		p.paths[addr] = t
	}
	return t
}

func (a *Manager) tick() {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for id, q := range a.pending {
		if now.Sub(q.sent) > 5*time.Second {
			delete(a.pending, id)
		}
	}
	if now.Sub(a.lastMine) > 5*time.Second {
		a.lastMine = now
		a.mine = a.addresses()
	}
	for _, p := range a.peers {
		a.addPaths(p)
		for addr, t := range p.paths {
			if now.Sub(t.lastPing) >= p.interval(t) {
				t.lastPing = now
				if t.relayed {
					a.register(addr)
				}
				a.ping(p, addr, addr == p.current, 0, a.raw.send)
			}
		}
		a.choose(p)
	}
	if now.Sub(a.lastSync) > time.Second {
		a.lastSync = now
		// WireGuard follows the peer when a packet comes from another
		// address. Put it back if the chosen path works. If it does not,
		// WireGuard may have found the peer sooner than the probes did.
		real := a.wg.status()
		for _, p := range a.peers {
			k := real[p.public]
			e := k.endpoint
			p.connected = k.connected
			if !p.current.IsValid() && e.IsValid() {
				// Taken over from the previous agent, so it probably works.
				p.current = e
				if t := p.path(e); t != nil {
					t.pongs, t.lastPong = 1, now
				}
			} else if t := p.paths[p.current]; t != nil && (e != p.current || !p.applied) && now.Sub(t.lastPong) < 2500*time.Millisecond {
				a.apply(p)
			}
		}
	}
}

// addPaths lists every address worth trying and forgets the ones that are not.
func (a *Manager) addPaths(p *peer) {
	want := map[netip.AddrPort]bool{}
	for _, addr := range p.Public {
		want[netip.AddrPortFrom(addr, uint16(Port))] = true
	}
	for _, addr := range p.announced {
		if !slices.Contains(a.mine, addr) {
			want[addr] = true
		}
	}
	for addr := range want {
		p.path(addr)
	}
	for _, r := range a.peers {
		if r == p {
			continue
		}
		for _, addr := range r.Public {
			addr := netip.AddrPortFrom(addr, uint16(RelayBase+p.ID))
			want[addr] = true
			if t := p.path(addr); t != nil {
				t.relayed = true
			}
		}
	}
	for addr, t := range p.paths {
		if !want[addr] && addr != p.current && !t.alive() && time.Since(t.heard) > 30*time.Second {
			delete(p.paths, addr)
		}
	}
}

// register tells a relay where this server is, on the port of one peer. The
// router may show a different address on every port.
func (a *Manager) register(addr netip.AddrPort) {
	for _, r := range a.peers {
		if slices.Contains(r.Public, addr.Addr()) {
			a.ping(r, addr, false, 0, a.raw.send)
			return
		}
	}
}

func (p *peer) interval(t *path) time.Duration {
	switch {
	case t.addr == p.current && t.pongs > 0:
		if t.lastPing.Sub(t.lastPong) > 0 && time.Since(t.lastPing) > 200*time.Millisecond+2*t.rtt {
			return 250 * time.Millisecond // no answer yet, find out quickly
		}
		return 2 * time.Second
	case t.alive() && t.pongs < t.need:
		return 500 * time.Millisecond
	case t.alive():
		return standby
	}
	// Try often at first, then less often.
	return min(max(time.Since(p.fresh)/10, time.Second), 15*time.Second)
}

// choose picks the path to use. If nothing answers it changes nothing: the
// peer's agent may just be restarting, while WireGuard still works.
func (a *Manager) choose(p *peer) {
	cur := p.paths[p.current]
	for _, t := range p.paths {
		t.limit = standby * 5 / 2
	}
	if cur != nil {
		cur.limit = deadAfter
		if cur.pongs > 0 && !cur.alive() {
			log.Printf("%s: %s path %v stopped working", p.Name, cur.kind(), cur.addr)
			// Be more careful with this path from now on.
			cur.pongs, cur.need = 0, 5
			p.fresh = time.Now()
			for _, t := range p.paths {
				t.lastPing = time.Time{} // check the others at once
			}
		}
	}
	for _, t := range p.paths {
		if t != cur && t.pongs > 0 && !t.alive() {
			t.pongs = 0
		}
	}
	best := cur
	if cur != nil && !cur.alive() {
		best = nil
	}
	for _, t := range p.paths {
		if t.usable() && t.betterThan(best) {
			best = t
		}
	}
	// Both sides should use the same path. The server with the lower number
	// decides, and the other one follows if the path works for it as well.
	if p.ID < a.cfg.ID {
		for _, t := range p.paths {
			if t.alive() && time.Since(t.nominated) < 5*time.Second && (best == nil || t.nominated.After(best.nominated)) {
				best = t
			}
		}
	}
	if best == nil || best == cur {
		return
	}
	log.Printf("%s: now %s through %v (%v)", p.Name, best.kind(), best.addr, best.rtt.Round(time.Microsecond))
	p.current = best.addr
	p.switches++
	best.limit = deadAfter
	if time.Since(best.lastPong) > deadAfter/2 {
		// It was on standby, so its last answer is old. Give it a full period.
		best.lastPong = time.Now()
	}
	best.lastPing = time.Now()
	if best.relayed {
		a.register(best.addr)
	}
	a.ping(p, best.addr, true, 0, a.raw.send)
	if !p.applied {
		p.hold = time.Now().Add(1500 * time.Millisecond)
	}
	a.apply(p)
}

// apply tells WireGuard about the path. If both servers start a handshake at
// the same moment, they reject each other's and try again only 5 s later. Both
// find a new path at the same moment, so the one with the lower number starts,
// and the other one waits a little.
func (a *Manager) apply(p *peer) {
	if p.ID < a.cfg.ID && !p.connected && time.Now().Before(p.hold) {
		return
	}
	a.wg.setEndpoint(p.public, p.current)
	p.applied = true
}

func (t *path) betterThan(o *path) bool {
	if o == nil {
		return true
	}
	if t.relayed != o.relayed {
		return o.relayed
	}
	// Changing for a small gain is not worth it.
	return t.rtt+time.Millisecond < o.rtt*7/10
}

// addresses lists where this server might be reachable: its own addresses, for
// servers in the same network, and how public servers see it.
func (a *Manager) addresses() []netip.AddrPort {
	var s []netip.AddrPort
	for _, addr := range a.public {
		s = append(s, netip.AddrPortFrom(addr, uint16(Port)))
	}
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if i.Name == Device || i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, addr := range addrs {
			if ip, err := netip.ParsePrefix(addr.String()); err == nil && ip.Addr().IsGlobalUnicast() {
				s = append(s, netip.AddrPortFrom(ip.Addr().Unmap(), uint16(Port)))
			}
		}
	}
	for _, addr := range a.seen {
		s = append(s, addr)
	}
	if s = sortAddrs(s); len(s) > maxPath/2 {
		s = s[:maxPath/2]
	}
	return s
}
