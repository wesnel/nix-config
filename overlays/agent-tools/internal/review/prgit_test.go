package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
)

func TestWorktree(t *testing.T) {
	t.Parallel()
	// A reviewer that runs the change's code or edits files can rewrite
	// its checkout's .git file. Removing the checkout must not then delete
	// whatever that file names: here another worktree's record in the
	// operator's clone.
	t.Run("tampered gitdir", func(t *testing.T) {
		t.Parallel()
		common := filepath.Join(t.TempDir(), "clone.git")
		other := filepath.Join(common, "worktrees", "operators-task")
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		mine := filepath.Join(common, "worktrees", "tree")
		// git is faked because the guard's banned-call check fails a test
		// that runs it; the answers are those git 2.56.0 gives for these
		// commands, with worktree remove refusing a checkout whose .git no
		// longer points back at its record.
		answer := func(dir string, _ []string, _ []byte, args []string) ([]byte, string, int) {
			for len(args) >= 2 && args[0] == "-c" {
				args = args[2:]
			}
			switch strings.Join(args, " ") {
			case "rev-parse --path-format=absolute --git-common-dir":
				return []byte(common + "\n"), "", 0
			case "rev-parse --absolute-git-dir":
				return []byte(mine + "\n"), "", 0
			}
			if len(args) >= 3 && args[0] == "worktree" && args[1] == "add" {
				wt := args[len(args)-2]
				if err := os.MkdirAll(mine, 0o755); err != nil {
					t.Error(err)
				}
				if err := os.MkdirAll(wt, 0o755); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+mine+"\n"), 0o644); err != nil {
					t.Error(err)
				}
				return nil, "", 0
			}
			if len(args) >= 2 && args[0] == "worktree" && args[1] == "remove" {
				return nil, "fatal: validation failed, cannot remove working tree: '.git' does not point back\n", 128
			}
			t.Errorf("git %q in %s: not answered", args, dir)
			return nil, "", 1
		}
		ctx := env.With(git.Fake(t.Context(), answer), env.New(t.TempDir(), "XDG_CACHE_HOME="+t.TempDir()))
		r := &span{top: t.TempDir(), tip: grownID}
		wt, remove, err := worktree(ctx, &source{}, r)
		if err != nil {
			t.Fatal(err)
		}
		// The reviewer points the checkout at the operator's other worktree.
		if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+other+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		remove()
		if _, err := os.Stat(other); err != nil {
			t.Errorf("another worktree's record was removed with the checkout: %v", err)
		}
		if _, err := os.Stat(mine); !os.IsNotExist(err) {
			t.Errorf("the checkout's own record %s is left behind: %v", mine, err)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("the checkout %s is left behind: %v", wt, err)
		}
	})
}
