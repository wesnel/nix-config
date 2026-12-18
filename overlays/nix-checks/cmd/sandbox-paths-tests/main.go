// Command sandbox-paths-tests checks that a host's Home Manager activation
// makes every directory its Claude Code sandbox lets commands write, since
// Linux's sandbox cannot bind a path that does not exist and the grant
// then does nothing:
//
//	sandbox-paths-tests -activation FILE -home HOME -allow-write FILE
//
// FILE holds the activation's text, HOME is the host's home directory and
// the -allow-write FILE holds the sandbox's allowWrite list as JSON. Each
// entry is read with `~/` or HOME as the home directory, which a home of
// the check's own stands in for; the activation must name it only as
// $HOME. The activation runs in bash, as Home Manager runs it.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

// activationShell sources the activation ($1) in bash as Home Manager's
// activation does: run prints its command in a dry run (DRY_RUN set) and
// runs it otherwise, and errorEcho writes to stdout, as the pinned Home
// Manager's lib/bash/home-manager.sh does.
const activationShell = `set -euo pipefail
run() {
  if [[ "${1-}" == --quiet || "${1-}" == --silence ]]; then shift; fi
  if [[ -v DRY_RUN ]]; then echo "$@"; else "$@"; fi
}
errorEcho() { printf '%s\n' "$*"; }
source "$1"
`

func main() {
	activationPath := flag.String("activation", "", "a file holding the activation's text")
	home := flag.String("home", "", "the host's home directory")
	allowWritePath := flag.String("allow-write", "", "a file holding the sandbox's allowWrite list as JSON")
	flag.Parse()
	if *activationPath == "" || *home == "" || *allowWritePath == "" {
		fmt.Fprintln(os.Stderr, "usage: sandbox-paths-tests -activation FILE -home HOME -allow-write FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
	if strings.Contains(c.ReadFile(*activationPath), *home) {
		c.Fatalf("the activation names %s, where it must say $HOME", *home)
	}
	var allowWrite []string
	c.Must(json.Unmarshal([]byte(c.ReadFile(*allowWritePath)), &allowWrite), "reading the allowWrite list")
	if len(allowWrite) == 0 {
		c.Fatalf("the allowWrite list is empty")
	}
	// Each entry relative to the home directory. One outside it is refused
	// here, before any activation runs, which could otherwise write there.
	var relative []string
	for _, p := range allowWrite {
		switch {
		case strings.HasPrefix(p, "~/"):
			relative = append(relative, strings.TrimPrefix(p, "~/"))
		case strings.HasPrefix(p, *home+"/"):
			relative = append(relative, strings.TrimPrefix(p, *home+"/"))
		default:
			c.Fatalf("%s is outside the home directory, where this check cannot make it", p)
		}
	}
	fixture := c.TempDir("", "sandbox-paths-tests-")

	// under gives each allowWrite entry's path in the home fake.
	under := func(fake string) []string {
		var paths []string
		for _, p := range relative {
			paths = append(paths, filepath.Join(fake, p))
		}
		return paths
	}
	n := 0
	// activate runs the activation in a home of its own, with extra
	// environment, and returns its stdout, its stderr and its error.
	activate := func(fake string, extra ...string) (string, string, error) {
		var stdout, stderr strings.Builder
		cmd := exec.Command("bash", "-c", activationShell, "bash", *activationPath)
		cmd.Env = append([]string{"HOME=" + fake, "PATH=" + os.Getenv("PATH")}, extra...)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	newHome := func() string {
		n++
		fake := filepath.Join(fixture, fmt.Sprintf("home%d", n))
		c.Must(os.Mkdir(fake, 0o755), "making a home")
		return fake
	}

	// A dry run makes nothing.
	fake := newHome()
	if stdout, stderr, err := activate(fake, "DRY_RUN=1"); err != nil {
		c.Errorf("a dry run failed: %v\n%s%s", err, stdout, stderr)
	}
	if entries, _ := os.ReadDir(fake); len(entries) > 0 {
		c.Errorf("a dry run wrote in the home: %d entries", len(entries))
	}

	// A first run makes every path a directory.
	fake = newHome()
	if stdout, stderr, err := activate(fake); err != nil {
		c.Fatalf("the activation failed in an empty home: %v\n%s%s", err, stdout, stderr)
	}
	paths := under(fake)
	for _, p := range paths {
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			c.Errorf("the sandbox may write %s, which the activation did not make a directory", p)
		}
	}

	// A second run leaves them, and what they hold, as they were.
	before := map[string]fs.FileInfo{}
	for _, p := range paths {
		c.WriteFile(filepath.Join(p, "kept"), "kept", 0o600)
		c.Must(os.Chmod(p, 0o750), "setting the mode of "+p)
		info, err := os.Stat(p)
		c.Must(err, "reading "+p)
		before[p] = info
	}
	if stdout, stderr, err := activate(fake); err != nil {
		c.Errorf("the activation failed when run again: %v\n%s%s", err, stdout, stderr)
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		c.Must(err, "reading "+p)
		if info.Mode() != before[p].Mode() || !info.ModTime().Equal(before[p].ModTime()) {
			c.Errorf("running the activation again changed %s: mode %v to %v, time %v to %v",
				p, before[p].Mode(), info.Mode(), before[p].ModTime(), info.ModTime())
		}
		if data, err := os.ReadFile(filepath.Join(p, "kept")); err != nil || string(data) != "kept" {
			c.Errorf("running the activation again lost what %s held: %v", p, err)
		}
	}

	// A path the activation cannot make, a file being in its place, fails
	// the activation, which names it where errorEcho writes, on stdout.
	fake = newHome()
	blocked := under(fake)[0]
	c.Must(os.MkdirAll(filepath.Dir(blocked), 0o755), "making the parent of "+blocked)
	c.WriteFile(blocked, "", 0o600)
	stdout, stderr, err := activate(fake)
	if err == nil {
		c.Errorf("the activation passed with a file where %s should be", blocked)
	}
	if !strings.Contains(stdout, "does not exist: "+blocked) {
		c.Errorf("the activation's failure does not name %s as missing on stdout:\n%s\nstderr:\n%s", blocked, stdout, stderr)
	}
	c.Exit("sandbox write path checks passed")
}
