package signpass

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// unsquashedRef is where squashFirst keeps a branch's tip from before the
// squash, which `git branch -f BRANCH REF` puts back.
const unsquashedRef = "refs/sign-pass/unsquashed/"

// squashPushes refuses a squash that does not push, or that publishes a
// branch: only the push's snapshot of every URL shows the squash folded what
// reviewers approved there. It refuses Options.Expect without a squash,
// which alone checks it.
func squashPushes(ctx context.Context, push, setUpstream bool) error {
	o := options(ctx)
	if len(o.Expect) > 0 && !o.Squash {
		return refuse("--expect needs --squash: it binds a squash to the heads its pull requests were approved at")
	}
	if o.Squash && (!push || setUpstream) {
		return refuse("--squash needs --push, and not --set-upstream: it folds only what every push URL already holds")
	}
	return nil
}

// expected refuses a branch Options.Expect names that is not a local
// branch, not in the stack of one of tops (the top itself, or a branch
// whose tip is in base..top), or whose tip in before is not the commit it
// names: the head its pull request was approved at, which a commit made
// since would fold in unapproved.
func expected(ctx context.Context, base string, tops []string, before map[string]string) error {
	expect := options(ctx).Expect
	for _, b := range slices.Sorted(maps.Keys(expect)) {
		tip, ok := before[b]
		if !ok {
			return refuse("--expect names %s, which is not a local branch", b)
		}
		in, err := inStack(ctx, base, tops, before, b)
		if err != nil {
			return err
		}
		if !in {
			return refuse("--expect names %s, which is not in the stack of %s", b, strings.Join(tops, ", "))
		}
		if tip != expect[b] {
			return refuse("%s is at %.12s, not at %.12s, the head --expect names, which its pull request was "+
				"approved at; squash it once that pull request is approved at %.12s", b, tip, expect[b], tip)
		}
	}
	return nil
}

// inStack reports whether branch b is one of tops, or has its tip in
// base..top for one of them, base defaulting to each top's DefaultBase.
func inStack(ctx context.Context, base string, tops []string, before map[string]string, b string) (bool, error) {
	for _, top := range tops {
		if b == top {
			return true, nil
		}
		from := base
		if from == "" {
			var err error
			if from, err = DefaultBase(ctx, top); err != nil {
				return false, err
			}
		}
		if git.In(ctx).OK("merge-base", "--is-ancestor", before[b], before[top]) &&
			!git.In(ctx).OK("merge-base", "--is-ancestor", before[b], from) {
			return true, nil
		}
	}
	return false, nil
}

// squashFirst folds the fixup!, amend! and squash! commits of the stacks
// whose tops are tops into the commits they name, unsigned, for the pass
// that then signs them to sign only the commits that remain
// (Options.Squash). Every check and rehearsal runs first; then it moves the
// tops and the branches stacked in what it rewrites in one ref transaction,
// keeping each old tip under unsquashedRef, and returns each moved branch's
// change; it touches no key and no remote. The files at every tip stay as
// they were, so worktrees that have them checked out stay clean. A check
// after it that refuses before signing starts must put the branches back
// (undoSquash).
//
// Tops that share commits, a fork's children, squash together: a later one
// replays its own commits from the fork onto the squashed copy of the fork
// (planSquash).
//
// Reviewers approved what the push URLs hold, so before moving anything it
// refuses: a branch Options.Expect names away from the head it names, or
// outside the stacks (expected); a branch with no upstream of its own name, or one whose tip is
// not its remote-tracking ref (what the push's snapshot then checks at each
// URL, refusing a URL that holds anything else); a fold into a commit of a
// lower branch of the stack, which would change that branch's files; and a
// local branch outside the stacks built on a commit they rewrite, which
// would be left on the unsquashed copy.
func squashFirst(ctx context.Context, base string, tops []string) (map[string]squashMove, error) {
	before, err := localBranches(ctx)
	if err != nil {
		return nil, err
	}
	if err := expected(ctx, base, tops, before); err != nil {
		return nil, err
	}
	// A top with nothing to fold squashes only once an earlier one rewrites
	// commits it shares, which tops' order cannot tell in advance.
	var done []squashed
	left := slices.Clone(tops)
	for progress := true; progress; {
		progress = false
		for i := 0; i < len(left); i++ {
			s, ok, err := planSquash(ctx, base, left[i], before, done)
			if err != nil {
				return nil, err
			}
			if ok {
				done = append(done, s)
				left = slices.Delete(left, i, i+1)
				i--
				progress = true
			}
		}
	}
	var moving []string
	for _, s := range done {
		moving = append(moving, s.moving...)
	}
	for _, s := range done {
		if err := builtOn(ctx, before, moving, s.from, s.tip); err != nil {
			return nil, err
		}
	}
	return moveOntoSquash(ctx, before, done)
}

// squashed is one stack's squash, checked and rehearsed: the unsigned
// rebase of from..tip onto onto ends at head, and moves the branches of
// moving, its top first.
type squashed struct {
	from, onto, tip, head string
	moving                []string
}

// planSquash checks and rehearses the squash of the stack whose top is
// branch, with ok false when there is nothing to squash.
func planSquash(ctx context.Context, base, branch string, before map[string]string, done []squashed) (s squashed, ok bool, err error) {
	s.tip = before[branch]
	if s.from, s.onto, ok, err = squashStart(ctx, base, branch, s.tip, done); err != nil || !ok {
		return s, false, err
	}
	if merges, _ := git.In(ctx).Run("rev-list", "--merges", s.from+".."+s.tip); merges != "" {
		return s, false, refuse("the commits to squash include merges, which re-signing would flatten; sign them by hand")
	}
	all, err := history.Between(ctx, s.from, s.tip)
	if err != nil {
		return s, false, err
	}
	kept := history.Squashed(all)
	if err := lintCommits(ctx, branch, kept, ""); err != nil {
		return s, false, err
	}
	stacked := stackedIn(ctx, before, branch, s.from, s.tip)
	s.moving = append([]string{branch}, stacked...)
	if err := inProgress(ctx, s.moving); err != nil {
		return s, false, err
	}
	if err := foldsBelow(ctx, branch, before, stacked, s.from, s.tip); err != nil {
		return s, false, err
	}
	if err := reviewed(ctx, before, s.moving); err != nil {
		return s, false, err
	}
	if s.head, err = rehearseSquash(ctx, s.from, s.onto, s.tip, kept); err != nil {
		return s, false, err
	}
	return s, true, nil
}

// squashStart is where the squash of branch, at tip, starts and the commit
// it lands on, with ok false when there is nothing to squash. A stack
// sharing commits that one of done rewrites replays its own commits, from
// where it forks from that one, onto the fork's squashed copy, which must
// have the fork's files, and may fold only among its own commits. Any
// other starts at its base and lands where it starts.
func squashStart(ctx context.Context, base, branch, tip string, done []squashed) (from, onto string, ok bool, err error) {
	e, fork := sharedWith(ctx, tip, done)
	if e == nil {
		if base == "" {
			if base, err = DefaultBase(ctx, branch); err != nil {
				return "", "", false, err
			}
		}
		from, folds, err := RangeStart(ctx, base, tip, true)
		return from, from, folds && err == nil, err
	}
	if _, _, err := RangeStart(ctx, fork, tip, true); err != nil {
		return "", "", false, err
	}
	below, err := history.Between(ctx, e.from, fork)
	if err != nil {
		return "", "", false, err
	}
	if onto, err = landing(ctx, e.onto, e.head, len(history.Squashed(below))); err != nil {
		return "", "", false, err
	}
	if mustTree(ctx, onto) != mustTree(ctx, fork) {
		return "", "", false, refuse("squashing would change the files at %.12s, where %s forks from %s; sign it "+
			"without --squash", fork, branch, e.moving[0])
	}
	return fork, onto, true, nil
}

// sharedWith is the squash of done whose rewritten commits tip shares the
// latest of, and the commit where tip forks from it; nil when tip shares
// none.
func sharedWith(ctx context.Context, tip string, done []squashed) (*squashed, string) {
	var e *squashed
	var fork string
	for i := range done {
		m, err := git.In(ctx).Run("merge-base", tip, done[i].tip)
		if err != nil || git.In(ctx).OK("merge-base", "--is-ancestor", m, done[i].from) {
			continue
		}
		if e == nil || git.In(ctx).OK("merge-base", "--is-ancestor", fork, m) {
			e, fork = &done[i], m
		}
	}
	return e, fork
}

// squashTops runs squashFirst on tips under Options.Squash, and returns the
// local branches as they then stand and each moved branch's change; without
// it, before as given and no changes.
func squashTops(ctx context.Context, base string, tips []string, before map[string]string) (map[string]string, map[string]squashMove, error) {
	if !options(ctx).Squash {
		return before, nil, nil
	}
	moves, err := squashFirst(ctx, base, tips)
	if err != nil {
		return nil, nil, err
	}
	before, err = localBranches(ctx)
	return before, moves, undoSquash(ctx, moves, err)
}

// squashMove is a branch the squash moved from tip Old to New, keeping Old
// under unsquashedRef, which held Backup before, an earlier squash's copy
// ("" for none).
type squashMove struct{ Old, New, Backup string }

// unsquashedRefs names, by branch, the ref keeping each moved branch's tip
// from before the squash, and the earlier copies those refs held.
func unsquashedRefs(moves map[string]squashMove) (refs, backups map[string]string) {
	for b, m := range moves {
		if refs == nil {
			refs = map[string]string{}
		}
		refs[b] = unsquashedRef + b
		if m.Backup != "" {
			if backups == nil {
				backups = map[string]string{}
			}
			backups[b] = m.Backup
		}
	}
	return refs, backups
}

// undoSquash returns err, first putting each branch of moves back where the
// squash found it and its unsquashed ref back as it was, in one ref
// transaction, when err is a refusal or failure before signing started; nil
// err undoes nothing. A branch moved since makes the transaction, and so the
// undo, fail, and the error then says how to put the branches back by hand.
func undoSquash(ctx context.Context, moves map[string]squashMove, err error) error {
	if err == nil || len(moves) == 0 {
		return err
	}
	if uerr := restoreSquash(ctx, moves); uerr != nil {
		return fmt.Errorf("%w; putting the squashed branches back failed too (%v), so put each back with "+
			"`git branch -f BRANCH %sBRANCH`", err, uerr, unsquashedRef)
	}
	return err
}

// restoreSquash moves each branch of moves back from New to Old, and its
// unsquashed ref back to Backup, in one ref transaction.
func restoreSquash(ctx context.Context, moves map[string]squashMove) error {
	var tx strings.Builder
	for b, m := range moves {
		fmt.Fprintf(&tx, "update refs/heads/%s %s %s\n", b, m.Old, m.New)
		if m.Backup == "" {
			fmt.Fprintf(&tx, "delete %s%s %s\n", unsquashedRef, b, m.Old)
		} else {
			fmt.Fprintf(&tx, "update %s%s %s %s\n", unsquashedRef, b, m.Backup, m.Old)
		}
	}
	_, err := git.In(ctx).Bytes([]byte("start\n"+tx.String()+"commit\n"), "update-ref", "--stdin")
	return err
}

// unsquash answers err, a push URL's snapshot refusing a squash's push: when
// nothing is pushed yet, it puts each branch the squash moved back on the
// tip reviewers approved, and its unsquashed ref as the pass found it
// (undoSquash), leaves the push's other branches, which had nothing to
// fold, drops the push state at path, and returns a refusal saying so,
// rather than leave the branches squashed and signed behind a push that URL
// refuses. Otherwise it returns resume, which says how to retry the push,
// and the undo's error if that fails too, as it does, moving no branch, when
// one has moved since the pass signed it.
func (todo *pushes) unsquash(ctx context.Context, path string, err, resume error) error {
	var r refusal.Refusal
	if !todo.Squash || len(todo.Unsquashed) == 0 || !errors.As(err, &r) || pushedTo(todo.URLs) != "" {
		return resume
	}
	// The undo expects each branch at the signed tip the pass wrote, not
	// where planning the push found it, so a commit made on one since, in a
	// later step of a plan included, fails the undo and is kept. State from
	// a build that kept no such tip leaves resume.
	moves := map[string]squashMove{}
	for _, b := range todo.Branches {
		ref, ok := todo.Unsquashed[b]
		if !ok {
			continue
		}
		old, err := git.In(ctx).Run("rev-parse", "--verify", "-q", ref)
		if err != nil || todo.Signed[b] == "" {
			return resume
		}
		moves[b] = squashMove{Old: old, New: todo.Signed[b], Backup: todo.Backups[b]}
	}
	if len(moves) == 0 {
		return resume
	}
	if uerr := restoreSquash(ctx, moves); uerr != nil {
		return fmt.Errorf("%w; undoing the squash failed too (%v)", resume, uerr)
	}
	if rerr := os.Remove(path); rerr != nil {
		return fmt.Errorf("%v; the squash is undone, but removing %s failed (%w), so remove it before signing again", err, path, rerr)
	}
	return refuse("%v; nothing was pushed, so the squash is undone and %s are back at the tips reviewers approved; "+
		"fix the cause and run the pass again", err, strings.Join(slices.Sorted(maps.Keys(moves)), ", "))
}

// moveOntoSquash moves each squash's top onto its head, and each other
// branch it moves onto the commit of its head that holds that branch's own
// kept commits, in one ref transaction, keeping each old tip under
// unsquashedRef, and returns each branch's move. It refuses, moving
// nothing, a stacked branch whose files would change.
func moveOntoSquash(ctx context.Context, before map[string]string, done []squashed) (map[string]squashMove, error) {
	if len(done) == 0 {
		return nil, nil
	}
	var tx strings.Builder
	moves := map[string]squashMove{}
	for _, s := range done {
		for i, b := range s.moving {
			at := s.head
			if i > 0 {
				var err error
				if at, err = stackedLanding(ctx, s, b, before[b]); err != nil {
					return nil, err
				}
			}
			// An earlier squash's copy is kept for the undo to restore.
			backup, _ := git.In(ctx).Run("rev-parse", "--verify", "-q", unsquashedRef+b)
			fmt.Fprintf(&tx, "update refs/heads/%s %s %s\n", b, at, before[b])
			if backup == "" {
				fmt.Fprintf(&tx, "create %s%s %s\n", unsquashedRef, b, before[b])
			} else {
				fmt.Fprintf(&tx, "update %s%s %s %s\n", unsquashedRef, b, before[b], backup)
			}
			moves[b] = squashMove{Old: before[b], New: at, Backup: backup}
		}
	}
	if _, err := git.In(ctx).Bytes([]byte("start\n"+tx.String()+"commit\n"), "update-ref", "--stdin"); err != nil {
		return nil, fmt.Errorf("moving %s onto their squash: %w", strings.Join(slices.Sorted(maps.Keys(moves)), ", "), err)
	}
	return moves, nil
}

// stackedLanding is the commit of squash s's head that holds the kept
// commits of b, a branch stacked below its top at tip. It refuses b if
// the files there would differ from tip's.
func stackedLanding(ctx context.Context, s squashed, b, tip string) (string, error) {
	own, err := history.Between(ctx, s.from, tip)
	if err != nil {
		return "", err
	}
	at, err := landing(ctx, s.onto, s.head, len(history.Squashed(own)))
	if err != nil {
		return "", err
	}
	if mustTree(ctx, at) != mustTree(ctx, tip) {
		return "", refuse("squashing would change the files at %s; sign it without --squash", b)
	}
	return at, nil
}

// foldsBelow refuses a fold commit above a stacked branch's tip whose
// target is at or below it: reviewers approved that branch's pull request
// without the fold.
func foldsBelow(ctx context.Context, branch string, before map[string]string, stacked []string, start, tip string) error {
	commits, err := readRange(ctx, start, tip)
	if err != nil {
		return err
	}
	for i, c := range commits {
		target, err := foldTarget(commits, i)
		if err != nil {
			return err
		}
		if target < 0 {
			continue
		}
		// The lowest branch holding the target owns it.
		owner := ""
		for _, b := range stacked {
			if !git.In(ctx).OK("merge-base", "--is-ancestor", c.sha, before[b]) &&
				git.In(ctx).OK("merge-base", "--is-ancestor", commits[target].sha, before[b]) &&
				(owner == "" || git.In(ctx).OK("merge-base", "--is-ancestor", before[b], before[owner])) {
				owner = b
			}
		}
		if owner != "" {
			return refuse("%q, above %s in %s's stack, folds into %s's commit %.12s, whose pull request was approved "+
				"without it; move that change onto %s, have it reviewed there, and run the pass again",
				c.subject, owner, branch, owner, commits[target].sha, owner)
		}
	}
	return nil
}

// builtOn refuses a local branch outside moving that holds a commit of
// start..tip, which the squash would leave on the unsquashed copy.
func builtOn(ctx context.Context, before map[string]string, moving []string, start, tip string) error {
	in := map[string]bool{}
	for _, b := range moving {
		in[b] = true
	}
	for b, oid := range before {
		if in[b] {
			continue
		}
		if base, err := git.In(ctx).Run("merge-base", oid, tip); err == nil && !git.In(ctx).OK("merge-base", "--is-ancestor", base, start) {
			return refuse("%s is built on commits this squash would rewrite, and would be left on the unsquashed copies; "+
				"squash the whole stack from its top, or move %s off those commits, and run the pass again", b, b)
		}
	}
	return nil
}

// reviewed refuses a branch of moving whose tip is not what its remote
// holds, as far as the remote-tracking ref says: the reviewers' approval is
// of that. The push's snapshot of each URL checks the URL itself.
func reviewed(ctx context.Context, before map[string]string, moving []string) error {
	byRemote, skipped, err := pushTargets(ctx, moving, false, "run the pass again")
	if err != nil {
		return err
	}
	for b := range skipped {
		return refuse("%s has no upstream, so no pull request was approved at its tip; --squash folds only what every "+
			"push URL holds", b)
	}
	for remote, targets := range byRemote {
		for _, t := range targets {
			if t.lease != before[t.branch] {
				return refuse("%s is at %.12s but %s/%s is at %.12s; --squash folds only what reviewers saw, so push "+
					"%s or drop what it adds, have it approved, and run the pass again", t.branch, before[t.branch], remote,
					t.branch, t.lease, t.branch)
			}
		}
	}
	return nil
}
