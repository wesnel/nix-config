package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
)

// TestStageInChildEnv checks that the staging child runs git with none of
// the GIT_ variables of ctx's Env, which main takes from this process
// before the child drops this process's own. It does not call t.Parallel:
// the child drops this process's GIT_ variables too.
func TestStageInChildEnv(t *testing.T) {
	dir := t.TempDir()
	worktree := filepath.Join(dir, "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	inherited := []string{"GIT_TRACE=" + filepath.Join(dir, "trace"), "GIT_DIR=" + filepath.Join(dir, "decoy")}
	var mu sync.Mutex
	var envs [][]string
	ctx := git.Fake(env.With(t.Context(), env.New(dir, inherited...)), func(_ string, e []string, _ []byte, _ []string) ([]byte, string, int) {
		mu.Lock()
		defer mu.Unlock()
		envs = append(envs, e)
		return nil, "fatal: stopped by the test", 128
	})
	args := []string{worktree, filepath.Join(dir, "index"), filepath.Join(dir, "objects"), "code.txt"}
	_, err := stageInChild(ctx, args)
	mu.Lock()
	defer mu.Unlock()
	if len(envs) == 0 {
		t.Fatalf("the child ran no git; it said %v", err)
	}
	for _, e := range envs {
		for _, kv := range e {
			for _, want := range inherited {
				if name, _, _ := strings.Cut(want, "="); strings.HasPrefix(kv, name+"=") {
					t.Errorf("the child ran git with %s from ctx's Env", kv)
				}
			}
		}
	}
}
