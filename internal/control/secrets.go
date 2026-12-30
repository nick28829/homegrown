package control

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

const (
	keySecrets    = "/secrets/"    // project/name
	keyRegistries = "/registries/" // project/host

	// oldSecrets are kept, because an update that is undone needs the value
	// from before.
	oldSecrets = 10
)

type storedSecret struct {
	Name     string
	Changed  time.Time
	By       string
	Versions []secretVersion // the newest first
}

type secretVersion struct {
	ID   string
	Data []byte // sealed
}

func (v storedSecret) find(version string) (secretVersion, bool) {
	i := slices.IndexFunc(v.Versions, func(o secretVersion) bool { return o.ID == version })
	if i < 0 {
		return secretVersion{}, false
	}
	return v.Versions[i], true
}

type storedRegistry struct {
	garden.Registry
	Data []byte // sealed password
}

type stored[T any] struct {
	value    T
	revision int64
}

// appsOf reads the apps of a project, and the revision of that moment.
func (s *Server) appsOf(ctx context.Context, project string) ([]stored[garden.App], int64, error) {
	r, err := s.db.Get(ctx, keyApps+project+"/", clientv3.WithPrefix())
	if err != nil {
		return nil, 0, err
	}
	var all []stored[garden.App]
	for _, kv := range r.Kvs {
		var a garden.App
		if err := json.Unmarshal(kv.Value, &a); err != nil {
			return nil, 0, err
		}
		all = append(all, stored[garden.App]{a, kv.ModRevision})
	}
	return all, r.Header.Revision, nil
}

// sameSince is true if nothing below a prefix was created or changed since.
func sameSince(prefix string, revision int64) clientv3.Cmp {
	return clientv3.Compare(clientv3.ModRevision(prefix), "<", revision+1).WithPrefix()
}

func usesSecret(a garden.App, name string) bool {
	for _, r := range a.Spec.Secrets {
		if r.Name == name {
			return true
		}
	}
	return false
}

func (s *Server) secrets(ctx context.Context, project string) ([]garden.SecretStatus, error) {
	all, err := list[storedSecret](ctx, s, keySecrets+project+"/")
	if err != nil {
		return nil, err
	}
	apps, _, err := s.appsOf(ctx, project)
	out := []garden.SecretStatus{}
	for _, v := range all {
		st := garden.SecretStatus{Name: v.Name, Changed: v.Changed, By: v.By, Apps: []string{}}
		for _, a := range apps {
			if usesSecret(a.value, v.Name) {
				st.Apps = append(st.Apps, a.value.Name)
			}
		}
		out = append(out, st)
	}
	return out, err
}

// setSecret stores a value. Apps that use it get new containers in the same
// step.
func (s *Server) setSecret(ctx context.Context, by actor, project, name, value string) error {
	if err := garden.CheckName(name); err != nil {
		return failure{400, err.Error()}
	}
	if value == "" || len(value) > garden.MaxSecret || strings.ContainsRune(value, 0) {
		return failure{400, fmt.Sprintf("a secret needs 1 to %d bytes, without null bytes", garden.MaxSecret)}
	}
	key := keySecrets + project + "/" + name
	for range 5 {
		var v storedSecret
		rev, err := s.getRev(ctx, key, &v)
		if err != nil && !isNotFound(err) {
			return err
		}
		if len(v.Versions) > 0 {
			old, err := s.vault.open(key, v.Versions[0].Data)
			if err != nil {
				return err
			}
			if string(old) == value {
				return nil // no reason to start containers again
			}
		}
		data, err := s.vault.seal(key, []byte(value))
		if err != nil {
			return err
		}
		next := secretVersion{rand.Text()[:10], data}
		v.Name, v.Changed, v.By = name, time.Now().UTC(), by.name
		v.Versions = append([]secretVersion{next}, v.Versions...)
		v.Versions = v.Versions[:min(len(v.Versions), oldSecrets)]
		apps, seen, err := s.appsOf(ctx, project)
		if err != nil {
			return err
		}
		cmps := []clientv3.Cmp{at(key, rev), present(keyProjects + project), sameSince(keyApps+project+"/", seen)}
		ops := []clientv3.Op{put(key, v)}
		for _, a := range apps {
			if !usesSecret(a.value, name) {
				continue
			}
			for env, r := range a.value.Spec.Secrets {
				if r.Name == name {
					a.value.Spec.Secrets[env] = garden.SecretRef{Name: name, Version: next.ID}
				}
			}
			ops = append(ops, put(keyApps+a.value.Key(), a.value))
		}
		if len(ops) > maxChanges {
			return failure{409, "too many apps use this secret"}
		}
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: "set secret", Project: project, Target: name}, cmps, ops...)
		if err != nil || ok {
			return err
		}
		if err := s.get(ctx, keyProjects+project, &garden.Project{}); isNotFound(err) {
			return noProject(project)
		}
	}
	return failure{409, "the project is being changed by someone else, try again"}
}

func (s *Server) removeSecret(ctx context.Context, by actor, project, name string) error {
	key := keySecrets + project + "/" + name
	for range 5 {
		apps, seen, err := s.appsOf(ctx, project)
		if err != nil {
			return err
		}
		for _, a := range apps {
			if usesSecret(a.value, name) {
				return failure{409, fmt.Sprintf("the app %s still uses the secret %s", a.value.Name, name)}
			}
		}
		if err := s.get(ctx, key, &storedSecret{}); isNotFound(err) {
			return failure{404, fmt.Sprintf("there is no secret named %s in the project %s", name, project)}
		}
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: "remove secret", Project: project, Target: name},
			[]clientv3.Cmp{present(key), sameSince(keyApps+project+"/", seen)}, clientv3.OpDelete(key))
		if err != nil || ok {
			return err
		}
	}
	return failure{409, "the project is being changed by someone else, try again"}
}

// refer fills in the current versions of the secrets that an app uses. The
// conditions prevent that one is deleted at the same moment.
func (s *Server) refer(ctx context.Context, app *garden.App) ([]clientv3.Cmp, error) {
	var cmps []clientv3.Cmp
	seen := map[string]bool{}
	for env, r := range app.Spec.Secrets {
		key := keySecrets + app.Project + "/" + r.Name
		var v storedSecret
		rev, err := s.getRev(ctx, key, &v)
		if isNotFound(err) {
			return nil, failure{400, fmt.Sprintf("there is no secret named %s in the project %s. Create it with: homegrown secret set %s --project %s", r.Name, app.Project, r.Name, app.Project)}
		}
		if err != nil {
			return nil, err
		}
		app.Spec.Secrets[env] = garden.SecretRef{Name: r.Name, Version: v.Versions[0].ID}
		if !seen[key] {
			seen[key] = true
			cmps = append(cmps, at(key, rev))
		}
	}
	return cmps, nil
}

func (s *Server) registries(ctx context.Context, project string) ([]garden.Registry, error) {
	all, err := list[storedRegistry](ctx, s, keyRegistries+project+"/")
	out := []garden.Registry{}
	for _, v := range all {
		out = append(out, v.Registry)
	}
	return out, err
}

func (s *Server) setRegistry(ctx context.Context, by actor, project string, r garden.Registry) error {
	host, err := garden.RegistryHost(r.Host + "/x/y")
	if err != nil || host != r.Host {
		return failure{400, fmt.Sprintf("%q is not a registry. Use for example ghcr.io or docker.io", r.Host)}
	}
	if r.User == "" || r.Password == "" || len(r.User)+len(r.Password) > garden.MaxSecret {
		return failure{400, "a registry needs a user name and a password or token"}
	}
	key := keyRegistries + project + "/" + r.Host
	v := storedRegistry{Registry: garden.Registry{Host: r.Host, User: r.User, Changed: time.Now().UTC(), By: by.name}}
	if v.Data, err = s.vault.seal(key, []byte(r.Password)); err != nil {
		return err
	}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "set registry login", Project: project, Target: r.Host},
		[]clientv3.Cmp{present(keyProjects + project)}, put(key, v))
	if err == nil && !ok {
		return noProject(project)
	}
	return err
}

func (s *Server) removeRegistry(ctx context.Context, by actor, project, host string) error {
	key := keyRegistries + project + "/" + host
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "remove registry login", Project: project, Target: host},
		[]clientv3.Cmp{present(key)}, clientv3.OpDelete(key))
	if err == nil && !ok {
		return failure{404, fmt.Sprintf("the project %s has no login for %s", project, host)}
	}
	return err
}

// registry returns the login that a project uses for an image, or nil.
func (s *Server) registry(ctx context.Context, project, image string) (*garden.Registry, error) {
	host, err := garden.RegistryHost(image)
	if err != nil {
		return nil, failure{400, err.Error()}
	}
	key := keyRegistries + project + "/" + host
	var v storedRegistry
	if err := s.get(ctx, key, &v); isNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	password, err := s.vault.open(key, v.Data)
	v.Password = string(password)
	return &v.Registry, err
}

// confide gives a server the secrets and logins of its own containers. One
// that is missing only stops the containers that need it.
func (s *Server) confide(ctx context.Context, v *garden.View) error {
	v.Secrets, v.Registries = map[string]string{}, map[string]garden.Registry{}
	loaded := map[string]storedSecret{}
	for _, r := range v.Replicas {
		for _, ref := range r.Spec.Secrets {
			key := keySecrets + r.Project + "/" + ref.Name
			if _, ok := loaded[key]; !ok {
				var x storedSecret
				if err := s.get(ctx, key, &x); err != nil && !isNotFound(err) {
					return err
				}
				loaded[key] = x
			}
			if x, ok := loaded[key].find(ref.Version); ok {
				value, err := s.vault.open(key, x.Data)
				if err != nil {
					log.Printf("control: the secret %s of %s: %v", ref.Name, r.Project, err)
					continue
				}
				v.Secrets[garden.SecretKey(r.Project, ref)] = string(value)
			}
		}
		host, err := garden.RegistryHost(r.Spec.Image)
		if _, ok := v.Registries[r.Project+"/"+host]; ok || err != nil {
			continue
		}
		login, err := s.registry(ctx, r.Project, r.Spec.Image)
		if err != nil {
			log.Printf("control: the login of %s for %s: %v", r.Project, host, err)
			continue
		}
		if login != nil {
			v.Registries[r.Project+"/"+host] = *login
		}
	}
	return nil
}
