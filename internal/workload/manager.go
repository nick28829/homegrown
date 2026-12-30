// Package workload runs the containers of one server. It works from the last
// known plan, so containers keep running and restart without the control plane.
package workload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"homegrown.tech/internal/garden"
)

// Container is a replica with everything a runtime needs to start it.
type Container struct {
	garden.Replica
	Address netip.Addr
	Gateway netip.Addr // the server itself, which also answers DNS queries
	Dir     string     // for its files on the server
	Log     string
	Env     []string          // all variables, sorted
	Volumes map[string]string // directories on the server, by path in the container
}

// Exit says how a container ended. The code is -1 if nobody knows it.
type Exit struct {
	Code int
	Text string
}

// Runtime does the work on the server. Tests replace it.
type Runtime interface {
	// Prepare reports whether containers can run, and sets the server up.
	Prepare(ctx context.Context) error
	// Network allows connections within each project and no others.
	Network(garden netip.Prefix, node int, all []garden.Endpoint) error
	List(ctx context.Context) ([]string, error)
	// Fetch loads an image. The login may be nil.
	Fetch(ctx context.Context, image string, login *garden.Registry) error
	Running(ctx context.Context, id string) (bool, error)
	// Start replaces what an earlier container with this ID left behind.
	Start(ctx context.Context, c Container) error
	// Wait returns how the container ended. An error means that it may still
	// be running.
	Wait(ctx context.Context, id string) (Exit, error)
	// Disk returns how many bytes the container has written outside volumes.
	Disk(ctx context.Context, id string) (int64, error)
	// Remove asks the container to stop and ends it after the grace period.
	Remove(ctx context.Context, id string, grace time.Duration) error
	// Clean deletes images that are not in use.
	Clean(ctx context.Context, keep []string) error
	// Check reports whether the app answers.
	Check(ctx context.Context, c Container) error
}

const (
	stopGrace  = 10 * time.Second
	maxLog     = 10 << 20
	cleanEvery = 24 * time.Hour
	fetchLimit = 15 * time.Minute
	maxDisk    = 10 << 30 // for a container without its volumes
)

// Delays are shorter in tests.
type Delays struct {
	Unit time.Duration // one second in real life
}

func (d Delays) seconds(n int) time.Duration { return time.Duration(n) * d.Unit }

type Manager struct {
	Volumes string // directory for data that outlives containers

	run    Runtime
	node   int
	dir    string
	delays Delays

	workers   sync.WaitGroup
	mu        sync.Mutex
	garden    netip.Prefix
	view      garden.View
	wanted    map[string]garden.Replica
	endpoints []garden.Endpoint
	active    map[string]*worker
	problem   string // why no containers can run
	network   bool   // endpoints are in effect
	cleaned   time.Time
}

func New(run Runtime, node int, dir string, delays Delays) *Manager {
	if delays.Unit == 0 {
		delays.Unit = time.Second
	}
	return &Manager{
		run: run, node: node, dir: dir, delays: delays,
		active: map[string]*worker{}, problem: "still starting", cleaned: time.Now(),
	}
}

// Set tells what should run on this server and where all containers are.
func (m *Manager) Set(v garden.View) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.garden, m.view = v.Settings.Range, v
	m.wanted = map[string]garden.Replica{}
	for _, c := range v.Replicas {
		m.wanted[c.ID] = c
	}
	if !slices.Equal(m.endpoints, v.Endpoints) {
		m.endpoints, m.network = v.Endpoints, false
	}
}

// Report describes the containers, and why none can run.
func (m *Manager) Report() ([]garden.ReplicaState, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []garden.ReplicaState
	for _, w := range m.active {
		all = append(all, w.state)
	}
	slices.SortFunc(all, func(a, b garden.ReplicaState) int { return a.Slot - b.Slot })
	return all, m.problem
}

// Run works until the context ends. Containers stay when it returns.
func (m *Manager) Run(ctx context.Context) {
	defer m.workers.Wait() // they may be in the middle of something
	var checked time.Time
	for {
		if time.Since(checked) > m.delays.seconds(30) || m.failing() {
			m.prepare(ctx)
			checked = time.Now()
		}
		if !m.failing() {
			m.step(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.delays.Unit):
		}
	}
}

func (m *Manager) failing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.problem != ""
}

func (m *Manager) prepare(ctx context.Context) {
	err := m.run.Prepare(ctx)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	if problem != m.problem && problem != "" {
		log.Printf("containers: %s", problem)
	}
	m.problem = problem
}

func (m *Manager) step(ctx context.Context) {
	m.mu.Lock()
	r, endpoints, done := m.garden, m.endpoints, m.network
	m.mu.Unlock()
	if !done {
		// Containers only start once the firewall knows them.
		if err := m.run.Network(r, m.node, endpoints); err != nil {
			log.Printf("containers: network: %v", err)
			return
		}
		m.mu.Lock()
		m.network = slices.Equal(m.endpoints, endpoints)
		m.mu.Unlock()
	}
	existing, err := m.run.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("containers: %v", err)
		}
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wanted == nil || !m.network {
		return
	}
	for id, c := range m.wanted {
		if m.active[id] == nil {
			m.start(ctx, c)
		}
	}
	for id, w := range m.active {
		if _, ok := m.wanted[id]; !ok {
			w.stop()
		}
	}
	for _, id := range existing {
		if m.active[id] == nil { // left over from an agent that was stopped
			w := &worker{m: m, state: garden.ReplicaState{ID: id}, cancel: func() {}}
			m.active[id] = w
			m.workers.Go(func() { w.remove(ctx, false) })
		}
	}
	if time.Since(m.cleaned) > cleanEvery {
		m.cleaned = time.Now()
		var keep []string
		for _, c := range m.wanted {
			keep = append(keep, c.Spec.Pinned)
		}
		go func() {
			if err := m.run.Clean(ctx, keep); err != nil {
				log.Printf("containers: deleting old images: %v", err)
			}
		}()
	}
}

func (m *Manager) start(ctx context.Context, r garden.Replica) {
	dir := filepath.Join(m.dir, r.ID)
	gateway := m.garden.Addr().As4()
	gateway[2], gateway[3] = byte(m.node), 1
	own, cancel := context.WithCancel(ctx)
	w := &worker{
		m: m, cancel: cancel,
		c: Container{
			Replica: r, Address: r.Address(m.garden), Gateway: netip.AddrFrom4(gateway),
			Dir: dir, Log: filepath.Join(dir, "log"), Volumes: m.volumesOf(r),
		},
		state: garden.ReplicaState{ID: r.ID, Slot: r.Slot, Message: "starting"},
	}
	m.active[r.ID] = w
	m.workers.Go(func() {
		if r.Task {
			w.runOnce(own)
		} else {
			w.keepRunning(own)
		}
		if ctx.Err() == nil {
			w.remove(ctx, true)
		}
	})
}

// Logs returns the end of a container's output.
func (m *Manager) Logs(id string, limit int64) ([]byte, error) {
	m.mu.Lock()
	w := m.active[id]
	m.mu.Unlock()
	if w == nil || w.c.Log == "" {
		return nil, fmt.Errorf("the container %s is not on this server", id)
	}
	var all []byte
	for _, name := range []string{w.c.Log + ".1", w.c.Log} {
		b, err := tail(name, limit)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		all = append(all, b...)
	}
	if int64(len(all)) > limit {
		all = all[int64(len(all))-limit:]
	}
	return all, nil
}

func tail(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if i, err := f.Stat(); err == nil && i.Size() > limit {
		if _, err := f.Seek(-limit, io.SeekEnd); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// Find returns the ready containers of an app that another container may use.
// The second result tells whether the caller is a container at all.
func (m *Manager) Find(caller netip.Addr, app string) (found []netip.Addr, exists, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	project := ""
	for _, e := range m.endpoints {
		if e.Address == caller {
			project, known = e.Project, true
		}
	}
	for _, e := range m.endpoints {
		if known && e.Project == project && e.App == app {
			exists = true
			if e.Ready {
				found = append(found, e.Address)
			}
		}
	}
	return found, exists, known
}

// worker looks after one container.
type worker struct {
	m      *Manager
	c      Container
	state  garden.ReplicaState // protected by m.mu
	cancel func()
}

func (w *worker) stop() { w.cancel() }

func (w *worker) set(change func(*garden.ReplicaState)) {
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	change(&w.state)
}

func (w *worker) message(text string) {
	w.set(func(s *garden.ReplicaState) { s.Ready, s.Message = false, text })
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (w *worker) keepRunning(ctx context.Context) {
	d := w.m.delays
	wait := 1 // seconds until the next attempt
	for ctx.Err() == nil {
		began := time.Now()
		problem, err := w.once(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.message(err.Error())
		} else {
			w.set(func(s *garden.ReplicaState) { s.Ready, s.Message = false, problem; s.Restarts++ })
		}
		log.Printf("container %s of %s: %s", w.c.ID, w.c.AppKey(), w.text())
		if time.Since(began) > d.seconds(600) {
			wait = 1
		}
		pause(ctx, d.seconds(wait))
		wait = min(2*wait, 60)
	}
}

func (w *worker) text() string {
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	return w.state.Message
}

// confidential returns a container's variables and the login for its image.
func (m *Manager) confidential(r garden.Replica) (env []string, login *garden.Registry, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range r.Spec.Env {
		env = append(env, k+"="+v)
	}
	for k, ref := range r.Spec.Secrets {
		v, ok := m.view.Secrets[garden.SecretKey(r.Project, ref)]
		if !ok {
			return nil, nil, fmt.Errorf("the secret %s is not available", ref.Name)
		}
		env = append(env, k+"="+v)
	}
	slices.Sort(env)
	if host, err := garden.RegistryHost(r.Spec.Image); err == nil {
		if l, ok := m.view.Registries[r.Project+"/"+host]; ok {
			login = &l
		}
	}
	return env, login, nil
}

// once starts the container if necessary and returns why it ended.
func (w *worker) once(ctx context.Context) (string, error) {
	run := w.m.run
	running, err := run.Running(ctx, w.c.ID)
	if err != nil {
		return "", err
	}
	if !running {
		if err := w.launch(ctx, nil); err != nil {
			return "", err
		}
	}
	return w.watch(ctx)
}

// launch starts the container. The function runs right before.
func (w *worker) launch(ctx context.Context, before func() error) error {
	run := w.m.run
	c := w.c
	env, login, err := w.m.confidential(c.Replica)
	if err != nil {
		return err
	}
	c.Env = env
	w.message("fetching the image")
	fetch, cancel := context.WithTimeout(ctx, fetchLimit)
	err = run.Fetch(fetch, c.Spec.Pinned, login)
	cancel()
	if err != nil {
		return fmt.Errorf("the image cannot be fetched: %w", err)
	}
	if err := os.MkdirAll(w.c.Dir, 0o755); err != nil {
		return err
	}
	w.message("starting")
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	if err := run.Start(ctx, c); err != nil {
		return fmt.Errorf("it cannot start: %w", err)
	}
	return nil
}

// watch checks a running container until it ends or must be restarted.
func (w *worker) watch(ctx context.Context) (string, error) {
	d := w.m.delays
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		why string
		err error
	}
	ended := make(chan result, 1)
	go func() {
		e, err := w.m.run.Wait(ctx, w.c.ID)
		ended <- result{e.Text, err}
	}()
	measured := time.Now()
	began, lastGood := time.Now(), time.Time{}
	failures := 0
	next := time.After(d.Unit)
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case r := <-ended:
			if line := lastLine(w.c.Log); r.err == nil && line != "" {
				r.why += ". Its last output was: " + line
			}
			return r.why, r.err
		case <-next:
		}
		if err := rotate(w.c.Log); err != nil {
			log.Printf("container %s: %v", w.c.ID, err)
		}
		if time.Since(measured) > d.seconds(60) {
			measured = time.Now()
			if n, err := w.m.run.Disk(ctx, w.c.ID); err == nil && n > maxDisk {
				return tooMuch, w.m.run.Remove(ctx, w.c.ID, stopGrace)
			}
		}
		var err error
		if w.c.Spec.Port != 0 {
			check, cancel := context.WithTimeout(ctx, d.seconds(3))
			err = w.m.run.Check(check, w.c)
			cancel()
		} else if time.Since(began) < d.seconds(5) {
			err = errors.New("starting")
		}
		if ctx.Err() != nil {
			continue
		}
		if err == nil {
			lastGood, failures = time.Now(), 0
			w.set(func(s *garden.ReplicaState) { s.Ready, s.Worked, s.Message = true, true, "" })
			next = time.After(d.seconds(5))
			continue
		}
		failures++
		next = time.After(d.seconds(2))
		// One slow answer is no reason to send requests elsewhere.
		if lastGood.IsZero() || failures >= 3 {
			w.message(err.Error())
		}
		if !lastGood.IsZero() && time.Since(lastGood) > d.seconds(60) {
			return "it did not answer for a minute: " + err.Error(), w.m.run.Remove(ctx, w.c.ID, stopGrace)
		}
	}
}

// lastLine returns the end of a log, which often says why an app ended.
func lastLine(name string) string {
	b, err := tail(name, 300)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
	return text[strings.LastIndexByte(text, '\n')+1:]
}

// remove stops the container and forgets it.
func (w *worker) remove(ctx context.Context, polite bool) {
	w.m.mu.Lock()
	ready := w.state.Ready
	w.state.Ready, w.state.Message = false, "stopping"
	w.m.mu.Unlock()
	if polite && ready {
		// Other servers need a moment to stop sending requests here.
		pause(ctx, w.m.delays.seconds(6))
	}
	for ctx.Err() == nil {
		err := w.m.run.Remove(ctx, w.state.ID, stopGrace)
		if err == nil {
			err = os.RemoveAll(filepath.Join(w.m.dir, w.state.ID))
		}
		if err == nil {
			w.m.mu.Lock()
			delete(w.m.active, w.state.ID)
			w.m.mu.Unlock()
			return
		}
		log.Printf("container %s cannot be removed: %v", w.state.ID, err)
		pause(ctx, w.m.delays.seconds(5))
	}
}

// rotate keeps the size of a log within limits. The runtime appends to the
// file, so it can be emptied while in use.
func rotate(name string) error {
	i, err := os.Stat(name)
	if err != nil || i.Size() < maxLog {
		return nil //nolint:nilerr // there is no output yet
	}
	b, err := tail(name, maxLog)
	if err != nil {
		return err
	}
	if err := os.WriteFile(name+".1", b, 0o600); err != nil {
		return err
	}
	return os.Truncate(name, 0)
}

// Answers checks an app over the network.
func Answers(ctx context.Context, c Container) error {
	addr := net.JoinHostPort(c.Address.String(), strconv.Itoa(c.Spec.Port))
	if c.Spec.Health == "" {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("nothing answers on port %d", c.Spec.Port)
		}
		return conn.Close()
	}
	r, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+c.Spec.Health, nil)
	if err != nil {
		return err
	}
	resp, err := direct.Do(r)
	if err != nil {
		return fmt.Errorf("%s on port %d does not answer", c.Spec.Health, c.Spec.Port)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s answers with status %d", c.Spec.Health, resp.StatusCode)
	}
	return nil
}

// direct does not follow redirects, which could lead anywhere.
var direct = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{DisableKeepAlives: true},
}

// RemoveAll ends all containers.
func RemoveAll(ctx context.Context, run Runtime) error {
	if err := run.Prepare(ctx); err != nil {
		return err
	}
	ids, err := run.List(ctx)
	if err != nil {
		return err
	}
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { errs[i] = run.Remove(ctx, id, stopGrace) })
	}
	wg.Wait()
	return errors.Join(errs...)
}
