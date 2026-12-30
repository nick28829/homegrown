package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write docs/commands.md")

// help returns what a command prints for -h.
func help(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), append(slices.Clone(args), "-h"), &stdout, &stderr); code != 0 {
		t.Fatalf("homegrown %s -h: code %d: %s", strings.Join(args, " "), code, stderr.String())
	}
	return stderr.String()
}

var (
	option     = regexp.MustCompile(`(?m)^  -(\S+)(?: \S+)?\n    \t(.*)$`)
	byDefault  = regexp.MustCompile(` \(default "?([^"]*?)"?\)$`)
	manyInOne  = regexp.MustCompile(`^usage: homegrown (\S+) ([a-z]+(?:\|[a-z]+)+)\n$`)
	groupTitle = regexp.MustCompile(`^(\S.*):$`)
	groupEntry = regexp.MustCompile(`^  homegrown (\S+)`)
)

func describe(t *testing.T, b *strings.Builder, level string, args ...string) {
	t.Helper()
	text := help(t, args...)
	if m := manyInOne.FindStringSubmatch(text); m != nil {
		_, _ = fmt.Fprintf(b, "\n%s homegrown %s\n", level, m[1])
		for s := range strings.SplitSeq(m[2], "|") {
			describe(t, b, level+"#", m[1], s)
		}
		return
	}
	usage, _, _ := strings.Cut(strings.TrimPrefix(text, "usage: "), "\n")
	usage = strings.ReplaceAll(usage, ", or: ", "\n")
	_, _ = fmt.Fprintf(b, "\n%s homegrown %s\n\n```text\n%s\n```\n", level, strings.Join(args, " "), usage)
	for i, m := range option.FindAllStringSubmatch(text, -1) {
		if i == 0 {
			b.WriteString("\n| Option | Meaning | Default |\n|---|---|---|\n")
		}
		meaning, value := m[2], ""
		if d := byDefault.FindStringSubmatch(meaning); d != nil {
			meaning = strings.TrimSuffix(meaning, d[0])
			value = d[1]
			if strings.HasSuffix(value, "m0s") {
				value = strings.TrimSuffix(value, "0s")
			}
			value = "`" + value + "`"
		}
		if m[1] == "name" && (args[0] == "init" || args[0] == "join") {
			value = "the hostname"
		}
		_, _ = fmt.Fprintf(b, "| `--%s` | %s | %s |\n", m[1], strings.ReplaceAll(meaning, "|", `\|`), value)
	}
}

// The reference comes from the program itself, so it is always complete.
func TestCommandReference(t *testing.T) {
	var b strings.Builder
	b.WriteString(`# Commands

<!-- Written by "make docs" from the program. Do not change it here. -->

All commands act on the garden as whoever you are:

1. as a machine, if the variable ` + "`HOMEGROWN_TOKEN`" + ` is set
2. as the person who signed in with ` + "`homegrown login`" + `
3. as root on a server of the control plane, with ` + "`sudo`" + `

Options can come before or after names.
`)
	for l := range strings.SplitSeq(usage, "\n") {
		if m := groupTitle.FindStringSubmatch(l); m != nil {
			_, _ = fmt.Fprintf(&b, "\n## %s\n", m[1])
		} else if m := groupEntry.FindStringSubmatch(l); m != nil && m[1] != "version" {
			describe(t, &b, "###", m[1])
		}
	}
	file := filepath.Join("..", "..", "docs", "commands.md")
	if *update {
		if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil { //nolint:gosec // not secret
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != b.String() {
		t.Error("docs/commands.md does not match the program. Run: make docs")
	}
}

var (
	codeBlock = regexp.MustCompile("(?s)```(?:bash|yaml)\n(.*?)```")
	inline    = regexp.MustCompile("`(homegrown [^`]+)`")
	command   = regexp.MustCompile(`(?:^|[\s|/])homegrown ([a-z][^\n|]*)`)
	word      = regexp.MustCompile(`(?:"[^"]*"|[^\s"])+`)
)

// Every command in the docs must exist with these options. Asking for help
// after them checks that without doing anything.
func TestCommandsInDocs(t *testing.T) {
	files, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, file := range append(files, "../../README.md") {
		if filepath.Base(file) == "commands.md" {
			continue
		}
		raw, err := os.ReadFile(file) //nolint:gosec // found above
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(raw), "\\\n", " ")
		var found []string
		for _, m := range codeBlock.FindAllStringSubmatch(text, -1) {
			for l := range strings.SplitSeq(m[1], "\n") {
				if c := command.FindStringSubmatch(l); c != nil && !strings.Contains(l, "apt ") && !strings.Contains(l, "git clone") && !strings.HasPrefix(l, "cd ") {
					found = append(found, c[1])
				}
			}
		}
		for _, m := range inline.FindAllStringSubmatch(text, -1) {
			found = append(found, strings.TrimPrefix(m[1], "homegrown "))
		}
		for _, line := range found {
			var args []string
			for _, w := range word.FindAllString(line, -1) {
				if w == "--" {
					break // what follows is for the container
				}
				args = append(args, strings.ReplaceAll(w, `"`, ""))
			}
			if args[0] == "COMMAND" || args[0] == "version" {
				continue
			}
			n++
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append(args, "-h"), &stdout, &stderr); code != 0 {
				t.Errorf("%s: homegrown %s\n%s", filepath.Base(file), line, stderr.String())
			}
		}
	}
	if n < 50 {
		t.Errorf("found only %d commands", n)
	}
}

var (
	link    = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	heading = regexp.MustCompile(`(?m)^#+ (.+)$`)
	noise   = regexp.MustCompile(`[^\p{L}\p{N}\s_-]`)
	anyCode = regexp.MustCompile("(?s)```.*?```")
)

// anchors returns the names that GitHub and the website give to headings.
func anchors(t *testing.T, file string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(file) //nolint:gosec // part of the repository
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]bool{"": true}
	for _, m := range heading.FindAllStringSubmatch(anyCode.ReplaceAllString(string(raw), ""), -1) {
		all[strings.ReplaceAll(noise.ReplaceAllString(strings.ToLower(m[1]), ""), " ", "-")] = true
	}
	return all
}

// Links to files of this repository must work, also those to headings and
// those that take the way over GitHub because the website lacks the file.
func TestLinksInDocs(t *testing.T) {
	const root = "../.."
	files, err := filepath.Glob(root + "/docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, root+"/README.md", root+"/CONTRIBUTING.md") {
		raw, err := os.ReadFile(file) //nolint:gosec // found above
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range link.FindAllStringSubmatch(anyCode.ReplaceAllString(string(raw), ""), -1) {
			to, name, _ := strings.Cut(m[1], "#")
			target := filepath.Join(filepath.Dir(file), to)
			for _, kind := range []string{"blob", "tree"} {
				if in, ok := strings.CutPrefix(to, "https://github.com/nick28829/homegrown/"+kind+"/main/"); ok {
					target, to = filepath.Join(root, in), ""
				}
			}
			switch {
			case strings.Contains(to, "://"):
				continue
			case m[1][0] == '#':
				target = file
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s: there is no %s", filepath.Base(file), m[1])
			} else if name != "" && !anchors(t, target)[name] {
				t.Errorf("%s: there is no heading for %s", filepath.Base(file), m[1])
			}
		}
	}
}
