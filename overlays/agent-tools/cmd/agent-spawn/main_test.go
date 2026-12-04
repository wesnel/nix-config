package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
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
	for _, args := range [][]string{{"init", "-q", "-b", "main", repo}, {"-C", repo, "-c", "user.name=T", "-c", "user.email=t@e",
		"-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "First"}} {
		cmd := exec.Command("git", args...)
		cmd.Env = gitenv.Without(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	fake := filepath.Join(dir, "emacsclient")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '\"*agent-spawn: codex repo*\"\\n'\n"), 0o700); err != nil {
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
		code := run(e, []string{"--harness", "codex", "--dir", repo, "--prompt-file", prompt}, &stdout, &stderr)
		var got map[string]any
		if code != 0 || json.Unmarshal([]byte(stdout.String()), &got) != nil ||
			got["buffer"] != "*agent-spawn: codex repo*" || got["dir"] != repo || got["depth"] != float64(1) {
			t.Fatalf("exit %d, stdout %s, stderr %s", code, stdout.String(), stderr.String())
		}
	})
	t.Run("refuses a missing flag", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr strings.Builder
		if code := run(e, []string{"--harness", "codex", "--dir", repo}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Fatalf("exit %d, stderr %s", code, stderr.String())
		}
	})
	t.Run("refuses a host without agentSpawn", func(t *testing.T) {
		t.Parallel()
		e := e.Set(hostpaths.TestBaked(filepath.Join(dir, "none"), filepath.Join(dir, "state"))...)
		var stdout, stderr strings.Builder
		code := run(e, []string{"--harness", "codex", "--dir", repo, "--prompt-file", prompt}, &stdout, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), "agent-tools' config") {
			t.Fatalf("exit %d, stderr %s", code, stderr.String())
		}
	})
}
