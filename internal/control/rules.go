package control

import (
	"cmp"
	"slices"
	"time"

	"homegrown.tech/internal/garden"
)

// action is one change to the voting group.
type action struct {
	kind string // "add", "promote", "remove" or empty for no change
	node int
}

// wantVoters is how many servers should vote. Even numbers do not survive more
// failures than the odd number below them.
func wantVoters(nodes int) int {
	switch {
	case nodes >= 5:
		return 5
	case nodes >= 3:
		return 3
	}
	return 1
}

// nextAction decides the next change to the voting group. self is the server
// that decides, which is the leader.
func nextAction(st garden.Status, members []garden.Member, self int, now time.Time) action {
	nodes := map[int]garden.NodeStatus{}
	for _, n := range st.Nodes {
		nodes[n.ID] = n
	}
	gone := func(id int) bool {
		n := nodes[id]
		seen := n.Report.At
		if seen.IsZero() {
			seen = n.Joined
		}
		return !n.Alive && now.Sub(seen) > st.Settings.ReplaceAfter
	}
	var voters, healthy, learners, ready []garden.Member
	isMember := map[int]bool{}
	perSite := map[string]int{}
	for _, m := range members {
		if _, ok := nodes[m.ID]; !ok {
			return action{"remove", m.ID} // removed from the garden
		}
		isMember[m.ID] = true
		if m.Learner {
			if gone(m.ID) {
				return action{"remove", m.ID}
			}
			learners = append(learners, m)
			if nodes[m.ID].Alive && nodes[m.ID].Report.ControlReady {
				ready = append(ready, m)
			}
		} else {
			voters = append(voters, m)
			if !gone(m.ID) {
				healthy = append(healthy, m)
			}
		}
		if !gone(m.ID) {
			perSite[nodes[m.ID].Site]++
		}
	}

	want := wantVoters(len(nodes))
	if len(voters) > want {
		// Servers left the garden, or a replacement has taken over.
		var drop int
		for _, m := range voters {
			if m.ID != self && (drop == 0 || gone(m.ID) && !gone(drop) || gone(m.ID) == gone(drop) && m.ID > drop) {
				drop = m.ID
			}
		}
		if drop != 0 {
			return action{"remove", drop}
		}
	}

	var spare []garden.NodeStatus
	for _, n := range st.Nodes {
		if n.Alive && !isMember[n.ID] {
			spare = append(spare, n)
		}
	}
	// Only grow if the whole step is possible. Two voters are worse than one.
	reachable := len(healthy) + len(learners) + len(spare)
	for want > 1 && want > reachable {
		want -= 2
	}
	if len(healthy) >= want {
		return action{}
	}
	if len(learners) > len(ready) {
		// Two new members at the same time would wait for each other.
		return action{}
	}
	if len(healthy)+len(learners) < want {
		// etcd does not accept a new member while another one is missing.
		// Without the missing one the majority is the same.
		for _, m := range voters {
			if gone(m.ID) {
				return action{"remove", m.ID}
			}
		}
		slices.SortFunc(spare, func(a, b garden.NodeStatus) int {
			return cmp.Or(
				compareBool(a.Report.SlowDisk, b.Report.SlowDisk),
				cmp.Compare(perSite[a.Site], perSite[b.Site]),
				cmp.Compare(a.ID, b.ID),
			)
		})
		return action{"add", spare[0].ID}
	}
	if len(healthy)+len(ready) >= want {
		return action{"promote", ready[0].ID}
	}
	return action{}
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// majorityWithout reports whether the voters can still decide without one.
func majorityWithout(st garden.Status, id int) bool {
	voters, working := 0, 0
	for _, n := range st.Nodes {
		if n.Voter && n.ID != id {
			voters++
			if n.Alive && n.Report.ControlReady {
				working++
			}
		}
	}
	return working >= voters/2+1
}

// rebootAgain protects against a server that asks for a restart forever.
const rebootAgain = 24 * time.Hour

// nextReboot returns the server that may restart now, or 0. Only one restarts
// at a time, and only while all voters work, so that the garden keeps working.
func nextReboot(st garden.Status, now time.Time) int {
	if st.Reboot != nil || !st.Settings.Window.Contains(now) {
		return 0
	}
	voters := 0
	for _, n := range st.Nodes {
		if n.Learner || n.Voter && (!n.Alive || !n.Report.ControlReady) {
			return 0
		}
		if n.Voter {
			voters++
		}
	}
	if voters < wantVoters(len(st.Nodes)) {
		return 0 // the group is still growing or being repaired
	}
	// The leader goes last, to change leaders only once.
	rank := func(n garden.NodeStatus) int {
		switch {
		case n.ID == st.Leader:
			return 2
		case n.Voter:
			return 1
		}
		return 0
	}
	best := -1
	for i, n := range st.Nodes {
		if !n.Alive || !n.Report.RebootRequired || now.Sub(n.Rebooted) < rebootAgain {
			continue
		}
		if best < 0 || rank(n) < rank(st.Nodes[best]) {
			best = i
		}
	}
	if best < 0 {
		return 0
	}
	return st.Nodes[best].ID
}

// rebootDone reports whether the server is back and does its work again.
func rebootDone(st garden.Status) bool {
	for _, n := range st.Nodes {
		if n.ID == st.Reboot.Node {
			return n.Alive && n.Report.BootID != st.Reboot.BootID && (!n.Voter || n.Report.ControlReady)
		}
	}
	return true // it was removed
}
