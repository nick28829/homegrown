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
	slow   bool            // containers need a moment to stop
	broken map[string]bool // images that never work
	least  map[string]int  // fewest ready containers seen since reset
	took   map[string]int  // steps that each task container ran
	both   bool            // two containers used the same volume at the same time
}

func newSim(t *testing.T, sites ...string) *sim {
	s := &sim{t: t, now: now, broken: map[string]bool{}, took: map[string]int{}, a: apps{States: map[string]garden.AppState{}}}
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
	for _, v := range p.volumes {
		s.a.Volumes = slices.DeleteFunc(s.a.Volumes, func(o garden.Volume) bool { return o.AppKey() == v.AppKey() })
		s.a.Volumes = append(s.a.Volumes, v)
	}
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
		data := map[string]int{}
		for _, b := range before { // a container needs one more step to stop
			if s.slow && b.Ready && !slices.ContainsFunc(s.a.Replicas, func(r garden.Replica) bool { return r.ID == b.ID }) {
				b.Ready = false
				n.Report.Replicas = append(n.Report.Replicas, b)
				data["only one volume in these tests"]++
			}
		}
		for _, r := range s.a.Replicas {
			if r.Node != n.ID {
				continue
			}
			state := garden.ReplicaState{ID: r.ID, Slot: r.Slot}
			if j := slices.IndexFunc(before, func(b garden.ReplicaState) bool { return b.ID == r.ID }); j >= 0 {
				state = before[j]
				if r.Task {
					if s.took[r.ID]++; s.took[r.ID] >= 5 && !state.Done {
						state.Done = true
						if s.broken[r.Spec.Image] {
							state.Code, state.Message = 1, "it ended with code 1"
						}
					}
				} else if s.broken[r.Spec.Image] {
					state.Restarts++
					state.Message = "it ends with code 1"
				} else {
					state.Ready, state.Worked = true, true
				}
			}
			if len(r.Spec.Volumes) > 0 {
				data["only one volume in these tests"]++
			}
			n.Report.Replicas = append(n.Report.Replicas, state)
		}
		s.both = s.both || data["only one volume in these tests"] > 1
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

func TestVolumes(t *testing.T) {
	s := newSim(t, "a", "a", "a")
	s.slow = true
	data := func(p *garden.Spec) { p.Volumes = map[string]string{"data": "/data"} }
	s.deploy("db", "v1", 1, data)
	s.settle()
	s.want("db", "1")
	v := s.a.Volumes[0]
	if len(s.a.Volumes) != 1 || v.Node != 1 || v.Users != garden.FirstUsers || s.a.Replicas[0].Volume != v.ID || s.a.Replicas[0].Users != v.Users {
		t.Fatalf("%+v %+v", s.a.Volumes, s.a.Replicas)
	}

	// Its server is away: nothing else may run without the data.
	s.st.Nodes[0].Alive = false
	for range 60 {
		s.step()
	}
	s.want("db", "1")
	// A new version has to wait for the server as well.
	s.deploy("db", "v2", 1, data)
	for range 10 {
		s.step()
	}
	s.want("db", "")
	if m := s.a.States["p/db"].Message; !strings.Contains(m, "n1, which is away") {
		t.Errorf("message: %q", m)
	}
	s.st.Nodes[0].Alive = true
	s.settle()
	s.want("db", "1")
	if s.ready("db", "v2") != 1 || s.a.States["p/db"].Message != "" {
		t.Errorf("v2 does not work: %+v", s.a.States["p/db"])
	}

	// A broken version is undone, with the same data.
	s.broken["bad"] = true
	s.deploy("db", "bad", 1, data)
	s.settle()
	if s.ready("db", "v2") != 1 || len(s.a.Volumes) != 1 || s.a.Volumes[0].ID != v.ID {
		t.Errorf("not undone: %+v %+v", s.a.States["p/db"], s.a.Volumes)
	}

	// It stays when its server restarts for updates, and does not delay that.
	s.st.Reboot = &garden.Reboot{Node: 1, At: s.now}
	s.settle()
	s.want("db", "1")
	if !moved(*s.st.Reboot, s.st, s.a, schedule(s.st, s.a, s.now), s.now) {
		t.Error("the server may not restart")
	}
	s.st.Reboot = nil

	// Deleting the app keeps the data for the next one with this name.
	s.a.Apps = nil
	s.settle()
	s.want("db", "")
	s.deploy("other", "v1", 1, data)
	s.settle()
	s.deploy("db", "v3", 1, func(p *garden.Spec) { p.Volumes = map[string]string{"data": "/data", "more": "/more"} })
	s.settle()
	s.want("db", "1")
	i := slices.IndexFunc(s.a.Volumes, func(o garden.Volume) bool { return o.App == "db" })
	if o := s.a.Volumes[i]; o.ID != v.ID || len(o.Names) != 2 || len(s.a.Volumes) != 2 || s.a.Volumes[1-i].Users == o.Users {
		t.Errorf("%+v", s.a.Volumes)
	}
}

func TestVolumeHasOneContainer(t *testing.T) {
	s := newSim(t, "a")
	s.slow = true
	data := func(p *garden.Spec) { p.Volumes = map[string]string{"data": "/data"} }
	for _, image := range []string{"v1", "v2", "v3"} {
		s.deploy("db", image, 1, data)
		s.settle()
	}
	if s.both {
		t.Error("two containers had the same volume at the same time")
	}
}

func (s *sim) schedule(name, image, when string) {
	s.deploy(name, image, 1)
	a := &s.a.Apps[len(s.a.Apps)-1]
	a.Schedule, a.Changed = when, s.now
}

func TestTasks(t *testing.T) {
	s := newSim(t, "a", "a")
	runs := func() []garden.Run { return s.a.States["p/job"].Runs }
	wait := func(d time.Duration) {
		for end := s.now.Add(d); s.now.Before(end); {
			s.step()
		}
	}
	s.schedule("job", "v1", "*/10 * * * *")
	wait(time.Hour + time.Minute)
	if n := len(runs()); n != 6 {
		t.Fatalf("%d runs in one hour: %+v", n, runs())
	}
	for _, r := range runs()[1:] {
		if !r.OK || r.Ended.IsZero() || r.Started.Minute()%10 != 0 {
			t.Errorf("%+v", r)
		}
	}
	if len(s.a.Replicas) != 1 {
		t.Errorf("%d containers are left", len(s.a.Replicas))
	}

	// Its server is lost during a run.
	for runs()[0].Ended.IsZero() == false {
		s.step()
	}
	s.st.Nodes[s.a.Replicas[0].Node-1].Alive = false
	wait(9 * time.Minute)
	if r := runs()[0]; r.OK || !strings.Contains(r.Message, "lost") {
		t.Errorf("%+v", r)
	}
	wait(5 * time.Minute)
	if r := runs()[0]; !r.OK {
		t.Errorf("the next run did not use the other server: %+v", r)
	}

	// The control plane was away for five hours: one late run, not thirty.
	last := runs()[0].ID
	s.now = s.now.Add(5 * time.Hour)
	wait(time.Minute)
	if runs()[0].ID == last || runs()[1].ID != last {
		t.Errorf("after a break: %+v", runs()[:2])
	}

	s.broken["bad"] = true
	s.schedule("job", "bad", garden.Manual)
	count := func() string { return runs()[0].ID }
	before := count()
	wait(30 * time.Minute)
	if count() != before {
		t.Error("a manual task ran by itself")
	}
	state := s.a.States["p/job"]
	state.Start = true
	s.a.States["p/job"] = state
	wait(time.Minute)
	if r := runs()[0]; r.ID == before || r.OK || r.Message != "it ended with code 1" || s.a.States["p/job"].Start {
		t.Errorf("%+v", s.a.States["p/job"])
	}
}

// A run that takes longer than its interval is not disturbed.
func TestOverlappingRuns(t *testing.T) {
	s := newSim(t, "a")
	s.schedule("job", "v1", "* * * * *")
	most := 0
	for range 200 {
		for id := range s.took { // never ends
			s.took[id] = 0
		}
		s.step()
		most = max(most, len(s.a.Replicas))
	}
	if most != 1 || len(s.a.States["p/job"].Runs) != 1 {
		t.Errorf("%d containers at the same time, %d runs", most, len(s.a.States["p/job"].Runs))
	}
}
