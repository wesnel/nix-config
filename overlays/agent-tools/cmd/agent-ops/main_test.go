package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestRun(t *testing.T) {
	t.Parallel()
	// setup PATH looks the command up in the clone at PATH, and leaves this
	// process in its own directory.
	t.Run("setup in another worktree", func(t *testing.T) {
		t.Parallel()
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "init", "-q", "-b", "main")
		cmd.Dir, cmd.Env = dir, gitenv.Without(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		before, _ := os.Getwd()
		var stdout, stderr bytes.Buffer
		code := run(env.With(t.Context(), env.Process().In(t.TempDir())), "setup", []string{dir}, strings.NewReader(""), &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), filepath.Join(dir, ".git", "info", "agents.json")) {
			t.Errorf("exit %d, printed %s\n%s; want the settings of %s", code, stdout.String(), stderr.String(), dir)
		}
		if after, _ := os.Getwd(); after != before {
			t.Errorf("setup moved this process from %s to %s", before, after)
		}
	})
}
