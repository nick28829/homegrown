package main

import (
	"os"
	"path/filepath"
	"strings"

	"homegrown.tech/internal/agent"
	"homegrown.tech/internal/system"
	"homegrown.tech/internal/workload"
)

// host returns the real server, or files that stand for one in the fault tests,
// where many servers share one kernel.
func host() (agent.Host, error) {
	dir := os.Getenv("HOMEGROWN_TEST_HOST")
	if dir == "" {
		r, err := workload.NewContainerd()
		return agent.Host{
			BootID: system.BootID, RebootRequired: system.RebootRequired, Reboot: system.Reboot,
			Runtime: r, Images: workload.Registry{},
		}, err
	}
	file := func(name string) string { return filepath.Join(dir, name) }
	bootID := func() string {
		b, _ := os.ReadFile(file("boot-id"))
		return strings.TrimSpace(string(b))
	}
	fake := workload.Fake{Dir: file("containers"), BootID: bootID}
	return agent.Host{
		BootID: bootID, Runtime: fake, Images: fake,
		RebootRequired: func() bool { _, err := os.Stat(file("reboot-required")); return err == nil },
		Reboot:         func() error { return os.WriteFile(file("rebooting"), nil, 0o600) },
	}, nil
}
