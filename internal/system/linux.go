package system

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// OSRelease returns a field of /etc/os-release.
func OSRelease(field string) string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	for s := bufio.NewScanner(f); s.Scan(); {
		if v, ok := strings.CutPrefix(s.Text(), field+"="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

func readLine(file string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// BootID changes with every start of the server.
func BootID() string { return readLine("/proc/sys/kernel/random/boot_id") }

// Kernel returns the version of the running kernel.
func Kernel() string { return readLine("/proc/sys/kernel/osrelease") }

// RebootRequired reports whether an update only takes effect after a restart.
func RebootRequired() bool {
	_, err := os.Stat("/run/reboot-required")
	return err == nil
}

// Reboot restarts the server.
func Reboot() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "systemctl", "reboot").CombinedOutput(); err != nil {
		return fmt.Errorf("restart: %w: %s", err, out)
	}
	return nil
}

// SlowDisk reports whether a directory is on an SD card.
func SlowDisk(dir string) bool {
	return strings.HasPrefix(filepath.Base(mountSource(dir)), "mmcblk")
}

func mountSource(dir string) string {
	out, err := exec.Command("findmnt", "-n", "-o", "SOURCE", "-T", dir).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// Addresses returns this server's own addresses, without those of containers
// and of the private network.
func Addresses(skip string) []netip.Addr {
	var all []netip.Addr
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if i.Name == skip || i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 ||
			strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "veth") {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Unmap().IsGlobalUnicast() {
				all = append(all, p.Addr().Unmap())
			}
		}
	}
	return all
}

// PublicAddresses returns the addresses under which anyone can reach this
// server. A public IPv6 address alone does not count, because home routers
// usually block connections to it.
func PublicAddresses(skip string) []netip.Addr {
	var public []netip.Addr
	v4 := false
	for _, a := range Addresses(skip) {
		if !a.IsPrivate() && !carrierNAT.Contains(a) {
			public = append(public, a)
			v4 = v4 || a.Is4()
		}
	}
	if !v4 {
		return nil
	}
	return public
}

// Problem is a reason not to install Homegrown on this server.
type Problem struct {
	Text  string
	Fatal bool // cannot be overridden
}

var supported = map[string]string{"debian 13": "", "ubuntu 24.04": "", "ubuntu 26.04": ""}

// CheckServer looks for reasons why Homegrown should not take over a server.
func CheckServer(tcp []int, udp []int) []Problem {
	var all []Problem
	add := func(fatal bool, format string, args ...any) {
		all = append(all, Problem{fmt.Sprintf(format, args...), fatal})
	}
	if os.Geteuid() != 0 {
		add(true, "run this as root, for example with sudo")
		return all
	}
	id := OSRelease("ID") + " " + OSRelease("VERSION_ID")
	if _, ok := supported[id]; !ok {
		add(false, "%s is not supported, only Debian 13, Ubuntu 24.04 and Ubuntu 26.04", OSRelease("PRETTY_NAME"))
	}
	if mb := MemoryMB(); mb > 0 && mb < 900 {
		add(false, "the server has %d MB of memory, at least 1 GB is needed", mb)
	}
	for _, p := range tcp {
		if l, err := net.Listen("tcp", ":"+strconv.Itoa(p)); err != nil {
			add(true, "TCP port %d is already in use", p)
		} else {
			_ = l.Close()
		}
	}
	for _, p := range udp {
		if l, err := net.ListenPacket("udp", ":"+strconv.Itoa(p)); err != nil {
			add(true, "UDP port %d is already in use", p)
		} else {
			_ = l.Close()
		}
	}
	for _, unit := range []string{"docker", "k3s", "kubelet", "podman", "postgresql", "nginx", "apache2", "mysql"} {
		if exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil {
			add(false, "%s is running. Homegrown is made for servers without other workloads", unit)
		}
	}
	return all
}

// MemoryMB returns how much memory the server has, or 0 if that is unknown.
func MemoryMB() int {
	for l := range strings.Lines(readFile("/proc/meminfo")) {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "MemTotal:" {
			kb, _ := strconv.Atoi(f[1])
			return kb / 1024
		}
	}
	return 0
}

func readFile(name string) string {
	b, _ := os.ReadFile(name)
	return string(b)
}

// CheckRange reports whether this server already uses addresses of the range.
func CheckRange(garden netip.Prefix, skip string) error {
	out, err := exec.Command("ip", "-4", "route", "show", "table", "all").Output()
	if err != nil {
		return errors.New("cannot read the routes of this server")
	}
	for l := range strings.Lines(string(out)) {
		if strings.Contains(l, " dev "+skip+" ") {
			continue
		}
		for _, f := range strings.Fields(l)[:min(2, len(strings.Fields(l)))] {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				a, err := netip.ParseAddr(f)
				if err != nil {
					continue
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			if p.Bits() > 0 && p.Overlaps(garden) {
				return fmt.Errorf("this server already uses %s, which overlaps the garden's private range %s", p, garden)
			}
		}
	}
	return nil
}

// DiskFreeMB returns the space that is left where a directory is, or 0 if
// that is unknown.
func DiskFreeMB(dir string) int {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int(st.Bavail * uint64(st.Bsize) >> 20) //nolint:gosec // fits
}
