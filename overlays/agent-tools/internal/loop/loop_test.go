package loop

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestIdentity(t *testing.T) {
	t.Parallel()
	t.Run("negative offset", func(t *testing.T) {
		got, err := identity("Wesley Nelson <wgn@wgn.dev> 1790750341 -0700")
		if err != nil {
			t.Fatal(err)
		}
		// The date `git log --date=iso-strict` prints for this commit.
		if got["name"] != "Wesley Nelson" || got["email"] != "wgn@wgn.dev" || got["date"] != "2026-09-29T23:39:01-07:00" {
			t.Errorf("identity: %v", got)
		}
	})

	t.Run("positive offset", func(t *testing.T) {
		if got, _ := identity("A <a@b> 0 +0530"); got["date"] != "1970-01-01T05:30:00+05:30" {
			t.Errorf("positive offset: %v", got)
		}
	})
}

func TestVerdict(t *testing.T) {
	t.Parallel()
	verdicts := map[string]string{"approval": "Approval recommended", "changes": "Changes recommended", "error": "encountered an error"}

	t.Run("heading wins over prose", func(t *testing.T) {
		body := "<!-- ccr-overview-v2 -->\n## Copilot review overview\n### 🟡 Changes recommended\nApproval recommended once fixed."
		if v := verdictOf(verdicts, body); v != "changes" {
			t.Errorf("heading should win over prose: %s", v)
		}
	})

	t.Run("body fallback", func(t *testing.T) {
		if v := verdictOf(verdicts, "Copilot encountered an error and was unable to review"); v != "error" {
			t.Errorf("body fallback: %s", v)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		if v := verdictOf(verdicts, "nothing"); v != "unknown" {
			t.Errorf("unknown: %s", v)
		}
	})
}

func TestStackOrder(t *testing.T) {
	t.Parallel()
	prs := map[string]*PR{"a": {BaseRefName: "main"}, "b": {BaseRefName: "a"}, "c": {BaseRefName: "b"}, "x": {BaseRefName: "main"}}
	if got := strings.Join(stackOrder(prs, "b"), ","); got != "a,b,c" {
		t.Errorf("stack order: %s", got)
	}
}

func TestCheckFixups(t *testing.T) {
	t.Parallel()
	c := func(message string) Commit { return Commit{Message: message, Author: "T <t@e>"} }
	a, b := c("A first"), c("B second")
	// The messages are checked in a directory outside any repository.
	elsewhere, dir := newCheckout(t, "main"), t.TempDir()
	elsewhere.outside(dir)
	ctx := elsewhere.fake(env.With(t.Context(), env.Process().In(dir)))

	t.Run("fixups and nested fixups", func(t *testing.T) {
		fix := c("fixup! A first\n\nReview-Thread: x")
		nested := c("fixup! fixup! B second")
		if err := checkFixups(ctx, "br", []Commit{a, b}, []Commit{a, b, fix, nested}); err != nil {
			t.Errorf("fixups refused: %v", err)
		}
	})

	t.Run("plain commit", func(t *testing.T) {
		if err := checkFixups(ctx, "br", []Commit{a, b}, []Commit{a, b, c("stray")}); err == nil {
			t.Error("a plain commit was accepted")
		}
	})

	t.Run("fixup of another branch's commit", func(t *testing.T) {
		if err := checkFixups(ctx, "br", []Commit{a}, []Commit{a, c("fixup! elsewhere")}); err == nil {
			t.Error("a fixup of another branch's commit was accepted")
		}
	})

	t.Run("rewritten original", func(t *testing.T) {
		if err := checkFixups(ctx, "br", []Commit{a, b}, []Commit{c("A reworded"), b}); err == nil {
			t.Error("a rewritten original was accepted")
		}
	})

	t.Run("fixup of an amend", func(t *testing.T) {
		if err := checkFixups(ctx, "br", []Commit{a, b}, []Commit{a, b, c("fixup! amend! A first\n\nignored")}); err != nil {
			t.Errorf("a fixup! of an amend! refused: %v", err)
		}
	})

	for name, rewrite := range map[string]string{
		"amend":          "amend! A first\n\nA renamed",
		"squash":         "squash! B second\n\nmore",
		"amend of fixup": "amend! fixup! A first\n\nA renamed",
	} {
		t.Run("rewrite/"+name, func(t *testing.T) {
			if err := checkFixups(ctx, "br", []Commit{a, b}, []Commit{a, b, c(rewrite)}); err == nil || !strings.Contains(err.Error(), "--fixup=<commit>") {
				t.Errorf("%q: %v", rewrite, err)
			}
		})
	}

	for message, problem := range map[string]string{
		"fixup! A first\n\nReview-Thread: x\nSigned-off-by: T <t@e>": "Signed-off-by",
		"fixup! A first\n\nCo-Authored-By: C <c@e>":                  "Co-Authored-By",
		"fixup! A first\n\nAs in thread tZ1Cm.\n\nReview-Thread: x":  "tZ1Cm",
	} {
		t.Run("trailer/"+problem, func(t *testing.T) {
			err := checkFixups(ctx, "br", []Commit{a, b}, []Commit{a, b, c(message)})
			if _, ok := err.(Refusal); !ok || !strings.Contains(err.Error(), problem) || !strings.Contains(err.Error(), `"fixup! A first"`) ||
				!refusal.SaysInstead(err.Error()) {
				t.Errorf("%q: %v", message, err)
			}
		})
	}
}

func TestCommitBody(t *testing.T) {
	t.Parallel()
	t.Run("signed commit", func(t *testing.T) {
		raw := "tree abc\nparent p1\nauthor A <a@b> 1700000000 +0000\ncommitter C <c@d> 1700000001 -0100\n" +
			"gpgsig -----BEGIN PGP SIGNATURE-----\n \n line\n -----END PGP SIGNATURE-----\n\nSubject\n\nBody\n"
		body, err := commitBody("sha", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if body["message"] != "Subject\n\nBody\n" || body["tree"] != "abc" {
			t.Errorf("body: %v", body)
		}
		if body["signature"] != "-----BEGIN PGP SIGNATURE-----\n\nline\n-----END PGP SIGNATURE-----" {
			t.Errorf("signature: %q", body["signature"])
		}
	})

	t.Run("unreproducible header", func(t *testing.T) {
		if _, err := commitBody("sha", []byte("tree a\nmergetag x\n\nm")); err == nil {
			t.Error("an unreproducible header was accepted")
		}
	})
}

func TestCheckOpen(t *testing.T) {
	t.Parallel()
	repo := &Repo{Slug: "o/r", Default: "trunk", Viewer: "me"}
	pr := func(number int, head, author string) *PR {
		p := &PR{Number: number, HeadRefName: head}
		p.Author.Login = author
		return p
	}
	// view is what GitHub shows of o/r; each case builds its own.
	view := func() *remoteView {
		return &remoteView{
			Heads: map[string]string{"trunk": "t0", "parent": "p0", "theirs": "x0", "pushed": "q0"},
			PRs:   map[string]*PR{"parent": pr(1, "parent", "me"), "theirs": pr(2, "theirs", "other"), "taken": pr(3, "taken", "me"), "gone": pr(4, "gone", "me")},
		}
	}
	refused := map[string][2]string{
		"default head":       {"trunk", "trunk"},
		"main head":          {"main", "trunk"},
		"own base":           {"new", "new"},
		"head with a PR":     {"taken", "trunk"},
		"head at other tip":  {"pushed", "trunk"},
		"base without a PR":  {"new", "pushed"},
		"someone else's PR":  {"new", "theirs"},
		"base not on GitHub": {"new", "gone"},
	}
	for name, c := range refused {
		t.Run("refused/"+name, func(t *testing.T) {
			// l0 is each head's local tip.
			_, err := checkOpen(repo, view(), c[0], c[1], "l0")
			if _, ok := err.(Refusal); !ok {
				t.Errorf("%s: %v", name, err)
			}
		})
	}

	t.Run("on the default branch", func(t *testing.T) {
		if oid, err := checkOpen(repo, view(), "new", "trunk", "l0"); err != nil || oid != "t0" {
			t.Errorf("on the default branch: %s, %v", oid, err)
		}
	})

	t.Run("head on GitHub at the local tip", func(t *testing.T) {
		if oid, err := checkOpen(repo, view(), "pushed", "trunk", "q0"); err != nil || oid != "t0" {
			t.Errorf("head on GitHub at the local tip: %s, %v", oid, err)
		}
	})

	t.Run("stacked", func(t *testing.T) {
		if oid, err := checkOpen(repo, view(), "new", "parent", "l0"); err != nil || oid != "p0" {
			t.Errorf("stacked: %s, %v", oid, err)
		}
	})
}

// localStack is a checkout of o/r, with origin's trunk fetched, and these
// branches: parent on trunk and child on parent, each adding a file; aside,
// on trunk but not on parent; empty, with no commits of its own; period,
// whose commit's subject ends with one; reworded, a commit like
// period's with an amend! that rewords it; attributed, whose fixup! credits a co-author; and grandchild, on child.
// The commit IDs and git's answers about them are a real git's, from
// commits by T <t@e> at 2026-01-01T00:00:00Z; pushed adds what GitHub has.
type localStack struct {
	*checkout
	trunk, parent, child, grandchild string
	// ctx aims the package's git at the checkout.
	ctx context.Context
}

const (
	localTrunk      = "8445fe50fd7305b8952e82bb51f17134c0ea10e1"
	localParent     = "e351c81bff82d7a220ae87e735fa4c09e052849c"
	localChild      = "637ed7d39522af8569d01dfc0a73b52987143edf"
	localGrandchild = "1991a5fec0d74264248776b797c37ad3d9d201d2"
)

func newLocalStack(t *testing.T) *localStack {
	t.Helper()
	c := newCheckout(t, "attributed")
	c.remote("origin", "https://github.com/o/r.git")
	c.remote("another", "git@github.com:o/r.git")
	c.remote("fork", "https://github.com/f/r.git")
	for branch, id := range map[string]string{
		"trunk": localTrunk, "parent": localParent, "child": localChild,
		"aside": "c0067914a4999dcf818dd9198ad723a0829d4e7a", "empty": localTrunk,
		"period": "1069bcca54bbf1939892456d68e1ea048179d2a0", "reworded": "33796ad17be27ad5d44a0ae5e899d65d1b88d04a",
		"attributed": "c085b793dc6db7f258b4b968e03463837ec59594", "grandchild": localGrandchild,
	} {
		c.ref("refs/heads/"+branch, id)
	}
	c.ref("refs/remotes/origin/trunk", localTrunk)
	known := []string{"--remotes=origin/*", "--remotes=another/*"}
	since := func(tip string, not ...string) []string {
		return slices.Concat([]string{tip, "--not"}, not, known)
	}
	count := func(n string, args ...string) gittest.Reply {
		return gittest.Reply{Args: append([]string{"rev-list", "--count"}, args...), Stdout: n + "\n"}
	}
	messages := func(out string, args ...string) gittest.Reply {
		return gittest.Reply{Args: append([]string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01"}, args...), Stdout: out}
	}
	ancestor := func(code int, ancestor, of string) gittest.Reply {
		return gittest.Reply{Args: []string{"merge-base", "--is-ancestor", ancestor, of}, Code: code}
	}
	c.reply(
		ancestor(0, localParent, localChild),
		ancestor(1, localParent, "c0067914a4999dcf818dd9198ad723a0829d4e7a"),
		ancestor(0, localParent, localGrandchild),
		ancestor(0, "refs/remotes/origin/parent", localChild),
		ancestor(0, "refs/remotes/origin/parent", localGrandchild),
		ancestor(0, "refs/remotes/origin/child", localGrandchild),
		ancestor(1, "refs/remotes/origin/aside", localChild),
		count("1", "refs/remotes/origin/parent", "--not", localTrunk),
		count("0", "refs/remotes/origin/parent", "--not", localParent),
		count("2", "refs/remotes/origin/child", "--not", localTrunk),
		count("1", "refs/remotes/origin/child", "--not", localParent),
		count("0", since(localTrunk, localTrunk)...),
		count("1", since("1069bcca54bbf1939892456d68e1ea048179d2a0", localTrunk)...),
		count("2", since("33796ad17be27ad5d44a0ae5e899d65d1b88d04a", localTrunk)...),
		count("2", since("c085b793dc6db7f258b4b968e03463837ec59594", localTrunk)...),
		count("1", since(localChild, localParent)...),
		count("2", since(localChild, localTrunk)...),
		count("2", since(localChild)...),
		messages("Add x.\n\x00T <t@e>\x01\n", since("1069bcca54bbf1939892456d68e1ea048179d2a0", localTrunk)...),
		messages("Add x.\n\x00T <t@e>\x01\namend! Add x.\n\nAdd x\n\x00T <t@e>\x01\n", since("33796ad17be27ad5d44a0ae5e899d65d1b88d04a", localTrunk)...),
		messages("Add y\n\x00T <t@e>\x01\nfixup! Add y\n\nCo-Authored-By: C <c@e>\n\x00T <t@e>\x01\n", since("c085b793dc6db7f258b4b968e03463837ec59594", localTrunk)...),
		messages("child\n\x00T <t@e>\x01\n", since(localChild, localParent)...),
		messages("parent\n\x00T <t@e>\x01\nchild\n\x00T <t@e>\x01\n", since(localChild, localTrunk)...),
		messages("parent\n\x00T <t@e>\x01\nchild\n\x00T <t@e>\x01\n", since(localChild)...),
		gittest.Reply{Args: append([]string{"rev-list", "--objects"}, since(localChild, localParent)...),
			Stdout: localChild + "\n688722955a0da388b87b7b42b1f3c026a12c28a5 \nf2ad6c76f0115a6ba5b00456a849810e7ec0af20 c\n"},
		gittest.Reply{Args: []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"},
			Stdout: localChild + " commit\n688722955a0da388b87b7b42b1f3c026a12c28a5 tree\nf2ad6c76f0115a6ba5b00456a849810e7ec0af20 blob\n"},
		gittest.Reply{Args: append([]string{"rev-list", "--topo-order", "--reverse"}, since(localChild, localParent)...), Stdout: localChild + "\n"},
	)
	return &localStack{checkout: c, trunk: localTrunk, parent: localParent, child: localChild, grandchild: localGrandchild, ctx: inRepo(t, c)}
}

// pushed publishes branches, which leaves refs/remotes/origin/<branch> in
// the checkout as a fetch would.
func (s *localStack) pushed(branches ...string) {
	for _, branch := range branches {
		s.ref("refs/remotes/origin/"+branch, s.resolve(branch))
	}
}

func TestCheckLocal(t *testing.T) {
	t.Parallel()
	repo := &Repo{Slug: "o/r", Default: "trunk"}
	unfetched := strings.Repeat("1", 40)

	t.Run("stacked", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		local, known, err := checkLocal(s.ctx, repo, "child", "parent", s.parent, s.child, false)
		if err != nil || local != s.child {
			t.Fatalf("stacked: %s, %v", local, err)
		}
		if got := strings.Join(known, " "); got != s.parent+" --remotes=origin/* --remotes=another/*" {
			t.Errorf("known: %s", got)
		}
		objects, err := missingObjects(s.ctx, []string{local}, known)
		if err != nil {
			t.Fatal(err)
		}
		if got := objects.counts(); got["commit"] != 1 || got["tree"] != 1 || got["blob"] != 1 || len(objects.commits) != 1 {
			t.Errorf("objects over the parent: %v", got)
		}
	})

	// The default branch may have moved on GitHub past what was fetched;
	// what was fetched is still left out of the upload.
	t.Run("default base not fetched", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		if _, known, err := checkLocal(s.ctx, repo, "child", "trunk", unfetched, s.child, false); err != nil || strings.Join(known, " ") != "--remotes=origin/* --remotes=another/*" {
			t.Errorf("default base not fetched: %v, %v", known, err)
		}
	})

	// Each case names its branch, its base, and the base's commit, which is
	// trunk's unless it says otherwise.
	refused := map[string][3]string{
		"no new commits":     {"empty", "trunk", ""},
		"parent not fetched": {"child", "parent", unfetched},
		"not on its parent":  {"aside", "parent", "parent"},
		"Add x.":             {"period", "trunk", ""},
		"Co-Authored-By":     {"attributed", "trunk", ""},
	}
	for name, c := range refused {
		t.Run("refused/"+name, func(t *testing.T) {
			t.Parallel()
			s := newLocalStack(t)
			oid := c[2]
			switch oid {
			case "":
				oid = s.trunk
			case "parent":
				oid = s.parent
			}
			_, _, err := checkLocal(s.ctx, repo, c[0], c[1], oid, s.resolve(c[0]), false)
			if _, ok := err.(Refusal); !ok || !refusal.SaysInstead(err.Error()) {
				t.Errorf("%s: %v", name, err)
			}
			if (name == "Add x." || name == "Co-Authored-By") && !strings.Contains(fmt.Sprint(err), name) {
				t.Errorf("%s: %v does not name it", name, err)
			}
		})
	}

	// The signing pass keeps the amend! as a commit of its own and signs
	// the message it rewords as it stands, so opening refuses that message.
	t.Run("message an amend! rewords", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		_, _, err := checkLocal(s.ctx, repo, "reworded", "trunk", s.trunk, s.resolve("reworded"), false)
		if _, ok := err.(Refusal); !ok || !strings.Contains(err.Error(), `"Add x."`) {
			t.Errorf("a message an amend! rewords: %v; want a refusal naming \"Add x.\"", err)
		}
	})

	t.Run("upstream", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.set("branch.child.remote", "origin")
		s.set("branch.child.merge", "refs/heads/trunk")
		if err := setUpstream(s.ctx, repo, "child"); err != nil {
			t.Fatal(err)
		}
		if got := s.get("branch.child.remote") + " " + s.get("branch.child.merge"); got != "origin refs/heads/child" {
			t.Errorf("upstream: %s", got)
		}
	})
}

// lintNew's refusal says how to mend the message: an amend! that rewords a
// kept commit, folded in, or, where the message is an amend!'s or
// squash!'s own, whose body folding would carry into its target, the fold
// made again without the offending text, in a rebase that folds nothing
// even where rebase.autoSquash is set.
func TestLintNew(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, message, advice, not string }{
		{name: "a kept commit", message: "Add x.\n", advice: "commit an amend! that rewords it"},
		{name: "a fixup!", message: "fixup! Add x\n\nCo-Authored-By: C <c@e>\n", advice: "fold the folds in"},
		{name: "an amend!", message: "amend! Add x\n\nAdd x\n\nCo-Authored-By: C <c@e>\n",
			advice: "make the amend! again without that text, rewording it in `git -c commit.gpgsign=false rebase -i --no-autosquash --keep-base BASE`",
			not:    "fold the folds in"},
		{name: "a squash!", message: "squash! Add x\n\nMore.\n\nCo-Authored-By: C <c@e>\n",
			advice: "make the squash! again without that text, rewording it in `git -c commit.gpgsign=false rebase -i --no-autosquash --keep-base BASE`",
			not:    "fold the folds in"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			co := newCheckout(t, "br")
			co.reply(gittest.Reply{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", "br", "--not", "trunk"},
				Stdout: c.message + "\x00T <t@e>\x01\n"})
			err := lintNew(inRepo(t, co), "br", "br", []string{"trunk"})
			if _, ok := err.(Refusal); !ok || !strings.Contains(err.Error(), c.advice) ||
				(c.not != "" && strings.Contains(err.Error(), c.not)) {
				t.Errorf("lintNew: %v; want a refusal saying %q", err, c.advice)
			}
		})
	}
}

// TestCheckLocalParent covers a branch that contains a branch GitHub has
// but its base lacks: its pull request would carry the parent's commits.
func TestCheckLocalParent(t *testing.T) {
	t.Parallel()
	repo := &Repo{Slug: "o/r", Default: "trunk"}

	t.Run("default base refused, naming the parent", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.pushed("parent")
		_, _, err := checkLocal(s.ctx, repo, "child", "trunk", s.trunk, s.child, false)
		if _, ok := err.(Refusal); !ok || !refusal.SaysInstead(err.Error()) || !strings.Contains(fmt.Sprint(err), "--base parent") {
			t.Errorf("default base over a pushed parent: %v", err)
		}
	})

	t.Run("nearest parent when several", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.pushed("parent", "child")
		_, _, err := checkLocal(s.ctx, repo, "grandchild", "trunk", s.trunk, s.grandchild, false)
		if _, ok := err.(Refusal); !ok || !strings.Contains(fmt.Sprint(err), "--base child") {
			t.Errorf("nearest parent: %v", err)
		}
	})

	t.Run("explicit base that is the parent passes", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.pushed("parent")
		if _, _, err := checkLocal(s.ctx, repo, "child", "parent", s.parent, s.child, false); err != nil {
			t.Errorf("explicit parent base: %v", err)
		}
	})

	t.Run("explicit base above the nearest parent refused", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.pushed("parent", "child")
		_, _, err := checkLocal(s.ctx, repo, "grandchild", "parent", s.parent, s.grandchild, false)
		if _, ok := err.(Refusal); !ok || !strings.Contains(fmt.Sprint(err), "--base child") {
			t.Errorf("base below the nearest parent: %v", err)
		}
	})

	t.Run("parent already in the base passes", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.pushed("parent")
		if _, _, err := checkLocal(s.ctx, repo, "child", "trunk", s.parent, s.child, false); err != nil {
			t.Errorf("merged parent: %v", err)
		}
	})

	t.Run("unrelated remote branch passes", func(t *testing.T) {
		t.Parallel()
		s := newLocalStack(t)
		s.pushed("aside")
		if _, _, err := checkLocal(s.ctx, repo, "child", "trunk", s.trunk, s.child, false); err != nil {
			t.Errorf("unrelated remote branch: %v", err)
		}
	})
}

func TestSetup(t *testing.T) {
	t.Parallel()
	// setupRepo makes a clone, and returns a context that aims the package's
	// git at it and its agent settings file, which the test may write. Its
	// git directory is not named .git, which a sandbox may keep the test
	// from writing in.
	setupRepo := func(t *testing.T) (ctx context.Context, settings string) {
		t.Helper()
		c := newCheckout(t, "main")
		c.gitDir = filepath.Join(c.dir, "git")
		settings = filepath.Join(c.gitDir, "info", "agents.json")
		os.MkdirAll(filepath.Dir(settings), 0o755)
		return inRepo(t, c), settings
	}
	const configured = `{"setup": "echo generated > gen"}`

	t.Run("command without settings", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setupRepo(t)
		if s, err := SetupCommand(ctx); err != nil || s.Command != "" {
			t.Errorf("without settings: %+v, %v", s, err)
		}
	})

	t.Run("configured command", func(t *testing.T) {
		t.Parallel()
		ctx, settings := setupRepo(t)
		os.WriteFile(settings, []byte(configured), 0o644)
		s, err := SetupCommand(ctx)
		if err != nil || s.Command != "echo generated > gen" || s.Settings != settings {
			t.Fatalf("configured: %+v, %v", s, err)
		}
	})

	t.Run("runs in a worktree", func(t *testing.T) {
		t.Parallel()
		ctx, settings := setupRepo(t)
		os.WriteFile(settings, []byte(configured), 0o644)
		s, err := SetupCommand(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wt := t.TempDir()
		var log bytes.Buffer
		runs := RunSetup(withEnv(t.Context()), s.Command, []string{wt}, &log)
		if len(runs) != 1 || runs[0].Exit != 0 {
			t.Fatalf("setup did not run in the worktree: %+v\n%s", runs, log.String())
		}
		if _, err := os.Stat(filepath.Join(wt, "gen")); err != nil {
			t.Errorf("setup wrote nothing in the worktree: %v", err)
		}
		if !strings.Contains(log.String(), "setup in "+wt+": echo generated > gen\n") || !strings.Contains(log.String(), ": exit 0\n") {
			t.Errorf("the command or its status was not reported:\n%s", log.String())
		}
		if got, _ := os.ReadDir(wt); len(got) != 1 {
			t.Errorf("setup left more than its output in the worktree: %v", got)
		}
		if runs := RunSetup(withEnv(t.Context()), "exit 3", []string{wt}, &log); runs[0].Exit != 3 {
			t.Errorf("a failed setup: %+v", runs)
		}
	})
}

// The setup command runs with the variables of the context's Env, but
// those that would send its git to another repository.
func TestRunSetupEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := withEnv(t.Context(), "SETUP_SAYS=from the Env", "GIT_DIR="+filepath.Join(t.TempDir(), ".git"))
	var log bytes.Buffer
	runs := RunSetup(ctx, `printf '%s|%s' "$SETUP_SAYS" "${GIT_DIR-unset}" > said`, []string{dir}, &log)
	if len(runs) != 1 || runs[0].Exit != 0 {
		t.Fatalf("setup failed: %+v\n%s", runs, log.String())
	}
	if said, _ := os.ReadFile(filepath.Join(dir, "said")); string(said) != "from the Env|unset" {
		t.Errorf("the setup command saw %q, want the Env's SETUP_SAYS and no GIT_DIR", said)
	}
}
