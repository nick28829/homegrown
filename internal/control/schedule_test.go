package control

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"homegrown.tech/internal/garden"
)

// sim runs the scheduler against servers that do what they are told.
type sim struct {
	t      *testing.T
	st     garden.Status
	a      apps
	now    time.Time
	broken map[string]bool // images that never work
	least  map[string]int  // fewest ready containers seen since reset
}

func newSim(t *testing.T, sites ...string) *sim {
	s := &sim{t: t, now: now, broken: map[string]bool{}, a: apps{States: map[string]garden.AppState{}}}
	for i, site := range sites {
		n := server(i+1, site, "")
		n.Name = fmt.Sprintf("n%d", i+1)
		n.Report.Arch, n.Report.MemoryMB = "amd64", 2048
		s.st.Nodes = append(s.st.Nodes, n)
	}
	return s
}

func (s *sim) deploy(name, image string, replicas int, change ...func(*garden.Spec)) {
	app := garden.App{Project: "p", Name: name, Replicas: replicas,
		Spec: garden.Spec{Image: image, Archs: []string{"amd64"}, MemoryMB: 128}}
	for _, f := range change {
		f(&app.Spec)
	}
	s.a.Apps = slices.DeleteFunc(s.a.Apps, func(o garden.App) bool { return o.Name == name })
	s.a.Apps = append(s.a.Apps, app)
	s.least = map[string]int{name: replicas}
}

// step runs the scheduler once and lets the servers act for 3 seconds.
func (s *sim) step() plan {
	p := schedule(s.st, s.a, s.now)
	s.a.Replicas = slices.DeleteFunc(s.a.Replicas, func(r garden.Replica) bool { return slices.Contains(p.remove, r.ID) })
	s.a.Replicas = append(s.a.Replicas, p.create...)
	for k, v := range p.states {
		s.a.States[k] = v
	}
	s.now = s.now.Add(3 * time.Second)
	for i := range s.st.Nodes {
		n := &s.st.Nodes[i]
		if !n.Alive {
			continue
		}
		n.Report.At = s.now
		before := n.Report.Replicas
		n.Report.Replicas = nil
		for _, r := range s.a.Replicas {
			if r.Node != n.ID {
				continue
			}
			state := garden.ReplicaState{ID: r.ID, Slot: r.Slot}
			if j := slices.IndexFunc(before, func(b garden.ReplicaState) bool { return b.ID == r.ID }); j >= 0 {
				state = before[j]
				if s.broken[r.Spec.Image] {
					state.Restarts++
					state.Message = "it ends with code 1"
				} else {
					state.Ready, state.Worked = true, true
				}
			}
			n.Report.Replicas = append(n.Report.Replicas, state)
		}
	}
	for name, least := range s.least {
		s.least[name] = min(least, s.ready(name, ""))
	}
	return p
}

func (s *sim) ready(name, image string) (count int) {
	for _, r := range s.a.Replicas {
		n := s.st.Nodes[r.Node-1]
		for _, st := range n.Report.Replicas {
			if st.ID == r.ID && r.App == name && n.Alive && st.Ready && (image == "" || r.Spec.Image == image) {
				count++
			}
		}
	}
	return count
}

// settle runs until nothing changes any more.
func (s *sim) settle() {
	s.t.Helper()
	quiet := 0
	for range 200 {
		if s.step().empty() {
			quiet++
		} else {
			quiet = 0
		}
		if quiet == 8 {
			return
		}
	}
	s.t.Fatal("the scheduler does not come to rest")
}

// where lists the servers of an app's containers.
func (s *sim) where(name string) string {
	var all []string
	for _, r := range s.a.Replicas {
		if r.App == name {
			all = append(all, fmt.Sprint(r.Node))
		}
	}
	slices.Sort(all)
	return strings.Join(all, " ")
}

func (s *sim) want(name, where string) {
	s.t.Helper()
	if got := s.where(name); got != where {
		s.t.Errorf("%s runs on %q, want %q", name, got, where)
	}
}

func TestSpread(t *testing.T) {
	s := newSim(t, "a", "a", "b")
	s.deploy("web", "v1", 2)
	s.settle()
	s.want("web", "1 3") // both sites
	s.deploy("web", "v1", 4)
	s.settle()
	s.want("web", "1 2 3 3")
	s.deploy("web", "v1", 1)
	s.settle()
	if len(s.a.Replicas) != 1 {
		t.Errorf("%d containers are left", len(s.a.Replicas))
	}
	s.a.Apps = nil
	s.settle()
	s.want("web", "")
}

func TestUpdateKeepsContainersReady(t *testing.T) {
	for _, replicas := range []int{1, 2, 3} {
		s := newSim(t, "a", "a", "a")
		s.deploy("web", "v1", replicas)
		s.settle()
		s.deploy("web", "v2", replicas)
		s.settle()
		if s.ready("web", "v2") != replicas || len(s.a.Replicas) != replicas {
			t.Errorf("%d replicas: %d new ones, %d in total", replicas, s.ready("web", "v2"), len(s.a.Replicas))
		}
		if s.least["web"] < replicas {
			t.Errorf("%d replicas: only %d were ready during the update", replicas, s.least["web"])
		}
	}
}

func TestUndoBrokenUpdate(t *testing.T) {
	s := newSim(t, "a", "a", "a")
	s.broken["bad"] = true
	s.deploy("web", "v1", 2)
	s.settle()
	s.deploy("web", "bad", 2)
	s.settle()
	if s.ready("web", "v1") != 2 || len(s.a.Replicas) != 2 || s.least["web"] < 2 {
		t.Errorf("%d of %d containers run the old version, at least %d were ready", s.ready("web", "v1"), len(s.a.Replicas), s.least["web"])
	}
	if m := s.a.States["p/web"].Message; !strings.Contains(m, "undone") || !strings.Contains(m, "code 1") {
		t.Errorf("message: %q", m)
	}
	s.deploy("web", "v3", 2)
	s.settle()
	if s.ready("web", "v3") != 2 || s.a.States["p/web"].Message != "" {
		t.Errorf("a new version does not start after a broken one: %+v", s.a.States["p/web"])
	}
}

func TestBrokenFromTheStart(t *testing.T) {
	s := newSim(t, "a")
	s.broken["bad"] = true
	s.deploy("web", "bad", 1)
	for range 20 {
		s.step()
	}
	if len(s.a.Replicas) != 1 || !strings.Contains(s.a.States["p/web"].Message, "code 1") {
		t.Errorf("%d containers, %+v", len(s.a.Replicas), s.a.States["p/web"])
	}
}

func TestLostServer(t *testing.T) {
	s := newSim(t, "a", "a", "a")
	s.deploy("web", "v1", 2)
	s.settle()
	s.want("web", "1 2")
	s.st.Nodes[0].Alive = false
	for range 10 { // 30 s
		s.step()
	}
	s.want("web", "1 2") // it may come back
	for range 10 {
		s.step()
	}
	s.want("web", "2 3")
	s.st.Nodes[0].Alive = true
	s.settle()
	s.want("web", "2 3")
}

func TestSpreadAgain(t *testing.T) {
	s := newSim(t, "a", "a")
	s.deploy("web", "v1", 2)
	s.settle()
	s.st.Nodes[0].Alive = false
	for range 30 {
		s.step()
	}
	s.want("web", "2 2")
	s.st.Nodes[0].Alive = true
	s.least["web"] = 2
	s.settle()
	s.want("web", "1 2")
	if s.least["web"] < 2 {
		t.Error("a container was missing while they spread out")
	}
}

func TestMoveBeforeReboot(t *testing.T) {
	s := newSim(t, "a", "a")
	s.deploy("web", "v1", 1)
	s.settle()
	s.want("web", "1")
	s.least["web"] = 1 // it was not ready before its first start
	s.st.Reboot = &garden.Reboot{Node: 1, At: s.now}
	if moved(*s.st.Reboot, s.st, s.a, schedule(s.st, s.a, s.now), s.now) {
		t.Error("the server may restart although its container was not moved")
	}
	s.settle()
	s.want("web", "2")
	if s.least["web"] < 1 {
		t.Error("the app was away while it moved")
	}
	if !moved(*s.st.Reboot, s.st, s.a, schedule(s.st, s.a, s.now), s.now) {
		t.Error("the server may not restart although it is empty")
	}
	s.st.Nodes[0].Report.Replicas = []garden.ReplicaState{{ID: "stopping"}}
	if moved(*s.st.Reboot, s.st, s.a, schedule(s.st, s.a, s.now), s.now) {
		t.Error("the server may restart although a container still stops")
	}
}

func TestNoRoom(t *testing.T) {
	s := newSim(t, "a", "a")
	big := func(p *garden.Spec) { p.MemoryMB = 1000 }
	s.deploy("web", "v1", 3, big)
	s.settle()
	s.want("web", "1 2")
	if m := s.a.States["p/web"].Message; !strings.Contains(m, "1000 MB") {
		t.Errorf("message: %q", m)
	}
	// An update without room for one more replaces them one after another.
	s.deploy("web", "v1", 2, big)
	s.settle()
	s.deploy("web", "v2", 2, big)
	s.settle()
	if s.ready("web", "v2") != 2 || s.least["web"] < 1 {
		t.Errorf("%d new containers, at least %d were ready", s.ready("web", "v2"), s.least["web"])
	}
	// A restart does not wait for containers that cannot move.
	s.st.Reboot = &garden.Reboot{Node: 1, At: s.now}
	if !moved(*s.st.Reboot, s.st, s.a, schedule(s.st, s.a, s.now), s.now) {
		t.Error("the restart waits although no server has room")
	}
	s.want("web", "1 2")
}

func TestArchitecture(t *testing.T) {
	s := newSim(t, "a", "a")
	s.st.Nodes[0].Report.Arch = "arm64"
	s.deploy("web", "v1", 2)
	s.settle()
	s.want("web", "2 2")
	s.deploy("other", "v1", 1, func(p *garden.Spec) { p.Archs = []string{"riscv64"} })
	s.settle()
	s.want("other", "")
	if m := s.a.States["p/other"].Message; !strings.Contains(m, "riscv64") {
		t.Errorf("message: %q", m)
	}
}

// Addresses of containers that still stop must not be used again.
func TestSlots(t *testing.T) {
	s := newSim(t, "a")
	s.st.Nodes[0].Report.Replicas = []garden.ReplicaState{{ID: "old", Slot: garden.FirstSlot}}
	s.deploy("web", "v1", 2)
	p := schedule(s.st, s.a, s.now)
	if len(p.create) != 2 || p.create[0].Slot != garden.FirstSlot+1 || p.create[1].Slot != garden.FirstSlot+2 {
		t.Errorf("%+v", p.create)
	}
}
