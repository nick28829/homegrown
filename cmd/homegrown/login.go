package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"homegrown.tech/internal/agent"
	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/system"
)

// call sends a request to the garden: as a machine, as the person who signed
// in, or as root through the agent on this server.
func (c *cli) call(ctx context.Context, method, path string, in, out any) error {
	a, err := c.access()
	if err != nil {
		return err
	}
	if a == nil {
		return agent.Call(ctx, c.socket, method, path, in, out)
	}
	return agent.CallFrom(ctx, *a, method, path, in, out)
}

// access is nil if nobody signed in here.
func (c *cli) access() (*garden.Access, error) {
	if t := os.Getenv("HOMEGROWN_TOKEN"); t != "" {
		a, err := garden.ParseAccess(garden.Machine, t)
		if err != nil {
			return nil, fmt.Errorf("HOMEGROWN_TOKEN: %w", err)
		}
		return &a, nil
	}
	var a garden.Access
	err := system.ReadJSON(c.login, &a)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return &a, err
}

// loginFile is where a person's session is stored.
func loginFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "" // cannot be read, so this only prevents signing in
	}
	return filepath.Join(dir, "homegrown", "login.json")
}

func (c *cli) signIn(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("login", flag.ContinueOnError)
	name := f.String("name", "", "your name, if you do not use an invitation")
	rest, err := c.flags(f, args, 1, "login INVITATION, or: homegrown login DOMAIN")
	if err != nil {
		return err
	}
	if c.login == "" {
		return errors.New("there is no directory for your settings, set HOME")
	}
	in := bufio.NewReader(os.Stdin)
	var a garden.Access
	var s garden.Session
	if strings.HasPrefix(rest[0], garden.Invitation) {
		if a, err = garden.ParseAccess(garden.Invitation, rest[0]); err != nil {
			return fmt.Errorf("the invitation: %w", err)
		}
		password, err := c.newPassword(in)
		if err != nil {
			return err
		}
		q := garden.AcceptRequest{Secret: a.Secret, Password: password}
		a.Secret = ""
		if err := agent.CallFrom(ctx, a, "POST", "/api/v1/accept", q, &s); err != nil {
			return err
		}
	} else {
		if err := garden.CheckDomain(rest[0]); err != nil {
			return err
		}
		// Only a public certificate proves here that this is the right garden.
		a.Addresses = []string{net.JoinHostPort(rest[0], "443")}
		if *name == "" {
			*name = c.ask(in, "Name: ")
		}
		password, err := c.password(in, "Password: ")
		if err != nil {
			return err
		}
		q := garden.LoginRequest{Name: *name, Password: password}
		err = agent.CallFrom(ctx, a, "POST", "/api/v1/login", q, &s)
		if agent.NeedsCode(err) {
			q.Code = c.ask(in, "Code of your authenticator app: ")
			err = agent.CallFrom(ctx, a, "POST", "/api/v1/login", q, &s)
		}
		if err != nil {
			return err
		}
	}
	a.Secret = s.Secret
	if err := os.MkdirAll(filepath.Dir(c.login), 0o700); err != nil {
		return err
	}
	if err := system.WriteJSON(c.login, a); err != nil {
		return err
	}
	return c.print("You are signed in as %s until %s.\n", s.User, s.Expires.Local().Format("2 January 2006"))
}

func (c *cli) ask(in *bufio.Reader, prompt string) string {
	_, _ = fmt.Fprint(c.stderr, prompt)
	line, _ := in.ReadString('\n')
	return strings.TrimSpace(line)
}

// factor turns the code of an authenticator app on or off for signing in.
func (c *cli) factor(ctx context.Context, args []string) error {
	in := bufio.NewReader(os.Stdin)
	const route = "/api/v1/factor"
	return c.sub(ctx, "factor", args, map[string]func(context.Context, []string) error{
		"on": func(ctx context.Context, args []string) error {
			if _, err := c.flags(flag.NewFlagSet("factor on", flag.ContinueOnError), args, 0, "factor on"); err != nil {
				return err
			}
			password, err := c.password(in, "Your password: ")
			if err != nil {
				return err
			}
			var f garden.Factor
			if err := c.call(ctx, "POST", route, password, &f); err != nil {
				return err
			}
			if err := c.print("Add this to your authenticator app, with \"enter a key\":\n\n  %s\n\nOr use this link: %s\n\n", f.Secret, f.URL); err != nil {
				return err
			}
			if err := c.call(ctx, "PUT", route, c.ask(in, "Code that the app shows: "), nil); err != nil {
				return err
			}
			return c.print("From now on, you need a code to sign in. If you lose the app, an operator can help with: homegrown user invite\n")
		},
		"off": func(ctx context.Context, args []string) error {
			if _, err := c.flags(flag.NewFlagSet("factor off", flag.ContinueOnError), args, 0, "factor off"); err != nil {
				return err
			}
			if err := c.call(ctx, "DELETE", route, c.ask(in, "Code that the app shows: "), nil); err != nil {
				return err
			}
			return c.print("Your password is enough to sign in now.\n")
		},
	})
}

func (c *cli) password(in *bufio.Reader, prompt string) (string, error) {
	fd := int(os.Stdin.Fd()) //nolint:gosec // file descriptors are small
	if !term.IsTerminal(fd) {
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no password was given")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	_, _ = fmt.Fprint(c.stderr, prompt)
	raw, err := term.ReadPassword(fd)
	_, _ = fmt.Fprintln(c.stderr)
	return string(raw), err
}

func (c *cli) newPassword(in *bufio.Reader) (string, error) {
	first, err := c.password(in, fmt.Sprintf("Choose a password with at least %d characters: ", garden.MinPassword))
	if err != nil {
		return "", err
	}
	if err := garden.CheckPassword("", first); err != nil {
		return "", err
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) { //nolint:gosec // file descriptors are small
		return first, nil
	}
	second, err := c.password(in, "Repeat it: ")
	if err == nil && first != second {
		err = errors.New("the passwords differ")
	}
	return first, err
}

func (c *cli) signOut(ctx context.Context, args []string) error {
	if _, err := c.flags(flag.NewFlagSet("logout", flag.ContinueOnError), args, 0, "logout"); err != nil {
		return err
	}
	var a garden.Access
	err := system.ReadJSON(c.login, &a)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("you are not signed in")
	}
	if err != nil {
		return err
	}
	// Forget the session here in any case.
	err = agent.CallFrom(ctx, a, "POST", "/api/v1/logout", nil, nil)
	if e := os.Remove(c.login); e != nil {
		return e
	}
	if err != nil && !agent.SignedOut(err) {
		return fmt.Errorf("you are signed out here, but the garden does not know that: %w", err)
	}
	return c.print("You are signed out.\n")
}

func (c *cli) whoami(ctx context.Context, args []string) error {
	if _, err := c.flags(flag.NewFlagSet("whoami", flag.ContinueOnError), args, 0, "whoami"); err != nil {
		return err
	}
	var me garden.Me
	if err := c.call(ctx, "GET", "/api/v1/me", nil, &me); err != nil {
		return err
	}
	var a garden.Access
	if os.Getenv("HOMEGROWN_TOKEN") == "" && system.ReadJSON(c.login, &a) == nil && a.Fingerprint != "" && len(me.Addresses) > 0 {
		a.Addresses = me.Addresses // servers come and go
		if err := system.WriteJSON(c.login, a); err != nil {
			return err
		}
	}
	text := me.Name
	if me.Operator {
		text += ", operator of the garden"
	}
	for _, p := range sorted(me.Projects) {
		text += fmt.Sprintf("\n%s in %s", me.Projects[p], p)
	}
	return c.print("%s\n", text)
}

func day(t time.Time) string { return t.Local().Format("2006-01-02") }
