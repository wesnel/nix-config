package loop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// fakeOpenPRs answers the GraphQL that finds the repository and the
// viewer's open PRs, for the viewer "me" in o/r: bases maps each PR's head
// branch to its base.
type fakeOpenPRs struct{ bases map[string]string }

func (f *fakeOpenPRs) graphQL(_ context.Context, query string, vars map[string]any, out any) error {
	var data any
	switch {
	case strings.Contains(query, "viewer { login }"):
		data = map[string]any{"viewer": map[string]any{"login": "me"},
			"repository": map[string]any{"id": "R", "nameWithOwner": "o/r", "defaultBranchRef": map[string]any{"name": "main"}}}
	case strings.Contains(query, "search(query"):
		nodes := []any{}
		n := 0
		for head, base := range f.bases {
			n++
			nodes = append(nodes, map[string]any{"number": n, "headRefName": head, "baseRefName": base,
				"author": map[string]any{"login": "me"}})
		}
		data = map[string]any{"search": map[string]any{"nodes": nodes}}
	default:
		return errors.New("unexpected query: " + query)
	}
	encoded, _ := json.Marshal(data)
	return json.Unmarshal(encoded, out)
}

// checkStack is a checkout of o/r, whose default branch is main, with
// lower and upper open PRs and upper checked out, and a context that aims
// the package's git at it.
func checkStack(t *testing.T) (context.Context, *checkout, *fakeOpenPRs) {
	t.Helper()
	c := newCheckout(t, "upper")
	c.remote("origin", "https://github.com/o/r.git")
	f := &fakeOpenPRs{bases: map[string]string{"lower": "main", "upper": "lower"}}
	return withOutside(inRepo(t, c), outside{graphQL: f.graphQL}), c, f
}

// TestSignCheck checks that agent-pr sign-check refuses a stack that is not
// linear, or when HEAD heads none of the viewer's PRs, before it looks at a
// commit, and a stack whose squash changes a branch's files.
func TestSignCheck(t *testing.T) {
	t.Parallel()
	t.Run("a stack that is not linear", func(t *testing.T) {
		t.Parallel()
		ctx, _, f := checkStack(t)
		f.bases["side"] = "lower"
		if _, err := SignCheck(ctx); err == nil || !strings.Contains(err.Error(), "linear") {
			t.Errorf("a stack that is not linear: %v", err)
		}
	})

	t.Run("HEAD heads no PR", func(t *testing.T) {
		t.Parallel()
		ctx, c, _ := checkStack(t)
		c.switchTo("main", "")
		if _, err := SignCheck(ctx); !refused(err) {
			t.Errorf("main: %v", err)
		}
	})

	t.Run("a fixup in the wrong branch", func(t *testing.T) {
		t.Parallel()
		ctx, c, _ := checkStack(t)
		wrongBranchFixup(c)
		if _, err := SignCheck(ctx); !refused(err) || !strings.Contains(err.Error(), "squashing changes lower's files") {
			t.Errorf("a fixup of lower's commit on upper: %v", err)
		}
	})
}

// wrongBranchFixup lays out in c, as git 2.56.0 reports them, main's base
// commit; lower's "L1 add a" and "L2 add b", with a fixup of L1; and upper's
// "U1 add c", with a fixup of U1 and a fixup of L1 that changes lower's
// file. Squashed, the stray fixup lands in lower, leaving lower's tree
// changed and upper's the same.
func wrongBranchFixup(c *checkout) {
	const (
		up        = "61f883c8c01bd1e5f23b7ccc0e87cbfa53b087e9"
		lower     = "fe3d1197c8ded35d7ea08de1eed57a5d90651563"
		upper     = "112349cddc35ee3a44a9a72f377eb7995975b8a4"
		lowerTree = "f30160ac8155a564d7f9e3be5e843e2388ed74fb"
		upperTree = "58140e847c8173da528acb93f7e76fb2788e36d9"
		// The squashed commits: L1, L2 with the stray fixup in it, U1.
		l1, l2, u1 = "90f7a0a4f5d9427d2d95cf36f9e273241aca8a8c", "f5c7b655ecaa5f03172480cc8c92865691467d1d", "08825302859fdbbfeea54a9521d984269da75da4"
	)
	c.ref("refs/heads/main", up)
	c.ref("refs/remotes/origin/main", up)
	c.ref("refs/heads/lower", lower)
	c.switchTo("upper", upper)
	log := func(rng, out string) gittest.Reply {
		return gittest.Reply{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", rng}, Stdout: out}
	}
	c.reply(
		gittest.Reply{Args: []string{"merge-base", "refs/heads/lower", "refs/remotes/origin/main"}, Stdout: up + "\n"},
		gittest.Reply{Args: []string{"rev-list", "--merges", up + "..refs/heads/upper"}},
		gittest.Reply{Args: []string{"rev-parse", "refs/heads/lower^{tree}"}, Stdout: lowerTree + "\n"},
		gittest.Reply{Args: []string{"rev-parse", "refs/heads/upper^{tree}"}, Stdout: upperTree + "\n"},
		log(up+"..refs/heads/lower", "L1 add a\n\x00T <t@e>\x01\nL2 add b\n\x00T <t@e>\x01\n"+
			"fixup! L1 add a\n\nReview-Thread: https://x/1\n\x00T <t@e>\x01\n"),
		log("refs/heads/lower..refs/heads/upper", "U1 add c\n\x00T <t@e>\x01\nfixup! U1 add c\n\x00T <t@e>\x01\n"+
			"fixup! L1 add a\n\x00T <t@e>\x01\n"),
		gittest.Reply{Args: []string{"worktree", "add", "--detach"},
			Stdout: "HEAD is now at 112349c fixup! L1 add a\n", Stderr: "Preparing worktree (detached HEAD 112349c)\n"},
		gittest.Reply{Args: []string{"rebase", "-i", "--autosquash", "--force-rebase", up},
			Stderr: "Rebasing (1/6)\rRebasing (2/6)\rRebasing (3/6)\rRebasing (4/6)\rRebasing (5/6)\rRebasing (6/6)\r" +
				"Successfully rebased and updated detached HEAD.\n"},
		gittest.Reply{Args: []string{"rev-list", "--reverse", up + "..HEAD"}, Stdout: l1 + "\n" + l2 + "\n" + u1 + "\n"},
		log(up+".."+l2, "L1 add a\n\x00T <t@e>\x01\nL2 add b\n\x00T <t@e>\x01\n"),
		gittest.Reply{Args: []string{"rev-parse", l2 + "^{tree}"}, Stdout: "4752f54e6b9db968fbaf2b54244a3f45186b814a\n"},
		log(l2+".."+u1, "U1 add c\n\x00T <t@e>\x01\n"),
		gittest.Reply{Args: []string{"rev-parse", u1 + "^{tree}"}, Stdout: upperTree + "\n"},
		gittest.Reply{Args: []string{"rebase", "--abort"}, Stderr: "fatal: no rebase in progress\n", Code: 128},
		gittest.Reply{Args: []string{"worktree", "remove", "--force"}},
	)
}
