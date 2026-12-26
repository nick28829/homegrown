// The agent keeps WireGuard connected to every other server of a garden,
// directly where possible and through a relay otherwise.
//
// The kernel's WireGuard carries the traffic. The agent only finds out which
// addresses reach a peer and sets the best one as the peer's endpoint.
package main

import (
	"encoding/json"
	"log"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/nacl/box"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

type Config struct {
	Slot       int // number of this server in the garden, 1 to 250
	PrivateKey string
	Port       int    // WireGuard port
	StateFile  string // addresses of the peers, survives a reboot
	StatusFile string
	Peers      []PeerConfig // including this server
}

type PeerConfig struct {
	Name      string
	Slot      int
	PublicKey string
	Port      int
	Public    []netip.Addr // set on servers that anyone can reach, which also relay
}

// Each server needs its own relay port, because WireGuard packets do not say
// who they are for. The port names the receiver.
const relayBase = 52000

// unsafe switches off one mechanism, to check that the tester notices.
var unsafe = os.Getenv("UNSAFE")

func main() {
	log.SetFlags(log.Lmicroseconds)
	var cfg Config
	raw, err := os.ReadFile(os.Args[1])
	check(err)
	check(json.Unmarshal(raw, &cfg))
	private, err := wgtypes.ParseKey(cfg.PrivateKey)
	check(err)

	a := &agent{cfg: cfg, peers: map[int]*peer{}, pending: map[string]pending{}, seen: map[seenKey]netip.AddrPort{}}
	for _, pc := range cfg.Peers {
		if pc.Slot == cfg.Slot {
			a.self = pc
			continue
		}
		p := &peer{PeerConfig: pc, paths: map[netip.AddrPort]*path{}, fresh: time.Now()}
		public, err := wgtypes.ParseKey(pc.PublicKey)
		check(err)
		p.public = public
		box.Precompute(&p.key, (*[32]byte)(&public), (*[32]byte)(&private))
		a.peers[pc.Slot] = p
	}
	a.loadState()
	a.wg, err = openWireGuard(cfg.Slot, private, cfg.Port, a.peers)
	check(err)
	a.raw, err = openRaw(cfg.Port, a.receive)
	check(err)
	if len(a.self.Public) > 0 && unsafe != "norelay" {
		check(a.startRelay())
	}
	for {
		a.tick()
		time.Sleep(100 * time.Millisecond)
	}
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// State is what the agent needs to find its peers again without any help.
type State map[int][]netip.AddrPort

func (a *agent) loadState() {
	raw, err := os.ReadFile(a.cfg.StateFile)
	if err != nil || unsafe == "nocache" {
		return
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		log.Printf("ignoring damaged state file: %v", err)
		return
	}
	for slot, addrs := range s {
		if p := a.peers[slot]; p != nil {
			p.announced = addrs
		}
	}
}

func (a *agent) saveState() {
	s := State{}
	for slot, p := range a.peers {
		s[slot] = p.announced
	}
	writeJSON(a.cfg.StateFile, s)
}

type PeerStatus struct {
	Kind   string // "direct", "relay" or "none"
	Path   netip.AddrPort
	Millis float64
	// Switches counts how often the path changed.
	Switches int
}

func (a *agent) writeStatus() {
	s := map[string]PeerStatus{}
	for _, p := range a.peers {
		st := PeerStatus{Kind: "none", Path: p.current, Switches: p.switches}
		if c := p.paths[p.current]; c != nil && c.alive() {
			st.Kind, st.Millis = c.kind(), float64(c.rtt.Microseconds())/1000
		}
		s[p.Name] = st
	}
	writeJSON(a.cfg.StatusFile, s)
}

func writeJSON(file string, v any) {
	raw, err := json.Marshal(v)
	check(err)
	if err := os.WriteFile(file+".tmp", raw, 0o600); err != nil {
		log.Print(err)
		return
	}
	if err := os.Rename(file+".tmp", file); err != nil {
		log.Print(err)
	}
}

func sortAddrs(s []netip.AddrPort) []netip.AddrPort {
	slices.SortFunc(s, func(a, b netip.AddrPort) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(s)
}
