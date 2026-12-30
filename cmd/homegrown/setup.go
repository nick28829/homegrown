package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"time"

	"homegrown.tech/internal/agent"
	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
	"homegrown.tech/internal/system"
	"homegrown.tech/internal/workload"
)

type setupFlags struct {
	name, site, public string
	force, noStart     bool
}

func (s *setupFlags) add(f *flag.FlagSet) {
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(strings.ToLower(host), ".")
	f.StringVar(&s.name, "name", host, "name of this server")
	f.StringVar(&s.site, "site", "main", "where the server is. Servers at one site may fail together")
	f.StringVar(&s.public, "public", "auto", "addresses under which anyone can reach this server, separated by commas, auto or none")
	f.BoolVar(&s.force, "force", false, "continue despite warnings")
	f.BoolVar(&s.noStart, "no-start", false, "do not start the service")
}

// prepare checks this server and returns its description.
func (c *cli) prepare(s setupFlags, private netip.Prefix) (agent.Server, error) {
	srv := agent.Server{Name: s.name, Site: s.site}
	if agent.Exists(c.dir) {
		return srv, errors.New("this server is already part of a garden. To start again, use: homegrown reset")
	}
	switch s.public {
	case "auto":
		srv.Public = system.PublicAddresses(network.Device)
	case "none":
	default:
		for a := range strings.SplitSeq(s.public, ",") {
			addr, err := netip.ParseAddr(strings.TrimSpace(a))
			if err != nil {
				return srv, fmt.Errorf("--public: %w", err)
			}
			srv.Public = append(srv.Public, addr)
		}
	}
	var bad, blocked bool
	for _, p := range system.CheckServer([]int{garden.Port}, []int{network.Port}) {
		_, _ = fmt.Fprintln(c.stderr, "-", p.Text)
		bad, blocked = true, blocked || p.Fatal
	}
	if blocked {
		return srv, errors.New("this server cannot be used yet")
	}
	if bad && !s.force {
		return srv, errors.New("this server is not ready. To continue anyway, add --force")
	}
	return srv, system.CheckRange(private, network.Device)
}

func (c *cli) init(ctx context.Context, args []string) error {
	var s setupFlags
	f := flag.NewFlagSet("init", flag.ContinueOnError)
	s.add(f)
	private := f.String("range", "10.90.0.0/16", "private addresses for the garden, a /16 network")
	window := f.String("window", "02:00-05:00", "when servers may restart for updates, in UTC")
	replace := f.Duration("replace-after", 10*time.Minute, "how long a server may be away before another one takes over its vote")
	if _, err := c.flags(f, args, 0, "init [options]"); err != nil {
		return err
	}
	r, err := netip.ParsePrefix(*private)
	if err != nil || r.Bits() != 16 || !r.Addr().Is4() || !r.Addr().IsPrivate() || r != r.Masked() {
		return errors.New("--range must be a private /16 network, for example 10.90.0.0/16")
	}
	w, err := garden.ParseWindow(*window)
	if err != nil {
		return err
	}
	srv, err := c.prepare(s, r)
	if err != nil {
		return err
	}
	if err := agent.Create(c.dir, srv, garden.Settings{Range: r, Window: w, ReplaceAfter: *replace}); err != nil {
		return err
	}
	if s.noStart {
		return nil
	}
	if err := c.start(ctx); err != nil {
		return err
	}
	return c.print("The garden is ready. To add a server, run here: homegrown token\n")
}

func (c *cli) join(ctx context.Context, args []string) error {
	var s setupFlags
	f := flag.NewFlagSet("join", flag.ContinueOnError)
	s.add(f)
	rest, err := c.flags(f, args, 1, "join [options] TOKEN")
	if err != nil {
		return err
	}
	t, err := garden.ParseToken(rest[0])
	if err != nil {
		return err
	}
	srv, err := c.prepare(s, t.Range)
	if err != nil {
		return err
	}
	if err := agent.Join(ctx, c.dir, t, srv); err != nil {
		return err
	}
	if s.noStart {
		return nil
	}
	if err := c.start(ctx); err != nil {
		return err
	}
	return c.print("This server is now part of the garden. To see all servers, run: homegrown status\n")
}

// start starts the service and waits until the control plane knows that this
// server is there.
func (c *cli) start(ctx context.Context) error {
	if out, err := exec.CommandContext(ctx, "systemctl", "enable", "--now", "homegrown").CombinedOutput(); err != nil {
		return fmt.Errorf("starting the service: %w: %s", err, out)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var last error
	for {
		var local agent.Local
		var st garden.Status
		last = agent.Call(ctx, c.socket, "GET", "/v1/local", nil, &local)
		if last == nil {
			last = agent.Call(ctx, c.socket, "GET", "/api/v1/status", nil, &st)
		}
		for _, n := range st.Nodes {
			if last == nil && n.ID == local.ID && n.Alive {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the service runs, but is not connected to the garden yet: %w. Look at: journalctl -u homegrown", last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (c *cli) reset(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("reset", flag.ContinueOnError)
	yes := f.Bool("yes", false, "do not ask")
	if _, err := c.flags(f, args, 0, "reset [options]"); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return errors.New("run this as root, for example with sudo")
	}
	if !agent.Exists(c.dir) {
		return errors.New("this server is not part of a garden")
	}
	if !*yes {
		_ = c.print("This deletes the garden's keys and data from this server, including the volumes of its apps. Other servers are not changed.\nTo remove it from the garden as well, run on another server: homegrown remove\nType \"reset\" to continue: ")
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(answer) != "reset" {
			return errors.New("nothing was changed")
		}
	}
	if out, err := exec.CommandContext(ctx, "systemctl", "disable", "--now", "homegrown").CombinedOutput(); err != nil {
		return fmt.Errorf("stopping the service: %w: %s", err, out)
	}
	if err := c.cleanup(ctx, nil); err != nil {
		return err
	}
	// Either may not exist.
	_ = exec.CommandContext(ctx, "ip", "link", "del", network.Device).Run()
	_ = exec.CommandContext(ctx, "nft", "delete", "table", "ip", "homegrown").Run()
	if err := agent.Reset(c.dir); err != nil {
		return err
	}
	return c.print("This server is no longer part of a garden.\n")
}

// recover continues a garden whose control plane lost its majority.
func (c *cli) recover(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("recover", flag.ContinueOnError)
	yes := f.Bool("yes", false, "do not ask")
	if _, err := c.flags(f, args, 0, "recover [options]"); err != nil {
		return err
	}
	if !*yes {
		_ = c.print("Use this only if most servers of the control plane are lost for good. This server then continues alone with its copy of the data. The latest changes may be missing.\nServers that come back later join again by themselves. Do not run this on two servers.\nType \"recover\" to continue: ")
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(answer) != "recover" {
			return errors.New("nothing was changed")
		}
	}
	if err := agent.Call(ctx, c.socket, "POST", "/v1/recover", nil, nil); err != nil {
		return err
	}
	return c.print("This server continues alone. It takes about 10 seconds, then look at: homegrown status\nRemove servers that are lost with: homegrown remove NAME\n")
}

// cleanup removes all containers from this server.
func (c *cli) cleanup(ctx context.Context, _ []string) error {
	h, err := host()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := workload.RemoveAll(ctx, h.Runtime); err != nil {
		return fmt.Errorf("removing containers: %w", err)
	}
	return nil
}
