package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"homegrown.tech/internal/garden"
)

func sorted[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }

func path(parts ...string) string {
	p := "/api/v1"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

// sub picks the second word of a command like "user add".
func (c *cli) sub(ctx context.Context, name string, args []string, all map[string]func(context.Context, []string) error) error {
	if len(args) > 0 && all[args[0]] != nil {
		return all[args[0]](ctx, args[1:])
	}
	_, _ = fmt.Fprintf(c.stderr, "usage: homegrown %s %s\n", name, strings.Join(sorted(all), "|"))
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		return flag.ErrHelp
	}
	return errUsage
}

// simple is a command without options that sends one request.
func (c *cli) simple(name string, params []string, request func(a []string) (method, path string, in any, done string)) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		f := flag.NewFlagSet(name, flag.ContinueOnError)
		rest, err := c.flags(f, args, len(params), name+" "+strings.Join(params, " "))
		if err != nil {
			return err
		}
		method, path, in, done := request(rest)
		if err := c.call(ctx, method, path, in, nil); err != nil {
			return err
		}
		return c.print("%s\n", done)
	}
}

func (c *cli) table(header string, rows [][]string) error {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, strings.ReplaceAll(header, " ", "\t"))
	for _, r := range rows {
		_, _ = fmt.Fprintln(w, strings.Join(r, "\t"))
	}
	_ = w.Flush()
	return c.print("%s", b.String())
}

func (c *cli) gateway(ctx context.Context, args []string) error {
	return c.sub(ctx, "gateway", args, map[string]func(context.Context, []string) error{
		"add": c.simple("gateway add", []string{"SERVER"}, func(a []string) (string, string, any, string) {
			return "PUT", path("gateways", a[0]), nil, a[0] + ` accepts traffic from the internet from now on. It needs TCP 80 and 443 open.
Certificates come from Let's Encrypt. By using a gateway you accept its terms: https://letsencrypt.org/repository/`
		}),
		"remove": c.simple("gateway remove", []string{"SERVER"}, func(a []string) (string, string, any, string) {
			return "DELETE", path("gateways", a[0]), nil, a[0] + " is no longer a gateway."
		}),
	})
}

func (c *cli) domain(ctx context.Context, args []string) error {
	rest, err := c.flags(flag.NewFlagSet("domain", flag.ContinueOnError), args, 1, "domain DOMAIN, or: homegrown domain none")
	if err != nil {
		return err
	}
	d := rest[0]
	if d == "none" {
		d = ""
	}
	if err := c.call(ctx, "PUT", path("domain"), d, nil); err != nil {
		return err
	}
	if d == "" {
		return c.print("The garden has no domain any more.\n")
	}
	return c.print("People can sign in with: homegrown login %s\nThis works once its DNS record leads to a gateway. To check, run: homegrown status\n", d)
}

func (c *cli) user(ctx context.Context, args []string) error {
	return c.sub(ctx, "user", args, map[string]func(context.Context, []string) error{
		"add": func(ctx context.Context, args []string) error {
			f := flag.NewFlagSet("user add", flag.ContinueOnError)
			operator := f.Bool("operator", false, "manages servers and users, and may do everything")
			rest, err := c.flags(f, args, 1, "user add NAME [options]")
			if err != nil {
				return err
			}
			return c.invite(ctx, path("users", rest[0]), garden.User{Operator: *operator}, rest[0])
		},
		"invite": func(ctx context.Context, args []string) error {
			rest, err := c.flags(flag.NewFlagSet("user invite", flag.ContinueOnError), args, 1, "user invite NAME")
			if err != nil {
				return err
			}
			return c.invite(ctx, path("users", rest[0], "invitation"), nil, rest[0])
		},
		"remove": c.simple("user remove", []string{"NAME"}, func(a []string) (string, string, any, string) {
			return "DELETE", path("users", a[0]), nil, a[0] + " can no longer sign in. Machine tokens that " + a[0] + " created still work, see: homegrown machine list"
		}),
		"list": func(ctx context.Context, args []string) error {
			if _, err := c.flags(flag.NewFlagSet("user list", flag.ContinueOnError), args, 0, "user list"); err != nil {
				return err
			}
			var all []garden.UserStatus
			if err := c.call(ctx, "GET", path("users"), nil, &all); err != nil {
				return err
			}
			var rows [][]string
			for _, u := range all {
				var roles []string
				if u.Operator {
					roles = append(roles, "operator")
				}
				for _, p := range sorted(u.Projects) {
					roles = append(roles, string(u.Projects[p])+" in "+p)
				}
				state := "active"
				if u.Invited {
					state = "invited"
				}
				rows = append(rows, []string{u.Name, state, day(u.Created), strings.Join(roles, ", ")})
			}
			return c.table("USER STATE CREATED ROLES", rows)
		},
	})
}

func (c *cli) invite(ctx context.Context, path string, in any, name string) error {
	var invitation string
	if err := c.call(ctx, "POST", path, in, &invitation); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.stderr, "Send this to %s in private. It works once and for three days, on any computer with Homegrown.\n", name)
	return c.print("homegrown login %s\n", invitation)
}

func (c *cli) project(ctx context.Context, args []string) error {
	return c.sub(ctx, "project", args, map[string]func(context.Context, []string) error{
		"add": c.simple("project add", []string{"NAME"}, func(a []string) (string, string, any, string) {
			return "POST", path("projects", a[0]), nil, "The project " + a[0] + " exists now. To let someone use it: homegrown project grant " + a[0] + " USER ROLE"
		}),
		"remove": c.simple("project remove", []string{"NAME"}, func(a []string) (string, string, any, string) {
			return "DELETE", path("projects", a[0]), nil, "The project " + a[0] + " is deleted."
		}),
		"grant": c.simple("project grant", []string{"PROJECT", "USER", "viewer|developer|admin"}, func(a []string) (string, string, any, string) {
			return "PUT", path("projects", a[0], "members", a[1]), a[2], a[1] + " is " + a[2] + " in " + a[0] + "."
		}),
		"revoke": c.simple("project revoke", []string{"PROJECT", "USER"}, func(a []string) (string, string, any, string) {
			return "DELETE", path("projects", a[0], "members", a[1]), nil, a[1] + " is no longer a member of " + a[0] + "."
		}),
		"list": func(ctx context.Context, args []string) error {
			if _, err := c.flags(flag.NewFlagSet("project list", flag.ContinueOnError), args, 0, "project list"); err != nil {
				return err
			}
			var all []garden.Project
			if err := c.call(ctx, "GET", path("projects"), nil, &all); err != nil {
				return err
			}
			var rows [][]string
			for _, p := range all {
				var members []string
				for _, u := range sorted(p.Members) {
					members = append(members, u+" ("+string(p.Members[u])+")")
				}
				rows = append(rows, []string{p.Name, day(p.Created), strings.Join(members, ", ")})
			}
			return c.table("PROJECT CREATED MEMBERS", rows)
		},
	})
}

func (c *cli) machine(ctx context.Context, args []string) error {
	project := func(f *flag.FlagSet) *string { return f.String("project", "default", "that the token belongs to") }
	return c.sub(ctx, "machine", args, map[string]func(context.Context, []string) error{
		"add": func(ctx context.Context, args []string) error {
			f := flag.NewFlagSet("machine add", flag.ContinueOnError)
			p := project(f)
			role := f.String("role", string(garden.Developer), "viewer or developer")
			days := f.Int("days", 90, "how long the token is valid, at most 365")
			rest, err := c.flags(f, args, 1, "machine add NAME [options]")
			if err != nil {
				return err
			}
			if *days < 1 || *days > 365 {
				return errors.New("--days must be between 1 and 365")
			}
			t := garden.MachineToken{Role: garden.Role(*role), Expires: time.Now().UTC().AddDate(0, 0, *days)}
			var token string
			if err := c.call(ctx, "POST", path("projects", *p, "tokens", rest[0]), t, &token); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(c.stderr, "Give this to the machine as the variable HOMEGROWN_TOKEN. It is not shown again, and expires on %s.\n", day(t.Expires))
			return c.print("%s\n", token)
		},
		"remove": func(ctx context.Context, args []string) error {
			f := flag.NewFlagSet("machine remove", flag.ContinueOnError)
			p := project(f)
			rest, err := c.flags(f, args, 1, "machine remove NAME [options]")
			if err != nil {
				return err
			}
			if err := c.call(ctx, "DELETE", path("projects", *p, "tokens", rest[0]), nil, nil); err != nil {
				return err
			}
			return c.print("The token %s no longer works.\n", rest[0])
		},
		"list": func(ctx context.Context, args []string) error {
			f := flag.NewFlagSet("machine list", flag.ContinueOnError)
			p := project(f)
			if _, err := c.flags(f, args, 0, "machine list [options]"); err != nil {
				return err
			}
			var all []garden.MachineToken
			if err := c.call(ctx, "GET", path("projects", *p, "tokens"), nil, &all); err != nil {
				return err
			}
			var rows [][]string
			for _, t := range all {
				rows = append(rows, []string{t.Name, string(t.Role), t.By, day(t.Created), day(t.Expires)})
			}
			return c.table("TOKEN ROLE CREATED-BY CREATED EXPIRES", rows)
		},
	})
}

func (c *cli) audit(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("audit", flag.ContinueOnError)
	project := f.String("project", "", "only show changes in this project")
	limit := f.Int("limit", 50, "how many changes to show")
	if _, err := c.flags(f, args, 0, "audit [options]"); err != nil {
		return err
	}
	p := path("audit")
	if *project != "" {
		p = path("projects", *project, "audit")
	}
	var all []garden.Change
	if err := c.call(ctx, "GET", fmt.Sprintf("%s?limit=%d", p, *limit), nil, &all); err != nil {
		return err
	}
	var rows [][]string
	for _, e := range all {
		rows = append(rows, []string{e.At.Local().Format(time.DateTime), e.By, e.Action, e.Project, e.Target})
	}
	return c.table("TIME BY CHANGE PROJECT TARGET", rows)
}
