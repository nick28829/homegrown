package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
	"homegrown.tech/internal/pki"
)

const (
	keyProjects = "/projects/"
	keyUsers    = "/users/"
	keySessions = "/sessions/" // hash of the secret
	keyInvites  = "/invites/"  // hash of the secret
	keyMachines = "/machines/" // project/name

	sessionLife = 30 * 24 * time.Hour
	inviteLife  = 3 * 24 * time.Hour

	sessionPrefix = "hgs."
	machinePrefix = "hgm."
)

// grant lets someone in until it expires. Leases of etcd are not exact enough,
// because they start again when the leader changes.
type grant struct {
	User    string
	Expires time.Time
}

// actor is who sent a request.
type actor struct {
	name     string // for the audit log
	user     string // empty for machine tokens and the server's administrator
	operator bool
	factor   bool
	session  string // key of the session
	// projects are those that a user or a machine token has a role in.
	projects map[string]garden.Role
}

func (a actor) may(project string, need garden.Role) bool {
	return a.operator || a.projects[project].Includes(need)
}

var errSignIn = failure{401, "you are not signed in, or no longer. Use: homegrown login"}

// identify finds out who sent a request from its secret.
func (s *Server) identify(ctx context.Context, r *http.Request) (actor, error) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Other websites can make a browser send the cookie, but not this header.
	if c, err := r.Cookie(webCookie); !ok && err == nil && fromWeb(r) {
		secret, ok = c.Value, strings.HasPrefix(c.Value, sessionPrefix)
	}
	switch {
	case ok && strings.HasPrefix(secret, sessionPrefix):
		return s.session(ctx, secret)
	case ok && strings.HasPrefix(secret, machinePrefix):
		return s.machine(ctx, secret)
	}
	return actor{}, errSignIn
}

func (s *Server) session(ctx context.Context, secret string) (actor, error) {
	key := keySessions + garden.HashSecret(secret)
	var g grant
	var u garden.User
	err := s.get(ctx, key, &g)
	if err == nil && !time.Now().Before(g.Expires) {
		return actor{}, errSignIn
	}
	if err == nil {
		err = s.get(ctx, keyUsers+g.User, &u)
	}
	if errors.Is(err, errNotFound) {
		return actor{}, errSignIn
	}
	if err != nil {
		return actor{}, err
	}
	a := actor{name: u.Name, user: u.Name, operator: u.Operator, factor: u.Factor != nil, session: key, projects: map[string]garden.Role{}}
	all, err := list[garden.Project](ctx, s, keyProjects)
	for _, p := range all {
		if role, ok := p.Members[u.Name]; ok {
			a.projects[p.Name] = role
		}
	}
	return a, err
}

// machine checks a token like hgm.project.name.random.
func (s *Server) machine(ctx context.Context, secret string) (actor, error) {
	refused := failure{401, "the machine token is wrong, expired or was deleted"}
	f := strings.Split(secret, ".")
	if len(f) != 4 || garden.CheckName(f[1]) != nil || garden.CheckName(f[2]) != nil {
		return actor{}, refused
	}
	var t garden.MachineToken
	err := s.get(ctx, keyMachines+f[1]+"/"+f[2], &t)
	if errors.Is(err, errNotFound) {
		return actor{}, refused
	}
	if err != nil {
		return actor{}, err
	}
	if subtle.ConstantTimeCompare([]byte(t.Hash), []byte(garden.HashSecret(secret))) != 1 || !time.Now().Before(t.Expires) {
		return actor{}, refused
	}
	return actor{name: "token " + t.Project + "/" + t.Name, projects: map[string]garden.Role{t.Project: t.Role}}, nil
}

// list reads all values below a prefix.
func list[T any](ctx context.Context, s *Server, prefix string) ([]T, error) {
	r, err := s.db.Get(ctx, prefix, clientv3.WithPrefix())
	if err != nil {
		return nil, err
	}
	all := make([]T, len(r.Kvs))
	for i, kv := range r.Kvs {
		if err := json.Unmarshal(kv.Value, &all[i]); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// origin is the address that counts for the limit on failed attempts. Only
// gateways of the garden may name another one.
func origin(r *http.Request, private netip.Prefix) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	a, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	a = a.Unmap()
	if private.Contains(a) && a == network.Address(private, int(a.As4()[2])) {
		if f, err := netip.ParseAddr(r.Header.Get("X-Forwarded-For")); err == nil {
			a = f.Unmap()
		}
	}
	if a.Is6() { // one customer usually has a whole /64
		p, _ := a.WithZone("").Prefix(64)
		a = p.Addr()
	}
	return a.String()
}

func (s *Server) login(ctx context.Context, r *http.Request, q garden.LoginRequest) (garden.Session, error) {
	key := origin(r, s.cfg.Range) + " " + q.Name
	if err := s.attempts.allowed(key, time.Now()); err != nil {
		return garden.Session{}, err
	}
	if len(q.Password) > 1000 || garden.CheckName(q.Name) != nil {
		return garden.Session{}, failure{400, "the name or the password is not valid"}
	}
	var u garden.User
	rev, err := s.getRev(ctx, keyUsers+q.Name, &u)
	if err != nil && !errors.Is(err, errNotFound) {
		return garden.Session{}, err
	}
	ok, err := checkPassword(ctx, u.Password, q.Password)
	if err != nil {
		return garden.Session{}, err
	}
	if ok && u.Factor != nil {
		if q.Code == "" {
			return garden.Session{}, errNeedCode
		}
		err := s.checkFactor(&u, u.Factor, q.Code)
		s.attempts.add(key, err == nil, time.Now())
		if err != nil {
			return garden.Session{}, err
		}
	} else {
		s.attempts.add(key, ok, time.Now())
	}
	if !ok {
		return garden.Session{}, failure{401, "the name or the password is wrong"}
	}
	write := put(keyUsers+u.Name, u) // the code was used
	session, put := newSession(u.Name)
	// The password must still be the same, and the user exist.
	ok, err = s.change(ctx, garden.Change{By: u.Name, Action: "sign in"},
		[]clientv3.Cmp{at(keyUsers+u.Name, rev)}, put, write)
	if err == nil && !ok {
		err = failure{409, "the user was changed at the same time, try again"}
	}
	return session, err
}

func newSession(user string) (garden.Session, clientv3.Op) {
	v := garden.Session{User: user, Secret: sessionPrefix + rand.Text() + rand.Text(), Expires: time.Now().UTC().Add(sessionLife)}
	return v, put(keySessions+garden.HashSecret(v.Secret), grant{user, v.Expires})
}

// unchanged is true while the stored text is the same.
func unchanged(key, v string) clientv3.Cmp {
	raw, _ := json.Marshal(v) // cannot fail
	return clientv3.Compare(clientv3.Value(key), "=", string(raw))
}

// sessionsOf lists the keys of a user's sessions.
func (s *Server) sessionsOf(ctx context.Context, user string) ([]string, error) {
	r, err := s.db.Get(ctx, keySessions, clientv3.WithPrefix())
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, kv := range r.Kvs {
		var g grant
		if json.Unmarshal(kv.Value, &g) == nil && g.User == user {
			keys = append(keys, string(kv.Key))
		}
	}
	return keys, nil
}

// endSessions signs a user out everywhere. It comes after the change that
// makes it necessary, so that nobody can sign in with the old password in
// between.
func (s *Server) endSessions(ctx context.Context, user, except string) error {
	keys, err := s.sessionsOf(ctx, user)
	for _, k := range keys {
		if err == nil && k != except {
			_, err = s.db.Delete(ctx, k)
		}
	}
	return err
}

// accept uses an invitation to choose a password.
func (s *Server) accept(ctx context.Context, q garden.AcceptRequest) (garden.Session, error) {
	refused := failure{403, "the invitation is wrong, expired or already used. Ask an operator for a new one"}
	key := keyInvites + garden.HashSecret(q.Secret)
	var g grant
	var u garden.User
	var rev int64
	err := s.get(ctx, key, &g)
	if err == nil {
		rev, err = s.getRev(ctx, keyUsers+g.User, &u)
	}
	if errors.Is(err, errNotFound) || err == nil && !time.Now().Before(g.Expires) {
		return garden.Session{}, refused
	}
	if err != nil {
		return garden.Session{}, err
	}
	if err := garden.CheckPassword(u.Name, q.Password); err != nil {
		return garden.Session{}, failure{400, err.Error()}
	}
	if u.Password, err = hashPassword(ctx, q.Password); err != nil {
		return garden.Session{}, err
	}
	u.Factor, u.NewFactor = nil, nil // maybe the phone was lost
	session, signIn := newSession(u.Name)
	ok, err := s.change(ctx, garden.Change{By: u.Name, Action: "choose a password"},
		[]clientv3.Cmp{present(key), at(keyUsers+u.Name, rev)}, clientv3.OpDelete(key), put(keyUsers+u.Name, u), signIn)
	if err == nil && !ok {
		err = refused
	}
	if err != nil {
		return garden.Session{}, err
	}
	return session, s.endSessions(ctx, u.Name, keySessions+garden.HashSecret(session.Secret))
}

func (s *Server) logout(ctx context.Context, by actor) error {
	_, err := s.db.Delete(ctx, by.session)
	return err
}

// access tells someone how to reach the garden from anywhere.
func (s *Server) access(ctx context.Context, secret string) (garden.Access, error) {
	st, err := s.status(ctx)
	if err != nil {
		return garden.Access{}, err
	}
	ca, err := s.ca(ctx)
	if err != nil {
		return garden.Access{}, err
	}
	return garden.Access{Secret: secret, Fingerprint: pki.Fingerprint(ca.Cert), Addresses: s.publicAddresses(st)}, nil
}

func (s *Server) publicAddresses(st garden.Status) []string {
	all := s.addresses(st)
	if d := st.Settings.Domain; d != "" {
		all = append([]string{d + ":443"}, all...)
	}
	return all
}

func (s *Server) me(ctx context.Context, by actor) (garden.Me, error) {
	st, err := s.status(ctx)
	return garden.Me{
		Name: by.name, User: by.user != "", Factor: by.factor, Operator: by.operator, Projects: by.projects, Addresses: s.publicAddresses(st),
	}, err
}

func (s *Server) users(ctx context.Context) ([]garden.UserStatus, error) {
	users, err := list[garden.User](ctx, s, keyUsers)
	if err != nil {
		return nil, err
	}
	projects, err := list[garden.Project](ctx, s, keyProjects)
	all := []garden.UserStatus{}
	for _, u := range users {
		v := garden.UserStatus{Name: u.Name, Operator: u.Operator, Created: u.Created, Invited: u.Password == "", Factor: u.Factor != nil, Projects: map[string]garden.Role{}}
		for _, p := range projects {
			if role, ok := p.Members[u.Name]; ok {
				v.Projects[p.Name] = role
			}
		}
		all = append(all, v)
	}
	return all, err
}

// addUser creates a user and returns the invitation.
func (s *Server) addUser(ctx context.Context, by actor, name string, operator bool) (string, error) {
	if err := garden.CheckName(name); err != nil {
		return "", failure{400, err.Error()}
	}
	// Removing an earlier user with this name may have stopped halfway.
	if err := s.get(ctx, keyUsers+name, &garden.User{}); isNotFound(err) {
		if err := s.forget(ctx, by, name); err != nil {
			return "", err
		}
	}
	u := garden.User{Name: name, Operator: operator, Created: time.Now().UTC()}
	action := "add user"
	if operator {
		action = "add operator"
	}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: action, Target: name}, []clientv3.Cmp{absent(keyUsers + name)}, put(keyUsers+name, u))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", failure{409, fmt.Sprintf("there is already a user named %s", name)}
	}
	return s.invite(ctx, by, name)
}

// invite lets a user choose a password, also a new one.
func (s *Server) invite(ctx context.Context, by actor, name string) (string, error) {
	secret := rand.Text() + rand.Text()
	a, err := s.access(ctx, secret)
	if err != nil {
		return "", err
	}
	g := grant{name, time.Now().UTC().Add(inviteLife)}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "invite user", Target: name},
		[]clientv3.Cmp{present(keyUsers + name)}, put(keyInvites+garden.HashSecret(secret), g))
	if err == nil && !ok {
		err = failure{404, fmt.Sprintf("there is no user named %s", name)}
	}
	return a.Encode(garden.Invitation), err
}

func (s *Server) removeUser(ctx context.Context, by actor, name string) error {
	if name == by.user {
		return failure{409, "you cannot remove yourself"}
	}
	invites, err := s.db.Get(ctx, keyInvites, clientv3.WithPrefix())
	if err != nil {
		return err
	}
	ops := []clientv3.Op{clientv3.OpDelete(keyUsers + name)}
	for _, kv := range invites.Kvs {
		var g grant
		if json.Unmarshal(kv.Value, &g) == nil && g.User == name && len(ops) < maxChanges {
			ops = append(ops, clientv3.OpDelete(string(kv.Key)))
		}
	}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "remove user", Target: name}, []clientv3.Cmp{present(keyUsers + name)}, ops...)
	if err == nil && !ok {
		return failure{404, fmt.Sprintf("there is no user named %s", name)}
	}
	if err != nil {
		return err
	}
	return s.forget(ctx, by, name)
}

// forget deletes sessions and memberships of a user who does not exist.
func (s *Server) forget(ctx context.Context, by actor, name string) error {
	projects, err := list[garden.Project](ctx, s, keyProjects)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if _, ok := p.Members[name]; ok {
			if err := s.setMember(ctx, by, p.Name, name, ""); err != nil {
				return err
			}
		}
	}
	return s.endSessions(ctx, name, "")
}

func (s *Server) projects(ctx context.Context, by actor) ([]garden.Project, error) {
	all, err := list[garden.Project](ctx, s, keyProjects)
	return slices.DeleteFunc(all, func(p garden.Project) bool { return !by.may(p.Name, garden.Viewer) }), err
}

func (s *Server) addProject(ctx context.Context, by actor, name string) error {
	if err := garden.CheckName(name); err != nil {
		return failure{400, err.Error()}
	}
	p := garden.Project{Name: name, Created: time.Now().UTC()}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "add project", Project: name}, []clientv3.Cmp{absent(keyProjects + name)}, put(keyProjects+name, p))
	if err == nil && !ok {
		return failure{409, fmt.Sprintf("there is already a project named %s", name)}
	}
	return err
}

func noProject(name string) error {
	return failure{404, fmt.Sprintf("there is no project named %s. Create it with: homegrown project add %s", name, name)}
}

func (s *Server) removeProject(ctx context.Context, by actor, name string) error {
	empty, clear := absent(keyApps+name+"/").WithPrefix(), absent(keyVolumes+name+"/").WithPrefix()
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "remove project", Project: name},
		[]clientv3.Cmp{present(keyProjects + name), empty, clear},
		clientv3.OpDelete(keyProjects+name), clientv3.OpDelete(keyMachines+name+"/", clientv3.WithPrefix()),
		clientv3.OpDelete(keySecrets+name+"/", clientv3.WithPrefix()), clientv3.OpDelete(keyRegistries+name+"/", clientv3.WithPrefix()))
	if err != nil || ok {
		return err
	}
	if err := s.get(ctx, keyProjects+name, &garden.Project{}); errors.Is(err, errNotFound) {
		return noProject(name)
	}
	return failure{409, "the project still has apps or volumes. Delete them first, see: homegrown apps, and: homegrown volume list --project " + name}
}

// setMember gives a user a role in a project. An empty role takes it away.
func (s *Server) setMember(ctx context.Context, by actor, project, user string, role garden.Role) error {
	action := "remove member"
	cmps := []clientv3.Cmp{}
	if role != "" {
		if err := role.Check(); err != nil {
			return failure{400, err.Error()}
		}
		if err := s.get(ctx, keyUsers+user, &garden.User{}); errors.Is(err, errNotFound) {
			return failure{404, fmt.Sprintf("there is no user named %s. An operator can add one", user)}
		}
		action = "make " + string(role)
		cmps = append(cmps, present(keyUsers+user))
	}
	for range 5 {
		var p garden.Project
		rev, err := s.getRev(ctx, keyProjects+project, &p)
		if errors.Is(err, errNotFound) {
			return noProject(project)
		}
		if err != nil {
			return err
		}
		if role == "" {
			if _, ok := p.Members[user]; !ok {
				return failure{404, fmt.Sprintf("%s is not a member of %s", user, project)}
			}
			delete(p.Members, user)
		} else {
			if p.Members == nil {
				p.Members = map[string]garden.Role{}
			}
			p.Members[user] = role
		}
		ok, err := s.change(ctx, garden.Change{By: by.name, Action: action, Project: project, Target: user}, append(cmps, at(keyProjects+project, rev)), put(keyProjects+project, p))
		if err != nil || ok {
			return err
		}
	}
	return failure{409, "the project is being changed by someone else, try again"}
}

func (s *Server) machines(ctx context.Context, project string) ([]garden.MachineToken, error) {
	all, err := list[garden.MachineToken](ctx, s, keyMachines+project+"/")
	for i := range all {
		all[i].Hash = ""
	}
	return all, err
}

func (s *Server) addMachine(ctx context.Context, by actor, t garden.MachineToken) (string, error) {
	now := time.Now().UTC()
	if err := t.Check(now); err != nil {
		return "", failure{400, err.Error()}
	}
	secret := machinePrefix + t.Project + "." + t.Name + "." + rand.Text() + rand.Text()
	t.By, t.Created, t.Hash = by.name, now, garden.HashSecret(secret)
	a, err := s.access(ctx, secret)
	if err != nil {
		return "", err
	}
	key := keyMachines + t.Project + "/" + t.Name
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "add " + string(t.Role) + " token", Project: t.Project, Target: t.Name},
		[]clientv3.Cmp{absent(key), present(keyProjects + t.Project)}, put(key, t))
	if err == nil && !ok {
		err = failure{409, fmt.Sprintf("there is already a token named %s, or the project was deleted", t.Name)}
	}
	return a.Encode(garden.Machine), err
}

func (s *Server) removeMachine(ctx context.Context, by actor, project, name string) error {
	key := keyMachines + project + "/" + name
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: "remove token", Project: project, Target: name}, []clientv3.Cmp{present(key)}, clientv3.OpDelete(key))
	if err == nil && !ok {
		return failure{404, fmt.Sprintf("there is no token named %s in the project %s", name, project)}
	}
	return err
}
