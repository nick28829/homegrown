package main

import (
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
	a     *agent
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

func (a *agent) startRelay() error {
	r := &relay{a: a, ports: map[int]*net.UDPConn{}, where: map[at]netip.AddrPort{}, who: map[from]int{}}
	for slot := range a.peers {
		c, err := net.ListenUDP("udp", &net.UDPAddr{Port: relayBase + slot})
		if err != nil {
			return err
		}
		_ = c.SetReadBuffer(4 << 20)
		_ = c.SetWriteBuffer(4 << 20)
		r.ports[slot] = c
	}
	a.relay = r
	for slot := range r.ports {
		go r.read(slot)
	}
	return nil
}

func (r *relay) read(slot int) {
	buf := make([]byte, 65536)
	for {
		n, src, err := r.ports[slot].ReadFromUDPAddrPort(buf)
		if err != nil {
			continue // for example an ICMP error caused by an earlier packet
		}
		src = unmap(src)
		b := buf[:n]
		if n >= 30 && string(b[:4]) == magic && int(b[5]) == r.a.cfg.Slot {
			r.receive(slot, src, b)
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
		r.mu.RUnlock()
		if ok && dst.IsValid() {
			_, _ = r.ports[sender].WriteToUDPAddrPort(b, dst)
		}
	}
}

// receive handles probes to the relay itself. A server registers with one.
func (r *relay) receive(slot int, src netip.AddrPort, b []byte) {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	p, m, ok := r.a.open(b)
	if !ok || p.Slot == slot {
		return
	}
	send := func(to netip.AddrPort, b []byte) { _, _ = r.ports[slot].WriteToUDPAddrPort(b, to) }
	key := at{slot, p.Slot, src.Addr().Is6()}
	r.mu.RLock()
	known := r.where[key] == src
	r.mu.RUnlock()
	if m.Type == "ping" {
		r.a.pong(p, src, m.ID, send)
		if !known && unsafe != "nochallenge" {
			// It may be an old ping that someone else sent again. Only the
			// real server can answer a new one.
			r.a.ping(p, src, false, relayBase+slot, send)
			return
		}
	} else if q, ok := r.a.answered(p, src, m.ID); !ok || q.port != relayBase+slot {
		return
	}
	if known {
		return
	}
	log.Printf("relay: %s is at %v on port %d", p.Name, src, relayBase+slot)
	r.mu.Lock()
	delete(r.who, from{slot, r.where[key]})
	r.where[key] = src
	r.who[from{slot, src}] = p.Slot
	r.mu.Unlock()
}
