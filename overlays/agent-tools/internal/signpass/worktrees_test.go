package signpass

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// TestHeld checks the worktree Plan runs each branch in, which
// publication-status prints as the pass's -C, when git lists the branch in
// more than one worktree.
func TestHeld(t *testing.T) {
	t.Parallel()
	// entry is one block of `git worktree list --porcelain` holding feat.
	entry := func(dir string, extra ...string) string {
		return strings.Join(append([]string{"worktree " + dir, "HEAD 0000", "branch refs/heads/feat"}, extra...), "\n")
	}
	for _, c := range []struct {
		name string
		// blocks builds the listing's blocks from a live directory and a
		// missing one, and names which the pass should run feat in.
		blocks func(live, missing string) ([]string, string)
	}{
		{"a live worktree listed before a prunable one: the live one",
			func(live, missing string) ([]string, string) {
				return []string{entry(live), entry(missing, "prunable gitdir file points to non-existent location")}, live
			}},
		{"a live worktree listed after a prunable one: the live one",
			func(live, missing string) ([]string, string) {
				return []string{entry(missing, "prunable gitdir file points to non-existent location"), entry(live)}, live
			}},
		// A locked worktree on an unmounted volume keeps its record, and git
		// does not call it prunable.
		{"a live worktree listed before a locked one whose directory is gone: the live one",
			func(live, missing string) ([]string, string) {
				return []string{entry(live), entry(missing, "locked")}, live
			}},
		{"two live worktrees: the one git lists last",
			func(live, _ string) ([]string, string) {
				other := t.TempDir()
				return []string{entry(other), entry(live)}, live
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			main := t.TempDir()
			live, missing := t.TempDir(), filepath.Join(t.TempDir(), "gone")
			blocks, want := c.blocks(live, missing)
			list := fmt.Sprintf("worktree %s\nHEAD 0000\nbranch refs/heads/main\n\n%s\n", main, strings.Join(blocks, "\n\n"))
			if got := held(parseCheckouts(t.Context(), list))["feat"].path; got != want {
				t.Errorf("feat runs in %s, want %s", got, want)
			}
		})
	}
}
