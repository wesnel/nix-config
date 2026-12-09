package signpass

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

const (
	squashBase = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	// squashHead and its children are the unsigned squash a rehearsal left.
	squashHead = "5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f"
	squashSide = "6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b"
	// earlier is an earlier squash's copy of a branch, under unsquashedRef.
	earlier = "7b6c5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9b8c"
)

// reviewedStack is a stack as reviewers saw it, signed by a review pass:
// parent, child and grandchild, one commit each, and a chunk of
// grandchild's.
func reviewedStack() []commit {
	return chain("sha1", squashBase, "gpgsig", "Add parent", "Add child", "Add grandchild",
		"fixup! Add grandchild\n\nThe second chunk.")
}

// lineage is merge-base --is-ancestor's answer for every two of oids, a
// line of history oldest first.
func lineage(oids ...string) []gittest.Reply {
	var replies []gittest.Reply
	for i, a := range oids {
		for j, b := range oids {
			replies = append(replies, ancestor(a, b, i <= j))
		}
	}
	return replies
}

func oids(cs []commit) []string {
	var ids []string
	for _, c := range cs {
		ids = append(ids, c.oid)
	}
	return ids
}

// refusedWith fails t unless err is a refusal saying want.
func refusedWith(t *testing.T, err error, want string) {
	t.Helper()
	var r refusal.Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v; want a refusal saying %q", err, want)
	}
}

// transacting is a pass's context whose git answers with replies, and
// answers each `update-ref --stdin` with code, keeping the transaction it
// was given in txs.
func transacting(t *testing.T, code int, txs *[]string, replies ...gittest.Reply) context.Context {
	t.Helper()
	dir := t.TempDir()
	script := gittest.Script(t, replies...)
	return git.Fake(env.With(passContext(t), env.New(dir, "HOME="+dir)),
		func(at string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
			if len(args) == 2 && args[0] == "update-ref" && args[1] == "--stdin" {
				*txs = append(*txs, string(stdin))
				if code != 0 {
					return nil, "fatal: cannot lock ref\n", code
				}
				return nil, "", 0
			}
			return script(at, vars, stdin, args)
		})
}

// sortedLines is tx's lines in order, for a transaction built from a map.
func sortedLines(tx string) []string {
	lines := strings.Split(strings.TrimSuffix(tx, "\n"), "\n")
	slices.Sort(lines)
	return lines
}

// A squash must push, without publishing a branch: only the push's
// snapshot of every URL shows that it folds what reviewers approved there.
// --expect binds a squash, so it is refused without one.
func TestSquashPushes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                      string
		squash, push, setUpstream bool
		expect                    map[string]string
		refused                   string
	}{
		{name: "a pass that keeps folds"},
		{name: "a squash that pushes", squash: true, push: true},
		{name: "a squash that does not push", squash: true, refused: "--squash needs --push"},
		{name: "a squash that publishes", squash: true, push: true, setUpstream: true, refused: "and not --set-upstream"},
		{name: "--expect without --squash", push: true, expect: map[string]string{"grandchild": squashHead},
			refused: "--expect needs --squash"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := tuned(passContext(t), func(o *Options) { o.Squash, o.Expect = c.squash, c.expect })
			err := squashPushes(ctx, c.push, c.setUpstream)
			if c.refused != "" {
				refusedWith(t, err, c.refused)
			} else if err != nil {
				t.Errorf("squashPushes: %v", err)
			}
		})
	}
}

// --expect names each branch of a stack at the head its pull request was
// approved at: a squash refuses a branch moved past it, a branch outside
// the stack, and a name that is no local branch.
func TestExpected(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	before := map[string]string{"parent": c[0].oid, "child": c[1].oid, "grandchild": c[3].oid, "side": squashBase}
	for _, tc := range []struct {
		name    string
		expect  map[string]string
		refused string
	}{
		{"every branch of the stack at its approved head", map[string]string{"parent": c[0].oid, "child": c[1].oid,
			"grandchild": c[3].oid}, ""},
		{"a branch moved past its approval", map[string]string{"parent": c[0].oid, "grandchild": c[1].oid},
			fmt.Sprintf("grandchild is at %.12s, not at %.12s, the head --expect names", c[3].oid, c[1].oid)},
		{"a branch outside the stack", map[string]string{"grandchild": c[3].oid, "side": squashBase},
			"--expect names side, which is not in the stack of grandchild"},
		{"no such branch", map[string]string{"nosuch": c[3].oid}, "--expect names nosuch, which is not a local branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t, lineage(append([]string{squashBase}, oids(c)...)...)...)
			ctx = tuned(ctx, func(o *Options) { o.Squash, o.Expect = true, tc.expect })
			err := expected(ctx, squashBase, []string{"grandchild"}, before)
			if tc.refused != "" {
				refusedWith(t, err, tc.refused)
			} else if err != nil {
				t.Errorf("expected: %v", err)
			}
		})
	}
}

// A squash folds only what reviewers saw, as far as the remote-tracking ref
// says: it refuses a branch with a commit since its last push, or with no
// upstream at all.
func TestReviewed(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	unreviewed := chain("sha1", c[3].oid, "", "fixup! Add grandchild\n\nAn unreviewed chunk.")[0]
	upstream := []gittest.Reply{
		says("origin\n", "config", "--get", "branch.grandchild.remote"),
		says("refs/heads/grandchild\n", "config", "--get", "branch.grandchild.merge"),
		says(c[3].oid+"\n", "rev-parse", "--verify", "-q", "refs/remotes/origin/grandchild"),
	}
	for _, tc := range []struct {
		name     string
		tip      string
		replies  []gittest.Reply
		refused  string
		reviewed bool
	}{
		{name: "at its remote-tracking ref", tip: c[3].oid, replies: upstream, reviewed: true},
		{name: "a commit since its last push", tip: unreviewed.oid, replies: upstream,
			refused: fmt.Sprintf("grandchild is at %.12s but origin/grandchild is at %.12s", unreviewed.oid, c[3].oid)},
		{name: "no upstream", tip: c[3].oid,
			refused: "grandchild has no upstream, so no pull request was approved at its tip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t, append(slices.Clone(tc.replies),
				says("origin\n", "remote"),
				fails(1, "config"),
				fails(1, "rev-parse", "--verify", "-q"),
				fails(1, "symbolic-ref", "-q"))...)
			err := reviewed(ctx, map[string]string{"grandchild": tc.tip}, []string{"grandchild"})
			if tc.refused != "" {
				refusedWith(t, err, tc.refused)
			} else if err != nil {
				t.Errorf("reviewed: %v", err)
			}
		})
	}
}

// A chunk above a stacked branch that folds into that branch's commit, or
// a lower one's, would change the files of a pull request approved without
// it: the lowest branch holding the target is named.
func TestFoldsBelow(t *testing.T) {
	t.Parallel()
	stack := reviewedStack()
	for _, tc := range []struct {
		name    string
		chunks  []string
		refused string
	}{
		{name: "a chunk of the top's own commit"},
		{name: "a chunk of the parent's commit", chunks: []string{"fixup! Add parent\n\nA chunk of the parent."},
			refused: fmt.Sprintf(`"fixup! Add parent", above parent in grandchild's stack, folds into parent's commit %.12s`, stack[0].oid)},
		{name: "a chunk of the child's commit", chunks: []string{"amend! Add child\n\nAdd the child"},
			refused: fmt.Sprintf(`"amend! Add child", above child in grandchild's stack, folds into child's commit %.12s`, stack[1].oid)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			commits := append(slices.Clone(stack), chain("sha1", stack[3].oid, "gpgsig", tc.chunks...)...)
			tip := commits[len(commits)-1].oid
			before := map[string]string{"parent": stack[0].oid, "child": stack[1].oid, "grandchild": tip}
			ctx := faked(t, append(rangeReplies("sha1", squashBase, tip, commits...), lineage(oids(commits)...)...)...)
			err := foldsBelow(ctx, "grandchild", before, []string{"child", "parent"}, squashBase, tip)
			if tc.refused != "" {
				refusedWith(t, err, tc.refused)
			} else if err != nil {
				t.Errorf("foldsBelow: %v", err)
			}
		})
	}
}

// A squash refuses to rewrite a commit a branch outside the stacks it
// squashes is built on, which would leave that branch on the unsquashed
// copy.
func TestBuiltOn(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	moving := []string{"grandchild", "child", "parent"}
	for _, tc := range []struct {
		name, forks, start string
		below              bool
		refused            string
	}{
		{name: "a branch on a rewritten commit", forks: c[0].oid, start: c[0].oid + "^",
			refused: "side is built on commits this squash would rewrite"},
		{name: "a branch on the base", forks: squashBase, start: c[0].oid + "^", below: true},
		{name: "a branch below what the squash rewrites", forks: c[0].oid, start: c[2].oid + "^", below: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t, says(tc.forks+"\n", "merge-base", squashSide, c[3].oid), ancestor(tc.forks, tc.start, tc.below))
			before := map[string]string{"parent": c[0].oid, "child": c[1].oid, "grandchild": c[3].oid, "side": squashSide}
			err := builtOn(ctx, before, moving, tc.start, c[3].oid)
			if tc.refused != "" {
				refusedWith(t, err, tc.refused)
			} else if err != nil {
				t.Errorf("builtOn: %v", err)
			}
		})
	}
}

// A squash starts at the oldest commit a fold names and lands where it
// starts; a top sharing commits an earlier squash rewrote replays its own
// commits from the fork onto the fork's squashed copy, which must have the
// fork's files.
func TestSquashStart(t *testing.T) {
	t.Parallel()
	t.Run("a stack of its own", func(t *testing.T) {
		t.Parallel()
		c := reviewedStack()
		ctx := faked(t, rangeReplies("sha1", squashBase, c[3].oid, c...)...)
		from, onto, ok, err := squashStart(ctx, squashBase, "grandchild", c[3].oid, nil)
		if want := c[2].oid + "^"; err != nil || !ok || from != want || onto != want {
			t.Errorf("squashStart = %s, %s, %v, %v; want %s twice", from, onto, ok, err, want)
		}
	})
	t.Run("nothing to fold", func(t *testing.T) {
		t.Parallel()
		c := chain("sha1", squashBase, "gpgsig", "Add side")
		ctx := faked(t, rangeReplies("sha1", squashBase, c[0].oid, c...)...)
		if _, _, ok, err := squashStart(ctx, squashBase, "side", c[0].oid, nil); err != nil || ok {
			t.Errorf("squashStart = %v, %v; want nothing to squash", ok, err)
		}
	})
	// side forks from parent above parent's chunk; grandchild's squash,
	// done first, rewrote parent.
	parent := chain("sha1", squashBase, "gpgsig", "Add parent", "fixup! Add parent\n\nA chunk of the parent.",
		"Add child", "Add grandchild")
	fork := parent[1].oid
	side := chain("sha1", fork, "gpgsig", "Add side")[0]
	done := []squashed{{from: squashBase, onto: squashBase, tip: parent[3].oid, head: squashHead,
		moving: []string{"grandchild", "child", "parent"}}}
	const squashedParent = "8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b0c9d"
	for _, tc := range []struct {
		name, tree string
		refused    string
	}{
		{name: "a sibling of a squashed top", tree: "a1b2c3d4e5f60718293a4b5c6d7e8f9011223344"},
		{name: "a sibling whose fork the squash changed", tree: "b2c3d4e5f60718293a4b5c6d7e8f901122334455",
			refused: fmt.Sprintf("squashing would change the files at %.12s, where side forks from grandchild", fork)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t, append(rangeReplies("sha1", fork, side.oid, side),
				says(fork+"\n", "merge-base", side.oid, parent[3].oid),
				ancestor(fork, squashBase, false),
				logged(squashBase+".."+fork, "Add parent", "fixup! Add parent\n\nA chunk of the parent."),
				says(squashedParent+"\n"+squashHead+"\n", "rev-list", "--reverse", squashBase+".."+squashHead),
				says("a1b2c3d4e5f60718293a4b5c6d7e8f9011223344\n", "rev-parse", fork+"^{tree}"),
				says(tc.tree+"\n", "rev-parse", squashedParent+"^{tree}"))...)
			from, onto, ok, err := squashStart(ctx, squashBase, "side", side.oid, done)
			if tc.refused != "" {
				refusedWith(t, err, tc.refused)
			} else if err != nil || !ok || from != fork || onto != squashedParent {
				t.Errorf("squashStart = %s, %s, %v, %v; want side's own commits from %s onto %s", from, onto, ok, err,
					fork, squashedParent)
			}
		})
	}
}

// A squash moves its top onto the rehearsed head and each stacked branch
// onto the commit of it that holds its own commits, in one transaction
// that keeps every old tip under unsquashedRef, over an earlier squash's
// copy; it moves nothing when a stacked branch's files would change.
func TestMoveOntoSquash(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	const squashedChild = "8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b0c9d"
	before := map[string]string{"child": c[1].oid, "grandchild": c[3].oid}
	done := []squashed{{from: squashBase, onto: squashBase, tip: c[3].oid, head: squashHead,
		moving: []string{"grandchild", "child"}}}
	for _, tc := range []struct {
		name, tree string
		refused    string
	}{
		{name: "the child's files kept", tree: "a1b2c3d4e5f60718293a4b5c6d7e8f9011223344"},
		{name: "the child's files changed", tree: "b2c3d4e5f60718293a4b5c6d7e8f901122334455",
			refused: "squashing would change the files at child; sign it without --squash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var txs []string
			ctx := transacting(t, 0, &txs,
				logged(squashBase+".."+c[1].oid, "Add parent", "Add child"),
				says(c[0].oid+"\n"+squashedChild+"\n"+squashHead+"\n", "rev-list", "--reverse", squashBase+".."+squashHead),
				says("a1b2c3d4e5f60718293a4b5c6d7e8f9011223344\n", "rev-parse", c[1].oid+"^{tree}"),
				says(tc.tree+"\n", "rev-parse", squashedChild+"^{tree}"),
				says(earlier+"\n", "rev-parse", "--verify", "-q", unsquashedRef+"grandchild"),
				fails(1, "rev-parse", "--verify", "-q", unsquashedRef+"child"))
			moves, err := moveOntoSquash(ctx, before, done)
			if tc.refused != "" {
				refusedWith(t, err, tc.refused)
				if len(txs) != 0 {
					t.Errorf("the refused squash moved branches: %q", txs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"start\n" +
				"update refs/heads/grandchild " + squashHead + " " + c[3].oid + "\n" +
				"update " + unsquashedRef + "grandchild " + c[3].oid + " " + earlier + "\n" +
				"update refs/heads/child " + squashedChild + " " + c[1].oid + "\n" +
				"create " + unsquashedRef + "child " + c[1].oid + "\n" +
				"commit\n"}
			if !slices.Equal(txs, want) {
				t.Errorf("transactions:\n%q\nwant\n%q", txs, want)
			}
			wantMoves := map[string]squashMove{"grandchild": {Old: c[3].oid, New: squashHead, Backup: earlier},
				"child": {Old: c[1].oid, New: squashedChild}}
			if !reflect.DeepEqual(moves, wantMoves) {
				t.Errorf("moves = %+v; want %+v", moves, wantMoves)
			}
		})
	}
}

// A refusal after the squash, before signing starts, puts every branch
// back on the tip reviewers approved and every unsquashed ref back as an
// earlier squash left it, in one transaction that expects each branch where
// the squash put it; when that fails, the error says how to do it by hand.
func TestUndoSquash(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	moves := map[string]squashMove{
		"child":      {Old: c[1].oid, New: squashSide},
		"grandchild": {Old: c[3].oid, New: squashHead, Backup: earlier},
	}
	undo := []string{
		"commit",
		"delete " + unsquashedRef + "child " + c[1].oid,
		"start",
		"update refs/heads/child " + c[1].oid + " " + squashSide,
		"update refs/heads/grandchild " + c[3].oid + " " + squashHead,
		"update " + unsquashedRef + "grandchild " + earlier + " " + c[3].oid,
	}
	t.Run("no error", func(t *testing.T) {
		t.Parallel()
		var txs []string
		if err := undoSquash(transacting(t, 0, &txs), moves, nil); err != nil || len(txs) != 0 {
			t.Errorf("undoSquash = %v, transactions %q; want nothing undone", err, txs)
		}
	})
	t.Run("a refusal before signing", func(t *testing.T) {
		t.Parallel()
		var txs []string
		refused := refuse("this worktree has untracked files")
		err := undoSquash(transacting(t, 0, &txs), moves, refused)
		if !errors.Is(err, refused) || err.Error() != refused.Error() {
			t.Errorf("undoSquash = %v; want %v", err, refused)
		}
		if len(txs) != 1 || !slices.Equal(sortedLines(txs[0]), undo) {
			t.Errorf("transactions %q; want one of %q", txs, undo)
		}
	})
	t.Run("a branch moved since", func(t *testing.T) {
		t.Parallel()
		var txs []string
		refused := refuse("this worktree has untracked files")
		err := undoSquash(transacting(t, 128, &txs), moves, refused)
		if !errors.Is(err, refused) || !strings.Contains(err.Error(), "putting the squashed branches back failed too") ||
			!strings.Contains(err.Error(), "`git branch -f BRANCH "+unsquashedRef+"BRANCH`") {
			t.Errorf("undoSquash = %v; want the refusal and how to put the branches back", err)
		}
	})
}

// A push URL's snapshot refusing a squash before anything is pushed puts
// each branch the squash moved back on the tip reviewers approved, but only
// from the tip the pass signed, leaves the branches it did not squash, and
// drops the push state; otherwise the push is left to resume.
func TestUnsquash(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	const (
		signed     = "9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e"
		signedSide = "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"
	)
	snapshot := refuse("grandchild at hub:hub.git is not there, so no pull request there holds what --squash folded")
	resume := fmt.Errorf("%v; the branches are signed, so fix the cause and run `git sign-pass --resume`", snapshot)
	todo := func() *pushes {
		return &pushes{Branches: []string{"grandchild", "side"}, Squash: true,
			Unsquashed: map[string]string{"grandchild": unsquashedRef + "grandchild"},
			Backups:    map[string]string{"grandchild": earlier},
			Signed:     map[string]string{"grandchild": signed, "side": signedSide},
			URLs: []urlPush{{Remote: "origin", URL: "hub:hub.git", NeedsSnapshot: true,
				Refs: []refPush{{Branch: "grandchild", New: signed}, {Branch: "side", New: signedSide}}}}}
	}
	undo := "start\nupdate refs/heads/grandchild " + c[3].oid + " " + signed + "\n" +
		"update " + unsquashedRef + "grandchild " + earlier + " " + c[3].oid + "\ncommit\n"
	for _, tc := range []struct {
		name   string
		change func(*pushes)
		err    error
		code   int
		// undone is whether the squash is undone; tried, whether the undo
		// was tried.
		undone, tried bool
	}{
		{name: "nothing pushed", err: snapshot, undone: true, tried: true},
		{name: "a branch moved since the pass signed it", err: snapshot, code: 128, tried: true},
		{name: "a URL already pushed", err: snapshot, change: func(p *pushes) { p.URLs[0].Refs[1].Done = true }},
		{name: "a pass that did not squash", err: snapshot, change: func(p *pushes) { p.Squash = false }},
		{name: "a failure, not a refusal", err: errors.New("ssh: connect to host hub: Connection refused")},
		{name: "state without the signed tips", err: snapshot, change: func(p *pushes) { p.Signed = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "grandchild.json")
			if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			p := todo()
			if tc.change != nil {
				tc.change(p)
			}
			var txs []string
			ctx := transacting(t, tc.code, &txs, says(c[3].oid+"\n", "rev-parse", "--verify", "-q", unsquashedRef+"grandchild"))
			err := p.unsquash(ctx, path, tc.err, resume)
			switch {
			case tc.undone:
				refusedWith(t, err, "nothing was pushed, so the squash is undone and grandchild are back at the tips reviewers approved")
			case tc.tried:
				if err == nil || !strings.HasPrefix(err.Error(), resume.Error()) || !strings.Contains(err.Error(), "undoing the squash failed too") {
					t.Errorf("unsquash = %v; want %v and the undo's failure", err, resume)
				}
			default:
				if err != resume {
					t.Errorf("unsquash = %v; want %v", err, resume)
				}
			}
			if want := map[bool][]string{true: {undo}}[tc.tried]; !slices.Equal(txs, want) {
				t.Errorf("transactions:\n%q\nwant\n%q", txs, want)
			}
			if exists(path) == tc.undone {
				t.Errorf("the push state is there: %v; want %v", exists(path), !tc.undone)
			}
		})
	}
}

// A squash's push is leased on each squashed branch's tip from before the
// squash, which reviewers approved, not on its remote-tracking ref.
func TestLeaseReviewed(t *testing.T) {
	t.Parallel()
	c := reviewedStack()
	todo := &pushes{Unsquashed: map[string]string{"grandchild": unsquashedRef + "grandchild"},
		URLs: []urlPush{{URL: "hub:hub.git", Refs: []refPush{{Branch: "grandchild", Old: c[2].oid}, {Branch: "side", Old: squashSide}}}}}
	ctx := faked(t, says(c[3].oid+"\n", "rev-parse", "--verify", "-q", unsquashedRef+"grandchild"))
	if err := todo.leaseReviewed(ctx); err != nil {
		t.Fatal(err)
	}
	if got := todo.URLs[0].Refs; got[0].Old != c[3].oid || got[1].Old != squashSide {
		t.Errorf("leases %+v; want grandchild on %s and side as it was", got, c[3].oid)
	}
}

// A pass keeps fixup!, amend! and squash! commits as commits of their own,
// whatever rebase.autoSquash says; only a pass an earlier build started
// with them folding autosquashes.
func TestRebaseArgs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fixups bool
		want   []string
	}{
		{"keeping folds", false, []string{"rebase", "--force-rebase", "--gpg-sign", "--update-refs", "--no-autosquash", squashBase, "br"}},
		{"an earlier build's folds", true, []string{"rebase", "--force-rebase", "--gpg-sign", "--update-refs", "-i", "--autosquash", squashBase, "br"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &pending{Branch: "br", Start: squashBase, Fixups: tc.fixups}
			if got := p.rebaseArgs(passContext(t)); !slices.Equal(got, tc.want) {
				t.Errorf("rebaseArgs = %q; want %q", got, tc.want)
			}
		})
	}
}

// A plan has begun once its first step's pending state is saved or its
// result recorded: before that, a refusal undoes the squash.
func TestBegan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		next    int
		result  bool
		pending bool
		began   bool
	}{
		{name: "not started"},
		{name: "first step entered", next: 1},
		{name: "first step saved", next: 1, pending: true, began: true},
		{name: "first step done", next: 1, result: true, began: true},
		{name: "second step entered", next: 2, began: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			common := t.TempDir()
			if tc.pending {
				dir := filepath.Join(common, "sign-pass", "pending")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "grandchild.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			pl := &plan{Steps: []step{{Branch: "grandchild"}, {Branch: "side"}}, Next: tc.next, Results: map[string]any{}}
			if tc.result {
				pl.Results["grandchild"] = map[string]any{}
			}
			ctx := faked(t, says(common+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"))
			if got := pl.began(ctx); got != tc.began {
				t.Errorf("began = %v; want %v", got, tc.began)
			}
		})
	}
}
