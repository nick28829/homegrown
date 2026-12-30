package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
	"go.etcd.io/etcd/server/v3/etcdserver/api/v3client"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/pki"
)

type anyImage struct{}

func (anyImage) Find(_ context.Context, image string, _ *garden.Registry) (string, []string, error) {
	return image, []string{"amd64"}, nil
}

// testServer runs the API with a real etcd, without a controller.
func testServer(t *testing.T) *Server {
	t.Helper()
	c := embed.NewConfig()
	c.Dir, c.LogLevel = t.TempDir(), "panic"
	c.ListenClientUrls, c.AdvertiseClientUrls = nil, nil
	u, _ := url.Parse("http://127.0.0.1:0")
	c.ListenPeerUrls = []url.URL{*u}
	// Servers are found by their private address.
	private, _ := url.Parse("http://10.90.1.1:2380")
	c.AdvertisePeerUrls = []url.URL{*private}
	c.InitialCluster = c.Name + "=" + private.String()
	e, err := embed.StartEtcd(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	<-e.Server.ReadyNotify()
	s := &Server{etcd: e, db: v3client.New(e.Server), cfg: Config{
		ID: 1, Name: "one", Range: netip.MustParsePrefix("10.90.0.0/16"), Images: anyImage{},
		Addresses: func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("5.0.0.1")} },
		Logs:      func(context.Context, garden.Replica) (string, error) { return "output", nil },
	}}
	s.cfg.VaultFile = filepath.Join(t.TempDir(), "secrets.key")
	for !s.isLeader() {
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

// person calls the API as somebody.
type person struct {
	t      *testing.T
	h      http.Handler
	secret string
}

func (c person) call(method, path string, in, out any) int {
	c.t.Helper()
	raw, _ := json.Marshal(in)
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+c.secret)
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if out != nil && w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			c.t.Fatal(err)
		}
	}
	return w.Code
}

func (c person) must(method, path string, in, out any) {
	c.t.Helper()
	if code := c.call(method, path, in, out); code != 200 {
		c.t.Fatalf("%s %s: %d", method, path, code)
	}
}

const password = "correct horse battery"

// fill creates a garden with one server.
func fill(t *testing.T, s *Server) {
	t.Helper()
	ca, _ := pki.NewCA()
	key, _ := ca.KeyPEM()
	window, _ := garden.ParseWindow("never")
	if err := s.Init(t.Context(), Bootstrap{
		CACert: pki.CertPEM(ca.Cert.Raw), CAKey: key, Settings: garden.Settings{Range: s.cfg.Range, Window: window},
		Node: garden.Node{ID: 1, Name: "one", CertHash: "h"},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAccess(t *testing.T) {
	s := testServer(t)
	fill(t, s)
	ctx := t.Context()
	root := person{t, s.People(true), ""}
	stranger := person{t, s.People(false), ""}
	invite := func(name string, operator bool) string {
		var text string
		root.must("POST", "/api/v1/users/"+name, garden.User{Operator: operator}, &text)
		a, err := garden.ParseAccess(garden.Invitation, text)
		if err != nil {
			t.Fatal(err)
		}
		return a.Secret
	}
	as := func(name string, operator bool) person {
		secret := invite(name, operator)
		var v garden.Session
		stranger.must("POST", "/api/v1/accept", garden.AcceptRequest{Secret: secret, Password: password}, &v)
		if code := stranger.call("POST", "/api/v1/accept", garden.AcceptRequest{Secret: secret, Password: password}, nil); code != 403 {
			t.Errorf("an invitation worked twice: %d", code)
		}
		return person{t, s.People(false), v.Secret}
	}
	root.must("POST", "/api/v1/projects/shop", nil, nil)
	root.must("POST", "/api/v1/projects/bank", nil, nil)
	people := map[string]person{"stranger": stranger, "nobody": as("nobody", false), "op": as("op", true)}
	for _, role := range []string{viewer, develop, admin} {
		people[role] = as(role, false)
		root.must("PUT", "/api/v1/projects/shop/members/"+role, role, nil)
	}
	app := garden.App{Replicas: 1, Domains: []string{"shop.example.com"}, Spec: garden.Spec{Image: "x", Port: 80, MemoryMB: 64, Env: map[string]string{"PASSWORD": "hush-hush"}}}
	people[develop].must("PUT", "/api/v1/projects/shop/apps/web", app, nil)

	t.Run("every route", func(t *testing.T) {
		// Who may use what, written down a second time on purpose.
		allowed := map[string][]string{
			anyone: {"stranger", "nobody", viewer, develop, admin, "op"}, signedIn: {"nobody", viewer, develop, admin, "op"},
			operator: {"op"}, viewer: {viewer, develop, admin, "op"}, develop: {develop, admin, "op"}, admin: {admin, "op"},
		}
		public := []string{"POST /api/v1/login", "POST /api/v1/accept"}
		for _, r := range s.routes() {
			if (r.who == anyone) != slices.Contains(public, r.pattern) {
				t.Errorf("%s is for %s", r.pattern, r.who)
			}
			method, path, _ := strings.Cut(r.pattern, " ")
			if method == "DELETE" || strings.HasSuffix(path, "logout") {
				path = strings.ReplaceAll(path, "{user}", "missing") // keep what the test needs
			}
			for _, project := range []string{"shop", "bank"} {
				p := strings.NewReplacer("{project}", project, "{name}", "missing", "{user}", "missing", "{id}", "missing", "{host}", "missing").Replace(path)
				if method == "DELETE" && p == "/api/v1/projects/"+project || strings.HasSuffix(p, "logout") {
					continue // tested below
				}
				for name, c := range people {
					want := slices.Contains(allowed[r.who], name)
					if project == "bank" && strings.Contains(path, "{project}") {
						want = name == "op"
					}
					// An allowed request may still fail, but for other reasons.
					code := c.call(method, p, "nonsense", nil)
					if got := code != 401 && code != 403; got != want && r.who != anyone {
						t.Errorf("%s as %s in %s: %d, allowed is %v", r.pattern, name, project, code, want)
					}
				}
			}
		}
	})

	t.Run("secrets are hidden", func(t *testing.T) {
		for name, want := range map[string]string{viewer: hidden, develop: "hush-hush"} {
			var all []garden.AppStatus
			people[name].must("GET", "/api/v1/apps", nil, &all)
			if len(all) != 1 || all[0].Spec.Env["PASSWORD"] != want {
				t.Errorf("%s sees %v", name, all)
			}
		}
		var all []garden.AppStatus
		people["nobody"].must("GET", "/api/v1/apps", nil, &all)
		var projects []garden.Project
		people["nobody"].must("GET", "/api/v1/projects", nil, &projects)
		if len(all)+len(projects) != 0 {
			t.Errorf("nobody sees %v %v", all, projects)
		}
		if _, err := s.db.Txn(ctx).Then(put(keyReplicas+"abc", garden.Replica{ID: "abc", Project: "shop"})).Commit(); err != nil {
			t.Fatal(err)
		}
		if a, b := people[viewer].call("GET", "/api/v1/containers/abc/logs", nil, nil), people["nobody"].call("GET", "/api/v1/containers/abc/logs", nil, nil); a != 200 || b != 404 {
			t.Errorf("logs: %d %d", a, b)
		}
	})

	t.Run("domains belong to one app", func(t *testing.T) {
		if code := root.call("PUT", "/api/v1/projects/bank/apps/web", app, nil); code != 409 {
			t.Errorf("bank took the domain of shop: %d", code)
		}
		if code := root.call("PUT", "/api/v1/domain", "shop.example.com", nil); code != 409 {
			t.Errorf("the garden took the domain of shop: %d", code)
		}
		other := app
		other.Domains = []string{"new.example.com"}
		people[develop].must("PUT", "/api/v1/projects/shop/apps/web", other, nil)
		root.must("PUT", "/api/v1/projects/bank/apps/web", app, nil)
		root.must("DELETE", "/api/v1/projects/bank/apps/web", nil, nil)
		root.must("PUT", "/api/v1/domain", "shop.example.com", nil)
		root.must("PUT", "/api/v1/domain", "", nil)
		people[develop].must("PUT", "/api/v1/projects/shop/apps/web", app, nil)
	})

	t.Run("machine tokens", func(t *testing.T) {
		add := func(name string, role garden.Role, life time.Duration) (person, int) {
			var text string
			code := people[admin].call("POST", "/api/v1/projects/shop/tokens/"+name, garden.MachineToken{Role: role, Expires: time.Now().Add(life)}, &text)
			a, _ := garden.ParseAccess(garden.Machine, text)
			return person{t, s.People(false), a.Secret}, code
		}
		if _, code := add("bad", garden.Admin, time.Hour); code != 400 {
			t.Errorf("a token became admin: %d", code)
		}
		if _, code := add("bad", garden.Viewer, 9000*time.Hour); code != 400 {
			t.Errorf("a token lasts too long: %d", code)
		}
		ci, _ := add("ci", garden.Developer, time.Hour)
		ci.must("PUT", "/api/v1/projects/shop/apps/web", app, nil)
		for _, p := range []string{"PUT /api/v1/projects/bank/apps/web", "GET /api/v1/projects/shop/tokens", "GET /api/v1/users"} {
			method, path, _ := strings.Cut(p, " ")
			if code := ci.call(method, path, app, nil); code != 403 {
				t.Errorf("%s with a token: %d", p, code)
			}
		}
		for _, secret := range []string{ci.secret + "x", "hgm.shop.ci.", "hgm.shop.missing.x", "hgm.../../x", "hgs.x", "", "hgm.bank.ci." + ci.secret[len("hgm.shop.ci."):]} {
			if code := (person{t, ci.h, secret}).call("GET", "/api/v1/me", nil, nil); code != 401 {
				t.Errorf("the token %q: %d", secret, code)
			}
		}
		short, _ := add("short", garden.Viewer, 1500*time.Millisecond)
		short.must("GET", "/api/v1/me", nil, nil)
		time.Sleep(1600 * time.Millisecond)
		if code := short.call("GET", "/api/v1/me", nil, nil); code != 401 {
			t.Errorf("an expired token works: %d", code)
		}
		if err := s.clean(ctx, time.Now()); err != nil {
			t.Error(err)
		}
		var all []garden.MachineToken
		people[admin].must("GET", "/api/v1/projects/shop/tokens", nil, &all)
		if len(all) != 1 || all[0].Hash != "" || all[0].By != "admin" {
			t.Errorf("tokens: %+v", all)
		}
		people[admin].must("DELETE", "/api/v1/projects/shop/tokens/ci", nil, nil)
		if code := ci.call("GET", "/api/v1/me", nil, nil); code != 401 {
			t.Errorf("a deleted token works: %d", code)
		}
	})

	t.Run("stored secrets", func(t *testing.T) { testSecrets(t, s, people) })

	t.Run("sessions", func(t *testing.T) {
		login := func(name, password string) (person, int) {
			var v garden.Session
			code := stranger.call("POST", "/api/v1/login", garden.LoginRequest{Name: name, Password: password}, &v)
			return person{t, stranger.h, v.Secret}, code
		}
		second, code := login(viewer, password)
		if code != 200 {
			t.Fatalf("sign in: %d", code)
		}
		second.must("POST", "/api/v1/logout", nil, nil)
		if code := second.call("GET", "/api/v1/me", nil, nil); code != 401 {
			t.Errorf("after signing out: %d", code)
		}
		people[viewer].must("GET", "/api/v1/me", nil, nil)
		// A new password ends the old sessions.
		var text string
		root.must("POST", "/api/v1/users/viewer/invitation", nil, &text)
		a, _ := garden.ParseAccess(garden.Invitation, text)
		if code := stranger.call("POST", "/api/v1/accept", garden.AcceptRequest{Secret: a.Secret, Password: "short"}, nil); code != 400 {
			t.Errorf("a short password: %d", code)
		}
		var v garden.Session
		stranger.must("POST", "/api/v1/accept", garden.AcceptRequest{Secret: a.Secret, Password: password + "2"}, &v)
		if code := people[viewer].call("GET", "/api/v1/me", nil, nil); code != 401 {
			t.Errorf("a session survived the new password: %d", code)
		}
		if _, code := login(viewer, password); code != 401 {
			t.Errorf("the old password works: %d", code)
		}
		for range freeAttempts {
			login("op", "wrong")
		}
		if _, code := login("op", password); code != 429 {
			t.Errorf("guessing has no limit: %d", code)
		}
		if _, code := login("ghost", "wrong"); code != 401 {
			t.Errorf("an unknown user: %d", code)
		}
	})

	t.Run("removing", func(t *testing.T) {
		root.must("DELETE", "/api/v1/users/admin", nil, nil)
		if code := people[admin].call("GET", "/api/v1/me", nil, nil); code != 401 {
			t.Errorf("a removed user: %d", code)
		}
		again := as(admin, false)
		var me garden.Me
		again.must("GET", "/api/v1/me", nil, &me)
		if len(me.Projects) != 0 {
			t.Errorf("a new user inherits %v", me.Projects)
		}
		if code := root.call("DELETE", "/api/v1/projects/shop", nil, nil); code != 409 {
			t.Errorf("deleted a project with apps: %d", code)
		}
		if code := people[develop].call("DELETE", "/api/v1/projects/shop", nil, nil); code != 403 {
			t.Errorf("a developer deletes a project: %d", code)
		}
		root.must("DELETE", "/api/v1/projects/shop/apps/web", nil, nil)
		root.must("DELETE", "/api/v1/projects/shop", nil, nil)
		if code := root.call("PUT", "/api/v1/projects/shop/apps/web", app, nil); code != 404 {
			t.Errorf("deployed to a deleted project: %d", code)
		}
		r, err := s.db.Get(ctx, keyDomains, clientv3.WithPrefix())
		if err != nil || len(r.Kvs) != 0 {
			t.Errorf("domains are left: %v %v", r, err)
		}
	})

	t.Run("audit log", func(t *testing.T) {
		var all []garden.Change
		people["op"].must("GET", "/api/v1/audit?limit=5000", nil, &all)
		text, _ := json.Marshal(all)
		for _, want := range []string{`"By":"token shop/ci","Action":"deploy app","Project":"shop","Target":"web"`, `"By":"root on one","Action":"remove user"`, `"Action":"make viewer"`} {
			if !strings.Contains(string(text), want) {
				t.Errorf("the log lacks %s", want)
			}
		}
		for _, secret := range []string{password, "hush-hush", "-value"} {
			if strings.Contains(string(text), secret) {
				t.Error("the log contains secrets")
			}
		}
		if !slices.IsSortedFunc(all, func(a, b garden.Change) int { return b.At.Compare(a.At) }) {
			t.Error("the log is not sorted")
		}
	})

	t.Run("certificates", func(t *testing.T) {
		q := garden.CertRequest{Op: garden.CertStore, Key: "certificates/a/a.key", Value: []byte("key")}
		if _, err := s.certs(ctx, 1, "h", q); err == nil {
			t.Error("a server that is no gateway stored a key")
		}
		root.must("PUT", "/api/v1/gateways/one", nil, nil)
		do := func(q garden.CertRequest) garden.CertResponse {
			t.Helper()
			a, err := s.certs(ctx, 1, "h", q)
			if err != nil {
				t.Error(err)
			}
			return a
		}
		do(q)
		if a := do(garden.CertRequest{Op: garden.CertLoad, Key: q.Key}); !a.Found || string(a.Value) != "key" {
			t.Errorf("load: %+v", a)
		}
		if a := do(garden.CertRequest{Op: garden.CertList, Key: "certificates"}); len(a.Keys) != 1 {
			t.Errorf("list: %+v", a)
		}
		do(garden.CertRequest{Op: garden.CertDelete, Key: "certificates/a"})
		if a := do(garden.CertRequest{Op: garden.CertLoad, Key: q.Key}); a.Found {
			t.Error("deleted, but still there")
		}
		lock := func(op, holder string) bool {
			return do(garden.CertRequest{Op: op, Key: "x", Holder: holder}).Found
		}
		if !lock(garden.CertLock, "a") || lock(garden.CertLock, "b") || !lock(garden.CertLock, "a") {
			t.Error("the lock does not exclude")
		}
		lock(garden.CertUnlock, "b")
		if lock(garden.CertLock, "b") {
			t.Error("b released the lock of a")
		}
		lock(garden.CertUnlock, "a")
		if !lock(garden.CertLock, "b") {
			t.Error("the lock is not free")
		}
		if _, err := s.certs(ctx, 1, "other", q); err == nil {
			t.Error("another certificate was accepted")
		}
	})
}

func TestOrigin(t *testing.T) {
	private := netip.MustParsePrefix("10.90.0.0/16")
	for _, tc := range []struct{ remote, forwarded, want string }{
		{"1.2.3.4:5", "", "1.2.3.4"},
		{"1.2.3.4:5", "9.9.9.9", "1.2.3.4"},   // a stranger cannot hide
		{"10.90.2.1:5", "9.9.9.9", "9.9.9.9"}, // a gateway
		{"10.90.2.10:5", "9.9.9.9", "10.90.2.10"},
		{"[2001:db8:1:2:3::4]:5", "", "2001:db8:1:2::"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		r.Header.Set("X-Forwarded-For", tc.forwarded)
		if got := origin(r, private); got != tc.want {
			t.Errorf("origin(%s, %s) = %s, want %s", tc.remote, tc.forwarded, got, tc.want)
		}
	}
}
