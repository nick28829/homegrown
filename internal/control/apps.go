package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

const (
	keyApps     = "/apps/" // project/name
	keyStates   = "/appstates/"
	keyReplicas = "/replicas/"
	keyVolumes  = "/volumes/" // project/app
	// keyPlan changes with every change by the scheduler. Two servers that
	// both think they lead can therefore not both act on the same state.
	keyPlan = "/plan"
)

// Images looks images up in their registry.
type Images interface {
	// Find returns the image by its content and the architectures it runs on.
	// The login may be nil.
	Find(ctx context.Context, image string, login *garden.Registry) (pinned string, archs []string, err error)
}

func (s *Server) apps(ctx context.Context) (apps, error) {
	a := apps{States: map[string]garden.AppState{}}
	r, err := s.db.Txn(ctx).Then(
		clientv3.OpGet(keyApps, clientv3.WithPrefix()),
		clientv3.OpGet(keyStates, clientv3.WithPrefix()),
		clientv3.OpGet(keyReplicas, clientv3.WithPrefix()),
		clientv3.OpGet(keyPlan),
		clientv3.OpGet(keyVolumes, clientv3.WithPrefix()),
	).Commit()
	if err != nil {
		return a, err
	}
	kvs := func(i int) []*mvccpb.KeyValue { return r.Responses[i].GetResponseRange().Kvs }
	for _, kv := range kvs(0) {
		var v garden.App
		if err := json.Unmarshal(kv.Value, &v); err != nil {
			return a, err
		}
		a.Apps = append(a.Apps, v)
	}
	for _, kv := range kvs(1) {
		var v garden.AppState
		if err := json.Unmarshal(kv.Value, &v); err != nil {
			return a, err
		}
		a.States[strings.TrimPrefix(string(kv.Key), keyStates)] = v
	}
	for _, kv := range kvs(2) {
		var v garden.Replica
		if err := json.Unmarshal(kv.Value, &v); err != nil {
			return a, err
		}
		a.Replicas = append(a.Replicas, v)
	}
	for _, kv := range kvs(3) {
		a.revision = kv.ModRevision
	}
	for _, kv := range kvs(4) {
		var v garden.Volume
		if err := json.Unmarshal(kv.Value, &v); err != nil {
			return a, err
		}
		a.Volumes = append(a.Volumes, v)
	}
	return a, nil
}

// maxChanges keeps a transaction within etcd's limits.
const maxChanges = 500

// scheduleApps starts and removes containers.
func (s *Server) scheduleApps(ctx context.Context, st garden.Status) error {
	a, err := s.apps(ctx)
	if err != nil {
		return err
	}
	p := schedule(st, a, time.Now().UTC())
	var ops []clientv3.Op
	for _, v := range p.volumes { // before the containers that use them
		ops = append(ops, put(keyVolumes+v.AppKey(), v))
	}
	for _, id := range p.remove {
		ops = append(ops, clientv3.OpDelete(keyReplicas+id))
	}
	for _, r := range p.create {
		ops = append(ops, put(keyReplicas+r.ID, r))
	}
	for key, state := range p.states {
		ops = append(ops, put(keyStates+key, state))
	}
	for i := range a.States { // of deleted apps
		if !slices.ContainsFunc(a.Apps, func(app garden.App) bool { return app.Key() == i }) {
			ops = append(ops, clientv3.OpDelete(keyStates+i))
		}
	}
	if r := st.Reboot; r != nil && !r.Ready && moved(*r, st, a, p, time.Now()) {
		next := *r
		next.Ready = true
		ops = append(ops, put(keyReboot, next))
	}
	if len(ops) == 0 {
		return nil
	}
	ops = ops[:min(len(ops), maxChanges)] // the rest follows in the next run
	t, err := s.db.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(keyPlan), "=", a.revision)).
		Then(append(ops, clientv3.OpPut(keyPlan, ""))...).Commit()
	if err != nil || !t.Succeeded {
		return err
	}
	for _, r := range p.create {
		log.Printf("control: %s gets container %s on server %d", r.AppKey(), r.ID, r.Node)
	}
	for key, state := range p.states {
		if state.Message != "" {
			log.Printf("control: %s: %s", key, state.Message)
		}
	}
	return nil
}

// containers fills in what a server should run and where containers are.
func containers(v *garden.View, st garden.Status, a apps, id int) {
	ready := map[string]bool{}
	for _, n := range st.Nodes {
		for _, r := range n.Report.Replicas {
			ready[r.ID] = n.Alive && r.Ready
		}
	}
	for _, o := range a.Volumes {
		if o.Node == id {
			v.Volumes = append(v.Volumes, o)
		}
	}
	for _, r := range a.Replicas {
		if r.Node == id {
			v.Replicas = append(v.Replicas, r)
		}
		v.Endpoints = append(v.Endpoints, garden.Endpoint{
			Project: r.Project, App: r.App, Address: r.Address(st.Settings.Range), Port: r.Spec.Port, Ready: ready[r.ID],
		})
	}
}

// hidden replaces values that may be secret for those who must not see them.
const hidden = "(hidden)"

func withoutSecrets(s garden.Spec) garden.Spec {
	env := map[string]string{}
	for k := range s.Env {
		env[k] = hidden
	}
	s.Env = env
	return s
}

func (s *Server) appStatus(ctx context.Context, by actor) ([]garden.AppStatus, error) {
	st, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.apps(ctx)
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	states := map[string]garden.ReplicaState{}
	for _, n := range st.Nodes {
		names[n.ID] = n.Name
		for _, r := range n.Report.Replicas {
			r.Ready = r.Ready && n.Alive
			if !n.Alive {
				r.Message = "the server is away"
			}
			states[r.ID] = r
		}
	}
	all := []garden.AppStatus{}
	for _, app := range a.Apps {
		if !by.may(app.Project, garden.Viewer) {
			continue
		}
		v := garden.AppStatus{App: app, State: a.States[app.Key()]}
		if !by.may(app.Project, garden.Developer) {
			v.Spec = withoutSecrets(v.Spec)
			if v.State.Working != nil {
				w := withoutSecrets(*v.State.Working)
				v.State.Working = &w
			}
		}
		if p, err := garden.ParseSchedule(app.Schedule); app.Task() && err == nil && p != nil {
			v.Next = p.Next(time.Now())
		}
		for _, d := range app.Domains {
			v.Routes = append(v.Routes, domainStatus(st, d))
		}
		for _, r := range a.Replicas {
			if r.AppKey() != app.Key() {
				continue
			}
			c := states[r.ID]
			if c.ID == "" {
				c.Message = "starting"
			}
			if c.Done && c.Code == 0 {
				c.Message = "finished"
			}
			v.Replicas = append(v.Replicas, garden.ReplicaStatus{
				ID: r.ID, Node: names[r.Node], Address: r.Address(st.Settings.Range),
				Current: r.Version == app.Spec.Version(), Ready: c.Ready, Restarts: c.Restarts, Message: c.Message,
			})
		}
		all = append(all, v)
	}
	return all, nil
}

// deploy creates or changes an app.
func (s *Server) deploy(ctx context.Context, by actor, app garden.App) error {
	if err := app.Check(); err != nil {
		return failure{400, err.Error()}
	}
	if err := s.get(ctx, keyProjects+app.Project, &garden.Project{}); isNotFound(err) {
		return noProject(app.Project)
	} else if err != nil {
		return err
	}
	login, err := s.registry(ctx, app.Project, app.Spec.Image)
	if err != nil {
		return err
	}
	app.Spec.Pinned, app.Spec.Archs, err = s.cfg.Images.Find(ctx, app.Spec.Image, login)
	if err != nil {
		return failure{400, fmt.Sprintf("the image %s cannot be used: %v", app.Spec.Image, err)}
	}
	slices.Sort(app.Spec.Archs)
	app.Changed = time.Now().UTC()
	key := keyApps + app.Key()
	for range 5 {
		var old garden.App
		rev, err := s.getRev(ctx, key, &old) // 0 if there is none
		if err != nil && !isNotFound(err) {
			return err
		}
		cmps, ops, err := s.claim(ctx, app.Key(), old.Domains, app.Domains)
		if err != nil {
			return err
		}
		secrets, err := s.refer(ctx, &app)
		if err != nil {
			return err
		}
		cmps = append(cmps, secrets...)
		ops = append(ops, put(key, app))
		// Deploying a version again that did not work gives it another chance.
		var state garden.AppState
		if err := s.get(ctx, keyStates+app.Key(), &state); err != nil && !isNotFound(err) {
			return err
		}
		if state.Failed != "" {
			state.Failed, state.Message = "", ""
			ops = append(ops, put(keyStates+app.Key(), state), clientv3.OpPut(keyPlan, ""))
		}
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: "deploy app", Project: app.Project, Target: app.Name},
			append(cmps, at(key, rev), present(keyProjects+app.Project)), ops...)
		if err != nil || ok {
			return err
		}
	}
	return failure{409, "the app is being changed by someone else, try again"}
}

func (s *Server) deleteApp(ctx context.Context, by actor, project, name string) error {
	key := keyApps + project + "/" + name
	for range 5 {
		var old garden.App
		rev, err := s.getRev(ctx, key, &old)
		if isNotFound(err) {
			return failure{404, fmt.Sprintf("there is no app named %s in the project %s", name, project)}
		}
		if err != nil {
			return err
		}
		ops := []clientv3.Op{clientv3.OpDelete(key)}
		for _, d := range old.Domains {
			ops = append(ops, clientv3.OpDelete(keyDomains+d))
		}
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: "delete app", Project: project, Target: name}, []clientv3.Cmp{at(key, rev)}, ops...)
		if err != nil || ok {
			return err
		}
	}
	return failure{409, "the app is being changed by someone else, try again"}
}

func noContainer(id string) error { return failure{404, "there is no container " + id} }

// replica finds a container and the server it runs on.
func (s *Server) replica(ctx context.Context, id string) (garden.Replica, error) {
	var r garden.Replica
	err := s.get(ctx, keyReplicas+id, &r)
	if isNotFound(err) {
		return r, noContainer(id)
	}
	return r, err
}
