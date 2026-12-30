package workload

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homegrown.tech/internal/garden"
)

var private = netip.MustParsePrefix("10.90.0.0/16")

type testRuntime struct {
	Fake
	started atomic.Int32
	sick    atomic.Bool
}

func (r *testRuntime) Fetch(context.Context, string, *garden.Registry) error { return nil }

func (r *testRuntime) Start(ctx context.Context, c Container) error {
	r.started.Add(1)
	return errors.Join(r.Fake.Start(ctx, c), os.WriteFile(c.Log, []byte("hello\n"), 0o600))
}

func (r *testRuntime) Check(context.Context, Container) error {
	if r.sick.Load() {
		return errors.New("nothing answers")
	}
	return nil
}

func newTest(t *testing.T) (*Manager, *testRuntime, func()) {
	r := &testRuntime{Fake: Fake{Dir: t.TempDir(), BootID: func() string { return "1" }}}
	return startTest(t, r, t.TempDir())
}

func startTest(t *testing.T, r *testRuntime, dir string) (*Manager, *testRuntime, func()) {
	m := New(r, 1, dir, Delays{Unit: 5 * time.Millisecond})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	return m, r, func() { cancel(); <-done }
}

func replica(id string, slot int) garden.Replica {
	return garden.Replica{ID: id, Project: "p", App: "web", Node: 1, Slot: slot, Spec: garden.Spec{Port: 80}}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 1000 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("not reached: %s", what)
}

func ready(m *Manager, count int) func() bool {
	return func() bool {
		all, _ := m.Report()
		n := 0
		for _, r := range all {
			if r.Ready {
				n++
			}
		}
		return n == count && len(all) == count
	}
}

func TestLifeOfContainers(t *testing.T) {
	m, r, stop := newTest(t)
	m.Set(garden.View{Settings: garden.Settings{Range: private}, Replicas: []garden.Replica{replica("a", 10), replica("b", 11)}, Endpoints: nil})
	until(t, "both work", ready(m, 2))
	if b, err := m.Logs("a", 100); err != nil || string(b) != "hello\n" {
		t.Errorf("logs: %q, %v", b, err)
	}

	// One ends by itself and starts again.
	if err := os.Remove(r.file("a")); err != nil {
		t.Fatal(err)
	}
	until(t, "a was restarted", func() bool {
		all, _ := m.Report()
		return all[0].Restarts == 1 && all[0].Ready
	})
	if line := lastLine(m.dir + "/a/log"); line != "hello" {
		t.Errorf("last line: %q", line)
	}

	// A new agent takes over what runs, and removes what it does not know.
	stop()
	if err := os.WriteFile(r.file("old"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := r.started.Load()
	m, _, stop = startTest(t, r, m.dir)
	defer stop()
	m.Set(garden.View{Settings: garden.Settings{Range: private}, Replicas: []garden.Replica{replica("a", 10)}, Endpoints: nil})
	until(t, "only a is left", func() bool {
		ids, _ := r.List(t.Context())
		return ready(m, 1)() && len(ids) == 1
	})
	if r.started.Load() != before {
		t.Error("the new agent restarted a running container")
	}
}

func TestNothingIsRemovedBeforeThePlanIsKnown(t *testing.T) {
	m, r, stop := newTest(t)
	defer stop()
	if err := os.WriteFile(r.file("a"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if ids, _ := r.List(t.Context()); len(ids) != 1 {
		t.Error("a container was removed without a plan")
	}
	_ = m
}

func TestSickContainer(t *testing.T) {
	m, r, stop := newTest(t)
	defer stop()
	m.Set(garden.View{Settings: garden.Settings{Range: private}, Replicas: []garden.Replica{replica("a", 10)}, Endpoints: nil})
	until(t, "a works", ready(m, 1))
	r.sick.Store(true)
	until(t, "a is not ready", func() bool {
		all, _ := m.Report()
		return !all[0].Ready && all[0].Message == "nothing answers"
	})
	until(t, "a was restarted", func() bool { return r.started.Load() > 1 })
}

func TestRotate(t *testing.T) {
	name := t.TempDir() + "/log"
	if err := os.WriteFile(name, []byte(strings.Repeat("x", maxLog)+"end"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rotate(name); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(name + ".1")
	i, _ := os.Stat(name)
	if len(b) != maxLog || !strings.HasSuffix(string(b), "xend") || i.Size() != 0 {
		t.Errorf("%d bytes kept, %d left", len(b), i.Size())
	}
}

func TestFindOnlyWithinProject(t *testing.T) {
	m := New(nil, 1, "", Delays{})
	at := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	m.Set(garden.View{Settings: garden.Settings{Range: private}, Endpoints: []garden.Endpoint{
		{Project: "p", App: "web", Address: at("10.90.1.10"), Ready: true},
		{Project: "p", App: "db", Address: at("10.90.2.10"), Ready: true},
		{Project: "p", App: "db", Address: at("10.90.3.10")},
		{Project: "q", App: "other", Address: at("10.90.2.11"), Ready: true},
	}})
	if found, _, _ := m.Find(at("10.90.1.10"), "db"); len(found) != 1 || found[0] != at("10.90.2.10") {
		t.Errorf("db: %v", found)
	}
	if found, exists, _ := m.Find(at("10.90.1.10"), "other"); len(found) != 0 || exists {
		t.Errorf("another project is visible: %v", found)
	}
	if _, _, known := m.Find(at("10.90.1.1"), "db"); known {
		t.Error("strangers get answers")
	}
}

func TestSecretsAndLogins(t *testing.T) {
	m := New(nil, 1, t.TempDir(), Delays{})
	r := replica("a", 10)
	r.Spec.Image, r.Spec.Env = "ghcr.io/acme/shop:1", map[string]string{"B": "2"}
	r.Spec.Secrets = map[string]garden.SecretRef{"A": {Name: "key", Version: "v1"}}
	v := garden.View{Registries: map[string]garden.Registry{"other/ghcr.io": {User: "x"}}}
	m.Set(v)
	if _, _, err := m.confidential(r); err == nil {
		t.Error("the container would start without its secret")
	}
	v.Secrets = map[string]string{"p/key@v1": "1", "other/key@v1": "wrong"}
	m.Set(v)
	env, login, err := m.confidential(r)
	if err != nil || strings.Join(env, " ") != "A=1 B=2" || login != nil {
		t.Errorf("%v %v %v", env, login, err)
	}
	v.Registries["p/ghcr.io"] = garden.Registry{User: "me"}
	if _, login, _ = m.confidential(r); login == nil || login.User != "me" {
		t.Errorf("login: %v", login)
	}
}

func TestTaskRunsOnce(t *testing.T) {
	m, r, stop := newTest(t)
	set := func(m *Manager, ids ...string) {
		v := garden.View{Settings: garden.Settings{Range: private}}
		for i, id := range ids {
			c := replica(id, 10+i)
			c.Task, c.Spec.Port, c.Spec.Timeout, c.Spec.Image = true, 0, 60, id
			v.Replicas = append(v.Replicas, c)
		}
		m.Set(v)
	}
	state := func(m *Manager, i int) garden.ReplicaState {
		all, _ := m.Report()
		if len(all) <= i {
			return garden.ReplicaState{}
		}
		return all[i]
	}
	set(m, "good", "broken")
	until(t, "both run", func() bool { return state(m, 0).Message == "running" && state(m, 1).Message == "running" })

	// The agent restarts in the middle, and once more after the end.
	for i := range 2 {
		stop()
		m, _, stop = startTest(t, r, m.dir)
		set(m, "good", "broken")
		until(t, "both ended", func() bool { return state(m, 0).Done && state(m, 1).Done })
		if a, b := state(m, 0), state(m, 1); a.Code != 0 || b.Code != 1 || !strings.Contains(b.Message, "code 1. Its last output was: hello") {
			t.Errorf("%d: %+v %+v", i, a, b)
		}
	}
	if n := r.started.Load(); n != 2 {
		t.Errorf("%d starts of two tasks", n)
	}
	if b, err := m.Logs("good", 100); err != nil || string(b) != "hello\n" {
		t.Errorf("logs after the end: %q %v", b, err)
	}
	set(m)
	until(t, "nothing is left", ready(m, 0))
	stop()
}

func TestTaskTakesTooLong(t *testing.T) {
	m, _, stop := newTest(t)
	defer stop()
	c := replica("slow", 10)
	c.Task, c.Spec.Port, c.Spec.Timeout = true, 0, 1 // 60 units of 5 ms, and it needs 3 s
	m.Set(garden.View{Settings: garden.Settings{Range: private}, Replicas: []garden.Replica{c}})
	until(t, "it was stopped", func() bool {
		all, _ := m.Report()
		return len(all) == 1 && all[0].Done && all[0].Code == -1 && strings.Contains(all[0].Message, "longer than 1 minutes")
	})
}

func TestDeletedVolumes(t *testing.T) {
	m := New(nil, 1, t.TempDir(), Delays{})
	m.Volumes = t.TempDir()
	for _, id := range []string{"a", "b"} {
		if err := os.MkdirAll(m.Volumes+"/"+id+"/data", 0o755); err != nil {
			t.Fatal(err)
		}
	}
	names := func() string {
		all, _ := os.ReadDir(m.Volumes)
		var s []string
		for _, e := range all {
			s = append(s, e.Name())
		}
		return strings.Join(s, " ")
	}
	now := time.Unix(1000000, 0)
	keep := []garden.Volume{{ID: "a"}}
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{{0, "a deleted-1000000-b"}, {6 * 24 * time.Hour, "a deleted-1000000-b"}, {8 * 24 * time.Hour, "a"}} {
		if err := m.keepVolumes(keep, now.Add(tc.after)); err != nil {
			t.Fatal(err)
		}
		if got := names(); got != tc.want {
			t.Errorf("after %v: %s, want %s", tc.after, got, tc.want)
		}
	}
}
