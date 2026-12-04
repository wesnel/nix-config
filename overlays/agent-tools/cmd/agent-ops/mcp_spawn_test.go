package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// TestAgentSpawnTool: agent_spawn starts the session agent-spawn would,
// from typed arguments, with the worktree as the caller's directory and the
// depth the server was started with. The emacsclient is a fake, since a
// test must never reach the operator's Emacs: it saves the form it was sent
// and prints the buffer name as the server prints a string.
func TestAgentSpawnTool(t *testing.T) {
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
	form := filepath.Join(dir, "form")
	fake := filepath.Join(dir, "emacsclient")
	script := fmt.Sprintf("#!/bin/sh\nfor a; do :; done\nprintf '%%s' \"$a\" > %s\nprintf '\"*agent-spawn: codex repo*\"\\n'\n", form)
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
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
	ctx := env.With(t.Context(), env.New(dir, append(hostpaths.TestBaked(filepath.Join(dir, "config"), filepath.Join(dir, "state")),
		"PATH="+os.Getenv("PATH"), "HOME="+filepath.Join(dir, "home"), "AGENT_SPAWN_DEPTH=1")...))
	r := callTool(ctx, "agent_spawn", map[string]any{"worktree": repo, "harness": "codex", "dir": repo, "prompt": "Review it"}, "")
	text := fmt.Sprint(r["content"])
	if r["isError"] != false || !strings.Contains(text, `"buffer": "*agent-spawn: codex repo*"`) || !strings.Contains(text, `"depth": 2`) {
		t.Fatalf("agent_spawn: %v", r)
	}
	sent, err := os.ReadFile(form)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"/b/codex"`, `"--" "Review it"`, `"AGENT_SPAWN_DEPTH=2"`} {
		if !strings.Contains(string(sent), want) {
			t.Errorf("form lacks %s:\n%s", want, sent)
		}
	}

	t.Run("refuses a harness outside the list", func(t *testing.T) {
		r := callTool(ctx, "agent_spawn", map[string]any{"worktree": repo, "harness": "sh", "dir": repo, "prompt": "Go"}, "")
		if r["isError"] != true {
			t.Fatalf("agent_spawn: %v", r)
		}
	})
}
