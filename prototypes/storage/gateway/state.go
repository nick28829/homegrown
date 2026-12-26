package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// A bucket moves through these phases. The mover only starts the next phase
// once every gateway has confirmed the current one.
const (
	Home     = "home"     // everything goes to At
	Announce = "announce" // like Home; proves that every gateway is listening
	Freeze   = "freeze"   // writes wait, so none reaches At afterwards; reads as in Move
	Move     = "move"     // writes go to To; reads try To, then At
	Settle   = "settle"   // everything goes to To; deletes still leave tombstones
	Sweep    = "sweep"    // like Home, on the new backend; tombstones are removed
)

type State struct {
	Phase string
	At    string // backend that holds the bucket
	To    string `json:",omitempty"`
}

// atHome reports whether writes go to the original backend.
func (s State) atHome() bool { return s.Phase == Home || s.Phase == Announce || s.Phase == Sweep }

// readsBoth reports whether an object may be on either backend. That includes
// Freeze: other gateways may already have started to write to the new one
// while this one still waits to hear about it.
func (s State) readsBoth() bool { return s.Phase == Freeze || s.Phase == Move }

// target is the backend that new writes go to.
func (s State) target() string {
	if s.atHome() {
		return s.At
	}
	return s.To
}

var errFrozen = errors.New("bucket is busy, try again")

// bucket is this gateway's view of one bucket.
type bucket struct {
	name string
	mu   sync.Mutex
	cond *sync.Cond
	st   State
	rev  int64 // etcd revision of st
	// commits counts writes that may take effect at any moment. A freeze is
	// confirmed only when none are left.
	commits int
	// late counts uploads that write to At and may outlive a freeze. Settle is
	// confirmed only when none are left.
	late int
}

func newBucket(name string) *bucket {
	b := &bucket{name: name}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// thaw waits until writes are allowed. The caller holds b.mu.
func (b *bucket) thaw() error {
	deadline := time.Now().Add(12 * time.Second)
	if b.st.Phase == Freeze {
		defer time.AfterFunc(12*time.Second, b.cond.Broadcast).Stop()
	}
	for b.st.Phase == Freeze {
		if time.Now().After(deadline) {
			return errFrozen
		}
		b.cond.Wait()
	}
	return nil
}

func (b *bucket) state() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.st
}

func (b *bucket) revision() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rev
}

// begin starts a write. The returned state stays valid for it until done.
func (b *bucket) begin() (st State, done func(), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.thaw(); err != nil {
		return State{}, nil, err
	}
	b.commits++
	return b.st, sync.OnceFunc(func() { b.add(&b.commits, -1) }), nil
}

// beginLate starts an upload to At that may continue after a freeze.
func (b *bucket) beginLate() (st State, done func(), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.thaw(); err != nil {
		return State{}, nil, err
	}
	b.late++
	return b.st, sync.OnceFunc(func() { b.add(&b.late, -1) }), nil
}

func (b *bucket) add(n *int, d int) {
	b.mu.Lock()
	*n += d
	b.mu.Unlock()
	b.cond.Broadcast()
}

// apply takes over a newer state and returns once it may be confirmed.
func (b *bucket) apply(st State, rev int64) (current bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rev <= b.rev {
		return false
	}
	b.st, b.rev = st, rev
	b.cond.Broadcast()
	for b.rev == rev && (b.commits > 0 && st.Phase != Announce || b.late > 0 && st.Phase == Settle) {
		b.cond.Wait()
	}
	return b.rev == rev
}

// store keeps the bucket states in etcd.
type store struct {
	etcd    *clientv3.Client
	self    string
	mu      sync.Mutex
	buckets map[string]*bucket
}

const (
	bucketPrefix = "/buckets/"
	ackPrefix    = "/acks/"
)

func (s *store) bucket(name string) *bucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buckets[name]
}

func (s *store) names() (names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := range s.buckets {
		names = append(names, n)
	}
	return names
}

func (s *store) learn(key, value []byte, rev int64) {
	name := strings.TrimPrefix(string(key), bucketPrefix)
	var st State
	if err := json.Unmarshal(value, &st); err != nil {
		log.Printf("BAD STATE %s: %v", name, err)
		return
	}
	s.mu.Lock()
	b := s.buckets[name]
	if b == nil {
		b = newBucket(name)
		s.buckets[name] = b
	}
	s.mu.Unlock()
	go func() {
		if d := os.Getenv("DELAY"); d == s.self+":"+st.Phase {
			time.Sleep(5 * time.Second) // test: this gateway learns of the phase late
		}
		if !b.apply(st, rev) {
			return
		}
		log.Printf("STATE %s: %s %s->%s", name, st.Phase, st.At, st.To)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, err := s.etcd.Put(ctx, ackPrefix+name+"/"+s.self, strconv.FormatInt(rev, 10))
			cancel()
			b.mu.Lock()
			current := b.rev == rev
			b.mu.Unlock()
			if err == nil || !current {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
}

// load reads all states. A gateway must not serve before it succeeds.
func (s *store) load(ctx context.Context) (rev int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := s.etcd.Get(ctx, bucketPrefix, clientv3.WithPrefix())
	if err != nil {
		return 0, err
	}
	for _, kv := range resp.Kvs {
		s.learn(kv.Key, kv.Value, kv.ModRevision)
	}
	return resp.Header.Revision, nil
}

// follow keeps the states current. Without etcd the gateway goes on with what
// it knows. That is safe, because no phase ends without its confirmation.
func (s *store) follow(ctx context.Context, rev int64) {
	for ctx.Err() == nil {
		w, cancel := context.WithCancel(ctx)
		for resp := range s.etcd.Watch(clientv3.WithRequireLeader(w), bucketPrefix, clientv3.WithPrefix(), clientv3.WithRev(rev+1)) {
			if resp.Err() != nil {
				break
			}
			for _, e := range resp.Events {
				if e.Type == clientv3.EventTypePut {
					s.learn(e.Kv.Key, e.Kv.Value, e.Kv.ModRevision)
				}
				rev = e.Kv.ModRevision
			}
		}
		cancel()
		time.Sleep(200 * time.Millisecond)
		if r, err := s.load(ctx); err == nil {
			rev = r
		}
	}
}

// set replaces a bucket's state if it still has revision rev (0: is new).
func (s *store) set(ctx context.Context, name string, st State, rev int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	v, _ := json.Marshal(st)
	key := bucketPrefix + name
	resp, err := s.etcd.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(key), "=", rev)).Then(clientv3.OpPut(key, string(v))).Commit()
	if err != nil {
		return 0, err
	}
	if !resp.Succeeded {
		return 0, errors.New("state has changed")
	}
	return resp.Header.Revision, nil
}

// confirmed waits until every gateway has confirmed revision rev.
func (s *store) confirmed(ctx context.Context, name string, rev int64, gateways []string) error {
	for {
		resp, err := s.etcd.Get(ctx, ackPrefix+name+"/", clientv3.WithPrefix())
		if err == nil {
			acks := map[string]string{}
			for _, kv := range resp.Kvs {
				acks[strings.TrimPrefix(string(kv.Key), ackPrefix+name+"/")] = string(kv.Value)
			}
			missing := 0
			for _, g := range gateways {
				if acks[g] != strconv.FormatInt(rev, 10) {
					missing++
				}
			}
			if missing == 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
