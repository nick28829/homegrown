package control

import (
	"context"
	"fmt"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

func (s *Server) volumes(ctx context.Context, project string) ([]garden.VolumeStatus, error) {
	st, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	all, err := list[garden.Volume](ctx, s, keyVolumes+project+"/")
	if err != nil {
		return nil, err
	}
	apps, _, err := s.appsOf(ctx, project)
	out := []garden.VolumeStatus{}
	for _, v := range all {
		x := garden.VolumeStatus{App: v.App, Names: v.Names, Created: v.Created, Server: "a server that is gone"}
		for _, n := range st.Nodes {
			if n.ID == v.Node {
				x.Server = n.Name
			}
		}
		for _, a := range apps {
			x.Used = x.Used || a.value.Name == v.App && len(a.value.Spec.Volumes) > 0
		}
		out = append(out, x)
	}
	return out, err
}

// removeVolumes gives up the data of an app that does not use it any more. Its
// server keeps the files for some days.
func (s *Server) removeVolumes(ctx context.Context, by actor, project, app string) error {
	key := project + "/" + app
	for range 5 {
		var a garden.App
		rev, err := s.getRev(ctx, keyApps+key, &a)
		if err != nil && !isNotFound(err) {
			return err
		}
		if len(a.Spec.Volumes) > 0 {
			return failure{409, fmt.Sprintf("the app %s still uses its volumes. Delete the app first", app)}
		}
		if err := s.get(ctx, keyVolumes+key, &garden.Volume{}); isNotFound(err) {
			return failure{404, fmt.Sprintf("the app %s has no volumes in the project %s", app, project)}
		} else if err != nil {
			return err
		}
		// The scheduler must not plan with these volumes any more.
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: "delete volumes", Project: project, Target: app},
			[]clientv3.Cmp{at(keyApps+key, rev), present(keyVolumes + key)}, clientv3.OpDelete(keyVolumes+key), clientv3.OpPut(keyPlan, ""))
		if err != nil || ok {
			return err
		}
	}
	return failure{409, "the app is being changed by someone else, try again"}
}

// startTask asks the scheduler to run a task now.
func (s *Server) startTask(ctx context.Context, by actor, project, name string) error {
	key := project + "/" + name
	for range 5 {
		var a garden.App
		rev, err := s.getRev(ctx, keyApps+key, &a)
		if isNotFound(err) || err == nil && !a.Task() {
			return failure{404, fmt.Sprintf("there is no task named %s in the project %s", name, project)}
		}
		if err != nil {
			return err
		}
		var state garden.AppState
		before, err := s.getRev(ctx, keyStates+key, &state)
		if err != nil && !isNotFound(err) {
			return err
		}
		if state.Start || len(state.Runs) > 0 && state.Runs[0].Ended.IsZero() {
			return failure{409, name + " is already running"}
		}
		state.Start = true
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: "start task", Project: project, Target: name},
			[]clientv3.Cmp{at(keyApps+key, rev), at(keyStates+key, before)}, put(keyStates+key, state), clientv3.OpPut(keyPlan, ""))
		if err != nil || ok {
			return err
		}
	}
	return failure{409, "the task is being changed by someone else, try again"}
}
