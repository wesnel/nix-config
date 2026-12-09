package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/plans"
)

// planFor writes a plan in f's plans directory naming branch, with o's
// harness, sessions and repositories.
func planFor(t *testing.T, f *fixture, branch string, o plans.NewOptions) {
	t.Helper()
	o.Title, o.Slug, o.Branches = "Write "+branch, "write-"+branch, []string{"origin/main.." + branch}
	if _, err := f.plans.New(git.Fake(t.Context(), outsideRepository), o, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// reviewerOf is the general reviewer authorReviewer picks for given,
// resolved in f's Env and git.
func reviewerOf(t *testing.T, f *fixture, given string) string {
	t.Helper()
	ctx := f.ctx(t)
	s, err := parseSource(ctx, given)
	if err != nil {
		t.Fatal(err)
	}
	r, err := resolveSource(ctx, s, false, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	return authorReviewer(ctx, s, r, os.Stderr)
}

// authorLines are branchLines with the answers to what changeBranches
// asks: origin/main is no symbolic ref, and feature and main are the
// branches at their tips. main..feature and feature..main are answered
// too.
func authorLines() map[string]reply {
	return with(branchLines(), map[string]reply{
		"symbolic-ref --quiet refs/remotes/origin/main":                                   {code: 1},
		"for-each-ref --points-at " + featureID + " --format=%(refname:short) refs/heads": {out: "feature\n"},
		"for-each-ref --points-at " + movedID + " --format=%(refname:short) refs/heads":   {out: "main\n"},
		"rev-parse --verify --end-of-options main^{commit}":                               {out: movedID + "\n"},
		"rev-parse --verify --end-of-options feature^{commit}":                            {out: featureID + "\n"},
		"log --reverse --format=%H %s " + movedID + ".." + featureID:                      {out: featureID + " Add a feature\n"},
		"log --reverse --format=%H %s " + featureID + ".." + movedID:                      {out: movedID + " Move main on\n"},
	})
}

// The general reviewer is the family other than the change's author's, as
// the plan naming its branch in its repository records it, whichever
// harness runs the review; with no such plan, the other than the caller's.
func TestAuthorReviewer(t *testing.T) {
	t.Parallel()
	inCodex := func(f *fixture) { f.setenv("CODEX_THREAD_ID", "thread") }
	for _, c := range []struct {
		name string
		// plan is the plan's, written for branch, feature where it is "".
		plan        *plans.NewOptions
		branch      string
		caller      func(*fixture)
		given, want string
	}{
		{name: "codex author, claude caller", plan: &plans.NewOptions{Harness: "codex"}, given: "feature", want: "claude"},
		{name: "claude author, codex caller", plan: &plans.NewOptions{Harness: "claude"}, caller: inCodex,
			given: "feature", want: "codex"},
		{name: "sessions", plan: &plans.NewOptions{Sessions: []string{"codex:abc"}}, given: "feature", want: "claude"},
		{name: "harness over sessions", plan: &plans.NewOptions{Harness: "claude", Sessions: []string{"codex:abc"}},
			given: "feature", want: "codex"},
		{name: "range", plan: &plans.NewOptions{Harness: "codex"}, given: "main..feature", want: "claude"},
		{name: "this repository's plan", plan: &plans.NewOptions{Harness: "codex", Repos: []string{"o/r"}},
			given: "feature", want: "claude"},
		{name: "another repository's plan", plan: &plans.NewOptions{Harness: "codex", Repos: []string{"o/other"}},
			given: "feature", want: "codex"},
		// A range whose tip the default branch is at is not main's
		// author's change.
		{name: "default branch at the tip", plan: &plans.NewOptions{Harness: "codex"}, branch: "main",
			given: "feature..main", want: "codex"},
		{name: "no plan, claude caller", given: "feature", want: "codex"},
		{name: "no plan, codex caller", caller: inCodex, given: "feature", want: "claude"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := setUpFake(t, false)
			newWorld(t, f, authorLines())
			if c.plan != nil {
				branch := c.branch
				if branch == "" {
					branch = "feature"
				}
				planFor(t, f, branch, *c.plan)
			}
			if c.caller != nil {
				c.caller(f)
			}
			if got := reviewerOf(t, f, c.given); got != c.want {
				t.Errorf("reviewer of %s %q, want %q", c.given, got, c.want)
			}
		})
	}

	// A remote-tracking branch is its local name's, with no local branch.
	t.Run("remote-tracking branch", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, with(authorLines(), map[string]reply{
			"check-ref-format refs/heads/origin/feature":                                       {},
			"rev-parse --verify --quiet --end-of-options refs/heads/origin/feature^{commit}":   {code: 1},
			"check-ref-format refs/remotes/origin/feature":                                     {},
			"rev-parse --verify --quiet --end-of-options refs/remotes/origin/feature^{commit}": {out: featureID + "\n"},
			"merge-base refs/remotes/origin/main refs/remotes/origin/feature":                  {out: grownID + "\n"},
			"merge-base --is-ancestor refs/remotes/origin/feature " + grownID:                  {code: 1},
			"rev-parse --verify --end-of-options refs/remotes/origin/feature^{commit}":         {out: featureID + "\n"},
			"for-each-ref --points-at " + featureID + " --format=%(refname:short) refs/heads":  {},
		}))
		planFor(t, f, "feature", plans.NewOptions{Harness: "codex"})
		if got := reviewerOf(t, f, "origin/feature"); got != "claude" {
			t.Errorf("reviewer of origin/feature %q, want claude", got)
		}
	})

	// A part that records no harness is its plan's, as its sub-agent
	// runs in the plan's harness.
	t.Run("part", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, authorLines())
		parent, err := f.plans.New(git.Fake(t.Context(), outsideRepository), plans.NewOptions{Title: "Write features",
			Slug: "features", Harness: "codex"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := must(f.plans.Open(parent.Plan)).AddEntry(plans.EntryOptions{Section: "Distribution",
			Title: "Write the feature"}, time.Now()); err != nil {
			t.Fatal(err)
		}
		planFor(t, f, "feature", plans.NewOptions{Parent: parent.Plan, Part: "P1"})
		if got := reviewerOf(t, f, "feature"); got != "claude" {
			t.Errorf("reviewer of feature %q, want claude", got)
		}
	})

	// A pull request is its head branch's, by the name GitHub gives, which
	// no local branch need have.
	t.Run("pull request", func(t *testing.T) {
		t.Parallel()
		gh := newPRWorld(t)
		gh.pr["headRefName"] = "feature"
		pr, err := Fetch(gh.ctx(), "o/r", 7, "")
		if err != nil {
			t.Fatal(err)
		}
		f := setUpFake(t, false)
		w := newWorld(t, f, with(authorLines(), map[string]reply{
			"for-each-ref --points-at " + prHead + " --format=%(refname:short) refs/heads": {},
		}))
		planFor(t, f, "feature", plans.NewOptions{Harness: "codex"})
		s := &source{given: "o/r#7", owner: "o", repo: "r", number: 7, pr: pr, env: f.env}
		if got := authorReviewer(f.ctx(t), s, &span{top: w.top, tip: prHead}, os.Stderr); got != "claude" {
			t.Errorf("reviewer of o/r#7 %q, want claude", got)
		}
	})

	// A planning line under the Plan heading, before its drawer, leaves the
	// drawer read.
	t.Run("planning line", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, authorLines())
		planFor(t, f, "feature", plans.NewOptions{Harness: "codex"})
		found, err := f.plans.Find(plans.FindOptions{Branch: "feature"})
		if err != nil || len(found) != 1 {
			t.Fatalf("found %+v, %v", found, err)
		}
		data := string(must(os.ReadFile(found[0].File)))
		scheduled := strings.Replace(data, "* Plan\n", "* Plan\nSCHEDULED: <2026-12-10 Thu>\n", 1)
		if scheduled == data {
			t.Fatalf("no Plan heading in\n%s", data)
		}
		if err := os.WriteFile(found[0].File, []byte(scheduled), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := reviewerOf(t, f, "feature"); got != "claude" {
			t.Errorf("reviewer of feature %q, want claude", got)
		}
	})

	// Plans that cannot be read are reported, and the reviewer is the other
	// family than the caller's.
	t.Run("unreadable plans", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		config := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(config, []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.setenv("AGENT_TOOLS_CONFIG", config)
		var stderr strings.Builder
		if got := reviewerFor(env.With(t.Context(), f.env), "o/r", []string{"feature"}, &stderr); got != "codex" ||
			!strings.Contains(stderr.String(), config) {
			t.Errorf("reviewer %q, stderr %q; want codex, and the error reading %s", got, stderr.String(), config)
		}
	})

	// Uncommitted work is the branch's checked out where it is.
	t.Run("uncommitted", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		uncommitted(t, f, map[string]reply{"symbolic-ref --quiet --short HEAD": {out: "feature\n"}})
		planFor(t, f, "feature", plans.NewOptions{Harness: "codex"})
		if got := reviewerOf(t, f, "."); got != "claude" {
			t.Errorf("reviewer of uncommitted work on feature %q, want claude", got)
		}
	})

	// A review run without --reviewer is the author's other family's.
	// Both providers are held, so it stops before any runs, saying which
	// it could not run.
	t.Run("review", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, true)
		newWorld(t, f, authorLines())
		planFor(t, f, "feature", plans.NewOptions{Harness: "claude"})
		inCodex(f)
		hold(t, f, "claude", "codex")
		code, out, stderr := f.runDelegate(t, "--plan", f.plan, "feature")
		if code != 4 || len(out.NotRun) != 1 || out.NotRun[0]["reviewer"] != "codex" {
			t.Errorf("exit %d, not run %v; want codex alone\n%s", code, out.NotRun, stderr)
		}
		if strings.Contains(stderr, "the claude review could not run here") {
			t.Errorf("tried claude first\n%s", stderr)
		}
	})

	// A second opinion asked without --reviewer is the other family than
	// the checked-out branch's author's, in this repository. Both
	// providers are held, so it stops saying which reviewer it chose.
	t.Run("ask", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name, repo, want string
		}{
			{"this repository's plan", "o/r", "codex"},
			{"another repository's plan", "o/other", "claude"},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				f := askFiles(setUpFake(t, true))
				planFor(t, f, "main", plans.NewOptions{Harness: "claude", Repos: []string{c.repo}})
				inCodex(f)
				hold(t, f, "claude", "codex")
				code, _, stderr := f.askCodex(t, "--question", ".git/question.md", "code.txt")
				if want := "the " + c.want + " reviewer cannot answer here"; code != 4 || !strings.Contains(stderr, want) {
					t.Errorf("exit %d, want 4 and %q\n%s", code, want, stderr)
				}
			})
		}
	})
}
