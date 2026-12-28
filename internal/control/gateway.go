package control

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

const (
	keyGateways  = "/gateways/" // ID of the server
	keyDomains   = "/domains/"  // who a domain belongs to, project/app or ownDomain
	keyCerts     = "/certs/"
	keyCertLocks = "/certlocks/"

	ownDomain   = "/" // the garden itself
	lockSeconds = 30
)

type storedCert struct {
	Value    []byte
	Modified int64
}

func gatewayKey(id int) string { return keyGateways + strconv.Itoa(id) }

func (s *Server) setGateway(ctx context.Context, by actor, name string, on bool) error {
	st, err := s.status(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(st.Nodes, func(n garden.NodeStatus) bool { return n.Name == name })
	if i < 0 {
		return failure{404, fmt.Sprintf("there is no server named %s", name)}
	}
	n := st.Nodes[i]
	if on {
		_, err = s.change(ctx, garden.Change{By: by.name, Action: "add gateway", Target: name},
			[]clientv3.Cmp{present(nodeKey(n.ID))}, put(gatewayKey(n.ID), true))
		return err
	}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "remove gateway", Target: name},
		[]clientv3.Cmp{present(gatewayKey(n.ID))}, clientv3.OpDelete(gatewayKey(n.ID)))
	if err == nil && !ok {
		return failure{404, name + " is not a gateway"}
	}
	return err
}

func taken(domain string) error {
	// Do not tell by whom, because it may be a project of others.
	return failure{409, fmt.Sprintf("the domain %s is already in use", domain)}
}

// setDomain changes where people reach the garden itself.
func (s *Server) setDomain(ctx context.Context, by actor, domain string) error {
	if domain != "" {
		if err := garden.CheckDomain(domain); err != nil {
			return failure{400, err.Error()}
		}
	}
	return s.setSettings(ctx, garden.Change{By: by.name, Action: "set the garden's domain", Target: domain},
		func(v *garden.Settings) ([]clientv3.Cmp, []clientv3.Op) {
			old := v.Domain
			v.Domain = domain
			if old == domain {
				return nil, nil
			}
			var cmps []clientv3.Cmp
			var ops []clientv3.Op
			if old != "" {
				ops = append(ops, clientv3.OpDelete(keyDomains+old))
			}
			if domain != "" {
				cmps = append(cmps, absent(keyDomains+domain))
				ops = append(ops, put(keyDomains+domain, ownDomain))
			}
			return cmps, ops
		})
}

// claim returns what makes the domains belong to an app. Another app may take
// them at the same moment, which the conditions prevent.
func (s *Server) claim(ctx context.Context, app string, old, next []string) ([]clientv3.Cmp, []clientv3.Op, error) {
	var cmps []clientv3.Cmp
	var ops []clientv3.Op
	for _, d := range next {
		r, err := s.db.Get(ctx, keyDomains+d)
		if err != nil {
			return nil, nil, err
		}
		if len(r.Kvs) == 0 {
			cmps, ops = append(cmps, absent(keyDomains+d)), append(ops, put(keyDomains+d, app))
			continue
		}
		var owner string
		if err := json.Unmarshal(r.Kvs[0].Value, &owner); err != nil {
			return nil, nil, err
		}
		if owner != app {
			return nil, nil, taken(d)
		}
		cmps = append(cmps, unchanged(keyDomains+d, app))
	}
	for _, d := range old {
		if !slices.Contains(next, d) {
			ops = append(ops, clientv3.OpDelete(keyDomains+d))
		}
	}
	return cmps, ops, nil
}

// routes fills in what gateways need to know.
func routes(v *garden.View, st garden.Status, a apps, id int) {
	gateway := false
	for _, n := range st.Nodes {
		if n.Gateway {
			v.Gateways = append(v.Gateways, n.ID)
			gateway = gateway || n.ID == id
		}
	}
	if !gateway {
		return
	}
	for _, app := range a.Apps {
		for _, d := range app.Domains {
			v.Routes = append(v.Routes, garden.Route{Domain: d, Project: app.Project, App: app.Name})
		}
	}
}

// domainStatus combines what the gateways say about a domain.
func domainStatus(st garden.Status, domain string) garden.DomainStatus {
	d := garden.DomainStatus{Name: domain, Message: "no server is a gateway. An operator can choose one with: homegrown gateway add SERVER"}
	found := false
	for _, n := range st.Nodes {
		if !n.Gateway {
			continue
		}
		var problem string
		switch g := n.Report.Gateway; {
		case !n.Alive:
			problem = n.Name + " is away"
		case g == nil:
			problem = n.Name + " is still starting its gateway"
		case g.Problem != "":
			problem = n.Name + ": " + g.Problem
		default:
			text, ok := g.Domains[domain]
			if !ok {
				text = "waiting for the gateway"
			}
			problem = text
		}
		if problem == "" {
			return garden.DomainStatus{Name: domain, Ready: true}
		}
		if !found || n.Alive { // rather what a working gateway says
			d.Message, found = problem, true
		}
	}
	return d
}

// certs lets gateways share certificates. Their keys must not reach any other
// server.
func (s *Server) certs(ctx context.Context, id int, hash string, q garden.CertRequest) (garden.CertResponse, error) {
	var a garden.CertResponse
	st, err := s.status(ctx)
	if err != nil {
		return a, err
	}
	if !slices.ContainsFunc(st.Nodes, func(n garden.NodeStatus) bool { return n.ID == id && n.CertHash == hash && n.Gateway }) {
		return a, failure{403, "only gateways may do this"}
	}
	if len(q.Key) > 1000 || q.Key == "" && q.Op != garden.CertList {
		return a, failure{400, "invalid key"}
	}
	switch q.Op {
	case garden.CertStore:
		v := storedCert{q.Value, time.Now().Unix()}
		_, err = s.db.Txn(ctx).If(present(gatewayKey(id))).Then(put(keyCerts+q.Key, v)).Commit()
	case garden.CertLoad:
		var v storedCert
		err = s.get(ctx, keyCerts+q.Key, &v)
		if isNotFound(err) {
			return a, nil
		}
		a.Found, a.Value, a.Keys = err == nil, v.Value, []garden.CertKey{{Key: q.Key, Size: int64(len(v.Value)), Modified: v.Modified}}
	case garden.CertDelete:
		_, err = s.db.Txn(ctx).Then(clientv3.OpDelete(keyCerts+q.Key), clientv3.OpDelete(keyCerts+q.Key+"/", clientv3.WithPrefix())).Commit()
	case garden.CertList:
		prefix := keyCerts
		if q.Key != "" {
			prefix += strings.TrimSuffix(q.Key, "/") + "/"
		}
		var r *clientv3.GetResponse
		if r, err = s.db.Get(ctx, prefix, clientv3.WithPrefix()); err != nil {
			return a, err
		}
		for _, kv := range r.Kvs {
			var v storedCert
			if err := json.Unmarshal(kv.Value, &v); err != nil {
				return a, err
			}
			a.Keys = append(a.Keys, garden.CertKey{Key: strings.TrimPrefix(string(kv.Key), keyCerts), Size: int64(len(v.Value)), Modified: v.Modified})
		}
	case garden.CertLock:
		a.Found, err = s.lock(ctx, keyCertLocks+q.Key, q.Holder)
	case garden.CertUnlock:
		_, err = s.db.Txn(ctx).If(unchanged(keyCertLocks+q.Key, q.Holder)).Then(clientv3.OpDelete(keyCertLocks + q.Key)).Commit()
	default:
		err = failure{400, "unknown operation"}
	}
	return a, err
}

// lock takes a lock or extends it, and reports whether the holder has it.
func (s *Server) lock(ctx context.Context, key, holder string) (bool, error) {
	if holder == "" {
		return false, failure{400, "a lock needs a holder"}
	}
	lease, err := s.db.Grant(ctx, lockSeconds)
	if err != nil {
		return false, err
	}
	set := put(key, holder, clientv3.WithLease(lease.ID))
	r, err := s.db.Txn(ctx).If(absent(key)).Then(set).Commit()
	if err != nil || r.Succeeded {
		return err == nil, err
	}
	r, err = s.db.Txn(ctx).If(unchanged(key, holder)).Then(set).Commit()
	if err != nil {
		return false, err
	}
	if !r.Succeeded {
		_, err = s.db.Revoke(ctx, lease.ID)
	}
	return r.Succeeded, err
}
