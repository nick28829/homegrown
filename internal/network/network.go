// Package network connects the servers of a garden with WireGuard, directly
// where possible and through a relay otherwise.
//
// The kernel's WireGuard carries the traffic. This package only finds out which
// addresses reach a peer and sets the best one as the peer's endpoint. If it
// stops, connections stay up. prototypes/network describes the design.
package network

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/netip"
	"os"
	"slices"
	"time"

	"golang.org/x/crypto/nacl/box"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"homegrown.tech/internal/system"
)

const (
	// Port is the UDP port of WireGuard on every server.
	Port = 51820
	// RelayBase plus the number of a server is its port on every relay.
	// WireGuard packets do not say who they are for, the port does.
	RelayBase = 52000
)

type Config struct {
	ID         int // number of this server, 1 to 250
	Range      netip.Prefix
	PrivateKey string
	StateFile  string // addresses of the peers, survives a reboot
}

// Peer is another server of the garden.
type Peer struct {
	ID        int
	Name      string
	PublicKey string
	Public    []netip.Addr // set if anyone can reach the server
}

// Address is the private address of a server.
func Address(garden netip.Prefix, id int) netip.Addr {
	b := garden.Addr().As4()
	b[2], b[3] = byte(id), 1
	return netip.AddrFrom4(b)
}

func subnet(garden netip.Prefix, id int) netip.Prefix {
	return netip.PrefixFrom(Address(garden, id), 24).Masked()
}

// Start brings the private network up with the peers' last known addresses.
func Start(cfg Config, public []netip.Addr, peers []Peer) (*Manager, error) {
	private, err := wgtypes.ParseKey(cfg.PrivateKey)
	if err != nil {
		return nil, err
	}
	a := &Manager{
		cfg: cfg, public: public, peers: map[int]*peer{},
		pending: map[string]pending{}, seen: map[seenKey]netip.AddrPort{}, known: State{},
	}
	a.loadState()
	a.wg, err = openWireGuard(private, Port, netip.PrefixFrom(Address(cfg.Range, cfg.ID), cfg.Range.Bits()))
	if err != nil {
		return nil, fmt.Errorf("WireGuard: %w", err)
	}
	if err := a.SetPeers(public, peers); err != nil {
		return nil, err
	}
	a.mu.Lock() // a probe may arrive before raw is set
	a.raw, err = openRaw(Port, a.receive)
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			a.tick()
			time.Sleep(100 * time.Millisecond)
		}
	}()
	return a, nil
}

// SetPeers adds new peers and removes missing ones.
func (a *Manager) SetPeers(public []netip.Addr, peers []Peer) error {
	private, err := wgtypes.ParseKey(a.cfg.PrivateKey)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.public = public
	next := map[int]*peer{}
	for _, pc := range peers {
		if pc.ID == a.cfg.ID {
			continue
		}
		if old := a.peers[pc.ID]; old != nil && old.PublicKey == pc.PublicKey {
			old.Peer = pc
			next[pc.ID] = old
			continue
		}
		key, err := wgtypes.ParseKey(pc.PublicKey)
		if err != nil {
			return fmt.Errorf("key of %s: %w", pc.Name, err)
		}
		p := &peer{Peer: pc, public: key, paths: map[netip.AddrPort]*path{}, fresh: time.Now(), announced: a.known[pc.ID]}
		box.Precompute(&p.key, (*[32]byte)(&key), (*[32]byte)(&private))
		next[pc.ID] = p
	}
	a.peers = next
	for id := range a.known {
		if next[id] == nil {
			delete(a.known, id)
		}
	}
	if len(public) > 0 && a.relay == nil {
		a.relay = newRelay(a)
	}
	if a.relay != nil {
		a.relay.setPeers(next)
	}
	return a.wg.setPeers(next, func(id int) netip.Prefix { return subnet(a.cfg.Range, id) })
}

// State is what a server needs to find its peers again without any help.
type State map[int][]netip.AddrPort

func (a *Manager) loadState() {
	raw, err := os.ReadFile(a.cfg.StateFile)
	if err == nil {
		err = json.Unmarshal(raw, &a.known)
	}
	if err != nil {
		a.known = State{}
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("ignoring stored addresses: %v", err)
		}
	}
}

func (a *Manager) saveState() {
	if err := system.WriteJSON(a.cfg.StateFile, a.known); err != nil {
		log.Printf("storing addresses: %v", err)
	}
}

// Kinds of a connection.
const (
	Direct = "direct"
	Relay  = "relay"
	None   = "none"
)

// Status describes the connection to a peer.
type Status struct {
	Kind   string
	Path   string        `json:",omitempty"`
	RTT    time.Duration `json:",omitempty"`
	Switch int           // how often the path changed
}

// Status returns the connection to every peer.
func (a *Manager) Status() map[int]Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := map[int]Status{}
	for id, p := range a.peers {
		s := Status{Kind: None, Switch: p.switches}
		if t := p.paths[p.current]; t != nil && t.alive() {
			s = Status{Kind: t.kind(), Path: t.addr.String(), RTT: t.rtt, Switch: p.switches}
		}
		m[id] = s
	}
	return m
}

func sortAddrs(s []netip.AddrPort) []netip.AddrPort {
	slices.SortFunc(s, netip.AddrPort.Compare)
	return slices.Compact(s)
}
