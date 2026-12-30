package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"

	"homegrown.tech/internal/garden"
)

// variables collects repeated --env options.
type variables map[string]string

func (v variables) String() string { return "" }

func (v variables) Set(s string) error {
	name, value, ok := strings.Cut(s, "=")
	if !ok {
		return errors.New("use NAME=VALUE")
	}
	v[name] = value
	return nil
}

// secretRefs collects repeated --secret options.
type secretRefs map[string]garden.SecretRef

func (r secretRefs) String() string { return "" }

func (r secretRefs) Set(s string) error {
	variable, name, ok := strings.Cut(s, "=")
	if !ok {
		return errors.New("use VARIABLE=SECRET, with the name of a secret and not its value")
	}
	r[variable] = garden.SecretRef{Name: name}
	return nil
}

// names collects repeated --domain options.
type names []string

func (n *names) String() string { return "" }

func (n *names) Set(s string) error {
	*n = append(*n, strings.ToLower(s))
	return nil
}

func appPath(project, name string) string {
	return path("projects", project, "apps", name)
}

func (c *cli) deploy(ctx context.Context, args []string) error {
	// Everything after -- is the command, even if it looks like an option.
	var command []string
	for i, a := range args {
		if a == "--" {
			args, command = args[:i], args[i+1:]
			break
		}
	}
	f := flag.NewFlagSet("deploy", flag.ContinueOnError)
	a := garden.App{Spec: garden.Spec{Env: variables{}, Secrets: secretRefs{}, Command: command}}
	f.StringVar(&a.Project, "project", "default", "containers only reach others of the same project")
	f.StringVar(&a.Spec.Image, "image", "", "for example nginx:1.29 or ghcr.io/acme/shop:1.4.2")
	f.IntVar(&a.Replicas, "replicas", 1, "how many containers run")
	f.IntVar(&a.Spec.Port, "port", 0, "port that the app listens on")
	f.StringVar(&a.Spec.Health, "health", "", "path that answers when the app works, for example /health")
	f.IntVar(&a.Spec.MemoryMB, "memory", 256, "memory for each container in MB")
	f.IntVar(&a.Spec.CPU, "cpu", 0, "limit for each container in thousandths of a core, 0 for none")
	f.Var(variables(a.Spec.Env), "env", "variable as NAME=VALUE, can be repeated")
	f.Var(secretRefs(a.Spec.Secrets), "secret", "variable with a secret as VARIABLE=SECRET, can be repeated. See: homegrown secret")
	f.Var((*names)(&a.Domains), "domain", "where the internet reaches the app, for example shop.example.com, can be repeated")
	rest, err := c.flags(f, args, 1, "deploy NAME --image IMAGE [options] [-- COMMAND]")
	if err != nil {
		return err
	}
	a.Name = rest[0]
	if err := a.Check(); err != nil {
		return err
	}
	if err := c.call(ctx, "PUT", appPath(a.Project, a.Name), a, nil); err != nil {
		return err
	}
	return c.print("%s is on its way. To see how it is doing, run: homegrown apps\n", a.Name)
}

func (c *cli) apps(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("apps", flag.ContinueOnError)
	asJSON := f.Bool("json", false, "for scripts")
	if _, err := c.flags(f, args, 0, "apps [options]"); err != nil {
		return err
	}
	var all []garden.AppStatus
	if err := c.call(ctx, "GET", "/api/v1/apps", nil, &all); err != nil {
		return err
	}
	if *asJSON {
		e := json.NewEncoder(c.stdout)
		e.SetIndent("", "  ")
		return e.Encode(all)
	}
	return c.print("%s", appsText(all))
}

func appsText(all []garden.AppStatus) string {
	if len(all) == 0 {
		return "No apps yet. Start one with: homegrown deploy NAME --image IMAGE\n"
	}
	var b, notes strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, "PROJECT\tAPP\tIMAGE\tCONTAINER\tSERVER\tADDRESS\tSTATE")
	for _, a := range all {
		if a.State.Message != "" {
			_, _ = fmt.Fprintf(&notes, "%s: %s\n", a.Name, a.State.Message)
		}
		for _, d := range a.Routes {
			if d.Ready {
				d.Message = "works"
			}
			_, _ = fmt.Fprintf(&notes, "https://%s (%s): %s\n", d.Name, a.Name, d.Message)
		}
		if len(a.Replicas) == 0 {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t-\t-\t-\t%s\n", a.Project, a.Name, a.Spec.Image, "no containers")
		}
		for _, r := range a.Replicas {
			state := "ready"
			if !r.Ready {
				state = r.Message
			}
			if r.Restarts > 0 {
				state += fmt.Sprintf(", %d restarts", r.Restarts)
			}
			if !r.Current {
				state += ", other version"
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%v\t%s\n", a.Project, a.Name, a.Spec.Image, r.ID, r.Node, r.Address, state)
		}
	}
	_ = w.Flush()
	if notes.Len() > 0 {
		b.WriteString("\n" + notes.String())
	}
	return b.String()
}

func (c *cli) undeploy(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("delete", flag.ContinueOnError)
	project := f.String("project", "default", "of the app")
	rest, err := c.flags(f, args, 1, "delete NAME [options]")
	if err != nil {
		return err
	}
	if err := c.call(ctx, "DELETE", appPath(*project, rest[0]), nil, nil); err != nil {
		return err
	}
	return c.print("%s is deleted. Its containers stop now.\n", rest[0])
}

func (c *cli) logs(ctx context.Context, args []string) error {
	rest, err := c.flags(flag.NewFlagSet("logs", flag.ContinueOnError), args, 1, "logs CONTAINER")
	if err != nil {
		return err
	}
	var text string
	if err := c.call(ctx, "GET", path("containers", rest[0], "logs"), nil, &text); err != nil {
		return err
	}
	return c.print("%s", text)
}
