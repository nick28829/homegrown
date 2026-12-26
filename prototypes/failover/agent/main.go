// Prototype of homegrown's Postgres failover (milestone M0). Design ideas come
// from Patroni; see README.md for what is the same and what differs.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
)

const (
	loopWait = time.Second
	leaseTTL = 10 // seconds
	// A primary stops this long after its last successful renewal was *sent*,
	// so always before the lease can expire.
	leaseUse = 7 * time.Second
	// The fencer is the backstop if the agent does not manage to.
	fenceAfter = 8500 * time.Millisecond

	statePath = "/data/state.json"
)

type Agent struct {
	name  string
	peers []string
	pg    *Postgres
	dcs   *DCS
	proxy walProxy

	// ctl serialises everything that changes Postgres or State.
	ctl   chan struct{}
	state State
	// saved is a copy of state that /status can read without ctl. Otherwise
	// two candidates checking each other would both look unreachable.
	saved atomic.Pointer[State]

	leading       bool
	validUntil    time.Time // when leading: must stop by then
	pgFailures    int
	backoffUntil  time.Time
	followFailure int
	lastMsg       string

	mu           sync.Mutex
	failsafeSeen time.Time
}

func (a *Agent) lock(d time.Duration) bool {
	select {
	case a.ctl <- struct{}{}:
		return true
	case <-time.After(d):
		return false
	}
}
func (a *Agent) unlock() { <-a.ctl }

func (a *Agent) save() {
	// Continuing with an unsaved promise would be unsafe.
	if err := a.state.Save(statePath); err != nil {
		log.Fatalf("cannot save state: %v", err)
	}
	s := a.state
	a.saved.Store(&s)
}

func (a *Agent) say(f string, args ...any) {
	if m := fmt.Sprintf(f, args...); m != a.lastMsg {
		a.lastMsg = m
		log.Print(m)
	}
}

type sealReply struct {
	Name    string   `json:"name"`
	Voted   bool     `json:"voted"`
	Reason  string   `json:"reason,omitempty"`
	Pos     Position `json:"pos"`
	Primary bool     `json:"primary"`
}

// seal is a vote. It promises to never again accept WAL from an older leader,
// stops replication, and only then reports the position. Together with quorum
// commit this means a stale primary cannot confirm writes once a new one has
// its votes, whatever the clocks say.
func (a *Agent) seal(epoch int64) sealReply {
	r := sealReply{Name: a.name}
	if !a.lock(3 * time.Second) {
		r.Reason = "busy"
		return r
	}
	defer a.unlock()
	if epoch <= a.state.Promised {
		r.Reason = fmt.Sprintf("already promised %d", a.state.Promised)
		return r
	}
	a.state.Promised = epoch
	a.save()
	a.proxy.Cut()
	if a.leading {
		a.demote("a newer election has started")
	}
	lsn, err := a.pg.SettledLSN(4 * time.Second)
	if err != nil {
		r.Reason = err.Error()
		return r
	}
	r.Pos = a.state.Position(lsn)
	if r.Pos.Epoch == 0 {
		r.Reason = "data is incomplete"
		return r
	}
	r.Voted = true
	return r
}

// demote stops the primary immediately and restarts it as a standby.
func (a *Agent) demote(why string) {
	log.Printf("DEMOTE: %s", why)
	a.leading = false
	a.pg.Stop("immediate")
	_ = setFence(0)
	if err := a.pg.StartStandby(); err != nil {
		log.Printf("restart as standby: %v", err)
	}
}

func (a *Agent) extend(from time.Time) {
	a.validUntil = from.Add(leaseUse)
	if err := setFence(time.Until(from.Add(fenceAfter))); err != nil {
		log.Printf("fencer unavailable: %v", err)
		a.validUntil = time.Now() // not safe to lead without it
	}
}

func (a *Agent) lead() {
	start := time.Now()
	err := a.dcs.Renew(a.validUntil)
	switch {
	case err == nil:
		a.extend(start)
		a.say("leading epoch %d", a.dcs.epoch)
	case errors.Is(err, errLostLease):
		start = time.Now()
		if start.Before(a.validUntil) && a.allMembersAgree() {
			ok, err := a.dcs.Resume(leaseTTL)
			if ok {
				a.extend(start)
				log.Printf("RESUMED epoch %d: the lease expired, but all members still follow", a.dcs.epoch)
				break
			}
			log.Printf("cannot resume: %v", err)
		}
		a.demote(err.Error())
		return
	default:
		start = time.Now()
		if a.allMembersAgree() {
			a.extend(start)
			a.say("etcd is unavailable, but all members confirm: continuing to lead epoch %d", a.dcs.epoch)
		} else {
			a.say("cannot renew: %v", err)
		}
	}
	if !time.Now().Before(a.validUntil) {
		a.demote("lease deadline reached")
		return
	}
	primary, _, err := a.pg.Status()
	if err == nil && primary {
		a.pgFailures = 0
		return
	}
	if a.pgFailures++; a.pgFailures >= 3 || !a.pg.Running() {
		a.demote(fmt.Sprintf("local Postgres failed: %v", err))
		a.dcs.Release()
		a.backoffUntil = time.Now().Add(2 * time.Second)
	}
}

func (a *Agent) allMembersAgree() bool {
	for _, r := range fanout(a.peers, fmt.Sprintf("/failsafe?epoch=%d", a.dcs.epoch), min(time.Second, time.Until(a.validUntil))) {
		if !r.Voted {
			return false
		}
	}
	return true
}

// ask queries all peers at once and yields replies as they arrive.
// Unreachable peers yield an empty reply.
func ask(peers []string, path string, timeout time.Duration) <-chan sealReply {
	// A zero or negative Timeout means "wait forever" to net/http.
	c := http.Client{Timeout: max(timeout, time.Millisecond)}
	ch := make(chan sealReply, len(peers))
	var wg sync.WaitGroup
	for _, p := range peers {
		wg.Go(func() {
			out := sealReply{Name: p, Reason: "unreachable"}
			defer func() { ch <- out }()
			resp, err := c.Post("http://"+p+":8008"+path, "", bytes.NewReader(nil))
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var r sealReply
			if json.NewDecoder(resp.Body).Decode(&r) == nil {
				out = r
			}
		})
	}
	go func() { wg.Wait(); close(ch) }()
	return ch
}

func fanout(peers []string, path string, timeout time.Duration) (out []sealReply) {
	for r := range ask(peers, path, timeout) {
		out = append(out, r)
	}
	return out
}

func (a *Agent) backoff(d time.Duration) {
	a.backoffUntil = time.Now().Add(d + rand.N(2*time.Second))
}

func (a *Agent) elect(v View) {
	if time.Now().Before(a.backoffUntil) {
		return
	}
	a.mu.Lock()
	recent := time.Since(a.failsafeSeen) < leaseTTL*time.Second
	a.mu.Unlock()
	if recent {
		a.say("no leader key, but the primary was heard recently: waiting")
		return
	}
	bootstrap := !v.Initialized
	if !bootstrap {
		if a.pg.Empty() || a.state.Dirty {
			a.say("no leader and no usable local data: waiting")
			return
		}
		_, lsn, err := a.pg.Status()
		if err != nil {
			a.say("no leader and local Postgres is not ready: %v", err)
			_ = a.pg.StartStandby()
			return
		}
		// Cheap check first, to avoid elections that cannot succeed.
		mine, reachable := a.state.Position(lsn), 0
		if mine.Epoch == 0 {
			a.say("no leader and local data is incomplete: waiting")
			return
		}
		for _, r := range fanout(a.peers, "/status", time.Second) {
			if r.Pos.Epoch == 0 {
				continue
			}
			reachable++
			if !mine.AtLeast(r.Pos) && !r.Primary && os.Getenv("PGHA_UNSAFE_NOVOTE") == "" {
				a.say("%s is ahead: letting it go first", r.Name)
				a.backoff(time.Second)
				return
			}
		}
		if reachable == 0 {
			a.say("no leader and no other member reachable: waiting")
			return
		}
	}
	started := time.Now()
	epoch, err := a.dcs.Acquire(leaseTTL)
	if err != nil || epoch == 0 {
		a.backoff(500 * time.Millisecond)
		return
	}
	if err := a.takeOver(v, epoch, bootstrap); err != nil {
		log.Printf("ELECTION %d failed after %v: %v", epoch, time.Since(started).Round(time.Millisecond), err)
		a.leading = false
		if primary, _, err := a.pg.Status(); err == nil && primary {
			a.demote("promotion was not completed")
		}
		_ = setFence(0)
		a.dcs.Release()
		a.backoff(2 * time.Second)
		return
	}
	log.Printf("PROMOTED in epoch %d after %v", epoch, time.Since(started).Round(time.Millisecond))
}

func (a *Agent) takeOver(v View, epoch int64, bootstrap bool) error {
	if bootstrap {
		log.Printf("bootstrapping a new cluster")
		a.pg.Stop("immediate")
		if err := a.pg.Init(); err != nil {
			return err
		}
		a.state = State{Promised: a.state.Promised, Base: 1}
		a.save()
		if err := a.pg.StartStandby(); err != nil {
			return err
		}
	}
	// Vote for ourselves under the same rules as everybody else.
	if epoch <= a.state.Promised {
		return fmt.Errorf("already promised %d", a.state.Promised)
	}
	a.state.Promised = epoch
	a.save()
	a.proxy.Cut()
	lsn, err := a.pg.SettledLSN(4 * time.Second)
	if err != nil {
		return err
	}
	mine := a.state.Position(lsn)
	if mine.Epoch == 0 {
		return errors.New("local data is incomplete")
	}
	if !bootstrap && os.Getenv("PGHA_UNSAFE_NOVOTE") == "" {
		votes := 0
		var replies []sealReply
		for r := range ask(a.peers, fmt.Sprintf("/seal?epoch=%d", epoch), 5*time.Second) {
			replies = append(replies, r)
			if r.Voted && mine.AtLeast(r.Pos) {
				votes++
				break // enough; do not wait for a dead member
			}
		}
		// With 3 copies and every write on 2 of them, us plus one other
		// member always includes a copy of every confirmed write.
		if votes < 1 {
			return fmt.Errorf("no votes: my position %v, replies %+v", mine, replies)
		}
	}
	tl, err := a.dcs.NextTimeline()
	if err != nil {
		return err
	}
	start := time.Now()
	if err := a.dcs.Renew(start.Add(3 * time.Second)); err != nil {
		return err
	}
	a.extend(start)
	if !time.Now().Before(a.validUntil) {
		return errors.New("cannot arm the fencer")
	}
	a.state = State{Promised: epoch, Base: mine.Epoch, Cap: mine.LSN}
	a.save()
	sw, err := a.pg.Promote(tl)
	if err != nil {
		return err
	}
	a.state = State{Promised: epoch, Base: epoch}
	a.save()
	// Only now may others follow us, and so only now can writes be confirmed.
	fork := min(sw, mine.LSN)
	if err := a.dcs.PublishEpoch(epoch, Epoch{Parent: mine.Epoch, Timeline: tl, Fork: fork, Switch: sw}); err != nil {
		return err
	}
	if err := a.dcs.PublishReady(); err != nil {
		return err
	}
	a.leading, a.pgFailures = true, 0
	go func() { _, _ = run(60*time.Second, "psql", "-h", pgRun, "-U", "postgres", "-c", "checkpoint") }()
	return nil
}

func (a *Agent) follow(v View) {
	l := v.Leader
	target := l.Name + ":5432"
	if l.Name == a.name {
		a.say("leader key is left over from before a restart: waiting for it to expire")
		return
	}
	if !l.Ready || l.Epoch < a.state.Promised {
		a.say("waiting for %s to finish its promotion (epoch %d, promised %d)", l.Name, l.Epoch, a.state.Promised)
		return
	}
	info := v.Epochs[l.Epoch]
	if a.state.Follow == l.Epoch && !a.state.Dirty {
		a.proxy.Point(target)
		if a.pg.Running() {
			a.followFailure = 0
		} else if err := a.pg.StartStandby(); err != nil {
			a.say("start standby: %v", err)
			if a.followFailure++; a.followFailure > 5 {
				a.reclone(l, info)
			}
		}
		a.say("following %s in epoch %d", l.Name, l.Epoch)
		return
	}
	a.proxy.Cut()
	if a.pg.Empty() || a.state.Dirty {
		a.reclone(l, info)
		return
	}
	if !a.pg.Running() {
		_ = a.pg.StartStandby()
	}
	lsn, err := a.pg.SettledLSN(5 * time.Second)
	if err != nil {
		a.say("cannot determine local position: %v", err)
		if a.followFailure++; a.followFailure > 3 {
			a.reclone(l, info)
		}
		return
	}
	a.followFailure = 0
	pos := a.state.Position(lsn)
	if a.state.Cap == 0 && IsPrefix(pos, l.Epoch, v.Epochs) {
		log.Printf("following %s: %v is part of epoch %d", l.Name, pos, l.Epoch)
		a.state = State{Promised: max(a.state.Promised, l.Epoch), Base: pos.Epoch, Follow: l.Epoch, FollowSwitch: info.Switch}
		a.save()
		a.proxy.Point(target)
		return
	}
	log.Printf("REWIND: %v is not part of epoch %d", pos, l.Epoch)
	a.pg.Stop("fast")
	a.state.Dirty = true
	a.save()
	if err := a.pg.Rewind(l.Name); err != nil {
		log.Printf("rewind failed, cloning instead: %v", err)
		a.reclone(l, info)
		return
	}
	a.joinAfterCopy(l, info)
}

func (a *Agent) reclone(l *Leader, info Epoch) {
	log.Printf("CLONE from %s", l.Name)
	a.pg.Stop("immediate")
	a.state.Dirty = true
	a.save()
	if err := a.pg.Clone(l.Name); err != nil {
		log.Printf("clone failed: %v", err)
		return
	}
	a.joinAfterCopy(l, info)
}

// joinAfterCopy starts with no claim at all (Base 0): the member has no vote
// until it has replayed up to the start of the leader's own WAL.
func (a *Agent) joinAfterCopy(l *Leader, info Epoch) {
	a.state = State{Promised: max(a.state.Promised, l.Epoch), Follow: l.Epoch, FollowSwitch: info.Switch}
	a.save()
	a.followFailure = 0
	a.proxy.Point(l.Name + ":5432")
	if err := a.pg.StartStandby(); err != nil {
		log.Printf("start after copy: %v", err)
	}
}

func (a *Agent) tick() {
	if !a.lock(time.Hour) {
		return
	}
	defer a.unlock()
	if a.leading {
		a.lead()
		return
	}
	v, err := a.dcs.Load()
	switch {
	case err != nil:
		a.say("etcd is unavailable: %v", err)
	case v.Leader == nil:
		a.elect(v)
	default:
		a.follow(v)
	}
}

func (a *Agent) serve() {
	reply := func(w http.ResponseWriter, r sealReply) { _ = json.NewEncoder(w).Encode(r) }
	epochOf := func(r *http.Request) (e int64) { _, _ = fmt.Sscan(r.FormValue("epoch"), &e); return }
	http.HandleFunc("/seal", func(w http.ResponseWriter, r *http.Request) {
		rep := a.seal(epochOf(r))
		log.Printf("vote for epoch %d: %+v", epochOf(r), rep)
		reply(w, rep)
	})
	http.HandleFunc("/failsafe", func(w http.ResponseWriter, r *http.Request) {
		e := epochOf(r)
		rep := sealReply{Name: a.name}
		if a.lock(time.Second) {
			rep.Voted = !a.leading && a.state.Promised <= e && a.state.Follow == e
			a.unlock()
		}
		if rep.Voted {
			a.mu.Lock()
			a.failsafeSeen = time.Now()
			a.mu.Unlock()
		}
		reply(w, rep)
	})
	http.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		rep := sealReply{Name: a.name}
		if primary, lsn, err := a.pg.Status(); err == nil {
			rep.Primary, rep.Pos = primary, a.saved.Load().Position(lsn)
		}
		reply(w, rep)
	})
	log.Fatal(http.ListenAndServe(":8008", nil))
}

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	findBin()
	if len(os.Args) > 1 && os.Args[1] == "fence" {
		runFencer()
		return
	}
	name := os.Getenv("NODE")
	members := strings.Split(os.Getenv("MEMBERS"), ",")
	var peers []string
	for _, m := range members {
		if m != name {
			peers = append(peers, m)
		}
	}
	if len(members) != 3 || len(peers) != 2 {
		log.Fatal("the prototype supports exactly 3 members")
	}
	var clients []*clientv3.Client
	for _, m := range append([]string{name}, peers...) {
		c, err := clientv3.New(clientv3.Config{Endpoints: []string{"http://" + m + ":2379"}, Logger: zap.NewNop()})
		if err != nil {
			log.Fatal(err)
		}
		clients = append(clients, c)
	}
	a := &Agent{name: name, peers: peers, pg: &Postgres{name: name, others: peers},
		dcs: &DCS{clients: clients, c: clients[0], name: name}, ctl: make(chan struct{}, 1)}
	var err error
	if a.state, err = LoadState(statePath); err != nil {
		log.Fatal(err)
	}
	a.save()
	if err := a.pg.WriteConfig(); err != nil {
		log.Fatal(err)
	}
	if err := a.proxy.Serve(proxyAddr); err != nil {
		log.Fatal(err)
	}
	// Prototype simplification: an agent restart restarts Postgres too.
	a.pg.Stop("immediate")
	_ = setFence(0)
	log.Printf("starting with state %+v", a.state)
	if !a.pg.Empty() && !a.state.Dirty {
		if err := a.pg.StartStandby(); err != nil {
			log.Print(err)
		}
	}
	go a.serve()
	for {
		a.tick()
		wait := loopWait
		if a.leading { // never sleep past the deadline
			wait = min(wait, max(0, time.Until(a.validUntil)))
		}
		time.Sleep(wait)
	}
}
