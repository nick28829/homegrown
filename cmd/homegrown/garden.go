package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"homegrown.tech/internal/agent"
	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
)

func (c *cli) token(ctx context.Context, args []string) error {
	if _, err := c.flags(flag.NewFlagSet("token", flag.ContinueOnError), args, 0, "token"); err != nil {
		return err
	}
	var t string
	if err := c.call(ctx, "POST", "/api/v1/tokens", nil, &t); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(c.stderr, "Run this on the new server. The token works once and for one hour.")
	return c.print("homegrown join %s\n", t)
}

func (c *cli) remove(ctx context.Context, args []string) error {
	rest, err := c.flags(flag.NewFlagSet("remove", flag.ContinueOnError), args, 1, "remove NAME")
	if err != nil {
		return err
	}
	if err := c.call(ctx, "DELETE", "/api/v1/nodes/"+url.PathEscape(rest[0]), nil, nil); err != nil {
		return err
	}
	return c.print("%s is no longer part of the garden. To clean it up, run there: homegrown reset\n", rest[0])
}

func (c *cli) window(ctx context.Context, args []string) error {
	rest, err := c.flags(flag.NewFlagSet("window", flag.ContinueOnError), args, 1, "window TIME")
	if err != nil {
		return err
	}
	w, err := garden.ParseWindow(rest[0])
	if err != nil {
		return err
	}
	return c.call(ctx, "PUT", "/api/v1/window", w, nil)
}

func (c *cli) status(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := f.Bool("json", false, "for scripts")
	if _, err := c.flags(f, args, 0, "status [options]"); err != nil {
		return err
	}
	remote, err := c.access()
	if err != nil {
		return err
	}
	var local agent.Local
	if remote == nil {
		if err := agent.Call(ctx, c.socket, "GET", "/v1/local", nil, &local); err != nil {
			return err
		}
	}
	var st garden.Status
	err = c.call(ctx, "GET", "/api/v1/status", nil, &st)
	if *asJSON {
		if err != nil {
			return err
		}
		e := json.NewEncoder(c.stdout)
		e.SetIndent("", "  ")
		return e.Encode(st)
	}
	if err != nil && remote != nil {
		return err
	}
	if err != nil {
		// Show at least what this server sees by itself.
		if e := c.print("%s", localText(local)); e != nil {
			return e
		}
		return fmt.Errorf("the control plane cannot be reached, so nothing can be changed. Servers keep working. (%w)", err)
	}
	return c.print("%s", statusText(st, local, time.Now()))
}

func connection(id int, local agent.Local) string {
	switch local.ID {
	case 0:
		return "-" // seen from outside
	case id:
		return "this server"
	}
	p := local.Paths[id]
	switch p.Kind {
	case network.Direct:
		return fmt.Sprintf("direct, %d ms", p.RTT.Milliseconds())
	case network.Relay:
		return fmt.Sprintf("relay, %d ms", p.RTT.Milliseconds())
	}
	return "none"
}

func localText(local agent.Local) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, "SERVER\tSITE\tCONNECTION")
	for _, n := range local.View.Nodes {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", n.Name, n.Site, connection(n.ID, local))
	}
	_ = w.Flush()
	return b.String()
}

func gatewayText(st garden.Status) string {
	var b strings.Builder
	for _, n := range st.Nodes {
		if !n.Gateway {
			continue
		}
		state := "works"
		switch g := n.Report.Gateway; {
		case !n.Alive:
			state = "away"
		case g == nil:
			state = "starting"
		case g.Problem != "":
			state = g.Problem
		}
		_, _ = fmt.Fprintf(&b, "Gateway %s: %s\n", n.Name, state)
		if g := n.Report.Gateway; st.Settings.Domain != "" && n.Alive && g != nil && g.Problem == "" {
			if text, ok := g.Domains[st.Settings.Domain]; ok && text != "" {
				_, _ = fmt.Fprintf(&b, "  %s: %s\n", st.Settings.Domain, text)
			}
		}
	}
	if d := st.Settings.Domain; d != "" {
		_, _ = fmt.Fprintf(&b, "Domain of the garden: %s\n", d)
	}
	return b.String()
}

func statusText(st garden.Status, local agent.Local, now time.Time) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, "SERVER\tSITE\tADDRESS\tSTATE\tCONTROL PLANE\tCONNECTION\tVERSION")
	for _, n := range st.Nodes {
		state := "ok"
		switch {
		case st.Reboot != nil && st.Reboot.Node == n.ID:
			state = "restarting for updates"
		case !n.Alive && n.Report.At.IsZero():
			state = "never connected"
		case !n.Alive:
			state = "away for " + now.Sub(n.Report.At).Round(time.Second).String()
		case n.Report.RebootRequired:
			state = "ok, restart needed"
		}
		role := "-"
		switch {
		case n.ID == st.Leader:
			role = "leader"
		case n.Voter:
			role = "voter"
		case n.Learner:
			role = "preparing"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%v\t%s\t%s\t%s\t%s\n", n.Name, n.Site, network.Address(st.Settings.Range, n.ID),
			state, role, connection(n.ID, local), n.Report.Version)
	}
	_ = w.Flush()
	_, _ = fmt.Fprintf(&b, "\n%s\nServers may restart for updates: %s", garden.Survives(st), st.Settings.Window)
	if s := st.Settings.Window.String(); s != "always" && s != "never" {
		b.WriteString(" UTC")
	}
	b.WriteString("\n" + gatewayText(st))
	if r := st.Reboot; r != nil && now.Sub(r.At) > 15*time.Minute {
		for _, n := range st.Nodes {
			if n.ID == r.Node {
				_, _ = fmt.Fprintf(&b, "%s has not come back from its restart. Other servers do not restart until it does or is removed.\n", n.Name)
			}
		}
	}
	return b.String()
}
