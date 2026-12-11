package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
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
		// setup writes the settings into the repository's info directory.
		if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o755); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Getwd()
		var stdout, stderr bytes.Buffer
		ctx := git.Fake(env.With(t.Context(), env.Process().In(t.TempDir())), checkout(t, dir, false))
		code := run(ctx, "setup", []string{dir}, strings.NewReader(""), &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), filepath.Join(dir, ".git", "info", "agents.json")) {
			t.Errorf("exit %d, printed %s\n%s; want the settings of %s", code, stdout.String(), stderr.String(), dir)
		}
		if after, _ := os.Getwd(); after != before {
			t.Errorf("setup moved this process from %s to %s", before, after)
		}
	})
}
