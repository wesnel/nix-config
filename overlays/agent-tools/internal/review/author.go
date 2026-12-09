package review

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/routes"
)

// authorReviewer is the general reviewer of s, resolved as r: the family
// other than that of the change's author, as reviewerFor finds it from s's
// repository and the branches the change is on (changeBranches).
func authorReviewer(ctx context.Context, s *source, r *span, stderr io.Writer) string {
	return reviewerFor(ctx, s.slug(), changeBranches(ctx, s, r), stderr)
}

// reviewerFor is the family other than the harness of the newest of this
// host's plans, those of the config ctx's Env names, that names one of
// branches as its BRANCHES and repo, OWNER/NAME, among its REPOSITORIES
// where it names any; where none does, or it records no harness, the other
// family than the caller's (generalReviewer), and where the plans cannot be
// read, it says so on stderr. The commits cannot say who wrote them: all
// carry the operator's identity.
func reviewerFor(ctx context.Context, repo string, branches []string, stderr io.Writer) string {
	e := env.From(ctx)
	switch authorHarness(e, repo, branches, stderr) {
	case "codex":
		return "claude"
	case "claude":
		return "codex"
	}
	return generalReviewer(e)
}

// originRepo is origin's GitHub OWNER/NAME for the repository of ctx's
// Env, or "" where it has none.
func originRepo(ctx context.Context) string {
	s := &source{}
	if s.fromOrigin(ctx) != nil {
		return ""
	}
	return s.slug()
}

// changeBranches are the branches s, resolved as r, is on: a pull
// request's head branch, by the name GitHub gives (PR.HeadRef); a bare
// branch's own, without its remote for a remote-tracking one; for
// uncommitted work, the branch checked out in its worktree; and otherwise
// the local branches whose tip is r's, but the default branch
// (routes.DefaultRef), main and master, where every plan's work lands.
func changeBranches(ctx context.Context, s *source, r *span) []string {
	ctx = env.With(ctx, s.env)
	g := git.In(ctx)
	var out []string
	if s.pr != nil && s.pr.HeadRef != "" {
		out = append(out, s.pr.HeadRef)
	}
	if name, ok := strings.CutPrefix(s.branch, "refs/heads/"); ok {
		out = append(out, name)
	} else if name, ok := strings.CutPrefix(s.branch, "refs/remotes/"); ok {
		_, name, _ = strings.Cut(name, "/")
		out = append(out, name)
	}
	if s.uncommitted {
		return append(out, checkedOut(g)...)
	}
	landing := []string{"main", "master"}
	def := routes.DefaultRef(ctx, r.top)
	if target, err := g.Run("symbolic-ref", "--quiet", def); err == nil {
		def = target
	}
	if name, ok := strings.CutPrefix(def, "refs/remotes/origin/"); ok {
		landing = append(landing, name)
	}
	if refs, err := g.Run("for-each-ref", "--points-at", r.tip, "--format=%(refname:short)", "refs/heads"); err == nil {
		for _, b := range strings.Fields(refs) {
			if !slices.Contains(landing, b) {
				out = append(out, b)
			}
		}
	}
	return out
}

// checkedOut is the branch checked out in g's worktree, or none where HEAD
// is detached or there is no worktree.
func checkedOut(g git.Where) []string {
	if b, err := g.Run("symbolic-ref", "--quiet", "--short", "HEAD"); err == nil && b != "" {
		return []string{b}
	}
	return nil
}

// authorHarness is the harness of the newest plan file naming one of
// branches, and repo where its REPOSITORIES, or else its parent plan's,
// name any: its HARNESS, else that of its first SESSIONS entry
// (HARNESS:ID), else for a part its plan's, or "" where no plan says. Where
// the plans cannot be read, it says so on stderr and returns "".
func authorHarness(e env.Env, repo string, branches []string, stderr io.Writer) string {
	if len(branches) == 0 {
		return ""
	}
	c, err := plans.Load(e)
	if err != nil {
		fmt.Fprintf(stderr, "agent-review: the plans naming the change's author could not be read, so the reviewer "+
			"is the other family than this harness's: %v\n", err)
		return ""
	}
	for _, b := range branches {
		found, err := c.Find(plans.FindOptions{Branch: b})
		if err != nil {
			fmt.Fprintf(stderr, "agent-review: the plans naming branch %s could not be read: %v\n", b, err)
			continue
		}
		for _, f := range found {
			if !namesRepo(repo, f.Drawer, f.PlanDrawer) {
				continue
			}
			if h := cmp.Or(harnessOf(f.Drawer), harnessOf(f.PlanDrawer)); h != "" {
				return h
			}
		}
	}
	return ""
}

// namesRepo is whether the first of drawers that names any REPOSITORIES
// names repo among them, or true where none names any.
func namesRepo(repo string, drawers ...plans.Drawer) bool {
	for _, d := range drawers {
		if len(d.Repositories) > 0 {
			return slices.Contains(d.Repositories, repo)
		}
	}
	return true
}

func harnessOf(d plans.Drawer) string {
	if d.Harness != "" {
		return d.Harness
	}
	if len(d.Sessions) > 0 {
		if h, _, ok := strings.Cut(d.Sessions[0], ":"); ok {
			return h
		}
	}
	return ""
}
