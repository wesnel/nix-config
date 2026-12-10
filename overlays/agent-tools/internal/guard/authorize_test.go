package guard

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
)

// TestAuthorizeGitStage checks that the recheck of a git_stage call opens
// the worktree's repository in the Env of its context, and so asks a
// git.Fake there.
func TestAuthorizeGitStage(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	if err := os.Mkdir(filepath.Join(worktree, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var ran [][]string
	ctx := git.Fake(guardCtx(t), func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, args)
		return nil, "fatal: not a git repository", 128
	})
	err := AuthorizeGitStage(ctx, "session", "", worktree)
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(ran, func(args []string) bool { return slices.Contains(args, "rev-parse") }) {
		t.Errorf("the Fake on the recheck's context answered %q, want git rev-parse in %s; the recheck said %v", ran, worktree, err)
	}
}
