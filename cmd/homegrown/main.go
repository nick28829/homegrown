// Command homegrown is the single Homegrown binary: agent, control plane and
// CLI. So far it only reports its version.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set by the release build.
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		_, _ = fmt.Fprintln(stdout, "homegrown", version)
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "usage: homegrown version")
	return 2
}
