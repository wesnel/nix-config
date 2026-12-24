package loop

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// nextStep is the one step Next gives for branch in f's checkout.
func nextStep(t *testing.T, f *fakeOpen, branch string) NextStep {
	t.Helper()
	steps, err := nextSteps(f.ctx(t), []string{branch}, f.approvals)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 {
		t.Fatalf("steps: %v", steps)
	}
	return steps[0]
}

// signPass is the start of the sign-pass Next hands over: it names the
// worktree, so the operator may run it from any directory.
func signPass(c *checkout) string {
	return "git sign-pass -C " + shellQuote(c.dir)
}

// renameBranch renames branch from to, as `git branch -m FROM TO` does.
func renameBranch(c *checkout, from, to string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refs["refs/heads/"+to] = c.refs["refs/heads/"+from]
	delete(c.refs, "refs/heads/"+from)
	for _, key := range []string{"remote", "merge"} {
		if value, ok := c.config["branch."+from+"."+key]; ok {
			c.config["branch."+to+"."+key] = value
			delete(c.config, "branch."+from+"."+key)
		}
	}
	if c.branch == from {
		c.branch = to
	}
}

// renameRemote renames remote from to, as `git remote rename FROM TO` does.
func renameRemote(c *checkout, from, to string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remotes[to] = c.remotes[from]
	delete(c.remotes, from)
	for _, ref := range slices.Collect(maps.Keys(c.refs)) {
		if rest, ok := strings.CutPrefix(ref, "refs/remotes/"+from+"/"); ok {
			c.refs["refs/remotes/"+to+"/"+rest] = c.refs[ref]
			delete(c.refs, ref)
		}
	}
	for key, value := range c.config {
		if strings.HasPrefix(key, "branch.") && strings.HasSuffix(key, ".remote") && value == from {
			c.config[key] = to
		}
	}
}

// unpublished puts c on a new branch at id, one commit past main, which
// the push guard lets go public, with what git's object check says of id.
func unpublished(c *checkout, branch, id string) {
	c.set("push-guard.allowPublic", "o/r")
	c.switchTo(branch, id)
	c.reply(gittest.Reply{Args: []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"}, Stdout: id + " commit\n"})
}

// TestNext gives each state of a branch its one next step, from pushedBranch's
// checkout: feat, one unsigned commit past main, which GitHub has at its tip.
func TestNext(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"fetch", "push", "upstream"} {
		t.Run("quoted operands/"+state, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			c := f.repo
			branch, remote := "feat'`true`", "origin'`true`"
			renameRemote(c, "origin", remote)
			renameBranch(c, "feat", branch)
			tip := featID
			if state == "push" {
				tip = signedFeatID
			}
			c.ref("refs/heads/"+branch, tip)
			f.heads[branch], f.prs[branch] = tip, 7
			c.ref("refs/remotes/"+remote+"/"+branch, tip)
			c.set("branch."+branch+".remote", remote)
			c.set("branch."+branch+".merge", "refs/heads/"+branch)
			switch state {
			case "fetch":
				f.heads[branch] = startID
			case "push":
				c.ref("refs/heads/"+branch, signedLocalID)
			case "upstream":
				c.set("branch."+branch+".merge", "refs/heads/main")
			}
			step := nextStep(t, f, branch)
			command := ""
			if state == "push" {
				push, ok := step.(ToPush)
				if !ok {
					t.Fatalf("push state: %#v", step)
				}
				command = push.Command
			} else {
				blocked, ok := step.(Blocked)
				if !ok {
					t.Fatalf("blocked state: %#v", step)
				}
				start, end := strings.Index(blocked.Why, "`git "), strings.LastIndex(blocked.Why, "`, then")
				if start < 0 || end <= start {
					t.Fatalf("no recovery command: %s", blocked.Why)
				}
				command = blocked.Why[start+1 : end]
			}
			out, err := exec.CommandContext(t.Context(), "sh", "-c", "printf '%s\\n' "+command).CombinedOutput()
			if err != nil {
				t.Fatalf("cannot parse recovery command: %v: %s", err, out)
			}
			words := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if words[len(words)-1] != branch {
				t.Errorf("branch changed: %q", words)
			}
			if state == "fetch" && (len(words) != 4 || words[2] != remote) {
				t.Errorf("remote changed: %q", words)
			}
			if state == "upstream" && (len(words) != 4 || words[2] != "--set-upstream-to="+remote+"/"+branch) {
				t.Errorf("upstream changed: %q", words)
			}
		})
	}
	t.Run("not on GitHub: open it, signed or not", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		unpublished(f.repo, "fresh", freshID)
		step, ok := nextStep(t, f, "fresh").(ToOpen)
		if !ok || step.Kind != "open" || !strings.HasPrefix(step.Command, "agent-pr open --title") || !strings.HasSuffix(step.Command, " fresh") {
			t.Errorf("fresh: %+v", step)
		}
		if f.scopeReads != 0 {
			t.Errorf("a branch changing no workflow read the token's scopes %d times", f.scopeReads)
		}
	})

	// GitHub refuses to create a branch whose new commits change a
	// workflow for a token without the workflow scope, so the operator's
	// sign-pass pushes it, setting its upstream.
	for _, c := range []struct {
		name   string
		scopes []string
		known  bool
		open   bool
		why    string
	}{
		{"a token without the workflow scope", []string{"repo", "read:org"}, true, false, "token lacks the workflow scope"},
		{"a token of unknown scopes", nil, false, false, "GitHub lists no scopes for agent-pr's GitHub token"},
		{"a token with the workflow scope", []string{"repo", "workflow"}, true, true, ""},
	} {
		t.Run("not on GitHub, changing a workflow, with "+c.name, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			unpublished(f.repo, "fresh", freshID)
			f.repo.reply(gittest.Reply{Args: workflowChanges(freshID), Stdout: freshID + "\n"})
			f.scopes, f.scopesKnown = c.scopes, c.known
			step := nextStep(t, f, "fresh")
			if f.scopeReads != 1 {
				t.Errorf("scope reads: %d", f.scopeReads)
			}
			if c.open {
				if open, ok := step.(ToOpen); !ok || !strings.HasSuffix(open.Command, " fresh") {
					t.Errorf("fresh: %#v", step)
				}
				return
			}
			sign, ok := step.(ToSign)
			if !ok || sign.Command != signPass(f.repo)+" --set-upstream --notify ID fresh" || !strings.Contains(sign.Why, ".github/workflows/") ||
				!strings.Contains(sign.Why, c.why) {
				t.Errorf("fresh: %#v", step)
			}
		})
	}

	// Where agent-pr cannot tell whether GitHub would create the branch, the
	// operator's push creates it, which GitHub allows whatever it changes;
	// the failure is that branch's reason, not an error dropping every
	// branch's step.
	for _, c := range []struct {
		name    string
		changes gittest.Reply
		err     error
		why     string
	}{
		{
			"reading the token's scopes fails",
			gittest.Reply{Args: workflowChanges(freshID), Stdout: freshID + "\n"},
			errors.New("GitHub answered 502"), "GitHub answered 502",
		},
		{
			"finding a workflow change fails",
			gittest.Reply{Args: workflowChanges(freshID), Stderr: "fatal: bad revision\n", Code: 128},
			nil, "bad revision",
		},
	} {
		t.Run("not on GitHub, when "+c.name+": sign it", func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			unpublished(f.repo, "fresh", freshID)
			f.repo.reply(c.changes)
			f.scopes, f.scopesKnown, f.scopesErr = []string{"repo", "workflow"}, true, c.err
			sign, ok := nextStep(t, f, "fresh").(ToSign)
			if !ok || sign.Command != signPass(f.repo)+" --set-upstream --notify ID fresh" || !strings.Contains(sign.Why, c.why) {
				t.Errorf("fresh: %#v", sign)
			}
		})
	}

	t.Run("signed, not on GitHub, changing a workflow, with a token without the workflow scope: push it", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		// feat, signed, as GitHub has never had it, named fresh.
		c := f.repo
		c.mu.Lock()
		delete(c.refs, "refs/remotes/origin/feat")
		delete(c.config, "branch.feat.remote")
		delete(c.config, "branch.feat.merge")
		c.mu.Unlock()
		delete(f.heads, "feat")
		renameBranch(c, "feat", "fresh")
		c.set("push-guard.allowPublic", "o/r")
		c.reply(gittest.Reply{Args: []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"}, Stdout: signedFeatID + " commit\n"})
		f.repo.reply(
			gittest.Reply{Args: []string{"rev-list", "--topo-order", "--reverse", signedFeatID, "--not", startID, "--remotes=origin/*"}, Stdout: signedFeatID + "\n"},
			gittest.Reply{Args: workflowChanges(signedFeatID), Stdout: signedFeatID + "\n"},
			gittest.Reply{Args: []string{"merge-base", "refs/heads/fresh", "refs/remotes/origin/main"}, Stdout: startID + "\n"},
			gittest.Reply{Args: []string{"rev-list", "--count", signedFeatID, "--not", startID, "--remotes=origin/*"}, Stdout: "1\n"},
			gittest.Reply{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", signedFeatID, "--not", startID, "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\n"},
			gittest.Reply{Args: []string{"rev-list", "--objects", signedFeatID, "--not", startID, "--remotes=origin/*"}, Stdout: signedFeatID + "\n"},
		)
		f.scopes, f.scopesKnown = []string{"repo"}, true
		step := nextStep(t, f, "fresh")
		push, ok := step.(ToPush)
		if !ok || push.Command != signPass(f.repo)+" --set-upstream --notify ID fresh" || !strings.Contains(push.Why, "workflow scope") {
			t.Errorf("fresh: %#v", step)
		}
	})

	t.Run("on GitHub with no pull request: open it", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		if step, ok := nextStep(t, f, "feat").(ToOpen); !ok || !strings.HasSuffix(step.Command, " feat") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("unsigned on GitHub with no pull request: signing authority blocks opening", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		operatorProfile(t, f)
		step, ok := nextStep(t, f, "feat").(Blocked)
		if !ok || !strings.Contains(step.Why, "no signature") {
			t.Errorf("unsigned published branch: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("a pull request with unsigned commits: the operator signs and pushes", func(t *testing.T) {
		f := pushedBranch(t)
		f.prs["feat"] = 7
		step, ok := nextStep(t, f, "feat").(ToSign)
		if !ok || step.Command != signPass(f.repo)+" --push --notify ID feat" || step.Notify != "agent-plan sign-id --branch feat" || step.PR != 7 {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
		if step.Bodiless != nil || strings.Contains(step.text(), "no body") {
			t.Errorf("a branch with no fixups warns: %#v\n%s", step, step.text())
		}
	})

	t.Run("a sign step names each fixup with no body", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		// Below feat, the tip: a commit, then its fixups and an amend!, as
		// git log and cat-file list them.
		const base, bare, trailers, explained, amend = "4444444444444444444444444444444444444444", "1111111111111111111111111111111111111111",
			"5555555555555555555555555555555555555555", "2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"
		f.repo.reply(
			gittest.Reply{Args: []string{"rev-list", "--count", startID + ".." + featID}, Stdout: "6\n"},
			gittest.Reply{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + featID},
				Stdout: base + "\x00Add base\n" + bare + "\x00fixup! Add base\n" + trailers + "\x00fixup! Add base\n" +
					explained + "\x00fixup! Add base\n" + amend + "\x00amend! Add base\n" + featID + "\x00Add feat\n"},
			gittest.Reply{Args: []string{"cat-file", "commit", base}, Stdout: rawCommit(startID, "T <t@e>", "", "Add base")},
			gittest.Reply{Args: []string{"cat-file", "commit", bare}, Stdout: rawCommit(base, "T <t@e>", "", "fixup! Add base")},
			gittest.Reply{Args: []string{"cat-file", "commit", trailers}, Stdout: rawCommit(bare, "T <t@e>", "", "fixup! Add base\n\nReview-Finding: 1.F1")},
			gittest.Reply{Args: []string{"cat-file", "commit", explained}, Stdout: rawCommit(trailers, "T <t@e>", "", "fixup! Add base\n\nSay why.\n\nReview-Finding: 1.F2")},
			gittest.Reply{Args: []string{"cat-file", "commit", amend}, Stdout: rawCommit(explained, "T <t@e>", "", "amend! Add base")},
			gittest.Reply{Args: []string{"cat-file", "commit", featID}, Stdout: rawCommit(amend, "T <t@e>", "", "Add feat")},
			gittest.Reply{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", base + "^.." + featID},
				Stdout: "Add base\n\x00T <t@e>\x01\nfixup! Add base\n\x00T <t@e>\x01\nfixup! Add base\n\nReview-Finding: 1.F1\n\x00T <t@e>\x01\n" +
					"fixup! Add base\n\nSay why.\n\nReview-Finding: 1.F2\n\x00T <t@e>\x01\namend! Add base\n\x00T <t@e>\x01\nAdd feat\n\x00T <t@e>\x01\n"},
		)
		step, ok := nextStep(t, f, "feat").(ToSign)
		if !ok || !slices.Equal(step.Bodiless, []string{"fixup! Add base", "fixup! Add base"}) {
			t.Fatalf("feat: %#v", nextStep(t, f, "feat"))
		}
		if text := step.text(); !strings.Contains(text, "2 fixups with no body: fixup! Add base; fixup! Add base") || !strings.Contains(text, "signing-pass") || !strings.Contains(text, "outside a review loop regroup") {
			t.Errorf("text: %s", text)
		}
		if out, err := json.Marshal(step); err != nil || !strings.Contains(string(out), `"bodiless":["fixup! Add base","fixup! Add base"]`) {
			t.Errorf("JSON: %s, %v", out, err)
		}
	})

	// The pass names the worktree that has the branch checked out, or the
	// main checkout when none has, wherever publication-status runs, from
	// one `git worktree list`.
	for _, c := range []struct {
		name string
		// hold checks feat out where the case needs it and returns the
		// worktree the pass should name; fromLinked is whether Next runs
		// in another linked worktree rather than the main checkout.
		hold       func(r *checkout) string
		fromLinked bool
	}{
		{"a linked worktree has the branch: the pass names it, run from the main checkout",
			func(r *checkout) string { return r.worktree("feat") }, false},
		{"a linked worktree has the branch: the pass names it, run from another linked worktree",
			func(r *checkout) string { return r.worktree("feat") }, true},
		{"no worktree has the branch: the pass names the main checkout, run from a linked worktree",
			func(r *checkout) string { return r.dir }, true},
		// git worktree add --force checks one branch out twice; the pass
		// runs it in the one git lists last.
		{"two worktrees have the branch: the pass names the one git lists last",
			func(r *checkout) string {
				a, b := r.worktree("feat"), r.worktree("feat")
				return max(a, b)
			}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			f.prs["feat"] = 7
			f.repo.switchTo("main", "")
			want := c.hold(f.repo)
			ctx := f.ctx(t)
			if c.fromLinked {
				ctx = git.At(ctx, f.repo.worktree("other"))
			}
			steps, err := Next(ctx, []string{"feat"})
			if err != nil {
				t.Fatal(err)
			}
			if step, ok := steps[0].(ToSign); !ok || step.Command != "git sign-pass -C "+shellQuote(want)+" --push --notify ID feat" {
				t.Errorf("want the pass in %s: %#v", want, steps[0])
			}
			if n := f.repo.listed(); n != 1 {
				t.Errorf("git worktree list ran %d times, want once", n)
			}
		})
	}

	// git keeps a branch checked out in a worktree whose directory is gone
	// until its record is pruned, so no pass can run: the branch is blocked,
	// with what clears it, as the pass itself refuses it.
	for _, c := range []struct {
		name string
		// strand leaves a worktree holding feat gone and returns its path.
		strand func(r *checkout) string
	}{
		{"only a deleted worktree has the branch: blocked", func(r *checkout) string {
			wt := r.worktree("feat")
			r.prune(wt)
			return wt
		}},
		{"only a locked worktree whose directory is gone has the branch: blocked", func(r *checkout) string {
			wt := r.worktree("feat")
			r.unmount(wt)
			return wt
		}},
		{"a live worktree and a deleted one have the branch: blocked", func(r *checkout) string {
			r.worktree("feat")
			wt := r.worktree("feat")
			r.prune(wt)
			return wt
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			f.prs["feat"] = 7
			f.repo.switchTo("main", "")
			gone := c.strand(f.repo)
			steps, err := Next(f.ctx(t), []string{"feat"})
			if err != nil {
				t.Fatal(err)
			}
			if step, ok := steps[0].(Blocked); !ok || !strings.Contains(step.Why, gone) || !strings.Contains(step.Why, "git worktree prune") {
				t.Errorf("want blocked naming %s and git worktree prune: %#v", gone, steps[0])
			}
		})
	}

	// The scripted git knows one branch, so the call names it twice: two
	// sign steps all the same.
	t.Run("two sign steps in one call: one git worktree list for both", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		steps, err := Next(f.ctx(t), []string{"feat", "feat"})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			if _, ok := s.(ToSign); !ok {
				t.Errorf("want a sign step: %#v", s)
			}
		}
		if n := f.repo.listed(); n != 1 {
			t.Errorf("git worktree list ran %d times, want once", n)
		}
	})

	t.Run("a pull request at the signed tip: nothing", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", signedFeatID)
		published(f, "feat")
		if step, ok := nextStep(t, f, "feat").(Done); !ok || step.PR != 7 || step.Kind != "complete" || !strings.Contains(step.text(), "publication complete") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
		// A complete step prints no command, so needs no worktree.
		if n := f.repo.listed(); n != 0 {
			t.Errorf("git worktree list ran %d times, want none", n)
		}
	})

	t.Run("GitHub behind the signed tip: the operator pushes", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", signedFeatID)
		published(f, "feat")
		f.repo.ref("refs/heads/feat", signedMoreID)
		if step, ok := nextStep(t, f, "feat").(ToPush); !ok || step.Command != signPass(f.repo)+" --push --notify ID feat" {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("rewritten signed tip is blocked even with the same tree", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", signedFeatID)
		if _, ok := nextStep(t, f, "feat").(Blocked); !ok {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("unsigned local history cannot replace remote commits", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", remoteWorkID)
		published(f, "feat")
		f.repo.ref("refs/heads/feat", featID)
		if step := nextStep(t, f, "feat"); step == nil {
			t.Fatal("no next state")
		} else if _, ok := step.(Blocked); !ok {
			t.Fatalf("remote-ahead history must be blocked: %#v", step)
		}
	})

	t.Run("empty local range cannot hide remote commits", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", startID)
		if step := nextStep(t, f, "feat"); step == nil {
			t.Fatal("no next state")
		} else if _, ok := step.(Blocked); !ok {
			t.Fatalf("remote-ahead empty local range must be blocked: %#v", step)
		}
	})

	t.Run("branch arguments survive shell parsing", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		branch := "feat'`true`"
		renameBranch(f.repo, "feat", branch)
		published(f, branch)
		f.prs[branch] = 7
		step, ok := nextStep(t, f, branch).(ToSign)
		if !ok {
			t.Fatalf("next state: %#v", nextStep(t, f, branch))
		}
		for name, command := range map[string]string{"command": step.Command, "notify": step.Notify} {
			out, err := exec.CommandContext(t.Context(), "sh", "-c", "printf '%s\\n' "+command).CombinedOutput()
			if err != nil {
				t.Errorf("%s cannot be parsed: %v: %s", name, err, out)
				continue
			}
			words := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if words[len(words)-1] != branch {
				t.Errorf("%s changed branch argument: %q", name, words)
			}
		}
	})

	t.Run("an unpublished quoted branch has one literal open argument", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		branch := "fresh'`true`"
		unpublished(f.repo, branch, quotedID)
		step, ok := nextStep(t, f, branch).(ToOpen)
		if !ok {
			t.Fatalf("next state: %#v", nextStep(t, f, branch))
		}
		out, err := exec.CommandContext(t.Context(), "sh", "-c", "printf '%s\\n' "+step.Command).CombinedOutput()
		if err != nil {
			t.Fatalf("open command cannot be parsed: %v: %s", err, out)
		}
		words := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if words[len(words)-1] != branch {
			t.Errorf("open command changed branch: %q", words)
		}
	})

	t.Run("GitHub moved since the last fetch: fetch first", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.heads["feat"] = startID
		if step, ok := nextStep(t, f, "feat").(Blocked); !ok || !strings.Contains(step.Why, "git fetch origin feat") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("no commits of its own: nothing", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.repo.ref("refs/heads/empty", startID)
		if step, ok := nextStep(t, f, "empty").(Done); !ok || step.Kind != "complete" {
			t.Errorf("empty: %#v", nextStep(t, f, "empty"))
		}
	})

	t.Run("another user's pull request: blocked", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"], f.authors = 7, map[string]string{"feat": "someone-else"}
		if step, ok := nextStep(t, f, "feat").(Blocked); !ok || !strings.Contains(step.Why, "#7 is not a same-repository pull request by me") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("the current branch by default, and the text", func(t *testing.T) {
		f := pushedBranch(t)
		f.prs["feat"] = 7
		steps, err := Next(f.ctx(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		text := FormatNext(steps)
		if !strings.HasPrefix(text, "feat: sign:") || !strings.Contains(text, "\n  agent-plan sign-id --branch feat\n") ||
			!strings.Contains(text, "\n  "+signPass(f.repo)+" --push --notify ID feat\n") {
			t.Errorf("text:\n%s", text)
		}
		data, err := json.Marshal(steps)
		if err != nil {
			t.Fatal(err)
		}
		var decoded []map[string]any
		json.Unmarshal(data, &decoded)
		if len(decoded) != 1 || decoded[0]["kind"] != "sign" || decoded[0]["notify"] != "agent-plan sign-id --branch feat" {
			t.Errorf("JSON: %s", data)
		}
	})
}

// madeCommit is a commit a chunked test lays out beyond pushedHistory's:
// empty, by T <t@e>, authored and committed at 2026-01-01T00:00:00Z, on
// parent, with message, signed with signedFeatRaw's signature lines. Its ID
// is its object's, which operatorkey checks; its signature is not, since
// what git says of it, operatorSigned, is chunkHistory's answer.
type madeCommit struct{ id, parent, message string }

// operatorSignature is signedFeatRaw's signature lines.
const operatorSignature = " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQLG7YEgJNOSQ1uFhT248uMhsMRNezeNlcXZo0oGcwRow9LpxYeCRh7rBjAq/fU7YQ4\n XFK1KWOAmRi0ptfPYdZw0=\n"

// signedOn is the madeCommit on parent with message.
func signedOn(parent, message string) madeCommit {
	raw := rawCommit(parent, "T <t@e>", operatorSignature, message)
	sum := sha1.Sum([]byte(fmt.Sprintf("commit %d\x00%s", len(raw), raw))) //nolint:gosec // git's object ID
	return madeCommit{id: hex.EncodeToString(sum[:]), parent: parent, message: message}
}

// The chunked tests' commits, a stack on signedFeatID: feat's chunk, then
// upper's "Add upper" and its chunk, then top's; and plain's "Add plain",
// with no chunk, on startID.
var (
	featChunk  = signedOn(signedFeatID, "fixup! Add feat\n\nThe chunk that adds feat's tests.")
	upperAdd   = signedOn(featChunk.id, "Add upper")
	upperChunk = signedOn(upperAdd.id, "fixup! Add upper\n\nThe chunk that tests upper.")
	topAdd     = signedOn(upperChunk.id, "Add top")
	topChunk   = signedOn(topAdd.id, "fixup! Add top\n\nThe chunk that tests top.")
	plainAdd   = signedOn(startID, "Add plain")
)

// chunkHistory is what git says of the chunked tests' commits to the
// commands pushedHistory answers of its own, in the same forms: each
// commit's object and signature, and the commits past startID up to it.
var chunkHistory = func() []gittest.Reply {
	made := []madeCommit{featChunk, upperAdd, upperChunk, topAdd, topChunk, plainAdd}
	parents := map[string]string{signedFeatID: startID}
	subjects := map[string]string{signedFeatID: "Add feat"}
	for _, c := range made {
		parents[c.id] = c.parent
		subjects[c.id], _, _ = strings.Cut(c.message, "\n")
	}
	var replies []gittest.Reply
	for _, c := range made {
		var past []string // newest first
		for id := c.id; id != startID; id = parents[id] {
			past = append(past, id)
		}
		var newest, oldest strings.Builder
		for i := range past {
			newest.WriteString(past[i] + "\n")
			old := past[len(past)-1-i]
			oldest.WriteString(old + "\x00" + subjects[old] + "\n")
		}
		replies = append(replies,
			gittest.Reply{Args: []string{"cat-file", "commit", c.id}, Stdout: rawCommit(c.parent, "T <t@e>", operatorSignature, c.message)},
			gittest.Reply{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", c.id}, Stdout: operatorSigned},
			gittest.Reply{Args: []string{"rev-list", "--count", startID + ".." + c.id}, Stdout: fmt.Sprintf("%d\n", len(past))},
			gittest.Reply{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + c.id}, Stdout: oldest.String()},
			gittest.Reply{Args: []string{"rev-list", startID + ".." + c.id}, Stdout: newest.String()},
			gittest.Reply{Args: []string{"rev-list", c.id, "--not", startID}, Stdout: newest.String()})
		for _, ancestor := range past[1:] {
			replies = append(replies, gittest.Reply{Args: []string{"merge-base", "--is-ancestor", ancestor, c.id}})
		}
	}
	for _, b := range []string{"upper", "top", "plain"} {
		replies = append(replies, gittest.Reply{Args: []string{"merge-base", "refs/heads/" + b, "refs/remotes/origin/main"}, Stdout: startID + "\n"})
	}
	// feat's commits, as Open lists them.
	opened := []string{featChunk.id, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}
	return append(replies,
		gittest.Reply{Args: append([]string{"rev-list", "--count"}, opened...), Stdout: "2\n"},
		gittest.Reply{Args: append([]string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01"}, opened...),
			Stdout: "Add feat\n\x00T <t@e>\x01\n" + featChunk.message + "\n\x00T <t@e>\x01\n"})
}()

// chunked is pushedOperatorBranch with featChunk, a signed chunk "fixup!
// Add feat", on feat, which GitHub has at that tip in pull request #7.
func chunked(t *testing.T) *fakeOpen {
	t.Helper()
	f := pushedOperatorBranch(t)
	f.repo.reply(chunkHistory...)
	f.repo.ref("refs/heads/feat", featChunk.id)
	published(f, "feat")
	f.prs["feat"] = 7
	f.reviews = map[string]approval{}
	return f
}

// stacked checks out branch at c, as `git switch -c BRANCH` and committing
// there leave it, and publishes it, with pull request n based on base.
func stacked(f *fakeOpen, branch string, c madeCommit, n int, base string) {
	f.repo.switchTo(branch, c.id)
	published(f, branch)
	if f.bases == nil {
		f.bases = map[string]string{}
	}
	f.prs[branch], f.bases[branch] = n, base
}

// TestNextSquash keeps a signed branch's chunks, its fixup!, amend! and
// squash! commits, until every pull request of its stack is approved at its
// head, and then hands over the squash for the whole stack.
func TestNextSquash(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		review approval
	}{
		{"unapproved: complete, awaiting approval", approval{decision: "REVIEW_REQUIRED"}},
		{"approved at an older head: complete", approval{decision: "APPROVED", approvedAt: signedFeatID}},
		{"approved at its head but still short of approvals: complete", approval{decision: "REVIEW_REQUIRED", approvedAt: featChunk.id}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := chunked(t)
			f.reviews["feat"] = c.review
			step, ok := nextStep(t, f, "feat").(Done)
			if !ok || step.PR != 7 || !strings.Contains(step.Why, "until #7 is approved at its head") {
				t.Errorf("feat: %#v", nextStep(t, f, "feat"))
			}
		})
	}
	for _, decision := range []string{"APPROVED", ""} {
		t.Run("approved at its head: the squash/decision "+decision, func(t *testing.T) {
			t.Parallel()
			f := chunked(t)
			f.reviews["feat"] = approval{decision: decision, approvedAt: f.heads["feat"]}
			step, ok := nextStep(t, f, "feat").(ToSign)
			if !ok || step.Command != signPass(f.repo)+" --push --squash --expect feat="+f.heads["feat"]+" --notify ID feat" ||
				step.Notify != "agent-plan sign-id --branch feat" || step.PR != 7 {
				t.Errorf("feat: %#v", nextStep(t, f, "feat"))
			}
		})
	}
	t.Run("a stack is squashed whole, once each pull request is approved at its head", func(t *testing.T) {
		t.Parallel()
		f := chunked(t)
		stacked(f, "upper", upperAdd, 8, "feat")
		f.reviews["feat"] = approval{decision: "APPROVED", approvedAt: f.heads["feat"]}
		f.reviews["upper"] = approval{decision: "REVIEW_REQUIRED"}
		if step, ok := nextStep(t, f, "feat").(Done); !ok || !strings.Contains(step.Why, "until #8 is approved at its head") {
			t.Errorf("upper unapproved: %#v", nextStep(t, f, "feat"))
		}
		f.reviews["upper"] = approval{decision: "APPROVED", approvedAt: f.heads["upper"]}
		step, ok := nextStep(t, f, "feat").(ToSign)
		want := signPass(f.repo) + " --push --squash --expect feat=" + f.heads["feat"] + " --expect upper=" + f.heads["upper"] + " --notify ID upper"
		if !ok || step.Command != want || step.Notify != "agent-plan sign-id --branch upper" {
			t.Errorf("both approved: %#v", nextStep(t, f, "feat"))
		}
	})
	// The stack's approvals are read once a run, at feat's step; upper's
	// approval read there is of a head GitHub and the checkout have left by
	// upper's own step, so each row's squash expects upper at the head
	// approved, which git sign-pass refuses to squash from anywhere else.
	t.Run("a head moved since the stack's approvals were read: the squash expects the approved head", func(t *testing.T) {
		t.Parallel()
		f := chunked(t)
		stacked(f, "upper", upperAdd, 8, "feat")
		approved := f.heads["upper"]
		f.reviews["feat"] = approval{decision: "APPROVED", approvedAt: f.heads["feat"]}
		f.reviews["upper"] = approval{decision: "APPROVED", approvedAt: approved}
		moving := func(ctx context.Context, repo *Repo, numbers []int) (map[int]prApproval, error) {
			got, err := f.approvals(ctx, repo, numbers)
			f.repo.ref("refs/heads/upper", upperChunk.id)
			published(f, "upper")
			return got, err
		}
		steps, err := nextSteps(f.ctx(t), []string{"feat", "upper"}, moving)
		if err != nil {
			t.Fatal(err)
		}
		if tip := f.repo.at("refs/heads/upper"); tip == approved {
			t.Fatalf("upper did not move past its approved head %s", approved)
		}
		for i, b := range []string{"feat", "upper"} {
			if step, ok := steps[i].(ToSign); !ok || !strings.Contains(step.Command, " --expect upper="+approved+" ") {
				t.Errorf("%s, with upper moved past its approval: %#v, want the squash expecting upper at %s", b, steps[i], approved)
			}
		}
	})
	// The open pull requests are listed once a run, at feat's step, where
	// upper's is #8, approved at its head; #8 is then closed and #9 opened
	// for upper at the same head, unapproved, which upper's own step reads,
	// so neither row counts #8's approval for #9.
	t.Run("a pull request replaced at the same head: no squash", func(t *testing.T) {
		t.Parallel()
		f := chunked(t)
		stacked(f, "upper", upperChunk, 8, "feat")
		f.reviews["feat"] = approval{decision: "APPROVED", approvedAt: f.heads["feat"]}
		f.reviews["upper"] = approval{decision: "APPROVED", approvedAt: f.heads["upper"]}
		replacing := func(ctx context.Context, repo *Repo, numbers []int) (map[int]prApproval, error) {
			got, err := f.approvals(ctx, repo, numbers)
			f.prs["upper"], f.reviews["upper"] = 9, approval{decision: "REVIEW_REQUIRED"}
			return got, err
		}
		steps, err := nextSteps(f.ctx(t), []string{"feat", "upper"}, replacing)
		if err != nil {
			t.Fatal(err)
		}
		for i, b := range []string{"feat", "upper"} {
			if step, ok := steps[i].(Done); !ok || !strings.Contains(step.Why, "until #9 is approved at its head") {
				t.Errorf("%s, with upper's #8 replaced by #9: %#v", b, steps[i])
			}
		}
	})
	// The same replacement with only feat named: no step of upper's reads
	// #9, and GitHub still gives closed #8's approval of the head, which
	// counts for no open pull request.
	t.Run("a pull request closed after the listing, at its approved head: no squash", func(t *testing.T) {
		t.Parallel()
		f := chunked(t)
		stacked(f, "upper", upperAdd, 8, "feat")
		f.reviews["feat"] = approval{decision: "APPROVED", approvedAt: f.heads["feat"]}
		f.reviews["upper"] = approval{decision: "APPROVED", approvedAt: f.heads["upper"]}
		replacing := func(ctx context.Context, repo *Repo, numbers []int) (map[int]prApproval, error) {
			f.reviews["upper"] = approval{decision: "APPROVED", approvedAt: f.heads["upper"], state: "CLOSED"}
			got, err := f.approvals(ctx, repo, numbers)
			f.prs["upper"], f.reviews["upper"] = 9, approval{decision: "REVIEW_REQUIRED"}
			return got, err
		}
		steps, err := nextSteps(f.ctx(t), []string{"feat"}, replacing)
		if err != nil {
			t.Fatal(err)
		}
		if step, ok := steps[0].(Done); !ok || !strings.Contains(step.Why, "until #8 is approved at its head") {
			t.Errorf("feat, with upper's approved #8 closed: %#v, want no squash", steps[0])
		}
	})
	// A pull request past the search's one page could be a branch above
	// the ones listed, which a squash naming the listed tops would strand.
	t.Run("an open pull request listing cut short: no squash", func(t *testing.T) {
		t.Parallel()
		f := chunked(t)
		f.reviews["feat"] = approval{decision: "APPROVED", approvedAt: f.heads["feat"]}
		f.unlisted = 1
		if step, ok := nextStep(t, f, "feat").(Blocked); !ok || !strings.Contains(step.Why, "lists 1 of 2 open pull requests") {
			t.Errorf("a cut-short listing: %#v", nextStep(t, f, "feat"))
		}
	})
}

// reviewsGitHub is GitHub answering readApprovals' query: under each alias
// the query names, and only those, the pull request its pullRequest(number:)
// argument names, numbered N, has head hN, review decision "", and as its
// latest reviews an outsider's approval of hN, which GitHub leaves out when
// asked for writers only, then a writer's approval of hN when writer is set,
// with more reviews on a further page when more is set, which the query sees
// only by asking for pageInfo, and state CLOSED when closed is set, else
// OPEN, which the query sees only by asking for the pull request's state.
type reviewsGitHub struct {
	writer  bool
	more    bool
	closed  bool
	queries int
}

var (
	prAlias = regexp.MustCompile(`(pr\d+): pullRequest\(number: (\d+)\) \{([^{]*)`)
	prState = regexp.MustCompile(`\bstate\b`)
)

func (g *reviewsGitHub) graphQL(_ context.Context, query string, _ map[string]any, out any) error {
	g.queries++
	repository := map[string]any{}
	for _, m := range prAlias.FindAllStringSubmatch(query, -1) {
		pr := map[string]any{"headRefOid": "h" + m[2], "reviewDecision": ""}
		if prState.MatchString(m[3]) {
			pr["state"] = map[bool]string{false: "OPEN", true: "CLOSED"}[g.closed]
		}
		approvalOfHead := map[string]any{"state": "APPROVED", "commit": map[string]any{"oid": "h" + m[2]}}
		nodes := []any{}
		if !strings.Contains(query, "writersOnly: true") {
			nodes = append(nodes, approvalOfHead)
		}
		if g.writer {
			nodes = append(nodes, approvalOfHead)
		}
		reviews := map[string]any{"nodes": nodes}
		if strings.Contains(query, "pageInfo { hasNextPage }") {
			reviews["pageInfo"] = map[string]any{"hasNextPage": g.more}
		}
		pr["latestOpinionatedReviews"] = reviews
		repository[m[1]] = pr
	}
	encoded, _ := json.Marshal(map[string]any{"repository": repository})
	return json.Unmarshal(encoded, out)
}

// TestReadApprovals reads the approvals of several pull requests in one
// query, from GitHub's latest review of each user with write access.
func TestReadApprovals(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, g *reviewsGitHub) map[int]prApproval {
		t.Helper()
		got, err := readApprovals(withOutside(t.Context(), outside{graphQL: g.graphQL}), &Repo{Slug: "o/r"}, []int{7, 8, 9})
		if err != nil {
			t.Fatal(err)
		}
		if g.queries != 1 {
			t.Errorf("three pull requests' approvals took %d queries, want 1", g.queries)
		}
		return got
	}
	heads := map[int]string{7: "h7", 8: "h8", 9: "h9"}
	t.Run("an outsider's approval: none at the head", func(t *testing.T) {
		t.Parallel()
		got := read(t, &reviewsGitHub{})
		for n, head := range heads {
			if a, ok := got[n]; !ok || a.Head != head || a.atHead() {
				t.Errorf("#%d: %+v (read %v), want no writer's approval at its head %s", n, a, ok, head)
			}
		}
	})
	t.Run("a writer's approval of the head: approved", func(t *testing.T) {
		t.Parallel()
		got := read(t, &reviewsGitHub{writer: true})
		for n, head := range heads {
			if a := got[n]; a.Head != head || !a.atHead() {
				t.Errorf("#%d: %+v, want approved at its head %s", n, a, head)
			}
		}
	})
	// pullRequest(number:) gives a closed pull request too, with its head
	// and reviews, which an open one replacing it at that head must not
	// inherit.
	t.Run("a writer's approval of a closed pull request's head: not approved", func(t *testing.T) {
		t.Parallel()
		got := read(t, &reviewsGitHub{closed: true, writer: true})
		for n, head := range heads {
			if a := got[n]; a.Head != head || a.atHead() {
				t.Errorf("#%d: %+v, want its head %s not approved, since it is closed", n, a, head)
			}
		}
	})
	// A writer's review past the first page could be a later request for
	// changes, so an approval on that page does not stand.
	t.Run("a writer's approval of the head, with more reviews on a further page: not approved", func(t *testing.T) {
		t.Parallel()
		got := read(t, &reviewsGitHub{more: true, writer: true})
		for n, head := range heads {
			if a := got[n]; a.Head != head || a.atHead() {
				t.Errorf("#%d: %+v, want its head %s not approved, since its reviews run past the page read", n, a, head)
			}
		}
	})
}

// TestNextSquashReads counts the GraphQL queries publication-status makes
// over a stack of three pull requests, each holding a chunk and approved at
// its head, named by all its branches: the stack's approvals are read once
// for the run (one readApprovals, which TestReadApprovals shows is one
// query), and not at all for a branch with no fold commits.
func TestNextSquashReads(t *testing.T) {
	t.Parallel()
	f := chunked(t)
	stacked(f, "upper", upperChunk, 8, "feat")
	stacked(f, "top", topChunk, 9, "upper")
	for _, b := range []string{"feat", "upper", "top"} {
		f.reviews[b] = approval{decision: "APPROVED", approvedAt: f.heads[b]}
	}
	count := func(branches ...string) map[string]int {
		t.Helper()
		kinds := map[string]int{}
		counting := func(ctx context.Context, query string, vars map[string]any, out any) error {
			for kind, marker := range map[string]string{"repository": "viewer { login }", "view": "headPRs:",
				"search": "search(query", "approvals": "latestOpinionatedReviews("} {
				if strings.Contains(query, marker) {
					kinds[kind]++
				}
			}
			return f.graphQL(ctx, query, vars, out)
		}
		f.approvalReads = 0
		steps, err := nextSteps(alsoOutside(f.ctx(t), func(o *outside) { o.graphQL = counting }), branches, f.approvals)
		if err != nil {
			t.Fatal(err)
		}
		kinds["approvals"] += f.approvalReads
		for _, s := range steps {
			if _, ok := s.(ToSign); !ok && len(branches) > 1 {
				t.Errorf("step %#v, want the squash", s)
			}
		}
		return kinds
	}
	got := count("feat", "upper", "top")
	t.Logf("GraphQL queries for three branches: %v", got)
	if got["approvals"] != 1 {
		t.Errorf("the stack's approvals were read in %d queries, want 1", got["approvals"])
	}
	stacked(f, "plain", plainAdd, 10, "main")
	got = count("plain")
	t.Logf("GraphQL queries for a branch with no fold commits: %v", got)
	if got["approvals"] != 0 {
		t.Errorf("a branch with no fold commits read approvals in %d queries", got["approvals"])
	}
}

// Next only reads, so the guard runs it as a read: with its config and state
// homes and the repository's git directory read-only, it still checks the
// operator's signatures, and leaves every file in them as it was.
func TestNextWritesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// pr is the branch's pull request, 0 for none; ahead is whether the
		// branch has a signed commit GitHub lacks.
		pr    int
		ahead bool
		kind  string
	}{
		{"on GitHub with no pull request: open it", 0, false, "open"},
		{"GitHub behind the signed tip: push it", 7, true, "push"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := pushedOperatorBranch(t)
			if c.pr != 0 {
				f.prs["feat"] = c.pr
			}
			if c.ahead {
				f.repo.ref("refs/heads/feat", signedMoreID)
			}
			// The git directory is not .git, which a sandbox may keep the
			// test from making.
			f.repo.gitDir = filepath.Join(f.repo.dir, "git")
			if err := os.MkdirAll(filepath.Join(f.repo.gitDir, "objects"), 0o700); err != nil {
				t.Fatal(err)
			}
			dirs := []string{hostpaths.BakedConfigHome(f.e), hostpaths.BakedStateHome(f.e), f.e.Get("XDG_STATE_HOME"), f.repo.gitDir}
			before := files(t, dirs...)
			readOnly(t, dirs...)
			step := nextStep(t, f, "feat")
			data, _ := json.Marshal(step)
			var got struct{ Kind string }
			json.Unmarshal(data, &got)
			if got.Kind != c.kind {
				t.Errorf("step %#v, want %s", step, c.kind)
			}
			if after := files(t, dirs...); !maps.Equal(before, after) {
				t.Errorf("next wrote files:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// files is each file and directory under dirs, with its size and time of
// change.
func files(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			all[path] = fmt.Sprintf("%d %s", info.Size(), info.ModTime())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// readOnly takes write permission from every directory under dirs until the
// test ends.
func readOnly(t *testing.T, dirs ...string) {
	t.Helper()
	var changed []string
	for _, d := range dirs {
		filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				changed = append(changed, path)
			}
			return nil
		})
	}
	for _, d := range changed {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, d := range changed {
			os.Chmod(d, 0o700)
		}
	})
}
