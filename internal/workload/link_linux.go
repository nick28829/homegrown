package workload

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

// router is the address of the server on every container's link. All packets go
// to the server, which forwards them if the firewall allows it.
var router = netip.MustParseAddr("169.254.1.1")

// The private network's size, so that packets never have to be split.
const mtu = 1280

func ipNet(a netip.Addr) *net.IPNet {
	return &net.IPNet{IP: a.AsSlice(), Mask: net.CIDRMask(32, 32)}
}

// attach connects a container that was created but not started yet.
func attach(pid int, c Container) error {
	name := fmt.Sprintf("%s%d", linkPrefix, c.Slot)
	if old, err := netlink.LinkByName(name); err == nil {
		if err := netlink.LinkDel(old); err != nil {
			return fmt.Errorf("network: %w", err)
		}
	}
	ns, err := netns.GetFromPid(pid)
	if err != nil {
		return fmt.Errorf("network: %w", err)
	}
	defer func() { _ = ns.Close() }()
	if err := errors.Join(outside(name, ns, c), inside(ns, c)); err != nil {
		return fmt.Errorf("network: %w", err)
	}
	return nil
}

func outside(name string, ns netns.NsHandle, c Container) error {
	attrs := netlink.NewLinkAttrs()
	attrs.Name, attrs.MTU = name, mtu
	link := &netlink.Veth{LinkAttrs: attrs, PeerName: "eth0", PeerNamespace: netlink.NsFd(ns)}
	if err := netlink.LinkAdd(link); err != nil {
		return err
	}
	// The container cannot pretend to have another address.
	if err := os.WriteFile("/proc/sys/net/ipv4/conf/"+name+"/rp_filter", []byte("1"), 0o600); err != nil {
		return err
	}
	if err := netlink.AddrAdd(link, &netlink.Addr{IPNet: ipNet(router)}); err != nil {
		return err
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return err
	}
	return netlink.RouteReplace(&netlink.Route{
		LinkIndex: link.Index, Dst: ipNet(c.Address), Scope: netlink.SCOPE_LINK, Src: c.Gateway.AsSlice(),
	})
}

func inside(ns netns.NsHandle, c Container) error {
	h, err := netlink.NewHandleAt(ns)
	if err != nil {
		return err
	}
	defer h.Close()
	lo, err := h.LinkByName("lo")
	if err != nil {
		return err
	}
	if err := h.LinkSetUp(lo); err != nil {
		return err
	}
	link, err := h.LinkByName("eth0")
	if err != nil {
		return err
	}
	if err := h.LinkSetMTU(link, mtu); err != nil {
		return err
	}
	if err := h.AddrAdd(link, &netlink.Addr{IPNet: ipNet(c.Address)}); err != nil {
		return err
	}
	if err := h.LinkSetUp(link); err != nil {
		return err
	}
	return h.RouteAdd(&netlink.Route{
		LinkIndex: link.Attrs().Index, Gw: router.AsSlice(), Flags: int(netlink.FLAG_ONLINK),
	})
}
