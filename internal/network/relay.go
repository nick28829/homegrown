package network

import (
	"errors"
	"log"
	"net"
	"net/netip"
	"sync"
)

// relay passes on encrypted WireGuard packets between servers that cannot reach
// each other. It cannot read them.
//
// It has one port per server. A packet from A that arrives on B's port is sent
// to B from A's port, so B sees A at a fixed address.
type relay struct {
	a     *Manager
	ports map[int]*net.UDPConn

	mu sync.RWMutex
	// On each port: where a server is, and which server an address belongs to.
	where map[at]netip.AddrPort
	who   map[from]int
}

// A server may be known under an IPv4 and an IPv6 address at the same time.
type at struct {
	port, slot int
	v6         bool
}

type from struct {
	port int
	addr netip.AddrPort
}

func newRelay(a *Manager) *relay {
	return &relay{a: a, ports: map[int]*net.UDPConn{}, where: map[at]netip.AddrPort{}, who: map[from]int{}}
}

// setPeers opens a port for every peer and closes those of removed ones.
func (r *relay) setPeers(peers map[int]*peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, c := range r.ports {
		if peers[id] != nil {
			continue
		}
		_ = c.Close()
		delete(r.ports, id)
		for k, addr := range r.where {
			if k.port == id || k.slot == id {
				delete(r.where, k)
				delete(r.who, from{k.port, addr})
			}
		}
	}
	for id := range peers {
		if r.ports[id] != nil {
			continue
		}
		c, err := net.ListenUDP("udp", &net.UDPAddr{Port: RelayBase + id})
		if err != nil {
			log.Printf("relay: %v", err) // tried again with the next update
			continue
		}
		_ = c.SetReadBuffer(4 << 20)
		_ = c.SetWriteBuffer(4 << 20)
		r.ports[id] = c
		go r.read(id, c)
	}
}

func (r *relay) read(slot int, c *net.UDPConn) {
	buf := make([]byte, 65536)
	for {
		n, src, err := c.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue // for example an ICMP error caused by an earlier packet
		}
		src = unmap(src)
		b := buf[:n]
		if n >= 30 && string(b[:4]) == magic && int(b[5]) == r.a.cfg.ID {
			r.receive(slot, c, src, b)
			continue
		}
		r.mu.RLock()
		sender, ok := r.who[from{slot, src}]
		// Prefer the sender's kind of address. The other one connects a server
		// that only has IPv6 with one that only has IPv4.
		dst := r.where[at{sender, slot, src.Addr().Is6()}]
		if !dst.IsValid() {
			dst = r.where[at{sender, slot, !src.Addr().Is6()}]
		}
		out := r.ports[sender]
		r.mu.RUnlock()
		if ok && dst.IsValid() && out != nil {
			_, _ = out.WriteToUDPAddrPort(b, dst)
		}
	}
}

// receive handles probes to the relay itself. A server registers with one.
func (r *relay) receive(slot int, c *net.UDPConn, src netip.AddrPort, b []byte) {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	p, m, ok := r.a.open(b)
	if !ok || p.ID == slot {
		return
	}
	send := func(to netip.AddrPort, b []byte) { _, _ = c.WriteToUDPAddrPort(b, to) }
	key := at{slot, p.ID, src.Addr().Is6()}
	r.mu.RLock()
	known := r.where[key] == src
	r.mu.RUnlock()
	if m.Type == "ping" {
		r.a.pong(p, src, m.ID, send)
		if !known {
			// It may be an old ping that someone else sent again. Only the
			// real server can answer a new one.
			r.a.ping(p, src, false, RelayBase+slot, send)
			return
		}
	} else if q, ok := r.a.answered(p, src, m.ID); !ok || q.port != RelayBase+slot {
		return
	}
	if known {
		return
	}
	log.Printf("relay: %s is at %v on port %d", p.Name, src, RelayBase+slot)
	r.mu.Lock()
	delete(r.who, from{slot, r.where[key]})
	r.where[key] = src
	r.who[from{slot, src}] = p.ID
	r.mu.Unlock()
}
