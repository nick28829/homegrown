package network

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

// Device is the WireGuard interface of the private network.
const Device = "wg0"

// WireGuard's usual 1420 does not fit through many DSL and IPv6 connections,
// and routers do not reliably say so. 1280 fits through all of them.
const mtu = "1280"

// Keeps the router's mapping open while no agent runs. While one runs, its
// probes do that, because they use the same port.
var keepalive = 25 * time.Second

type wireguard struct{ *wgctrl.Client }

// openWireGuard creates the device, or takes over the one a previous agent
// left behind without interrupting its connections.
func openWireGuard(private wgtypes.Key, port int, address netip.Prefix) (*wireguard, error) {
	c, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	d, err := c.Device(Device)
	if err == nil && d.PrivateKey != private {
		if err := ip("link", "del", Device); err != nil {
			return nil, err
		}
	}
	if err != nil || d.PrivateKey != private {
		if err := ip("link", "add", Device, "type", "wireguard"); err != nil {
			return nil, err
		}
		if err := c.ConfigureDevice(Device, wgtypes.Config{PrivateKey: &private, ListenPort: &port}); err != nil {
			return nil, err
		}
	}
	if err := ip("addr", "replace", address.String(), "dev", Device); err != nil {
		return nil, err
	}
	return &wireguard{c}, ip("link", "set", Device, "up", "mtu", mtu)
}

// setPeers adds and removes peers. It does not touch the ones that stay.
func (w *wireguard) setPeers(peers map[int]*peer, subnet func(id int) netip.Prefix) error {
	d, err := w.Device(Device)
	if err != nil {
		return err
	}
	want := map[wgtypes.Key]bool{}
	for _, p := range peers {
		want[p.public] = true
	}
	var change []wgtypes.PeerConfig
	have := map[wgtypes.Key]bool{}
	for _, p := range d.Peers {
		have[p.PublicKey] = true
		if !want[p.PublicKey] {
			change = append(change, wgtypes.PeerConfig{PublicKey: p.PublicKey, Remove: true})
		}
	}
	for _, p := range peers {
		if !have[p.public] {
			s := subnet(p.ID)
			change = append(change, wgtypes.PeerConfig{
				PublicKey:  p.public,
				AllowedIPs: []net.IPNet{{IP: s.Addr().AsSlice(), Mask: net.CIDRMask(s.Bits(), 32)}},
			})
		}
	}
	if len(change) == 0 {
		return nil
	}
	return w.ConfigureDevice(Device, wgtypes.Config{Peers: change})
}

type wgPeer struct {
	endpoint  netip.AddrPort
	connected bool
}

func (w *wireguard) status() map[wgtypes.Key]wgPeer {
	d, err := w.Device(Device)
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
	err := w.ConfigureDevice(Device, wgtypes.Config{Peers: []wgtypes.PeerConfig{{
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
