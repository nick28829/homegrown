package control

import (
	"testing"
	"time"

	"homegrown.tech/internal/garden"
)

var now = time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)

// server describes a server in short form: v voter, l learner, r ready,
// d away for a moment, D away for long, s slow disk, b needs a restart.
func server(id int, site, flags string) garden.NodeStatus {
	n := garden.NodeStatus{Node: garden.Node{ID: id, Site: site}, Alive: true}
	n.Report.At = now
	for _, f := range flags {
		switch f {
		case 'v':
			n.Voter = true
		case 'l':
			n.Learner = true
		case 'r':
			n.Report.ControlReady = true
		case 'd':
			n.Alive = false
			n.Report.At = now.Add(-time.Minute)
		case 'D':
			n.Alive = false
			n.Report.At = now.Add(-time.Hour)
		case 's':
			n.Report.SlowDisk = true
		case 'b':
			n.Report.RebootRequired = true
		}
	}
	return n
}

func status(servers ...garden.NodeStatus) garden.Status {
	w, _ := garden.ParseWindow("02:00-05:00")
	return garden.Status{Nodes: servers, Leader: 1, Settings: garden.Settings{ReplaceAfter: 10 * time.Minute, Window: w}}
}

func members(st garden.Status) (m []garden.Member) {
	for _, n := range st.Nodes {
		if n.Voter || n.Learner {
			m = append(m, garden.Member{ID: n.ID, Learner: n.Learner})
		}
	}
	return m
}

func TestNextAction(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   garden.Status
		want action
	}{
		{"one server", status(server(1, "a", "vr")), action{}},
		{"two servers do not grow", status(server(1, "a", "vr"), server(2, "a", "")), action{}},
		{"third is away", status(server(1, "a", "vr"), server(2, "a", ""), server(3, "a", "d")), action{}},
		{"three servers", status(server(1, "a", "vr"), server(2, "a", ""), server(3, "a", "")), action{"add", 2}},
		{"second learner before a vote", status(server(1, "a", "vr"), server(2, "a", "lr"), server(3, "a", "")), action{"add", 3}},
		{"one after another", status(server(1, "a", "vr"), server(2, "a", "l"), server(3, "a", "")), action{}},
		{"wait for both", status(server(1, "a", "vr"), server(2, "a", "lr"), server(3, "a", "l")), action{}},
		{"both ready", status(server(1, "a", "vr"), server(2, "a", "lr"), server(3, "a", "lr")), action{"promote", 2}},
		{"finish growing", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "lr")), action{"promote", 3}},
		{"complete", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vr")), action{}},
		{"fourth does not vote", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vr"), server(4, "a", "")), action{}},
		{"prefer another site", status(server(1, "a", "vr"), server(2, "a", ""), server(3, "b", "")), action{"add", 3}},
		{"avoid SD cards", status(server(1, "a", "vr"), server(2, "b", "s"), server(3, "a", ""), server(4, "a", "")), action{"add", 3}},
		{"SD card if there is no choice", status(server(1, "a", "vr"), server(2, "a", "lr"), server(3, "a", "s")), action{"add", 3}},
		{"short failure", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vd"), server(4, "a", "")), action{}},
		{"long failure without a spare", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vD")), action{}},
		{"long failure", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vD"), server(4, "a", "")), action{"remove", 3}},
		{"replacement", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "D"), server(4, "a", "")), action{"add", 4}},
		{"replacement ready", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "D"), server(4, "a", "lr")), action{"promote", 4}},
		{"replaced", status(server(1, "a", "vr"), server(2, "a", "vD"), server(3, "a", "vr"), server(4, "a", "vr")), action{"remove", 2}},
		{"learner lost", status(server(1, "a", "vr"), server(2, "a", "lD"), server(3, "a", "")), action{"remove", 2}},
		{"shrink to one", status(server(1, "a", "vr"), server(2, "a", "vr")), action{"remove", 2}},
		{"five servers", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vr"), server(4, "a", ""), server(5, "a", "")), action{"add", 4}},
		{"five need two more", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vr"), server(4, "a", ""), server(5, "a", "d")), action{}},
	} {
		if got := nextAction(tc.st, members(tc.st), 1, now); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	st := status(server(1, "a", "vr"))
	if got := nextAction(st, append(members(st), garden.Member{ID: 9}), 1, now); got != (action{"remove", 9}) {
		t.Errorf("removed server: %+v", got)
	}
}

func TestNextReboot(t *testing.T) {
	three := func(a, b, c string) garden.Status {
		return status(server(1, "a", a), server(2, "a", b), server(3, "a", c))
	}
	recent := three("vr", "vrb", "vr")
	recent.Nodes[1].Rebooted = now.Add(-time.Hour)
	busy := three("vr", "vrb", "vrb")
	busy.Reboot = &garden.Reboot{Node: 2}
	closed := three("vr", "vrb", "vr")
	closed.Settings.Window, _ = garden.ParseWindow("never")
	for _, tc := range []struct {
		name string
		st   garden.Status
		want int
	}{
		{"nothing to do", three("vr", "vr", "vr"), 0},
		{"leader last", three("vrb", "vr", "vrb"), 3},
		{"leader", three("vrb", "vr", "vr"), 1},
		{"other voter away", three("vr", "vrb", "vd"), 0},
		{"other voter not ready", three("vr", "vrb", "v"), 0},
		{"still growing", three("vr", "lrb", "lr"), 0},
		{"not grown yet", three("vr", "b", ""), 0},
		{"restarted recently", recent, 0},
		{"another one restarts", busy, 0},
		{"outside the window", closed, 0},
		{"single server", status(server(1, "a", "vrb")), 1},
		{"away", status(server(1, "a", "vr"), server(2, "a", "bd")), 0},
		{"others first", status(server(1, "a", "vr"), server(2, "a", "vrb"), server(3, "a", "vr"), server(4, "a", "b")), 4},
	} {
		if got := nextReboot(tc.st, now); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestRebootDone(t *testing.T) {
	st := status(server(1, "a", "vr"), server(2, "a", "v"))
	st.Reboot = &garden.Reboot{Node: 2, BootID: "old"}
	st.Nodes[1].Report.BootID = "old"
	if rebootDone(st) {
		t.Error("done before the restart")
	}
	st.Nodes[1].Report.BootID = "new"
	if rebootDone(st) {
		t.Error("done before the control plane is ready")
	}
	st.Nodes[1].Report.ControlReady = true
	if !rebootDone(st) {
		t.Error("not done")
	}
}

func TestMajorityWithout(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   garden.Status
		want bool
	}{
		{"all work", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vr")), true},
		{"the removed one is away", status(server(1, "a", "vr"), server(2, "a", "vr"), server(3, "a", "vd")), true},
		{"another one is away", status(server(1, "a", "vr"), server(2, "a", "vd"), server(3, "a", "vr")), false},
	} {
		if got := majorityWithout(tc.st, 3); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
