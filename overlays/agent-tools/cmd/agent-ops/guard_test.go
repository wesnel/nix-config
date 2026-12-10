package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// TestGuard checks that agent-ops guard judges a call in the Env of run's
// context, and so asks a git.Fake there the git it runs.
func TestGuard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	config := filepath.Join(dir, "aliases")
	if err := os.WriteFile(config, []byte("[alias]\n\tp = status\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var ran [][]string
	vars := append(hostpaths.TestBaked(filepath.Join(dir, "config"), filepath.Join(dir, "state")), "HOME="+filepath.Join(dir, "home"))
	ctx := env.With(t.Context(), env.New(dir, vars...))
	ctx = git.Fake(ctx, func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, args)
		return nil, "", 0
	})
	// The guard reads the aliases of the configuration file a command
	// names with git config.
	command := "GIT_CONFIG_GLOBAL=" + config + " git p"
	event, err := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command},
		"cwd": dir, "session_id": "s"})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(ctx, "guard", []string{"--baseline"}, bytes.NewReader(event), &stdout, &stderr); code != 0 {
		t.Fatalf("guard: exit %d: %s", code, stderr.String())
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"config", "--file", config, "--null", "--list"}
	if !slices.ContainsFunc(ran, func(args []string) bool { return slices.Equal(args, want) }) {
		t.Errorf("the Fake on run's context answered %q, want the guard's git config --file %s; the guard said %s",
			ran, config, strings.TrimSpace(stdout.String()))
	}
}
