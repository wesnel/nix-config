package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// TestRun runs the command from its flags to emacsclient, with agent-tools'
// config baked in as an installed build bakes it. The emacsclient is a
// fake, since a test must never reach the operator's Emacs: it prints the
// buffer name as the server prints a string.
func TestRun(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	// git, answered as git 2.56.0 answers in a repository's main checkout
	// at repo, so that the test starts no git process.
	gitDir := filepath.Join(repo, ".git")
	replies := []gittest.Reply{
		{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: repo + "\n"},
		{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: gitDir + "\n"},
		{Args: []string{"-C", repo, "rev-parse", "--absolute-git-dir"}, Stdout: gitDir + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: gitDir + "\n"},
		{Args: []string{"rev-parse", "--is-inside-work-tree"}, Stdout: "true\n"},
	}
	in := func(t *testing.T, e env.Env) context.Context {
		return env.With(git.Fake(t.Context(), gittest.Script(t, replies...)), e)
	}
	fake := filepath.Join(dir, "emacsclient")
	if err := exefile.Write(fake, "#!/bin/sh\nprintf '\"*agent-spawn: codex repo*\"\\n'\n"); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config", "agent-tools", "config.json")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"agentSpawn": map[string]string{
		"socket": filepath.Join(dir, "server"), "emacsclient": fake, "claude": "/b/claude", "codex": "/b/codex"}})
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(repo, "prompt.md")
	if err := os.WriteFile(prompt, []byte("Go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := env.New(repo, append(hostpaths.TestBaked(filepath.Join(dir, "config"), filepath.Join(dir, "state")),
		"PATH="+os.Getenv("PATH"), "HOME="+filepath.Join(dir, "home"), "TMPDIR="+dir)...)

	t.Run("starts a session and reports it", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr strings.Builder
		code := run(in(t, e), []string{"--harness", "codex", "--dir", repo, "--prompt-file", prompt}, &stdout, &stderr)
		var got map[string]any
		if code != 0 || json.Unmarshal([]byte(stdout.String()), &got) != nil ||
			got["buffer"] != "*agent-spawn: codex repo*" || got["dir"] != repo || got["depth"] != float64(1) {
			t.Fatalf("exit %d, stdout %s, stderr %s", code, stdout.String(), stderr.String())
		}
	})
	t.Run("refuses a missing flag", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr strings.Builder
		if code := run(in(t, e), []string{"--harness", "codex", "--dir", repo}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Fatalf("exit %d, stderr %s", code, stderr.String())
		}
	})
	t.Run("refuses a host without agentSpawn", func(t *testing.T) {
		t.Parallel()
		e := e.Set(hostpaths.TestBaked(filepath.Join(dir, "none"), filepath.Join(dir, "state"))...)
		var stdout, stderr strings.Builder
		code := run(in(t, e), []string{"--harness", "codex", "--dir", repo, "--prompt-file", prompt}, &stdout, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), "agent-tools' config") {
			t.Fatalf("exit %d, stderr %s", code, stderr.String())
		}
	})
}
