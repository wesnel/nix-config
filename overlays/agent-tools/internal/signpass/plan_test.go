package signpass

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// A fork's later child replays onto the signed copy of its fork point,
// which a fixup the earlier child keeps above it leaves as it was; a replay
// that stops at a conflict is refused before any touch, naming the commit
// and what to do, and the replay's throwaway worktree is removed.
func TestRehearseFork(t *testing.T) {
	t.Parallel()
	const (
		base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		// The rehearsed copies of P1, of the fixup C1 keeps above it, and of
		// C1's own commit.
		onto  = "5e4d3c2b1a0f9e8d7c6b5a49382716f5e4d3c2b1"
		fixup = "7a6f5e4d3c2b1a0f9e8d7c6b5a49382716f5e4d3"
		c1    = "6f5e4d3c2b1a0f9e8d7c6b5a49382716f5e4d3c2"
	)
	p1 := chain("sha1", base, "", "P1")[0]
	c1a := chain("sha1", p1.oid, "", "fixup! P1", "C1a")[1]
	c2 := chain("sha1", p1.oid, "", "C2a")[0]
	common, home := t.TempDir(), t.TempDir()
	var ran []string
	script := gittest.Script(t, append(slices.Concat(rangeReplies("sha1", base, c2.oid, p1, c2), rangeReplies("sha1", p1.oid, c2.oid, c2)),
		// C2's range starts at P1, the commit C1 shares, which the pass
		// replays C2 from.
		says(base+"\n", "rev-parse", p1.oid+"^"),
		says(p1.oid+"\n", "merge-base", c2.oid, c1a.oid),
		ancestor(p1.oid, base, false),
		says("", "rev-list", "--merges", p1.oid+".."+c2.oid),
		says(home+"\n", "-C", home, "rev-parse", "--show-toplevel"),
		says(home+"/.git\n"+home+"/.git\n", "-C", home, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"),
		logged(base+".."+p1.oid, "P1"),
		says(onto+"\n"+fixup+"\n"+c1+"\n", "rev-list", "--reverse", base+".."+c1),
		logged(p1.oid+".."+c2.oid, "C2a"),
		says(p1.oid[:12]+"\n", "rev-parse", "--short=12", p1.oid),
		says("1\n", "rev-list", "--count", p1.oid+".."+c2.oid),
		says(common+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
		says("", "worktree", "add", "--detach", "SCRATCH", c2.oid),
		// Only a replay onto P1's copy, not the fixup's, is answered.
		gittest.Reply{Args: []string{"-C", "SCRATCH", "-c", "commit.gpgsign=false", "-c", "rebase.updateRefs=false", "rebase",
			"--force-rebase", "--no-autosquash", "--onto", onto, p1.oid}, Code: 1,
			Stderr: "Auto-merging p\nCONFLICT (content): Merge conflict in p\nerror: could not apply " + c2.oid[:7] + "... C2a\n" +
				"hint: Resolve all conflicts manually, mark them as resolved with\n"},
		says("", "-C", "SCRATCH", "rebase", "--abort"),
		says("", "worktree", "remove", "--force", "SCRATCH"))...)
	scratch := regexp.MustCompile(regexp.QuoteMeta(filepath.Join(common, "sign-pass")) + `/rehearsal-[^/]+`)
	ctx := git.Fake(env.With(passContext(t), env.New(home, "HOME="+home)), renamed(scratch, "SCRATCH",
		func(dir string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
			ran = append(ran, strings.Join(args, " "))
			return script(dir, vars, stdin, args)
		}))
	// C1, the fork's earlier child, has been rehearsed already.
	previous := []step{{Branch: "C1", From: -1, from: base, tip: c1a.oid, rehearsedFrom: base, rehearsedTip: c1}}
	_, _, err := prepareStep(ctx, "C2", base, map[string]string{"C2": c2.oid}, previous)
	want := "replaying C2 onto the signed copy of its fork point " + p1.oid[:12] + " conflicts at " + c2.oid[:7] + ` "C2a": restack it by hand`
	var r refusal.Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), want) {
		t.Errorf("prepareStep: %v; want a refusal saying %q", err, want)
	}
	if !slices.Contains(ran, "worktree remove --force SCRATCH") {
		t.Errorf("ran %q; want the worktree removed", ran)
	}
}

// A fork's later child lands each branch stacked on it on the copy of that
// branch's tip: the k-th commit its replay leaves, which counts every
// commit, or, for a step an earlier build saved with Fixups, whose replay
// autosquashes, the commits left once the folds are in.
func TestPrepareFork(t *testing.T) {
	t.Parallel()
	const (
		fork    = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		newFrom = "1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f"
		onto    = "5e4d3c2b1a0f9e8d7c6b5a49382716f5e4d3c2b1"
		tree    = "8b7a6f5e4d3c2b1a0f9e8d7c6b5a49382716f5e4"
	)
	// up, stacked on two, holds a commit and its fixup.
	cs := chain("sha1", fork, "", "C1", "fixup! C1", "C2")
	up, two := cs[1].oid, cs[2].oid
	for _, c := range []struct {
		name   string
		fixups bool
		lands  string
	}{
		{name: "kept", lands: "map[up:2]"},
		{name: "folded", fixups: true, lands: "map[up:1]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t,
				says(onto+"\n", "rev-list", "--reverse", newFrom+"..refs/heads/one"),
				says(tree+"\n", "rev-parse", onto+"^{tree}"),
				says("two "+two+"\nup "+up+"\n", "for-each-ref"),
				ancestor(up, "refs/heads/two", true),
				ancestor(up, fork, false),
				logged(fork+".."+up, "C1", "fixup! C1"),
				says(tree+"\n", "rev-parse"))
			s := step{Branch: "two", Fork: fork, Kept: 1, OntoTree: tree, Fixups: c.fixups}
			p, err := s.prepareFork(ctx, step{Branch: "one", NewFrom: newFrom})
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(p.Lands); got != c.lands {
				t.Errorf("lands %s; want %s", got, c.lands)
			}
		})
	}
}

// A pass over named tops says, before any touch, how many commits it signs
// and how many touches it takes: the review pass signs every chunk, and
// --squash only the commits folding leaves, one touch each, plus one per push
// URL. Both stop where the first step would check its branch out.
func TestPlan(t *testing.T) {
	t.Parallel()
	const (
		base   = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		hub    = "git@github.com:wesnel/repo.git"
		mirror = "git@git.sr.ht:~wesnel/repo"
		// Every commit's, as chain writes them.
		tree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	)
	chunks := []string{"Add a", "fixup! Add a\n\nThe second chunk.", "Add b", "fixup! Add b\n\nThe fourth chunk."}
	review := chain("sha1", base, "", chunks...)
	folded := chain("sha1", base, "", "Add a", "Add b")
	tip := review[3].oid
	for _, c := range []struct {
		name   string
		squash bool
		full   bool
		urls   string
		says   string
	}{
		{"review", false, false, hub + "\n" + mirror + "\n", "signing 4 commits on 1 branch; pushing 1 branch to 2 URLs; up to 6 key touches\n"},
		{"squash", true, false, hub + "\n" + mirror + "\n", "signing 2 commits on 1 branch; pushing 1 branch to 2 URLs; up to 4 key touches\n"},
		// planPush pushes to a URL once, however often origin lists it.
		{"a URL listed twice", false, false, hub + "\n" + hub + "\n" + mirror + "\n",
			"signing 4 commits on 1 branch; pushing 1 branch to 2 URLs; up to 6 key touches\n"},
		{"a URL listed twice in the full plan", false, true, hub + "\n" + hub + "\n" + mirror + "\n",
			"\n  push to origin (2 URL(s)): top\n  key touches: up to 6\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			var said strings.Builder
			ctx := tuned(env.With(passContext(t), env.New(dir, "HOME="+dir)), func(o *Options) {
				o.Squash, o.Err, o.Brief = c.squash, &said, !c.full
			})
			replies := []gittest.Reply{
				says("worktree "+dir+"\nHEAD "+base+"\nbranch refs/heads/main\n\n", "worktree", "list", "--porcelain"),
				says(base+"\n", "rev-parse", review[0].oid+"^"),
				says(base+"\n", "rev-parse", folded[0].oid+"^"),
				says(base[:12]+"\n", "rev-parse", "--short=12", base),
				says("", "rev-list", "--merges"),
				says("4\n", "rev-list", "--count", base+".."+tip),
				says("2\n", "rev-list", "--count", base+".."+folded[1].oid),
				logged(base+".."+tip, chunks...),
				logged(review[0].oid+"^.."+tip, chunks...),
				logged(base+".."+folded[1].oid, "Add a", "Add b"),
				logged(review[0].oid+"^.."+folded[1].oid, "Add a", "Add b"),
				// The squash's rehearsal.
				says("", "worktree", "add", "--detach", "SCRATCH", tip),
				says("", "-C", "SCRATCH", "-c", "commit.gpgsign=false", "-c", "rebase.updateRefs=false", "rebase",
					"-i", "--autosquash", "--force-rebase", "--onto", review[0].oid+"^", review[0].oid+"^"),
				says(folded[1].oid+"\n", "-C", "SCRATCH", "rev-parse", "HEAD"),
				says(tree+"\n", "rev-parse", folded[1].oid+"^{tree}"),
				says(tree+"\n", "rev-parse", tip+"^{tree}"),
				says("", "-C", "SCRATCH", "rebase", "--abort"),
				says("", "worktree", "remove", "--force", "SCRATCH"),
				says(dir+"\n", "-C", dir, "rev-parse", "--show-toplevel"),
				says(dir+"/.git\n"+dir+"/.git\n", "-C", dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"),
				says(dir+"/.git\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
				says(c.urls, "remote", "get-url", "--push", "--all", "origin"),
				says("origin\n", "config", "--get", "branch.top.remote"),
				says("refs/heads/top\n", "config", "--get", "branch.top.merge"),
				says(tip+"\n", "rev-parse", "--verify", "-q", "refs/remotes/origin/top"),
				says("origin\n", "remote"),
				fails(1, "config"),
				fails(1, "rev-parse", "--verify", "-q"),
				fails(1, "symbolic-ref", "-q"),
				{Args: []string{"worktree", "add", "-q"}, Stderr: "fatal: stopped here\n", Code: 128},
			}
			replies = append(replies, rangeReplies("sha1", "origin/main", tip, review...)...)
			replies = append(replies, rangeReplies("sha1", review[0].oid+"^", tip, review...)...)
			replies = append(replies, rangeReplies("sha1", "origin/main", folded[1].oid, folded...)...)
			// top is at tip until the squash moves it, and back once the pass
			// stops and undoes the squash.
			at := tip
			var moves []string
			script := gittest.Script(t, replies...)
			scratch := regexp.MustCompile(regexp.QuoteMeta(filepath.Join(dir, ".git", "sign-pass")) + `/rehearsal-[^/]+`)
			ctx = git.Fake(ctx, renamed(scratch, "SCRATCH", func(wd string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
				switch {
				case slices.Equal(args, []string{"for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/"}):
					return []byte("top " + at + "\n"), "", 0
				case slices.Equal(args, []string{"update-ref", "--stdin"}):
					moves = append(moves, string(stdin))
					at = map[string]string{tip: folded[1].oid, folded[1].oid: tip}[at]
					return nil, "", 0
				}
				return script(wd, vars, stdin, args)
			}))
			if _, err := Plan(ctx, "origin/main", []string{"top"}, true, false); err == nil || !strings.Contains(err.Error(), "stopped here") {
				t.Errorf("Plan: %v; want it stopped where the first step checks top out", err)
			}
			if !strings.Contains(said.String(), c.says) {
				t.Errorf("said\n%s\nwant %q", said.String(), c.says)
			}
			var want []string
			if c.squash {
				want = []string{
					fmt.Sprintf("start\nupdate refs/heads/top %s %s\ncreate %stop %[2]s\ncommit\n", folded[1].oid, tip, unsquashedRef),
					fmt.Sprintf("start\nupdate refs/heads/top %s %s\ndelete %stop %[1]s\ncommit\n", tip, folded[1].oid, unsquashedRef),
				}
			}
			if !slices.Equal(moves, want) {
				t.Errorf("moved refs %q; want %q", moves, want)
			}
		})
	}
}
