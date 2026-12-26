package main

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"time"

	"homegrown.tech/internal/garden"
)

type scenario struct {
	name string
	run  func(*world)
}

// three builds a garden from a VM and two servers at different homes.
func three(w *world, args ...string) (vm, home, pi *node) {
	vm, home, pi = w.vm("vm", 1), w.home("home", 1), w.home("pi", 2)
	vm.init(args...)
	home.join(vm)
	pi.join(vm)
	d := w.settle(vm, 60*time.Second, "vm", "home", "pi")
	w.fact("grew to 3 voters in %.0fs", d.Seconds())
	return vm, home, pi
}

// works checks that the control plane accepts changes on a server.
func (w *world) works(n *node, limit time.Duration) time.Duration {
	return w.within("changes are possible on "+n.name, limit, func() bool {
		_, err := n.cli("token")
		return err == nil
	})
}

var scenarios = []scenario{
	{"lose any server", func(w *world) {
		vm, home, pi := three(w)
		out, err := vm.cli("status")
		must(err)
		if !strings.Contains(out, "survives losing any one server") {
			w.fail("status does not say that the garden is safe:\n%s", out)
		}
		for i, n := range []*node{vm, home, pi} {
			other := []*node{home, pi, vm}[i]
			n.crash()
			d := w.works(other, 20*time.Second)
			w.within(n.name+" is reported as away", 40*time.Second, func() bool {
				st, err := other.status()
				if err != nil {
					return false
				}
				for _, s := range st.Nodes {
					if s.Name == n.name {
						return !s.Alive
					}
				}
				return false
			})
			w.fact("without %s: %.1fs", n.name, d.Seconds())
			n.powerOn()
			w.settle(other, 40*time.Second, "vm", "home", "pi")
		}
	}},
	{"restart for updates", func(w *world) {
		vm, home, pi := three(w, "--window", "never")
		all := []*node{vm, home, pi}
		for _, n := range all {
			must(os.WriteFile(n.dir("host/reboot-required"), nil, 0o600))
		}
		time.Sleep(10 * time.Second)
		for _, n := range all {
			if _, err := os.Stat(n.dir("host/rebooting")); err == nil {
				w.fail("%s restarts outside the window", n.name)
			}
		}
		_, err := vm.cli("window", "always")
		must(err)
		restarted := map[string]int{}
		var order []string
		var longest, since time.Duration
		start := time.Now()
		for len(restarted) < 3 || since < 15*time.Second {
			if time.Since(start) > 3*time.Minute {
				must(errors.New("not all servers restarted"))
			}
			var now []*node
			for _, n := range all {
				if _, err := os.Stat(n.dir("host/rebooting")); err == nil {
					now = append(now, n)
				}
			}
			if len(now) > 1 {
				w.fail("%d servers restart at the same time", len(now))
			}
			for _, n := range now {
				since = 0
				restarted[n.name]++
				order = append(order, n.name)
				w.logf("%s restarts", n.name)
				n.stopAgent(syscall.SIGTERM) // as systemd does
				w.sh(n.name, "ip link del wg0")
				must(os.Remove(n.dir("host/reboot-required")))
				other := all[0]
				if other == n {
					other = all[1]
				}
				longest = max(longest, w.works(other, 20*time.Second))
				time.Sleep(8 * time.Second)
				must(os.Remove(n.dir("host/rebooting")))
				n.powerOn()
			}
			time.Sleep(200 * time.Millisecond)
			since += 200 * time.Millisecond
		}
		for name, n := range restarted {
			if n != 1 {
				w.fail("%s restarted %d times", name, n)
			}
		}
		w.settle(vm, 40*time.Second, "vm", "home", "pi")
		w.fact("order %s, control plane away for at most %.1fs", strings.Join(order, ", "), longest.Seconds())
	}},
	{"replace a lost server", func(w *world) {
		vm, home, pi := three(w, "--replace-after", "15s")
		spare := w.vm("spare", 2)
		spare.join(vm)
		w.settle(vm, 20*time.Second, "vm", "home", "pi")
		if _, err := spare.cli("token"); err == nil || !strings.Contains(err.Error(), "vm") {
			w.fail("a server without a vote should name others: %v", err)
		}
		if _, err := spare.status(); err != nil {
			w.fail("status on a server without a vote: %v", err)
		}
		home.crash()
		d := w.within("spare votes instead of home", 90*time.Second, func() bool {
			st, err := vm.status()
			return err == nil && voters(st) == "vm pi spare"
		})
		w.fact("replaced after %.0fs", d.Seconds())
		home.powerOn()
		w.settle(vm, 40*time.Second, "vm", "pi", "spare")
		w.within("home deletes its old data", 20*time.Second, func() bool {
			_, err := os.Stat(home.dir("data/etcd"))
			return errors.Is(err, os.ErrNotExist)
		})
		// The garden must still survive losing one.
		pi.crash()
		w.works(spare, 20*time.Second)
	}},
	{"remove servers", func(w *world) {
		vm, home, pi := three(w)
		if _, err := vm.cli("remove", "vm"); err == nil {
			w.fail("a server could remove itself")
		}
		_, err := vm.cli("remove", "pi")
		must(err)
		w.settle(vm, 40*time.Second, "vm")
		w.within("pi loses its connection", 20*time.Second, func() bool {
			_, err := pi.status()
			return err != nil
		})
		// The same server can come back after a reset.
		pi.crash()
		must(os.RemoveAll(pi.dir("data")))
		pi.newBoot()
		pi.join(vm)
		w.settle(vm, 60*time.Second, "vm", "home", "pi")
		// The first server is still the leader. Remove it as well.
		if st, err := home.status(); err != nil || st.Nodes[0].ID != st.Leader {
			w.fail("the leader is not the server to remove: %v", err)
		}
		_, err = home.cli("remove", "vm")
		must(err)
		d := w.within("one of two servers votes", 60*time.Second, func() bool {
			st, err := home.status()
			return err == nil && len(st.Nodes) == 2 && (healthy(st, "home") || healthy(st, "pi"))
		})
		w.fact("leader removed after %.1fs", d.Seconds())
	}},
	{"power cut", func(w *world) {
		vm, home, pi := three(w)
		for _, n := range []*node{vm, home, pi} {
			n.crash()
		}
		// They come back one after another. One alone cannot decide anything.
		home.powerOn()
		time.Sleep(8 * time.Second)
		out, err := home.cli("status")
		if err == nil || !strings.Contains(out, "vm") {
			w.fail("a single server should show what it knows and an error: %v\n%s", err, out)
		}
		vm.powerOn()
		d := w.works(vm, 40*time.Second)
		w.fact("2 of 3 work after %.1fs", d.Seconds())
		pi.powerOn()
		w.settle(vm, 40*time.Second, "vm", "home", "pi")
	}},
	{"join tokens", func(w *world) {
		vm, home, pi := w.vm("vm", 1), w.home("home", 1), w.home("pi", 2)
		other := w.vm("other", 9)
		vm.init()
		other.init()
		t := vm.token()
		if _, err := home.cli("join", "--name", "vm", "--force", "--no-start", t); err == nil {
			w.fail("two servers have the same name")
		}
		_, err := home.cli("join", "--name", "home", "--force", "--no-start", t)
		must(err)
		home.startAgent()
		if _, err := pi.cli("join", "--name", "pi", "--force", "--no-start", t); err == nil || !strings.Contains(err.Error(), "already used") {
			w.fail("a token worked twice: %v", err)
		}
		// A token whose address leads to another garden.
		parsed, err := garden.ParseToken(vm.token())
		must(err)
		parsed.Addresses = []string{"5.0.0.9:7443"}
		if _, err := pi.cli("join", "--name", "pi", "--force", "--no-start", parsed.String()); err == nil || !strings.Contains(err.Error(), "another garden") {
			w.fail("pi trusted another garden: %v", err)
		}
		// Joins at the same moment get different numbers.
		late := w.vm("late", 3)
		t1, t2 := vm.token(), vm.token()
		done := make(chan error, 1)
		go func() {
			_, err := pi.cli("join", "--name", "pi", "--force", "--no-start", t1)
			done <- err
		}()
		_, err = late.cli("join", "--name", "late", "--force", "--no-start", t2)
		must(err)
		must(<-done)
		pi.startAgent()
		late.startAgent()
		w.within("4 servers are there", 40*time.Second, func() bool {
			st, err := vm.status()
			if err != nil || len(st.Nodes) != 4 {
				return false
			}
			ids := map[int]bool{}
			for _, n := range st.Nodes {
				ids[n.ID] = true
				if !n.Alive {
					return false
				}
			}
			return len(ids) == 4
		})
	}},
	{"join through any server", func(w *world) {
		// The control plane stays at home, but new servers only reach the VM.
		home, vm, pi := w.home("home", 1), w.vm("vm", 1), w.home("pi", 2)
		// The first join needs a way to home, for example port forwarding.
		w.sh("home-r", `nft insert rule ip filter in iifname "up0" tcp dport 7443 accept
nft insert rule ip filter pass iifname "up0" tcp dport 7443 accept
nft add chain ip nat pre '{ type nat hook prerouting priority dstnat; }'
nft add rule ip nat pre iifname "up0" tcp dport 7443 dnat to 192.168.1.10`)
		home.init("--public", "none")
		t, err := garden.ParseToken(home.token())
		must(err)
		t.Addresses = []string{"6.0.0.1:7443"}
		_, err = vm.cli("join", "--name", "vm", "--force", "--no-start", t.String())
		must(err)
		vm.startAgent()
		w.within("vm is there", 30*time.Second, func() bool {
			st, err := home.status()
			return err == nil && len(st.Nodes) == 2 && st.Nodes[1].Alive
		})
		w.sh("home-r", "nft flush chain ip nat pre")
		pi.join(home)
		w.settle(home, 60*time.Second, "home", "vm", "pi")
	}},
}

func voters(st garden.Status) string {
	var names []string
	for _, n := range st.Nodes {
		if n.Voter {
			names = append(names, n.Name)
		}
	}
	return strings.Join(names, " ")
}
