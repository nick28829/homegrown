package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/pki"
)

// Keys in etcd. All values are JSON.
const (
	keyCA       = "/ca"
	keySettings = "/settings"
	keyReboot   = "/reboot"
	keyNodes    = "/nodes/"
	keyReports  = "/reports/" // last report of each server
	keyAlive    = "/alive/"   // disappears when a server stops reporting
	keyTokens   = "/tokens/"

	aliveSeconds = 20
	tokenSeconds = 3600
)

type storedCA struct{ Cert, Key []byte }

func nodeKey(id int) string { return fmt.Sprintf("%s%03d", keyNodes, id) }

// failure is an error that the caller can do something about.
type failure struct {
	code int // HTTP status
	text string
}

func (f failure) Error() string { return f.text }

var errNotFound = errors.New("not found")

func (s *Server) get(ctx context.Context, key string, v any) error {
	_, err := s.getRev(ctx, key, v)
	return err
}

func isNotFound(err error) bool { return errors.Is(err, errNotFound) }

// getRev also returns the revision, for a condition that nobody else has
// changed the value.
func (s *Server) getRev(ctx context.Context, key string, v any) (int64, error) {
	r, err := s.db.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	if len(r.Kvs) == 0 {
		return 0, fmt.Errorf("%s: %w", key, errNotFound)
	}
	return r.Kvs[0].ModRevision, json.Unmarshal(r.Kvs[0].Value, v)
}

func at(key string, revision int64) clientv3.Cmp {
	return clientv3.Compare(clientv3.ModRevision(key), "=", revision)
}

func (s *Server) create(ctx context.Context, values map[string]any) error {
	var cmps []clientv3.Cmp
	var puts []clientv3.Op
	for k, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		cmps = append(cmps, absent(k))
		puts = append(puts, clientv3.OpPut(k, string(raw)))
	}
	_, err := s.db.Txn(ctx).If(cmps...).Then(puts...).Commit()
	return err
}

func absent(key string) clientv3.Cmp  { return clientv3.Compare(clientv3.CreateRevision(key), "=", 0) }
func present(key string) clientv3.Cmp { return clientv3.Compare(clientv3.CreateRevision(key), ">", 0) }

func put(key string, v any, opts ...clientv3.OpOption) clientv3.Op {
	raw, _ := json.Marshal(v) // only used with types that cannot fail
	return clientv3.OpPut(key, string(raw), opts...)
}

// status reads everything at the same revision.
func (s *Server) status(ctx context.Context) (garden.Status, error) {
	var st garden.Status
	r, err := s.db.Txn(ctx).Then(
		clientv3.OpGet(keySettings),
		clientv3.OpGet(keyNodes, clientv3.WithPrefix()),
		clientv3.OpGet(keyReports, clientv3.WithPrefix()),
		clientv3.OpGet(keyAlive, clientv3.WithPrefix()),
		clientv3.OpGet(keyReboot),
		clientv3.OpGet(keyGateways, clientv3.WithPrefix()),
	).Commit()
	if err != nil {
		return st, err
	}
	kvs := func(i int) []*mvccpb.KeyValue { return r.Responses[i].GetResponseRange().Kvs }
	if len(kvs(0)) == 0 {
		return st, failure{503, "the garden is still being created"}
	}
	if err := json.Unmarshal(kvs(0)[0].Value, &st.Settings); err != nil {
		return st, err
	}
	reports := map[int]garden.Report{}
	for _, kv := range kvs(2) {
		var p garden.Report
		if err := json.Unmarshal(kv.Value, &p); err != nil {
			return st, err
		}
		reports[p.Node] = p
	}
	alive := map[string]bool{}
	for _, kv := range kvs(3) {
		alive[strings.TrimPrefix(string(kv.Key), keyAlive)] = true
	}
	if len(kvs(4)) > 0 {
		st.Reboot = &garden.Reboot{}
		if err := json.Unmarshal(kvs(4)[0].Value, st.Reboot); err != nil {
			return st, err
		}
	}
	gateways := map[string]bool{}
	for _, kv := range kvs(5) {
		gateways[string(kv.Key)] = true
	}
	members, ids, err := s.members(ctx)
	if err != nil {
		return st, err
	}
	lead := uint64(s.etcd.Server.Leader())
	for id, m := range ids {
		if m == lead {
			st.Leader = id
		}
	}
	for _, kv := range kvs(1) {
		n := garden.NodeStatus{}
		if err := json.Unmarshal(kv.Value, &n.Node); err != nil {
			return st, err
		}
		n.Report = reports[n.ID]
		n.Alive = alive[strings.TrimPrefix(nodeKey(n.ID), keyNodes)]
		n.Gateway = gateways[gatewayKey(n.ID)]
		for _, m := range members {
			if m.ID == n.ID {
				n.Learner, n.Voter = m.Learner, !m.Learner
			}
		}
		st.Nodes = append(st.Nodes, n)
	}
	return st, nil
}

// renew signs a new certificate for a server. The current one stays valid until
// the server uses the new one, because this answer may get lost.
func (s *Server) renew(ctx context.Context, id int, hash string, csr []byte) ([]byte, error) {
	var n garden.Node
	rev, err := s.getRev(ctx, nodeKey(id), &n)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	if !n.Uses(hash) {
		return nil, failure{403, "this server is not part of the garden any more"}
	}
	ca, err := s.ca(ctx)
	if err != nil {
		return nil, err
	}
	cert, err := ca.Sign(csr, id, nodeAddress(garden.Settings{Range: s.cfg.Range}, id))
	if err != nil {
		return nil, failure{400, "invalid certificate request"}
	}
	n.CertHash = hash
	if n.NextCertHash, err = certHash(cert); err != nil {
		return nil, err
	}
	ok, err := s.change(ctx, garden.Change{By: n.Name, Action: "renew certificate", Target: n.Name}, []clientv3.Cmp{at(nodeKey(id), rev)}, put(nodeKey(id), n))
	if err == nil && !ok {
		err = failure{409, "the server is being changed, try again"}
	}
	return cert, err
}

// useNext ends the old certificate of a server.
func (s *Server) useNext(ctx context.Context, id int, hash string) error {
	var n garden.Node
	rev, err := s.getRev(ctx, nodeKey(id), &n)
	if err != nil || n.NextCertHash != hash {
		return err
	}
	n.CertHash, n.NextCertHash = hash, ""
	_, err = s.db.Txn(ctx).If(at(nodeKey(id), rev)).Then(put(nodeKey(id), n)).Commit()
	return err // the next report tries again if something else changed
}

// report stores what a server says about itself and answers with what it
// should know and do.
func (s *Server) report(ctx context.Context, id int, certHash string, p garden.Report) (garden.View, error) {
	var v garden.View
	st, err := s.status(ctx)
	if err != nil {
		return v, err
	}
	i := slices.IndexFunc(st.Nodes, func(n garden.NodeStatus) bool { return n.ID == id && n.Uses(certHash) })
	if i < 0 {
		return v, failure{403, "this server is not part of the garden any more"}
	}
	if st.Nodes[i].NextCertHash == certHash {
		if err := s.useNext(ctx, id, certHash); err != nil {
			return v, err
		}
	}
	p.Node, p.At = id, time.Now().UTC()
	key := strings.TrimPrefix(nodeKey(id), keyNodes)
	lease, err := s.db.Grant(ctx, aliveSeconds)
	if err != nil {
		return v, err
	}
	// The server may be removed at this moment. Do not bring it back.
	_, err = s.db.Txn(ctx).If(present(nodeKey(id))).Then(
		put(keyReports+key, p),
		put(keyAlive+key, true, clientv3.WithLease(lease.ID)),
	).Commit()
	if err != nil {
		return v, err
	}
	if v.Members, _, err = s.members(ctx); err != nil {
		return v, err
	}
	v.Settings = st.Settings
	for _, n := range st.Nodes {
		v.Nodes = append(v.Nodes, n.Node)
	}
	a, err := s.apps(ctx)
	if err != nil {
		return v, err
	}
	containers(&v, st, a, id)
	routes(&v, st, a, id)
	if err := s.confide(ctx, &v); err != nil {
		return v, err
	}
	v.Reboot = st.Reboot != nil && st.Reboot.Ready && st.Reboot.Node == id && st.Reboot.BootID == p.BootID
	return v, nil
}

func (s *Server) newToken(ctx context.Context, by actor) (garden.Token, error) {
	st, err := s.status(ctx)
	if err != nil {
		return garden.Token{}, err
	}
	ca, err := s.ca(ctx)
	if err != nil {
		return garden.Token{}, err
	}
	t := garden.NewToken(pki.Fingerprint(ca.Cert), s.addresses(st), st.Settings.Range)
	if len(t.Addresses) == 0 {
		return t, failure{409, "this server has no address that another one could reach"}
	}
	lease, err := s.db.Grant(ctx, tokenSeconds)
	if err != nil {
		return t, err
	}
	// The lease alone is not enough, see grant.
	_, err = s.change(ctx, garden.Change{By: by.name, Action: "create join token"}, nil,
		put(keyTokens+garden.HashSecret(t.Secret), grant{Expires: time.Now().UTC().Add(tokenSeconds * time.Second)}, clientv3.WithLease(lease.ID)))
	return t, err
}

// join adds a server. The token is used up in the same step.
func (s *Server) join(ctx context.Context, q garden.JoinRequest) (garden.JoinResponse, error) {
	var resp garden.JoinResponse
	token := garden.HashSecret(q.Secret)
	tokenKey := keyTokens + token
	refused := failure{403, "the token is wrong, expired or already used. Create a new one with: homegrown token"}
	for range 5 {
		r, err := s.db.Get(ctx, tokenKey)
		if err != nil {
			return resp, err
		}
		st, err := s.status(ctx)
		if err != nil {
			return resp, err
		}
		var node garden.Node
		var old bool
		for _, n := range st.Nodes {
			if n.TokenHash == token && n.PublicKey == q.PublicKey {
				node, old = n.Node, true // the answer to the first attempt got lost
			}
		}
		var g grant
		if len(r.Kvs) > 0 {
			if err := json.Unmarshal(r.Kvs[0].Value, &g); err != nil {
				return resp, err
			}
		}
		if !old && !time.Now().Before(g.Expires) {
			return resp, refused
		}
		if !old {
			if err := checkNew(st, q); err != nil {
				return resp, err
			}
			node = garden.Node{
				ID: freeID(st), Name: q.Name, Site: q.Site, PublicKey: q.PublicKey,
				Public: q.Public, Joined: time.Now().UTC(), TokenHash: token,
			}
			if node.ID == 0 {
				return resp, failure{409, fmt.Sprintf("a garden can have at most %d servers", garden.MaxID)}
			}
		}
		ca, err := s.ca(ctx)
		if err != nil {
			return resp, err
		}
		cert, err := ca.Sign(q.CSR, node.ID, nodeAddress(st.Settings, node.ID))
		if err != nil {
			return resp, failure{400, "invalid certificate request"}
		}
		node.NextCertHash = ""
		if node.CertHash, err = certHash(cert); err != nil {
			return resp, err
		}
		cond := []clientv3.Cmp{present(tokenKey), absent(nodeKey(node.ID))}
		if old {
			cond = []clientv3.Cmp{present(nodeKey(node.ID))}
		}
		ok, err := s.change(ctx, garden.Change{By: "join token", Action: "add server", Target: q.Name}, cond, clientv3.OpDelete(tokenKey), put(nodeKey(node.ID), node))
		if err != nil {
			return resp, err
		}
		if !ok {
			continue // someone else took the number or the token
		}
		st2, err := s.status(ctx)
		if err != nil {
			return resp, err
		}
		resp = garden.JoinResponse{ID: node.ID, Cert: cert, View: garden.View{Settings: st2.Settings}}
		for _, n := range st2.Nodes {
			resp.View.Nodes = append(resp.View.Nodes, n.Node)
		}
		resp.View.Members, _, err = s.members(ctx)
		return resp, err
	}
	return resp, failure{409, "too many servers join at the same time, try again"}
}

func checkNew(st garden.Status, q garden.JoinRequest) error {
	if err := garden.CheckName(q.Name); err != nil {
		return failure{400, err.Error()}
	}
	if err := garden.CheckName(q.Site); err != nil {
		return failure{400, "site: " + err.Error()}
	}
	if err := garden.CheckKey(q.PublicKey); err != nil {
		return failure{400, err.Error()}
	}
	for _, n := range st.Nodes {
		if n.Name == q.Name {
			return failure{409, fmt.Sprintf("there is already a server named %s. Choose another name with --name", q.Name)}
		}
		if n.PublicKey == q.PublicKey {
			return failure{409, "this server is already part of the garden"}
		}
	}
	return nil
}

func freeID(st garden.Status) int {
	for id := 1; id <= garden.MaxID; id++ {
		if !slices.ContainsFunc(st.Nodes, func(n garden.NodeStatus) bool { return n.ID == id }) {
			return id
		}
	}
	return 0
}

// removeNode takes a server out of the garden.
func (s *Server) removeNode(ctx context.Context, by actor, name string) error {
	st, err := s.status(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(st.Nodes, func(n garden.NodeStatus) bool { return n.Name == name })
	if i < 0 {
		return failure{404, fmt.Sprintf("there is no server named %s", name)}
	}
	n := st.Nodes[i]
	if n.ID == s.cfg.ID {
		return failure{409, "a server cannot remove itself. Run this on another server"}
	}
	if n.Voter && !majorityWithout(st, n.ID) {
		return failure{409, "removing this server now would stop the control plane, because too few of the others are connected"}
	}
	volumes, err := list[garden.Volume](ctx, s, keyVolumes)
	if err != nil {
		return err
	}
	for _, v := range volumes {
		if v.Node == n.ID {
			return failure{409, fmt.Sprintf("%s has the volumes of %s in the project %s, and nobody else has that data. Delete the app and its volumes first, see: homegrown volume", name, v.App, v.Project)}
		}
	}
	// Only the entry is deleted here, in one step. The controller then takes
	// the server's vote away. If the server is the leader, it hands over when
	// it learns that it was removed.
	key := strings.TrimPrefix(nodeKey(n.ID), keyNodes)
	_, err = s.change(ctx, garden.Change{By: by.name, Action: "remove server", Target: name}, nil,
		clientv3.OpDelete(nodeKey(n.ID)), clientv3.OpDelete(keyReports+key), clientv3.OpDelete(keyAlive+key),
		clientv3.OpDelete(gatewayKey(n.ID)))
	return err
}

func (s *Server) setWindow(ctx context.Context, by actor, w garden.Window) error {
	return s.setSettings(ctx, garden.Change{By: by.name, Action: "set the time for restarts", Target: w.String()},
		func(v *garden.Settings) ([]clientv3.Cmp, []clientv3.Op) { v.Window = w; return nil, nil })
}

// setSettings changes the settings and whatever must change with them.
func (s *Server) setSettings(ctx context.Context, c garden.Change, edit func(*garden.Settings) ([]clientv3.Cmp, []clientv3.Op)) error {
	var v garden.Settings
	rev, err := s.getRev(ctx, keySettings, &v)
	if err != nil {
		return err
	}
	cmps, ops := edit(&v)
	ok, err := s.change(ctx, c, append(cmps, at(keySettings, rev)), append(ops, put(keySettings, v))...)
	if err == nil && !ok {
		if len(cmps) > 0 {
			return taken(c.Target)
		}
		return failure{409, "someone else changed the settings at the same time, try again"}
	}
	return err
}

func (s *Server) startReboot(ctx context.Context, st garden.Status, id int) error {
	i := slices.IndexFunc(st.Nodes, func(n garden.NodeStatus) bool { return n.ID == id })
	now := time.Now().UTC()
	var n garden.Node
	rev, err := s.getRev(ctx, nodeKey(id), &n)
	if err != nil {
		return err
	}
	n.Rebooted = now
	_, err = s.db.Txn(ctx).If(absent(keyReboot), at(nodeKey(id), rev)).Then(
		put(keyReboot, garden.Reboot{Node: id, BootID: st.Nodes[i].Report.BootID, At: now}),
		put(nodeKey(id), n),
	).Commit()
	return err
}

func (s *Server) finishReboot(ctx context.Context) error {
	_, err := s.db.Delete(ctx, keyReboot)
	return err
}
