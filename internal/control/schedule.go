package control

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"homegrown.tech/internal/garden"
)

const (
	// awayAfter is how long a server may be silent before its containers
	// start elsewhere. It is longer than most restarts of the agent.
	awayAfter = 45 * time.Second
	// startWithin is how long a new version has until it must work. That
	// includes fetching the image.
	startWithin = 5 * time.Minute
	// failedRestarts of a container that never worked mean that it will not.
	failedRestarts = 3
	// moveWithin is how long a restart for updates waits for containers.
	moveWithin = 5 * time.Minute
	// systemMB is the memory that a server keeps for itself.
	systemMB = 512
)

// apps is everything the scheduler looks at.
type apps struct {
	Apps     []garden.App
	States   map[string]garden.AppState
	Replicas []garden.Replica
	// revision of the last change by the scheduler.
	revision int64
}

// plan is what the scheduler wants to change.
type plan struct {
	create []garden.Replica
	remove []string
	states map[string]garden.AppState
	stuck  map[string]bool // apps for which no server has room
}

func (p plan) empty() bool { return len(p.create)+len(p.remove)+len(p.states) == 0 }

// scheduler holds the view of one run of the rules.
type scheduler struct {
	now    time.Time
	nodes  map[int]garden.NodeStatus
	states map[string]garden.ReplicaState // by replica
	live   []garden.Replica               // including planned ones
	drain  int                            // server that is about to restart
	p      plan
}

// schedule compares the wanted apps with what runs. It changes little at a
// time and is called again and again, so it never waits for anything.
func schedule(st garden.Status, a apps, now time.Time) plan {
	s := &scheduler{
		now: now, nodes: map[int]garden.NodeStatus{}, states: map[string]garden.ReplicaState{},
		p: plan{states: map[string]garden.AppState{}, stuck: map[string]bool{}},
	}
	for _, n := range st.Nodes {
		s.nodes[n.ID] = n
		if n.Alive {
			for _, r := range n.Report.Replicas {
				s.states[r.ID] = r
			}
		}
	}
	if st.Reboot != nil {
		s.drain = st.Reboot.Node
	}
	wanted := map[string]bool{}
	for _, app := range a.Apps {
		wanted[app.Key()] = true
	}
	for _, r := range a.Replicas {
		if s.lost(r) || !wanted[r.AppKey()] {
			s.p.remove = append(s.p.remove, r.ID)
		} else {
			s.live = append(s.live, r)
		}
	}
	for _, app := range a.Apps {
		s.app(app, a.States[app.Key()])
	}
	return s.p
}

// lost reports whether the container's server is gone, or silent for so long
// that others should take over.
func (s *scheduler) lost(r garden.Replica) bool {
	n, ok := s.nodes[r.Node]
	return !ok || !n.Alive && s.now.Sub(n.Report.At) > awayAfter
}

func (s *scheduler) ready(r garden.Replica) bool { return s.states[r.ID].Ready }

// broken explains why a new container will not work, or returns "".
func (s *scheduler) broken(r garden.Replica) string {
	if !s.nodes[r.Node].Alive {
		return "" // nobody knows
	}
	st := s.states[r.ID]
	if st.Worked || !st.Ready && st.Restarts < failedRestarts && s.now.Sub(r.Created) < startWithin {
		return ""
	}
	if st.Ready {
		return ""
	}
	if st.Message != "" {
		return st.Message
	}
	return "it did not become ready in time"
}

func (s *scheduler) app(app garden.App, state garden.AppState) {
	key, spec := app.Key(), app.Spec
	before := state
	state.Message = ""
	if state.Failed != "" && state.Failed != spec.Version() {
		state.Failed = "" // the user changed it since
	}
	if state.Failed != "" && state.Working != nil {
		spec = *state.Working
		state.Message = before.Message
	}
	version := spec.Version()
	var current, old, all []garden.Replica // old ones have to go
	for _, r := range s.live {
		if r.AppKey() != key {
			continue
		}
		all = append(all, r)
		if r.Version == version && r.Node != s.drain {
			current = append(current, r)
		} else {
			old = append(old, r)
		}
	}
	if state.Failed == "" {
		for _, r := range current {
			why := s.broken(r)
			if why == "" {
				continue
			}
			state.Message = fmt.Sprintf("does not work on %s: %s", s.nodes[r.Node].Name, why)
			if state.Working != nil && state.Working.Version() != version {
				state.Failed = version
				state.Message = "the last change was undone, because it " + state.Message
				s.set(key, before, state)
				return // the next run brings the working version back
			}
		}
	}
	readyCount := func(list []garden.Replica) (n int) {
		for _, r := range list {
			if s.ready(r) {
				n++
			}
		}
		return n
	}
	remove := func(r garden.Replica) {
		s.p.remove = append(s.p.remove, r.ID)
		s.live = slices.DeleteFunc(s.live, func(o garden.Replica) bool { return o.ID == r.ID })
		all = slices.DeleteFunc(all, func(o garden.Replica) bool { return o.ID == r.ID })
	}
	switch {
	case readyCount(current) >= app.Replicas:
		for _, r := range old {
			remove(r)
		}
		if !s.spreading(current, app.Replicas) {
			s.shrink(current, app.Replicas, remove)
		}
		if len(current) == app.Replicas && s.crowded(current) {
			// The new one replaces a neighbour once it is ready.
			if r, ok := s.place(app, spec, version); ok && !slices.ContainsFunc(current, on(r.Node)) {
				s.live = append(s.live, r)
				s.p.create = append(s.p.create, r)
			}
		}
		if state.Failed == "" && app.Replicas > 0 {
			state.Working = &app.Spec
		}
	default:
		// Old containers go one by one as soon as they are not needed.
		for _, r := range old {
			if !s.ready(r) || readyCount(all) > app.Replicas {
				remove(r)
			}
		}
		// One more than wanted may run during a change.
		for len(current) < app.Replicas && len(all) < app.Replicas+min(1, len(old)) {
			r, ok := s.place(app, spec, version)
			if !ok {
				s.p.stuck[key] = true
				state.Message = s.noRoom(spec)
				// Make room by giving up one that is replaced anyway, but
				// never the last one.
				if i := slices.IndexFunc(all, func(r garden.Replica) bool { return r.Version != version }); i >= 0 &&
					readyCount(all) > 1 && readyCount(all) >= app.Replicas {
					remove(all[i])
				}
				break
			}
			current, all, s.live = append(current, r), append(all, r), append(s.live, r)
			s.p.create = append(s.p.create, r)
		}
		s.shrink(current, app.Replicas, remove)
	}
	s.set(key, before, state)
}

func (s *scheduler) set(key string, before, after garden.AppState) {
	same := before.Failed == after.Failed && before.Message == after.Message &&
		(before.Working == nil) == (after.Working == nil) &&
		(before.Working == nil || before.Working.Version() == after.Working.Version())
	if !same {
		s.p.states[key] = after
	}
}

func on(node int) func(garden.Replica) bool {
	return func(r garden.Replica) bool { return r.Node == node }
}

// crowded reports whether containers of one app share a server, for example
// because another server was away for a while.
func (s *scheduler) crowded(list []garden.Replica) bool {
	for i, r := range list {
		if slices.ContainsFunc(list[i+1:], on(r.Node)) {
			return true
		}
	}
	return false
}

// spreading reports whether an additional container is about to start on a
// server of its own.
func (s *scheduler) spreading(list []garden.Replica, want int) bool {
	if len(list) != want+1 || !s.crowded(list) {
		return false
	}
	i := slices.IndexFunc(list, func(r garden.Replica) bool { return !s.ready(r) })
	if i < 0 || s.broken(list[i]) != "" {
		return false
	}
	others := slices.Delete(slices.Clone(list), i, i+1)
	return !slices.ContainsFunc(others, on(list[i].Node))
}

// shrink removes containers that are too many, broken ones and those on
// crowded servers first.
func (s *scheduler) shrink(list []garden.Replica, want int, remove func(garden.Replica)) {
	if len(list) <= want {
		return
	}
	perNode := map[int]int{}
	for _, r := range list {
		perNode[r.Node]++
	}
	list = slices.Clone(list)
	for len(list) > want {
		worst := slices.MaxFunc(list, func(a, b garden.Replica) int {
			return cmp.Or(
				compareBool(!s.ready(a), !s.ready(b)),
				cmp.Compare(perNode[a.Node], perNode[b.Node]),
				a.Created.Compare(b.Created),
				cmp.Compare(a.ID, b.ID),
			)
		})
		perNode[worst.Node]--
		remove(worst)
		list = slices.DeleteFunc(list, func(r garden.Replica) bool { return r.ID == worst.ID })
	}
}

// usable reports whether new containers may start on the server.
func (s *scheduler) usable(n garden.NodeStatus, spec garden.Spec) bool {
	return n.Alive && n.ID != s.drain && n.Report.Runtime == "" && slices.Contains(spec.Archs, n.Report.Arch)
}

// freeMB is the memory that is not reserved yet.
func (s *scheduler) freeMB(n garden.NodeStatus) int {
	free := n.Report.MemoryMB - systemMB
	for _, r := range s.live {
		if r.Node == n.ID {
			free -= r.Spec.MemoryMB
		}
	}
	return free
}

func (s *scheduler) noRoom(spec garden.Spec) string {
	for _, n := range s.nodes {
		if s.usable(n, spec) {
			return fmt.Sprintf("no server has %d MB of memory free for another container", spec.MemoryMB)
		}
	}
	return fmt.Sprintf("no server is available that can run this image (%v)", spec.Archs)
}

// place chooses a server for one more container: first by site and server, so
// that a failure hits as few of the app's containers as possible, then by
// free memory.
func (s *scheduler) place(app garden.App, spec garden.Spec, version string) (garden.Replica, bool) {
	perSite, perNode := map[string]int{}, map[int]int{}
	for _, r := range s.live {
		if r.AppKey() == app.Key() && r.Version == version && r.Node != s.drain {
			perSite[s.nodes[r.Node].Site]++
			perNode[r.Node]++
		}
	}
	var fit []garden.NodeStatus
	for _, n := range s.nodes {
		if s.usable(n, spec) && s.freeMB(n) >= spec.MemoryMB && s.freeSlot(n) != 0 {
			fit = append(fit, n)
		}
	}
	if len(fit) == 0 {
		return garden.Replica{}, false
	}
	n := slices.MinFunc(fit, func(a, b garden.NodeStatus) int {
		return cmp.Or(
			cmp.Compare(perSite[a.Site], perSite[b.Site]),
			cmp.Compare(perNode[a.ID], perNode[b.ID]),
			cmp.Compare(s.freeMB(b), s.freeMB(a)),
			cmp.Compare(a.ID, b.ID),
		)
	})
	var id [5]byte
	_, _ = rand.Read(id[:]) // never fails
	return garden.Replica{
		ID: hex.EncodeToString(id[:]), Project: app.Project, App: app.Name, Node: n.ID, Slot: s.freeSlot(n),
		Version: version, Spec: spec, Created: s.now,
	}, true
}

// freeSlot returns an address that no container uses, or 0. Removed containers
// keep theirs until they have stopped.
func (s *scheduler) freeSlot(n garden.NodeStatus) int {
	used := map[int]bool{}
	for _, r := range n.Report.Replicas {
		used[r.Slot] = true
	}
	for _, r := range s.live {
		if r.Node == n.ID {
			used[r.Slot] = true
		}
	}
	for slot := garden.FirstSlot; slot <= garden.LastSlot; slot++ {
		if !used[slot] {
			return slot
		}
	}
	return 0
}

// moved reports whether a server may restart, because its containers run
// elsewhere or cannot.
func moved(r garden.Reboot, st garden.Status, a apps, p plan, now time.Time) bool {
	if now.Sub(r.At) > moveWithin {
		return true
	}
	planned := map[string]bool{}
	for _, c := range a.Replicas {
		if c.Node == r.Node && !p.stuck[c.AppKey()] {
			return false
		}
		planned[c.ID] = true
	}
	for _, n := range st.Nodes {
		for _, c := range n.Report.Replicas {
			if n.ID == r.Node && !planned[c.ID] {
				return false // it still stops
			}
		}
	}
	return true
}
