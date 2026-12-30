package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"homegrown.tech/internal/garden"
)

// value reads a secret from the terminal without showing it, or all of the
// input.
func (c *cli) value(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) { //nolint:gosec // file descriptors are small
		return c.password(bufio.NewReader(os.Stdin), prompt)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, garden.MaxSecret+2))
	// Most programs end their output with a line break that is not meant.
	return strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r"), err
}

// inProject is a command with one argument and the option --project.
func (c *cli) inProject(name, param string, do func(ctx context.Context, project, arg string) error) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		f := flag.NewFlagSet(name, flag.ContinueOnError)
		project := f.String("project", "default", "that it belongs to")
		want := 1
		if param == "" {
			want = 0
		}
		rest, err := c.flags(f, args, want, strings.TrimSpace(name+" "+param)+" [options]")
		if err != nil {
			return err
		}
		return do(ctx, *project, strings.Join(rest, ""))
	}
}

func (c *cli) secret(ctx context.Context, args []string) error {
	return c.sub(ctx, "secret", args, map[string]func(context.Context, []string) error{
		"set": c.inProject("secret set", "NAME", func(ctx context.Context, project, name string) error {
			v, err := c.value("Value: ")
			if err != nil {
				return err
			}
			if err := c.call(ctx, "PUT", path("projects", project, "secrets", name), v, nil); err != nil {
				return err
			}
			return c.print("The secret %s is stored. To use it, add this to homegrown deploy: --secret VARIABLE=%s\nApps that already use it start again with the new value.\n", name, name)
		}),
		"remove": c.inProject("secret remove", "NAME", func(ctx context.Context, project, name string) error {
			if err := c.call(ctx, "DELETE", path("projects", project, "secrets", name), nil, nil); err != nil {
				return err
			}
			return c.print("The secret %s is deleted.\n", name)
		}),
		"list": c.inProject("secret list", "", func(ctx context.Context, project, _ string) error {
			var all []garden.SecretStatus
			if err := c.call(ctx, "GET", path("projects", project, "secrets"), nil, &all); err != nil {
				return err
			}
			var rows [][]string
			for _, s := range all {
				rows = append(rows, []string{s.Name, day(s.Changed), s.By, strings.Join(s.Apps, ", ")})
			}
			return c.table("SECRET CHANGED BY APPS", rows)
		}),
	})
}

func (c *cli) registry(ctx context.Context, args []string) error {
	return c.sub(ctx, "registry", args, map[string]func(context.Context, []string) error{
		"login": func(ctx context.Context, args []string) error {
			f := flag.NewFlagSet("registry login", flag.ContinueOnError)
			project := f.String("project", "default", "whose apps use the login")
			user := f.String("user", "", "name at the registry")
			rest, err := c.flags(f, args, 1, "registry login HOST --user NAME [options]")
			if err != nil {
				return err
			}
			if *user == "" {
				return errors.New("--user is needed")
			}
			password, err := c.value(fmt.Sprintf("Password or token for %s: ", rest[0]))
			if err != nil {
				return err
			}
			if err := c.call(ctx, "PUT", path("projects", *project, "registries", rest[0]), garden.Registry{User: *user, Password: password}, nil); err != nil {
				return err
			}
			return c.print("Apps in %s can use private images from %s now.\n", *project, rest[0])
		},
		"logout": c.inProject("registry logout", "HOST", func(ctx context.Context, project, host string) error {
			if err := c.call(ctx, "DELETE", path("projects", project, "registries", host), nil, nil); err != nil {
				return err
			}
			return c.print("The login for %s is deleted.\n", host)
		}),
		"list": c.inProject("registry list", "", func(ctx context.Context, project, _ string) error {
			var all []garden.Registry
			if err := c.call(ctx, "GET", path("projects", project, "registries"), nil, &all); err != nil {
				return err
			}
			var rows [][]string
			for _, r := range all {
				rows = append(rows, []string{r.Host, r.User, day(r.Changed), r.By})
			}
			return c.table("REGISTRY USER CHANGED BY", rows)
		}),
	})
}
