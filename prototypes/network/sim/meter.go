package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/vishvananda/netlink"
)

// A meter keeps traffic running between two servers: a UDP packet every 10 ms
// and one TCP connection that must survive the whole scenario.
type meter struct {
	from, to *node
	udp      net.Conn
	tcp      net.Conn

	mu     sync.Mutex
	last   time.Time
	gap    time.Duration // longest time without an answer
	sent   int
	got    int
	tcpGap time.Duration
	tcpAt  time.Time
	tcpErr error
	closed bool
	noTCP  bool
}

func (n *node) echo() {
	n.w.inNS(n.name, func() error {
		u, err := net.ListenPacket("udp4", ":7")
		if err != nil {
			return err
		}
		go func() {
			buf := make([]byte, 65536)
			for {
				k, a, err := u.ReadFrom(buf)
				if errors.Is(err, net.ErrClosed) {
					return
				}
				if err == nil {
					_, _ = u.WriteTo(buf[:k], a)
				}
			}
		}()
		l, err := net.Listen("tcp4", ":7")
		if err != nil {
			return err
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
			}
		}()
		return nil
	})
}

func (w *world) measure(from, to *node) *meter {
	m := &meter{from: from, to: to}
	w.inNS(from.name, func() (err error) {
		if m.udp, err = net.Dial("udp4", to.ip()+":7"); err != nil {
			return err
		}
		m.tcp, err = net.DialTimeout("tcp4", to.ip()+":7", 10*time.Second)
		return err
	})
	w.meters = append(w.meters, m)
	m.last, m.tcpAt = time.Now(), time.Now()
	marker := append([]byte("PLAINTEXT-MARKER"), make([]byte, 16)...)
	go func() {
		for i := uint64(0); ; i++ {
			m.mu.Lock()
			if m.closed {
				m.mu.Unlock()
				return
			}
			m.sent++
			m.gap = max(m.gap, time.Since(m.last))
			m.tcpGap = max(m.tcpGap, time.Since(m.tcpAt))
			m.mu.Unlock()
			_, _ = m.udp.Write(marker)
			if i%5 == 0 && !m.isUDPOnly() {
				if _, err := m.tcp.Write(binary.BigEndian.AppendUint64(nil, i/5)); err != nil {
					m.setErr(err)
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	go func() {
		buf := make([]byte, 100)
		for {
			_, err := m.udp.Read(buf)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			m.mu.Lock()
			if err == nil {
				m.gap = max(m.gap, time.Since(m.last))
				m.last = time.Now()
				m.got++
			}
			m.mu.Unlock()
		}
	}()
	go func() {
		buf := make([]byte, 8)
		for i := uint64(0); ; i++ {
			if _, err := io.ReadFull(m.tcp, buf); err != nil {
				m.setErr(err)
				return
			}
			if got := binary.BigEndian.Uint64(buf); got != i {
				m.setErr(fmt.Errorf("answer %d instead of %d", got, i))
				return
			}
			m.mu.Lock()
			m.tcpGap = max(m.tcpGap, time.Since(m.tcpAt))
			m.tcpAt = time.Now()
			m.mu.Unlock()
		}
	}()
	return m
}

// udpOnly ends the TCP connection, for faults that no connection survives.
func (m *meter) udpOnly() {
	m.mu.Lock()
	m.noTCP = true
	m.mu.Unlock()
	_ = m.tcp.Close()
}

func (m *meter) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tcpErr == nil && !m.closed && !m.noTCP {
		m.tcpErr = err
	}
}

func (m *meter) isUDPOnly() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.noTCP
}

func (m *meter) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gap, m.tcpGap = time.Since(m.last), time.Since(m.tcpAt)
}

func (m *meter) longest() (udp, tcp time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.noTCP {
		return max(m.gap, time.Since(m.last)), 0
	}
	return max(m.gap, time.Since(m.last)), max(m.tcpGap, time.Since(m.tcpAt))
}

func (m *meter) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	_ = m.udp.Close()
	_ = m.tcp.Close()
}

// bigPackets sends the largest packets that fit into the tunnel, and a file.
func (w *world) bigPackets(from, to *node) {
	data := make([]byte, 1<<20)
	_, _ = rand.Read(data)
	w.inNS(from.name, func() error {
		c, err := net.Dial("udp4", to.ip()+":7")
		if err != nil {
			return err
		}
		defer c.Close()
		big, buf := data[:1280-28], make([]byte, 2000)
		ok := false
		for i := 0; i < 5 && !ok; i++ {
			_, _ = c.Write(big)
			_ = c.SetReadDeadline(time.Now().Add(time.Second))
			n, err := c.Read(buf)
			ok = err == nil && bytes.Equal(buf[:n], big)
		}
		if !ok {
			w.fail("%s to %s: a packet of full size does not get through", from.name, to.name)
		}
		t, err := net.DialTimeout("tcp4", to.ip()+":7", 5*time.Second)
		if err != nil {
			return err
		}
		defer t.Close()
		_ = t.SetDeadline(time.Now().Add(20 * time.Second))
		go func() { _, _ = t.Write(data) }()
		got := make([]byte, len(data))
		if _, err := io.ReadFull(t, got); err != nil || !bytes.Equal(got, data) {
			w.fail("%s to %s: transfer of 1 MB failed: %v", from.name, to.name, err)
		}
		return nil
	})
}

// speed measures one TCP connection for two seconds, in Gbit/s.
func (w *world) speed(from, to *node) float64 {
	var total int64
	w.inNS(to.name, func() error {
		l, err := net.Listen("tcp4", ":9")
		if err != nil {
			return err
		}
		go func() {
			c, err := l.Accept()
			_ = l.Close()
			if err == nil {
				_, _ = io.Copy(io.Discard, c)
				_ = c.Close()
			}
		}()
		return nil
	})
	var took time.Duration
	w.inNS(from.name, func() error {
		c, err := net.Dial("tcp4", to.ip()+":9")
		if err != nil {
			return err
		}
		buf := make([]byte, 1<<17)
		start := time.Now()
		for time.Since(start) < 2*time.Second {
			n, err := c.Write(buf)
			if err != nil {
				return err
			}
			total += int64(n)
		}
		took = time.Since(start)
		return c.Close()
	})
	return float64(total) * 8 / took.Seconds() / 1e9
}

func readCounters(device string) (int64, error) {
	l, err := netlink.LinkByName(device)
	if err != nil {
		return 0, err
	}
	s := l.Attrs().Statistics
	return int64(s.RxBytes + s.TxBytes), nil
}

// reach waits for the first answer through the tunnel.
func (w *world) reach(from, to *node) {
	w.inNS(from.name, func() error {
		c, err := net.Dial("udp4", to.ip()+":7")
		if err != nil {
			return err
		}
		defer c.Close()
		buf := make([]byte, 10)
		for start := time.Now(); time.Since(start) < 15*time.Second; {
			_, _ = c.Write([]byte("hello"))
			_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			if _, err := c.Read(buf); err == nil {
				return nil
			}
		}
		w.fail("%s to %s: no traffic after 15s", from.name, to.name)
		return nil
	})
}
