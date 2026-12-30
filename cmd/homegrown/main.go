// Command homegrown is the single Homegrown binary: agent, control plane and
// CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"homegrown.tech/internal/agent"
)

// version is set by the release build.
var version = "dev"

const usage = `Homegrown turns your own servers into a private cloud.

On a server:
  homegrown init            create a new garden on this server
  homegrown join TOKEN      join the garden of the token
  homegrown reset           remove the garden from this server

Apps:
  homegrown deploy NAME     run an app, or change it
  homegrown apps            show all apps and their containers
  homegrown logs CONTAINER  show the last output of a container
  homegrown delete NAME     delete an app
  homegrown run NAME        start a task now
  homegrown volume          list the data of apps, or remove it
  homegrown secret          set, remove or list passwords and keys for apps
  homegrown registry        login, logout or list for private images

People and projects:
  homegrown login DOMAIN    sign in from anywhere, also with an invitation
  homegrown logout          sign out
  homegrown ui              open the web interface without a domain
  homegrown factor          turn codes of an authenticator app on or off
  homegrown whoami          show who you are and what you may do
  homegrown project         add, remove, list, grant or revoke
  homegrown machine         add, remove or list tokens for CI and other programs
  homegrown user            add, invite, remove or list
  homegrown audit           show who changed what

The garden:
  homegrown status          show all servers and how they are doing
  homegrown token           create a token for another server
  homegrown remove NAME     remove a server from the garden
  homegrown recover         continue on this server after losing most of the
                            control plane
  homegrown gateway         add or remove servers that accept traffic from the
                            internet
  homegrown domain DOMAIN   where people reach the garden itself
  homegrown window TIME     when servers may restart for updates, in UTC,
                            for example 02:00-05:00, always or never

  homegrown version         show the version

Use "homegrown COMMAND -h" for the options of a command.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// cli holds what the commands share.
type cli struct {
	stdout io.Writer
	stderr io.Writer
	dir    string
	socket string
	login  string // file with the session of whoever signed in
}

var errUsage = errors.New("")

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	c := &cli{
		stdout: stdout, stderr: stderr,
		dir:    env("HOMEGROWN_DIR", "/var/lib/homegrown"),
		socket: env("HOMEGROWN_SOCKET", "/run/homegrown/admin.sock"),
		login:  env("HOMEGROWN_LOGIN", loginFile()),
	}
	commands := map[string]func(context.Context, []string) error{
		"init": c.init, "token": c.token, "join": c.join, "status": c.status,
		"remove": c.remove, "window": c.window, "reset": c.reset, "agent": c.agent,
		"deploy": c.deploy, "apps": c.apps, "logs": c.logs, "delete": c.undeploy,
		"login": c.signIn, "logout": c.signOut, "whoami": c.whoami, "user": c.user, "project": c.project,
		"machine": c.machine, "audit": c.audit, "secret": c.secret, "run": c.run, "volume": c.volume, "ui": c.ui, "factor": c.factor, "recover": c.recover, "registry": c.registry, "gateway": c.gateway, "domain": c.domain,
		"cleanup":   c.cleanup, // for the package
		"version":   func(context.Context, []string) error { return c.print("homegrown %s\n", version) },
		"--version": func(context.Context, []string) error { return c.print("homegrown %s\n", version) },
	}
	if len(args) == 0 || commands[args[0]] == nil {
		_, _ = fmt.Fprint(stderr, usage)
		if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
			return 0
		}
		return 2
	}
	err := commands[args[0]](ctx, args[1:])
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	}
	_, _ = fmt.Fprintln(stderr, "homegrown:", err)
	return 1
}

func env(name, otherwise string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return otherwise
}

func (c *cli) print(format string, args ...any) error {
	_, err := fmt.Fprintf(c.stdout, format, args...)
	return err
}

// flags parses options before and after the arguments, and requires want
// arguments.
func (c *cli) flags(f *flag.FlagSet, args []string, want int, usage string) ([]string, error) {
	f.SetOutput(c.stderr)
	f.Usage = func() {
		_, _ = fmt.Fprintf(c.stderr, "usage: homegrown %s\n", usage)
		f.PrintDefaults()
	}
	var rest []string
	for {
		if err := f.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, errUsage
		}
		if f.NArg() == 0 {
			break
		}
		rest = append(rest, f.Arg(0))
		args = f.Args()[1:]
	}
	if len(rest) != want {
		f.Usage()
		return nil, errUsage
	}
	return rest, nil
}

func (c *cli) agent(ctx context.Context, args []string) error {
	if _, err := c.flags(flag.NewFlagSet("agent", flag.ContinueOnError), args, 0, "agent"); err != nil {
		return err
	}
	log.SetFlags(0) // the journal adds the time
	h, err := host()
	if err != nil {
		return err
	}
	return agent.Run(ctx, agent.Config{Dir: c.dir, Socket: c.socket, Version: version, Host: h})
}
