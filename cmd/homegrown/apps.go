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

// volumes collects repeated --volume options.
type volumes map[string]string

func (v volumes) String() string { return "" }

func (v volumes) Set(s string) error {
	name, path, ok := strings.Cut(s, "=")
	if !ok {
		return errors.New("use NAME=PATH, for example data=/var/lib/app")
	}
	v[name] = path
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
	a := garden.App{Spec: garden.Spec{Env: variables{}, Secrets: secretRefs{}, Volumes: volumes{}, Command: command}}
	f.StringVar(&a.Project, "project", "default", "containers only reach others of the same project")
	f.StringVar(&a.Spec.Image, "image", "", "for example nginx:1.29 or ghcr.io/acme/shop:1.4.2")
	f.IntVar(&a.Replicas, "replicas", 1, "how many containers run")
	f.IntVar(&a.Spec.Port, "port", 0, "port that the app listens on")
	f.StringVar(&a.Spec.Health, "health", "", "path that answers when the app works, for example /health")
	f.IntVar(&a.Spec.MemoryMB, "memory", 256, "memory for each container in MB")
	f.IntVar(&a.Spec.CPU, "cpu", 0, "limit for each container in thousandths of a core, 0 for none")
	f.Var(variables(a.Spec.Env), "env", "variable as NAME=VALUE, can be repeated")
	f.Var(secretRefs(a.Spec.Secrets), "secret", "variable with a secret as VARIABLE=SECRET, can be repeated. See: homegrown secret")
	f.Var(volumes(a.Spec.Volumes), "volume", "keeps data as NAME=PATH, can be repeated. It is on one server and has no copy")
	f.StringVar(&a.Schedule, "schedule", "", "run a task at these times in UTC, like cron: \"30 2 * * *\", hourly, daily, weekly or manual")
	f.IntVar(&a.Spec.Timeout, "timeout", 0, "minutes that a task may take (default 60)")
	f.Var((*names)(&a.Domains), "domain", "where the internet reaches the app, for example shop.example.com, can be repeated")
	rest, err := c.flags(f, args, 1, "deploy NAME --image IMAGE [options] [-- COMMAND]")
	if err != nil {
		return err
	}
	a.Name = rest[0]
	if a.Task() && a.Spec.Timeout == 0 {
		a.Spec.Timeout = 60
	}
	if err := a.Check(); err != nil {
		return err
	}
	if err := c.call(ctx, "PUT", appPath(a.Project, a.Name), a, nil); err != nil {
		return err
	}
	if len(a.Spec.Volumes) > 0 {
		_, _ = fmt.Fprintln(c.stderr, "The volumes are on one server and have no backup yet. If that server is lost, so is their data.")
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
		if a.Task() {
			_, _ = fmt.Fprintf(&notes, "%s: %s\n", a.Name, taskText(a))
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

func taskText(a garden.AppStatus) string {
	text := "runs when you start it with: homegrown run " + a.Name
	if a.Project != "default" {
		text += " --project " + a.Project
	}
	if !a.Next.IsZero() {
		text = "runs next on " + a.Next.Format("2006-01-02 15:04") + " UTC"
	}
	for _, r := range a.State.Runs {
		if r.Ended.IsZero() {
			continue
		}
		result := "worked"
		if !r.OK {
			result = "failed: " + r.Message
		}
		return text + ". The run of " + r.Started.Format("2006-01-02 15:04") + " UTC " + result
	}
	return text
}

func (c *cli) run(ctx context.Context, args []string) error {
	return c.inProject("run", "NAME", func(ctx context.Context, project, name string) error {
		if err := c.call(ctx, "POST", appPath(project, name)+"/run", nil, nil); err != nil {
			return err
		}
		return c.print("%s starts now. To see how it is doing, run: homegrown apps\n", name)
	})(ctx, args)
}

func (c *cli) volume(ctx context.Context, args []string) error {
	return c.sub(ctx, "volume", args, map[string]func(context.Context, []string) error{
		"remove": c.inProject("volume remove", "APP", func(ctx context.Context, project, app string) error {
			if err := c.call(ctx, "DELETE", path("projects", project, "volumes", app), nil, nil); err != nil {
				return err
			}
			return c.print("The volumes of %s are deleted. Their server keeps the files for 7 days in /var/lib/homegrown/volumes.\n", app)
		}),
		"list": c.inProject("volume list", "", func(ctx context.Context, project, _ string) error {
			var all []garden.VolumeStatus
			if err := c.call(ctx, "GET", path("projects", project, "volumes"), nil, &all); err != nil {
				return err
			}
			var rows [][]string
			for _, v := range all {
				used := "in use"
				if !v.Used {
					used = "not in use"
				}
				rows = append(rows, []string{v.App, strings.Join(v.Names, ", "), v.Server, day(v.Created), used})
			}
			return c.table("APP VOLUMES SERVER CREATED STATE", rows)
		}),
	})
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
