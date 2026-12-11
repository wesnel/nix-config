package signpass

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// RangeStart calls a commit unsigned as git does, by the commit object
// alone: one with no signature header for the repository's object format
// is unsigned, and replace refs, grafts and a shallow file, which could
// show another object, are ignored. It starts at the oldest commit that is
// unsigned or that a fold targets.
func TestRangeStart(t *testing.T) {
	t.Parallel()
	const base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	// in is a context whose git answers readRange for base..tip holding
	// commits, and fails the test for a command that does not read objects
	// as they are: without replace refs, grafts or a shallow file.
	in := func(t *testing.T, format string, commits []commit) context.Context {
		t.Helper()
		script := gittest.Script(t, rangeReplies(format, base, "tip", commits...)...)
		return git.Fake(env.With(t.Context(), env.New(t.TempDir())), func(dir string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
			for _, v := range []string{"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/dev/null", "GIT_SHALLOW_FILE=/dev/null"} {
				if !slices.Contains(vars, v) {
					t.Errorf("git %q ran without %s", args, v)
				}
			}
			return script(dir, vars, stdin, args)
		})
	}
	signed := chain("sha1", base, "gpgsig", "Add a")
	for _, c := range []struct {
		name    string
		format  string
		commits []commit
		// start is the index of the commit whose parent RangeStart returns
		// keeping folds, or -1 for none, and squashStart the one it returns
		// with squash, which starts at the commit a fold names.
		start, squashStart int
		fixups             bool
	}{
		{"unsigned above signed", "sha1", append(signed, chain("sha1", signed[0].oid, "", "Add b")...), 1, 1, false},
		{"a signature header for another object format", "sha1", chain("sha1", base, "gpgsig-sha256", "Add a"), 0, 0, false},
		{"signed in a SHA-256 repository", "sha256", chain("sha256", base, "gpgsig-sha256", "Add a", "Add b"), -1, -1, false},
		{"a SHA-1 header in a SHA-256 repository", "sha256", chain("sha256", base, "gpgsig", "Add a"), 0, 0, false},
		{"a signature in the message only", "sha1", chain("sha1", base, "", "Add a\n\ngpgsig -----BEGIN SSH SIGNATURE-----"), 0, 0, false},
		{"a signed fixup of a signed commit", "sha1", chain("sha1", base, "gpgsig", "Add a", "Add b", "fixup! Add b"), -1, 1, true},
		{"a signed amend! of the oldest", "sha1", chain("sha1", base, "gpgsig", "Add a", "Add b", "amend! Add a\n\nAdd A"), -1, 0, true},
		{"an unsigned fixup above signed commits", "sha1", append(signed, chain("sha1", signed[0].oid, "", "fixup! Add a")...), 1, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, squash := range []bool{false, true} {
				start, fixups, err := RangeStart(in(t, c.format, c.commits), base, "tip", squash)
				at := c.start
				if squash {
					at = c.squashStart
				}
				want := ""
				if at >= 0 {
					want = c.commits[at].oid + "^"
				}
				if err != nil || start != want || fixups != c.fixups {
					t.Errorf("RangeStart squashing %v = %q, %v, %v; want %q, %v", squash, start, fixups, err, want, c.fixups)
				}
			}
		})
	}
	t.Run("a fold into a commit below the base", func(t *testing.T) {
		t.Parallel()
		_, _, err := RangeStart(in(t, "sha1", chain("sha1", base, "", "Add a", "fixup! Add z")), base, "tip", false)
		var r refusal.Refusal
		if !errors.As(err, &r) || !strings.Contains(err.Error(), `"fixup! Add z" folds into a commit that is not on this branch; retarget it`) {
			t.Errorf("RangeStart: %v; want the fold refused", err)
		}
	})
}
