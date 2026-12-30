//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"homegrown.tech/internal/garden"
)

// data checks what must not get lost or happen twice: volumes, secrets and
// runs of tasks.
func data(w *world) {
	vm, home, pi := three(w)
	all := map[string]*node{"vm": vm, "home": home, "pi": pi}
	ok := func(n *node, input string, args ...string) string {
		out, err := n.typed(input, args...)
		must(err)
		return out
	}
	app := func(n *node, name string) garden.AppStatus {
		for _, a := range apps(n) {
			if a.Name == name {
				return a
			}
		}
		return garden.AppStatus{}
	}
	ok(vm, "first", "secret", "set", "key")
	deploy := func(n *node, image string) {
		ok(n, "", "deploy", "db", "--image", image, "--port", "80", "--volume", "data=/data", "--secret", "KEY=key")
	}
	deploy(vm, "v1")
	w.ready(vm, "db", "v1", 1, 40*time.Second)
	at := where(vm, "db")[0]
	owner, ask := all[at], vm
	if owner == vm {
		ask = home
	}
	files := func() int {
		found, _ := filepath.Glob(owner.dir("data/volumes/*/data/*"))
		return len(found)
	}
	output := func() string {
		c := app(ask, "db").Replicas
		if len(c) != 1 {
			return ""
		}
		out, _ := ask.cli("logs", c[0].ID)
		return out
	}
	if files() != 1 || !strings.Contains(output(), "KEY=first") {
		w.fail("the container has %d files and the variables %q", files(), output())
	}
	// Nothing may start without the data, and it is there afterwards.
	owner.crash()
	time.Sleep(60 * time.Second)
	if got := where(ask, "db"); len(got) != 1 || got[0] != at {
		w.fail("without its server, the app with a volume is on %v", got)
	}
	ok(ask, "second", "secret", "set", "key") // the key for secrets survives as well
	owner.powerOn()
	w.within("the new value arrives", 60*time.Second, func() bool { return strings.Contains(output(), "KEY=second") })
	if files() != 2 {
		w.fail("the volume has %d files instead of 2", files())
	}
	if _, err := ask.cli("remove", at); err == nil || !strings.Contains(err.Error(), "volumes") {
		w.fail("a server with volumes was removed: %v", err)
	}

	ok(ask, "", "deploy", "job", "--image", "v1", "--schedule", "manual")
	ran := func(n *node) (string, bool) {
		if r := app(n, "job").State.Runs; len(r) > 0 && !r[0].Ended.IsZero() {
			return r[0].Message, r[0].OK
		}
		return "running", false
	}
	ok(ask, "", "run", "job")
	w.within("the task ran", 30*time.Second, func() bool { _, good := ran(ask); return good })
	// The control plane and the server of the task restart during a run.
	ok(ask, "", "run", "job")
	w.within("the task runs", 20*time.Second, func() bool {
		r := app(ask, "job").State.Runs
		return len(r) == 2 && r[0].Ended.IsZero()
	})
	time.Sleep(2 * time.Second)
	busy := app(ask, "job").Replicas[0].Node
	all[busy].crash()
	other := vm
	if busy == "vm" {
		other = pi
	}
	d := w.within("the interrupted run is known", 100*time.Second, func() bool {
		r := app(other, "job").State.Runs
		return len(r) == 2 && !r[0].Ended.IsZero()
	})
	why, _ := ran(other)
	w.fact("interrupted run noticed after %.0fs: %s", d.Seconds(), why)
	all[busy].powerOn()
	time.Sleep(10 * time.Second)
	if n := len(app(other, "job").State.Runs); n != 2 {
		w.fail("%d runs instead of 2", n)
	}

	ok(other, "", "delete", "db")
	ok(other, "", "volume", "remove", "db")
	w.within("the data is put aside", 40*time.Second, func() bool {
		found, _ := os.ReadDir(owner.dir("data/volumes"))
		return len(found) == 1 && strings.HasPrefix(found[0].Name(), "deleted-")
	})
}

// certificates replaces the certificates of all servers while they work.
func certificates(w *world) {
	vm, home, pi := three(w)
	hashes := func() map[string]string {
		all := map[string]string{}
		if st, err := vm.status(); err == nil {
			for _, n := range st.Nodes {
				if n.NextCertHash == "" {
					all[n.Name] = n.CertHash
				}
			}
		}
		return all
	}
	before := hashes()
	for _, n := range []*node{vm, home, pi} {
		must(os.WriteFile(n.dir("host/renew"), nil, 0o600))
	}
	w.within("all servers use new certificates", 40*time.Second, func() bool {
		now := hashes()
		for name, h := range before {
			if now[name] == "" || now[name] == h {
				return false
			}
		}
		return true
	})
	// They still work after a restart, and etcd uses them for new connections.
	for _, n := range []*node{home, vm, pi} {
		n.crash()
		n.powerOn()
		w.settle(home, 60*time.Second, "vm", "home", "pi")
	}
}

// recovery loses two of three servers and continues on the last one.
func recovery(w *world) {
	vm, home, pi := three(w)
	must2(vm.cli("deploy", "web", "--image", "v1", "--port", "80", "--replicas", "3"))
	w.ready(vm, "web", "v1", 3, 40*time.Second)
	if _, err := home.cli("recover", "--yes"); err == nil {
		w.fail("a working control plane was replaced")
	}
	vm.crash()
	pi.crash()
	time.Sleep(15 * time.Second)
	if _, err := home.cli("token"); err == nil {
		w.fail("one of three servers decides alone")
	}
	must2(home.cli("recover", "--yes"))
	w.within("the last server decides alone", 40*time.Second, func() bool {
		_, err := home.cli("deploy", "web", "--image", "v2", "--port", "80", "--replicas", "2")
		return err == nil
	})
	w.ready(home, "web", "v2", 2, 100*time.Second)
	// The others come back at the same time and would have a majority.
	vm.powerOn()
	pi.powerOn()
	w.settle(home, 100*time.Second, "vm", "home", "pi")
	for _, n := range []*node{vm, pi, home} {
		if got := images(n, "web"); got != "v2" {
			w.fail("%s says that %s runs", n.name, got)
		}
	}
}

func must2(_ string, err error) { must(err) }

func images(n *node, name string) string {
	for _, a := range apps(n) {
		if a.Name == name {
			return a.Spec.Image
		}
	}
	return "nothing"
}
