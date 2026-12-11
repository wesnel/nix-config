package routes

import (
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
)

// DefaultRef takes the first default branch the repository has, and
// MergeBase measures from it, or is "" where there is none.
func TestDefaultRef(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		refs       []string
	}{
		{"origin/HEAD first", "refs/remotes/origin/HEAD", []string{"refs/remotes/origin/main", "refs/remotes/origin/HEAD"}},
		{"origin/main before a local main", "refs/remotes/origin/main", []string{"refs/heads/main", "refs/remotes/origin/main"}},
		{"a local master", "refs/heads/master", []string{"refs/heads/master"}},
		{"none", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// As git answers rev-parse --verify -q: the commit, or nothing
			// and exit 1 for a ref the repository lacks.
			ctx := git.Fake(t.Context(), func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
				switch {
				case len(args) == 6 && args[2] == "rev-parse":
					for _, ref := range tc.refs {
						if args[5] == ref+"^{commit}" {
							return []byte("80fd4aadb1f1853c7cbc304e3f67031d6f83b187\n"), "", 0
						}
					}
					return nil, "", 1
				case len(args) == 5 && args[2] == "merge-base":
					return []byte("base of " + args[3] + "\n"), "", 0
				}
				t.Errorf("unexpected git %s", strings.Join(args, " "))
				return nil, "", 128
			})
			if got := DefaultRef(ctx, "/repo"); got != tc.want {
				t.Errorf("DefaultRef = %q, want %q", got, tc.want)
			}
			want := ""
			if tc.want != "" {
				want = "base of " + tc.want
			}
			if got := MergeBase(ctx, "/repo", "HEAD"); got != want {
				t.Errorf("MergeBase = %q, want %q", got, want)
			}
		})
	}
}
