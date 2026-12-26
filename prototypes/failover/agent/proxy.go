package main

import (
	"io"
	"net"
	"sync"
	"time"
)

// walProxy is the only route by which the local standby receives WAL. Its
// primary_conninfo always points here. Cutting it is therefore definitive: once
// Cut returns, the old primary cannot get another confirmation from us, no
// matter what Postgres is doing or how late a config reload would be handled.
type walProxy struct {
	mu     sync.Mutex
	target string
	conns  map[net.Conn]struct{}
}

func (p *walProxy) Serve(addr string) error {
	p.conns = map[net.Conn]struct{}{}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.handle(c)
		}
	}()
	return nil
}

func (p *walProxy) handle(down net.Conn) {
	defer down.Close()
	p.mu.Lock()
	target := p.target
	p.mu.Unlock()
	if target == "" {
		return
	}
	up, err := net.DialTimeout("tcp", target, 2*time.Second)
	if err != nil {
		return
	}
	defer up.Close()
	p.mu.Lock()
	if p.target != target { // changed while dialing
		p.mu.Unlock()
		return
	}
	p.conns[up], p.conns[down] = struct{}{}, struct{}{}
	p.mu.Unlock()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, down); done <- struct{}{} }()
	go func() { _, _ = io.Copy(down, up); done <- struct{}{} }()
	<-done
	p.mu.Lock()
	delete(p.conns, up)
	delete(p.conns, down)
	p.mu.Unlock()
}

func (p *walProxy) Target() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.target
}

func (p *walProxy) Cut() { p.Point("") }

func (p *walProxy) Point(target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.target == target {
		return
	}
	p.target = target
	for c := range p.conns {
		if t, ok := c.(*net.TCPConn); ok {
			_ = t.SetLinger(0) // drop unsent confirmations
		}
		_ = c.Close()
	}
	p.conns = map[net.Conn]struct{}{}
}
