package main

import (
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"homegrown.tech/internal/agent"
	"homegrown.tech/internal/gateway"
	"homegrown.tech/internal/system"
	"homegrown.tech/internal/workload"
)

// host returns the real server, or files that stand for one in the fault tests,
// where many servers share one kernel.
func host() (agent.Host, error) {
	dir := os.Getenv("HOMEGROWN_TEST_HOST")
	if dir == "" {
		r, err := workload.NewContainerd()
		if err != nil {
			return agent.Host{}, err
		}
		var authority gateway.Authority
		if t := os.Getenv("HOMEGROWN_TEST_AUTHORITY"); t != "" {
			authority, err = testAuthority(t)
		}
		return agent.Host{
			Authority: authority,
			BootID:    system.BootID, RebootRequired: system.RebootRequired, Reboot: system.Reboot,
			Runtime: r, Images: workload.Registry{},
		}, err
	}
	file := func(name string) string { return filepath.Join(dir, name) }
	bootID := func() string {
		b, _ := os.ReadFile(file("boot-id"))
		return strings.TrimSpace(string(b))
	}
	fake := workload.Fake{Dir: file("containers"), BootID: bootID}
	authority, err := testAuthority(dir)
	return agent.Host{
		BootID: bootID, Runtime: fake, Images: fake, Authority: authority,
		Renew:          func() bool { return os.Remove(file("renew")) == nil },
		RebootRequired: func() bool { _, err := os.Stat(file("reboot-required")); return err == nil },
		Reboot:         func() error { return os.WriteFile(file("rebooting"), nil, 0o600) },
	}, err
}

// testAuthority reads which ACME server to use instead of Let's Encrypt.
func testAuthority(dir string) (gateway.Authority, error) {
	url, err := os.ReadFile(filepath.Join(dir, "acme-url"))
	if errors.Is(err, os.ErrNotExist) {
		return gateway.Authority{}, nil
	}
	if err != nil {
		return gateway.Authority{}, err
	}
	root, err := os.ReadFile(filepath.Join(dir, "acme-root.pem"))
	pool := x509.NewCertPool()
	if err == nil && !pool.AppendCertsFromPEM(root) {
		err = errors.New("acme-root.pem is damaged")
	}
	_, e := os.Stat(filepath.Join(dir, "acme-short-lived"))
	return gateway.Authority{URL: strings.TrimSpace(string(url)), Roots: pool, ShortLived: e == nil}, err
}
