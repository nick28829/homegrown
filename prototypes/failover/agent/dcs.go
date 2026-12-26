package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
)

const (
	keyLeader   = "/pgha/leader"
	keyInit     = "/pgha/init"
	keyTimeline = "/pgha/timeline"
	keyEpochs   = "/pgha/epochs/"
)

var errLostLease = errors.New("leader key is no longer ours")

// Leader is the content of the leader key.
type Leader struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"` // promoted and safe to follow
	// Epoch is the etcd revision at which this leader was elected, so it
	// always increases. 0 in the stored value means "the key's own revision".
	Epoch int64 `json:"epoch,omitempty"`
}

type View struct {
	Leader      *Leader
	Initialized bool
	Epochs      map[int64]Epoch
}

type DCS struct {
	// clients has one entry per etcd member, the local one first. A frozen
	// member would otherwise stall a shared client for seconds.
	clients []*clientv3.Client
	c       *clientv3.Client // the one in use
	name    string
	lease   clientv3.LeaseID
	epoch   int64
	rev     int64 // revision that created our leader key
}

// attempt runs f against the current member, moving on to the next on failure.
func (d *DCS) attempt(until time.Time, f func(context.Context) error) error {
	var err error
	for range d.clients {
		ctx, cancel := context.WithTimeout(context.Background(), min(700*time.Millisecond, time.Until(until)))
		err = f(ctx)
		cancel()
		if err == nil || errors.Is(err, errLostLease) || !time.Now().Before(until) {
			return err
		}
		d.c = d.clients[(slices.Index(d.clients, d.c)+1)%len(d.clients)]
	}
	return err
}

func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Second)
}

func (d *DCS) Load() (View, error) {
	v := View{Epochs: map[int64]Epoch{}}
	var r *clientv3.GetResponse
	err := d.attempt(time.Now().Add(3*time.Second), func(ctx context.Context) (err error) {
		r, err = d.c.Get(ctx, "/pgha/", clientv3.WithPrefix()) // linearizable
		return err
	})
	if err != nil {
		return v, err
	}
	for _, kv := range r.Kvs {
		switch k := string(kv.Key); {
		case k == keyLeader:
			v.Leader = &Leader{}
			if err := json.Unmarshal(kv.Value, v.Leader); err != nil {
				return v, err
			}
			if v.Leader.Epoch == 0 {
				v.Leader.Epoch = kv.CreateRevision
			}
		case k == keyInit:
			v.Initialized = true
		case len(k) > len(keyEpochs) && k[:len(keyEpochs)] == keyEpochs:
			var e Epoch
			if err := json.Unmarshal(kv.Value, &e); err != nil {
				return v, err
			}
			id, err := strconv.ParseInt(k[len(keyEpochs):], 10, 64)
			if err != nil {
				return v, err
			}
			v.Epochs[id] = e
		}
	}
	return v, nil
}

// Acquire takes the leader key if it is free and returns the new epoch.
func (d *DCS) Acquire(ttl int64) (int64, error) {
	rev, err := d.create(ttl, Leader{Name: d.name})
	if rev != 0 {
		d.epoch = rev
	}
	return rev, err
}

// Resume takes the leader key back after an etcd outage outlived the lease. It
// keeps the epoch: no election happened, and the replicas never stopped
// following. It fails if anybody else holds the key.
func (d *DCS) Resume(ttl int64) (bool, error) {
	rev, err := d.create(ttl, Leader{Name: d.name, Ready: true, Epoch: d.epoch})
	return rev != 0, err
}

func (d *DCS) create(ttl int64, leader Leader) (int64, error) {
	ctx, cancel := opCtx()
	defer cancel()
	l, err := d.c.Grant(ctx, ttl)
	if err != nil {
		return 0, err
	}
	val, _ := json.Marshal(leader)
	r, err := d.c.Txn(ctx).
		If(clientv3.Compare(clientv3.CreateRevision(keyLeader), "=", 0)).
		Then(clientv3.OpPut(keyLeader, string(val), clientv3.WithLease(l.ID))).Commit()
	if err != nil || !r.Succeeded {
		// If the outcome is unknown, revoking (or expiry) removes the key.
		d.lease = l.ID
		d.Release()
		return 0, err
	}
	d.lease, d.rev = l.ID, r.Header.Revision
	return d.rev, nil
}

// Renew extends the lease. errLostLease is definitive; other errors are not.
func (d *DCS) Renew(until time.Time) error { return d.attempt(until, d.renew) }

func (d *DCS) renew(ctx context.Context) error {
	if _, err := d.c.KeepAliveOnce(ctx, d.lease); err != nil {
		if errors.Is(err, rpctypes.ErrLeaseNotFound) {
			return errLostLease
		}
		return err
	}
	r, err := d.c.Get(ctx, keyLeader)
	if err != nil {
		return err
	}
	if len(r.Kvs) == 0 || r.Kvs[0].CreateRevision != d.rev {
		return errLostLease
	}
	return nil
}

func (d *DCS) Release() {
	ctx, cancel := opCtx()
	defer cancel()
	_, _ = d.c.Revoke(ctx, d.lease)
}

func (d *DCS) guarded(ops ...clientv3.Op) error {
	ctx, cancel := opCtx()
	defer cancel()
	r, err := d.c.Txn(ctx).If(clientv3.Compare(clientv3.CreateRevision(keyLeader), "=", d.rev)).
		Then(ops...).Commit()
	if err == nil && !r.Succeeded {
		err = errLostLease
	}
	return err
}

// NextTimeline allocates a timeline ID that no other promotion ever used.
func (d *DCS) NextTimeline() (int, error) {
	ctx, cancel := opCtx()
	defer cancel()
	r, err := d.c.Get(ctx, keyTimeline)
	if err != nil {
		return 0, err
	}
	next := 2
	if len(r.Kvs) > 0 {
		cur, err := strconv.Atoi(string(r.Kvs[0].Value))
		if err != nil {
			return 0, err
		}
		next = cur + 1
	}
	// Only the leader key holder allocates, so the guard makes this atomic.
	return next, d.guarded(clientv3.OpPut(keyTimeline, strconv.Itoa(next)))
}

func (d *DCS) PublishEpoch(id int64, e Epoch) error {
	b, _ := json.Marshal(e)
	return d.guarded(clientv3.OpPut(fmt.Sprint(keyEpochs, id), string(b)))
}

func (d *DCS) PublishReady() error {
	b, _ := json.Marshal(Leader{Name: d.name, Ready: true})
	return d.guarded(clientv3.OpPut(keyLeader, string(b), clientv3.WithLease(d.lease)),
		clientv3.OpPut(keyInit, "1"))
}
