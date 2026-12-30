//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"homegrown.tech/internal/garden"
)

// A world is a small internet in which every server and router is a network
// namespace. Links to the internet delay packets by 5 ms in each direction.
type world struct {
	id    string
	dir   string
	start time.Time
	log   *os.File
	nodes []*node
	tools []*exec.Cmd // that are not agents

	mu     sync.Mutex
	facts  []string
	failed []string
}

type node struct {
	w      *world
	name   string
	boots  int
	agent  *exec.Cmd
	exited chan struct{}
	token  string // of a machine
	env    []string
}

type stop struct{ error }

// must stops the scenario.
func must(err error) {
	if err != nil {
		panic(stop{err})
	}
}

func (w *world) logf(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = fmt.Fprintf(w.log, "%7.2f "+format+"\n", append([]any{time.Since(w.start).Seconds()}, args...)...)
}

func (w *world) fail(format string, args ...any) {
	w.logf("FAIL "+format, args...)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failed = append(w.failed, fmt.Sprintf(format, args...))
}

func (w *world) fact(format string, args ...any) {
	w.logf(format, args...)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.facts = append(w.facts, fmt.Sprintf(format, args...))
}

func (w *world) ns(name string) string { return w.id + "-" + name }

func (w *world) sh(ns, script string) {
	out, err := exec.Command("ip", "netns", "exec", w.ns(ns), "sh", "-ec", script).CombinedOutput()
	if err != nil {
		must(fmt.Errorf("in %s: %w: %s\n%s", ns, err, out, script))
	}
}

func run(args ...string) {
	if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
		must(fmt.Errorf("%v: %w: %s", args, err, out))
	}
}

func (w *world) addNS(name string) {
	run("ip", "netns", "add", w.ns(name))
	w.sh(name, `ip link set lo up
sysctl -qw net.ipv4.ip_forward=1 net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0`)
}

func (w *world) uplink(ns, v4 string) {
	run("ip", "link", "add", "up0", "netns", w.ns(ns), "type", "veth", "peer", "name", ns, "netns", w.ns("inet"))
	w.sh("inet", fmt.Sprintf(`ip addr add 169.254.1.1/32 dev %[1]s
ip link set %[1]s up
ip route add %[2]s/32 dev %[1]s
tc qdisc add dev %[1]s root netem delay 5ms limit 10000`, ns, v4))
	w.sh(ns, fmt.Sprintf(`ip addr add %s/32 dev up0
ip link set up0 up
ip route add default via 169.254.1.1 dev up0 onlink
tc qdisc add dev up0 root netem delay 5ms limit 10000`, v4))
}

// vm is a server that anyone can reach.
func (w *world) vm(name string, number int) *node {
	w.addNS(name)
	w.uplink(name, fmt.Sprintf("5.0.0.%d", number))
	return w.node(name)
}

// home is a server behind its own router.
func (w *world) home(name string, number int) *node {
	r := name + "-r"
	w.addNS(r)
	w.uplink(r, fmt.Sprintf("6.0.0.%d", number))
	w.addNS(name)
	run("ip", "link", "add", "eth0", "netns", w.ns(name), "type", "veth", "peer", "name", "lan0", "netns", w.ns(r))
	w.sh(r, `ip addr add 192.168.1.1/24 dev lan0
ip link set lan0 up
nft -f - <<EOF
table ip nat {
  chain post { type nat hook postrouting priority srcnat; oifname "up0" masquerade; }
}
table ip filter {
  chain in { type filter hook input priority 0; iifname "up0" ct state new meta l4proto { tcp, udp } drop; }
  chain pass { type filter hook forward priority 0; iifname "up0" ct state new drop; }
}
EOF`)
	w.sh(name, `ip addr add 192.168.1.10/24 dev eth0
ip link set eth0 up
ip route add default via 192.168.1.1`)
	return w.node(name)
}

func (w *world) node(name string) *node {
	n := &node{w: w, name: name}
	must(os.MkdirAll(n.dir("host"), 0o755))
	n.newBoot()
	w.nodes = append(w.nodes, n)
	return n
}

// dir is inside the container, because shared folders do not support sockets.
func (n *node) dir(kind string) string { return filepath.Join("/work", n.w.id, n.name, kind) }

func (n *node) newBoot() {
	n.boots++
	must(os.WriteFile(n.dir("host/boot-id"), fmt.Appendf(nil, "%s-%d", n.name, n.boots), 0o600))
}

func (n *node) command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "ip", append([]string{"netns", "exec", n.w.ns(n.name), "/homegrown"}, args...)...)
	c.Env = append(os.Environ(), "HOMEGROWN_DIR="+n.dir("data"), "HOMEGROWN_SOCKET="+n.dir("admin.sock"), "HOMEGROWN_TEST_HOST="+n.dir("host"),
		"HOMEGROWN_LOGIN="+n.dir("login.json"), "HOMEGROWN_TOKEN="+n.token)
	c.Env = append(c.Env, n.env...)
	return c
}

// cli runs a command on the server.
func (n *node) cli(args ...string) (string, error) { return n.typed("", args...) }

// typed runs a command that asks for something.
func (n *node) typed(input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := n.command(ctx, args...)
	c.Stdin = strings.NewReader(input)
	var stdout, stderr strings.Builder
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	if err != nil {
		err = fmt.Errorf("%s: homegrown %s: %w: %s", n.name, args[0], err, stderr.String())
	}
	return stdout.String(), err
}

func (n *node) init(args ...string) {
	_, err := n.cli(append([]string{"init", "--name", n.name, "--force", "--no-start"}, args...)...)
	must(err)
	n.startAgent()
	n.w.within("the first server starts", 15*time.Second, func() bool {
		st, err := n.status()
		return err == nil && st.Nodes[0].Alive
	})
}

func (n *node) joinToken() string {
	out, err := n.cli("token")
	must(err)
	return strings.TrimSpace(strings.TrimPrefix(out, "homegrown join "))
}

func (n *node) join(via *node, args ...string) {
	_, err := n.cli(append([]string{"join", "--name", n.name, "--force", "--no-start", via.joinToken()}, args...)...)
	must(err)
	n.startAgent()
}

func (n *node) startAgent() {
	out, err := os.OpenFile(filepath.Join(n.w.dir, n.name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	must(err)
	_, _ = fmt.Fprintf(out, "--- start %d after %.1fs\n", n.boots, time.Since(n.w.start).Seconds())
	c := n.command(context.Background(), "agent")
	c.Stdout, c.Stderr = out, out
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	must(c.Start())
	_ = out.Close()
	n.agent, n.exited = c, make(chan struct{})
	go func(done chan struct{}) { _ = c.Wait(); close(done) }(n.exited)
}

// stopAgent ends the agent with a signal and waits for it.
func (n *node) stopAgent(s syscall.Signal) {
	if n.agent == nil {
		return
	}
	_ = n.agent.Process.Signal(s)
	select {
	case <-n.exited:
	case <-time.After(20 * time.Second):
		_ = n.agent.Process.Signal(syscall.SIGQUIT) // writes to the log what it is doing
		time.Sleep(time.Second)
		n.w.fail("%s: the agent does not stop", n.name)
		_ = n.agent.Process.Kill()
	}
	n.agent = nil
}

// crash turns the server off without warning.
func (n *node) crash() {
	n.w.logf("%s crashes", n.name)
	n.stopAgent(syscall.SIGKILL)
	n.w.sh(n.name, "ip link del wg0")
}

func (n *node) powerOn() {
	n.w.logf("%s starts", n.name)
	n.newBoot()
	n.startAgent()
}

func (n *node) status() (garden.Status, error) {
	var st garden.Status
	out, err := n.cli("status", "--json")
	if err == nil {
		err = json.Unmarshal([]byte(out), &st)
	}
	return st, err
}

// within waits until the condition is true.
func (w *world) within(what string, limit time.Duration, ok func() bool) time.Duration {
	start := time.Now()
	for time.Since(start) < limit {
		if ok() {
			w.logf("%s: after %.1fs", what, time.Since(start).Seconds())
			return time.Since(start)
		}
		time.Sleep(200 * time.Millisecond)
	}
	must(fmt.Errorf("%s: not within %v", what, limit))
	return 0
}

// healthy reports whether all servers are there and these ones vote.
func healthy(st garden.Status, voters ...string) bool {
	var got []string
	for _, n := range st.Nodes {
		if !n.Alive || n.Learner || n.Voter && !n.Report.ControlReady {
			return false
		}
		if n.Voter {
			got = append(got, n.Name)
		}
	}
	slices.Sort(voters)
	slices.Sort(got)
	return slices.Equal(got, voters)
}

// settle waits until all servers are there and these ones vote.
func (w *world) settle(ask *node, limit time.Duration, voters ...string) time.Duration {
	return w.within("voters are "+strings.Join(voters, ", "), limit, func() bool {
		st, err := ask.status()
		return err == nil && healthy(st, voters...)
	})
}
