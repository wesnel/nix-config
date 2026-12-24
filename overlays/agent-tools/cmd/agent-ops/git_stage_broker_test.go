package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestGitStageBrokerPolicy(t *testing.T) {
	t.Parallel()
	root := filepath.Join(realTempDir(t), `quoted"back\slash`)
	worktree := filepath.Join(root, "task")
	common := filepath.Join(root, "metadata")
	gitDir := filepath.Join(common, "worktrees", "task")
	put := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o600)
	put(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o600)
	put(filepath.Join(gitDir, "gitdir"), []byte(filepath.Join(worktree, ".git")+"\n"), 0o600)
	if err := os.Mkdir(filepath.Join(common, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Empty version-2 Git index, including its SHA-1 checksum.
	index, err := hex.DecodeString("44495243000000020000000039d890139ee5356c7ef572216cebcd27aa41f9df")
	if err != nil {
		t.Fatal(err)
	}
	put(filepath.Join(gitDir, "index"), index, 0o600)
	denials := []string{filepath.Join(worktree, "blocked.txt"), filepath.Join(worktree, "**", "*.secret")}
	policy := filepath.Join(root, "policy.json")
	data, err := json.Marshal(map[string]string{denials[0]: "deny", denials[1]: "deny"})
	if err != nil {
		t.Fatal(err)
	}
	put(policy, data, 0o600)
	config, err := json.Marshal(map[string]any{"guard": map[string]any{"credentialPaths": []string{filepath.Join(root, "credentials")}}})
	if err != nil {
		t.Fatal(err)
	}
	put(filepath.Join(root, "config", "agent-tools", "config.json"), config, 0o600)
	launcher := filepath.Join(root, "codex")
	// Native Codex needs a host sandbox unavailable in the Go suite. Capture
	// the broker's policy arguments and force child failure before installation;
	// the opt-in native test separately checks enforcement by Codex.
	if err := exefile.Write(launcher, `#!/bin/sh
for arg; do
  case "$arg" in
    git-stage-probe)
      printf '%s\n' "$@" > "$STAGE_CAPTURE/probe"
      printf 'confined\n'
      exit 0;;
    git-stage-child)
      printf '%s\n' "$@" > "$STAGE_CAPTURE/child"
      exit 7;;
  esac
done
exit 8
`); err != nil {
		t.Fatal(err)
	}
	ctx := env.With(t.Context(), env.New(worktree, append(hostpaths.TestBaked(filepath.Join(root, "config"), filepath.Join(root, "state")),
		"HOME="+root, "STAGE_CAPTURE="+root, gitStageCodexEnv+"="+launcher, gitStageDenialsEnv+"="+policy)...))
	var out, stderr bytes.Buffer
	if code := gitStage(ctx, worktree, []string{"README.md"}, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "the confined Git child failed") {
		t.Fatalf("broker did not reach the refusing child: exit %d, output %q: %s", code, out.String(), stderr.String())
	}
	for _, call := range []string{"probe", "child"} {
		args, err := os.ReadFile(filepath.Join(root, call))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range denials {
			if !bytes.Contains(args, []byte(strconv.Quote(path)+`="deny"`)) {
				t.Errorf("%s invocation lost configured denial %s", call, path)
			}
		}
	}
}
