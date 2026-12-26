package main

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"os/exec"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const device = "wg0"

// WireGuard's usual 1420 does not fit through many DSL and IPv6 connections,
// and routers do not reliably say so. 1280 fits through all of them.
var mtu = "1280"

// Keeps the router's mapping open while no agent runs. While one runs, its
// probes do that, because they use the same port.
var keepalive = 25 * time.Second

type wireguard struct{ *wgctrl.Client }

func init() {
	if unsafe == "bigmtu" {
		mtu = "1420"
	}
}

// openWireGuard creates the device, or takes over the one a previous agent
// left behind without interrupting its connections.
func openWireGuard(slot int, private wgtypes.Key, port int, peers map[int]*peer) (*wireguard, error) {
	c, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	w := &wireguard{c}
	existing := map[wgtypes.Key]bool{}
	if d, err := c.Device(device); err == nil {
		for _, p := range d.Peers {
			existing[p.PublicKey] = true
		}
	} else if err := ip("link", "add", device, "type", "wireguard"); err != nil {
		return nil, err
	}
	var add []wgtypes.PeerConfig
	for _, p := range peers {
		if !existing[p.public] {
			add = append(add, wgtypes.PeerConfig{
				PublicKey:  p.public,
				AllowedIPs: []net.IPNet{{IP: net.IPv4(10, 90, byte(p.Slot), 0), Mask: net.CIDRMask(24, 32)}},
			})
		}
	}
	if len(existing) == 0 {
		if err := c.ConfigureDevice(device, wgtypes.Config{PrivateKey: &private, ListenPort: &port}); err != nil {
			return nil, err
		}
		if err := ip("addr", "replace", fmt.Sprintf("10.90.%d.1/16", slot), "dev", device); err != nil {
			return nil, err
		}
	}
	if err := c.ConfigureDevice(device, wgtypes.Config{Peers: add}); err != nil {
		return nil, err
	}
	return w, ip("link", "set", device, "up", "mtu", mtu)
}

type wgPeer struct {
	endpoint  netip.AddrPort
	connected bool
}

func (w *wireguard) status() map[wgtypes.Key]wgPeer {
	d, err := w.Device(device)
	if err != nil {
		log.Print(err)
		return nil
	}
	m := map[wgtypes.Key]wgPeer{}
	for _, p := range d.Peers {
		s := wgPeer{connected: !p.LastHandshakeTime.IsZero()}
		if p.Endpoint != nil {
			s.endpoint = unmap(p.Endpoint.AddrPort())
		}
		m[p.PublicKey] = s
	}
	return m
}

func (w *wireguard) setEndpoint(key wgtypes.Key, to netip.AddrPort) {
	// Setting the keepalive for the first time also starts the handshake.
	err := w.ConfigureDevice(device, wgtypes.Config{Peers: []wgtypes.PeerConfig{{
		PublicKey: key, UpdateOnly: true,
		Endpoint: net.UDPAddrFromAddrPort(to), PersistentKeepaliveInterval: &keepalive,
	}}})
	if err != nil {
		log.Printf("set endpoint %v: %v", to, err)
	}
}

func ip(args ...string) error {
	if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("ip %v: %v: %s", args, err, out)
	}
	return nil
}
