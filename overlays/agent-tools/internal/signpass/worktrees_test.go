package signpass

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// TestWorktreesOf checks the worktree a pass of feat runs in, which
// publication-status prints as the pass's -C, and its refusal while a
// worktree git lists feat in has lost its directory: git keeps the branch
// checked out there, so the pass can enter it nowhere.
func TestWorktreesOf(t *testing.T) {
	t.Parallel()
	// entry is one block of `git worktree list --porcelain` holding feat.
	entry := func(dir string, extra ...string) string {
		return strings.Join(append([]string{"worktree " + dir, "HEAD 0000", "branch refs/heads/feat"}, extra...), "\n")
	}
	const prunable = "prunable gitdir file points to non-existent location"
	for _, c := range []struct {
		name string
		// blocks builds the listing's blocks from a live directory, a
		// missing path and the main checkout, and names the worktree the
		// pass runs feat in, or "" for a refusal naming the missing path.
		blocks func(t *testing.T, live, missing, main string) ([]string, string)
	}{
		{"a live worktree: that one",
			func(_ *testing.T, live, _, _ string) ([]string, string) {
				return []string{entry(live)}, live
			}},
		{"no worktree: the main checkout",
			func(_ *testing.T, _, _, main string) ([]string, string) {
				return nil, main
			}},
		{"two live worktrees: the one git lists last",
			func(t *testing.T, live, _, _ string) ([]string, string) {
				return []string{entry(t.TempDir()), entry(live)}, live
			}},
		{"a live worktree listed before a prunable one: refused",
			func(_ *testing.T, live, missing, _ string) ([]string, string) {
				return []string{entry(live), entry(missing, prunable)}, ""
			}},
		{"a live worktree listed after a prunable one: refused",
			func(_ *testing.T, live, missing, _ string) ([]string, string) {
				return []string{entry(missing, prunable), entry(live)}, ""
			}},
		// A locked worktree on an unmounted volume keeps its record, and git
		// does not call it prunable.
		{"only a locked worktree whose directory is gone: refused",
			func(_ *testing.T, _, missing, _ string) ([]string, string) {
				return []string{entry(missing, "locked")}, ""
			}},
		{"only a locked worktree with a file in its place: refused",
			func(t *testing.T, _, missing, _ string) ([]string, string) {
				if err := os.WriteFile(missing, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return []string{entry(missing, "locked")}, ""
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			main := t.TempDir()
			live, missing := t.TempDir(), filepath.Join(t.TempDir(), "gone")
			blocks, want := c.blocks(t, live, missing, main)
			list := fmt.Sprintf("worktree %s\nHEAD 0000\nbranch refs/heads/main\n", main)
			for _, b := range blocks {
				list += "\n" + b + "\n"
			}
			w, err := ListWorktrees(faked(t, says(list, "worktree", "list", "--porcelain")))
			if err != nil {
				t.Fatal(err)
			}
			got, err := w.Of("feat")
			if want == "" {
				var r refusal.Refusal
				if !errors.As(err, &r) || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "git worktree prune") {
					t.Errorf("want a refusal naming %s and git worktree prune: %q, %v", missing, got, err)
				}
				return
			}
			if err != nil || got != want {
				t.Errorf("feat runs in %q (%v), want %s", got, err, want)
			}
		})
	}
}

// The pass checks the worktrees of the branch it signs and of each branch
// stacked on its way before any touch, and refuses one held by a worktree
// whose directory is gone there, as publication-status does, rather than
// when detach reaches it, maybe after an earlier stack is signed. The
// script answers no `git status`, so a check that reads the live worktree
// first fails the test.
func TestCheckWorktrees(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, branch string
		stacked      []string
	}{
		{"the signed branch", "low", nil},
		{"a stacked branch", "top", []string{"low"}},
	} {
		t.Run(c.name+" in a live worktree and a deleted one: refused", func(t *testing.T) {
			t.Parallel()
			live, missing := t.TempDir(), filepath.Join(t.TempDir(), "gone")
			list := fmt.Sprintf("worktree %s\nHEAD 0000\nbranch refs/heads/main\n\n"+
				"worktree %s\nHEAD 0000\nbranch refs/heads/low\n\n"+
				"worktree %s\nHEAD 0000\nbranch refs/heads/low\nprunable gitdir file points to non-existent location\n",
				t.TempDir(), live, missing)
			ctx := faked(t, says(list, "worktree", "list", "--porcelain"))
			w, err := ListWorktrees(ctx)
			if err != nil {
				t.Fatal(err)
			}
			s := step{Branch: c.branch}
			err = s.checkWorktrees(ctx, c.stacked, w.held)
			var r refusal.Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "git worktree prune") {
				t.Errorf("want a refusal naming %s and git worktree prune: %v", missing, err)
			}
		})
	}
}
