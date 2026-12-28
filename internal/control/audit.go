package control

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

const (
	keyAudit   = "/audit/" // time and a random part
	maxAudit   = 10000     // entries that are kept
	cleanEvery = 10 * time.Minute
)

// change does something that a person or a program asked for, and records it
// in the same step. It returns false if a condition does not hold.
func (s *Server) change(ctx context.Context, c garden.Change, cmps []clientv3.Cmp, ops ...clientv3.Op) (bool, error) {
	c.At = time.Now().UTC()
	key := fmt.Sprintf("%s%020d-%s", keyAudit, c.At.UnixNano(), rand.Text()[:8])
	r, err := s.db.Txn(ctx).If(cmps...).Then(append(ops, put(key, c))...).Commit()
	if err != nil {
		return false, err
	}
	return r.Succeeded, nil
}

// audit returns the latest changes first, of one project or of all.
func (s *Server) audit(ctx context.Context, project string, limit int) ([]garden.Change, error) {
	opts := []clientv3.OpOption{clientv3.WithPrefix(), clientv3.WithSort(clientv3.SortByKey, clientv3.SortDescend)}
	if project == "" {
		opts = append(opts, clientv3.WithLimit(int64(limit)))
	}
	r, err := s.db.Get(ctx, keyAudit, opts...)
	if err != nil {
		return nil, err
	}
	all := []garden.Change{}
	for _, kv := range r.Kvs {
		var c garden.Change
		if err := json.Unmarshal(kv.Value, &c); err != nil {
			return nil, err
		}
		if (project == "" || c.Project == project) && len(all) < limit {
			all = append(all, c)
		}
	}
	return all, nil
}

// clean deletes what has expired and the oldest part of the audit log.
func (s *Server) clean(ctx context.Context, now time.Time) error {
	for _, prefix := range []string{keySessions, keyInvites, keyMachines, keyTokens} {
		r, err := s.db.Get(ctx, prefix, clientv3.WithPrefix())
		if err != nil {
			return err
		}
		for _, kv := range r.Kvs {
			var v struct{ Expires time.Time }
			if json.Unmarshal(kv.Value, &v) != nil || now.Before(v.Expires) {
				continue
			}
			if _, err := s.db.Delete(ctx, string(kv.Key)); err != nil {
				return err
			}
		}
	}
	r, err := s.db.Get(ctx, keyAudit, clientv3.WithPrefix(), clientv3.WithKeysOnly(),
		clientv3.WithSort(clientv3.SortByKey, clientv3.SortDescend), clientv3.WithLimit(maxAudit+1))
	if err != nil || len(r.Kvs) <= maxAudit {
		return err
	}
	_, err = s.db.Delete(ctx, keyAudit, clientv3.WithRange(string(r.Kvs[maxAudit].Key)+"\x00"))
	return err
}
