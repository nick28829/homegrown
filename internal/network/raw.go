package network

import (
	"encoding/binary"
	"errors"
	"log"
	"net"
	"net/netip"

	"golang.org/x/net/bpf"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// rawConn sends and receives probes on the port that the kernel's WireGuard
// uses. Routers therefore treat both as one connection: a path that works for
// a probe works for WireGuard, and trying a path does not disturb traffic.
// WireGuard ignores the probes, because they start with an unknown type.
type rawConn struct {
	port   int
	v4, v6 net.PacketConn
}

type sender func(to netip.AddrPort, msg []byte)
type receiver func(from netip.AddrPort, msg []byte, reply sender)

func openRaw(port int, receive receiver) (*rawConn, error) {
	r := &rawConn{port: port}
	f4, err := filter(port, bpf.LoadMemShift{Off: 0})
	if err != nil {
		return nil, err
	}
	f6, err := filter(port, bpf.LoadConstant{Dst: bpf.RegX, Val: 0})
	if err != nil {
		return nil, err
	}
	if r.v4, err = net.ListenPacket("ip4:udp", "0.0.0.0"); err != nil {
		return nil, err
	}
	// Without the filter the agent would get a copy of all traffic.
	p4 := ipv4.NewPacketConn(r.v4)
	if err := p4.SetBPF(f4); err != nil {
		return nil, err
	}
	go r.read(r.v4, receive)
	if r.v6, err = net.ListenPacket("ip6:udp", "::"); err != nil {
		log.Printf("no IPv6: %v", err)
		return r, nil
	}
	p6 := ipv6.NewPacketConn(r.v6)
	if err := p6.SetBPF(f6); err != nil {
		return nil, err
	}
	if err := p6.SetChecksum(true, 6); err != nil {
		return nil, err
	}
	go r.read(r.v6, receive)
	return r, nil
}

// filter accepts probes to the port. header loads the length of the IP header.
func filter(port int, header bpf.Instruction) ([]bpf.RawInstruction, error) {
	return bpf.Assemble([]bpf.Instruction{
		header,
		bpf.LoadIndirect{Off: 2, Size: 2},
		bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: uint32(port), SkipTrue: 3},
		bpf.LoadIndirect{Off: 8, Size: 4},
		bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: binary.BigEndian.Uint32([]byte(magic)), SkipTrue: 1},
		bpf.RetConstant{Val: 65535},
		bpf.RetConstant{Val: 0},
	})
}

func (r *rawConn) read(c net.PacketConn, receive receiver) {
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFrom(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil || n < 8 || int(binary.BigEndian.Uint16(buf[2:])) != r.port {
			continue
		}
		addr, ok := netip.AddrFromSlice(from.(*net.IPAddr).IP)
		if ok {
			receive(netip.AddrPortFrom(addr.Unmap(), binary.BigEndian.Uint16(buf)), append([]byte(nil), buf[8:n]...), r.send)
		}
	}
}

func (r *rawConn) send(to netip.AddrPort, msg []byte) {
	b := make([]byte, 8, 8+len(msg))
	binary.BigEndian.PutUint16(b[0:], uint16(r.port))
	binary.BigEndian.PutUint16(b[2:], to.Port())
	binary.BigEndian.PutUint16(b[4:], uint16(8+len(msg)))
	b = append(b, msg...)
	c := r.v4
	if to.Addr().Is4() {
		// The checksum covers the source address, which the route decides.
		u, err := net.Dial("udp4", to.String())
		if err != nil {
			return // no route, for example while the network is down
		}
		src := u.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
		_ = u.Close()
		binary.BigEndian.PutUint16(b[6:], checksum(src, to.Addr(), b))
	} else if c = r.v6; c == nil {
		return
	}
	// Lost probes are normal, so errors are too.
	_, _ = c.WriteTo(b, &net.IPAddr{IP: to.Addr().AsSlice()})
}

func checksum(src, dst netip.Addr, udp []byte) uint16 {
	sum := uint32(17) + uint32(len(udp))
	add := func(b []byte) {
		for i := 0; i+1 < len(b); i += 2 {
			sum += uint32(b[i])<<8 | uint32(b[i+1])
		}
		if len(b)%2 == 1 {
			sum += uint32(b[len(b)-1]) << 8
		}
	}
	add(src.AsSlice())
	add(dst.AsSlice())
	add(udp)
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	if c := ^uint16(sum); c != 0 {
		return c
	}
	return 0xffff
}

func unmap(a netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(a.Addr().Unmap(), a.Port()) }
