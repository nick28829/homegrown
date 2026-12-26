package main

import (
	"bytes"
	"testing"
)

func TestRun(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		code   int
		stdout string
	}{
		{[]string{"version"}, 0, "homegrown dev\n"},
		{[]string{"--version"}, 0, "homegrown dev\n"},
		{nil, 2, ""},
		{[]string{"unknown"}, 2, ""},
	} {
		var stdout, stderr bytes.Buffer
		code := run(tc.args, &stdout, &stderr)
		if code != tc.code || stdout.String() != tc.stdout {
			t.Errorf("run(%q) = %d, %q; want %d, %q", tc.args, code, stdout.String(), tc.code, tc.stdout)
		}
	}
}
