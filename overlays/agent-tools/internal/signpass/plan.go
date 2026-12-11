package signpass

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/sshmux"
)

// plan is a pass over several branches, run as one step per stack. A step
// signs a branch and every branch stacked below it, from wherever that branch
// is checked out, or from a throwaway worktree. When a later step's branch
// shares commits with an earlier step's, which a fork does (a parent with two
// children), the earlier step has already replaced those commits, so the later
// one replays only its own commits, from the commit it shares (its fork
// point, found before anything moved), onto that commit's signed copy, and
// signs them in the same rebase. A remembered parent tip would replay any
// parent commit added after the fork as a duplicate; the fork point cannot.
type plan struct {
	Steps []step `json:"steps"`
	// Next is the step after the one running.
	Next int `json:"next"`
	// Key is the branch whose push state holds the plan's push.
	Key         string `json:"key"`
	Push        bool   `json:"push,omitempty"`
	SetUpstream bool   `json:"setUpstream,omitempty"`
	Squash      bool   `json:"squash,omitempty"`
	// Unsquashed names, by branch, the ref keeping each tip the squash
	// folded, which the push is leased on (pushes.Unsquashed).
	Unsquashed map[string]string `json:"unsquashed,omitempty"`
	// Backups are the earlier copies those refs held (pushes.Backups).
	Backups map[string]string `json:"backups,omitempty"`
	Moved   []string          `json:"moved,omitempty"`
	// Signed is, by branch, the tip its last step wrote (pushes.Signed).
	Signed map[string]string `json:"signed,omitempty"`
	// Rewrites are the steps' rewrites left for the push (pushes.Rewrites).
	Rewrites []commitRewrites `json:"rewrites,omitempty"`
	// Unmoved are the named branches the pass leaves where they are that it
	// pushes too (unpushed); Held says why it pushes some others not.
	Unmoved []string          `json:"unmoved,omitempty"`
	Held    map[string]string `json:"held,omitempty"`
	Results map[string]any    `json:"results"`
}

// step signs one stack: from the oldest unsigned commit above Base, as a
// single-branch pass does, or, when From is an earlier step, by replaying
// Fork..Branch onto the signed copy of Fork, the Kept-th commit kept in step
// From's rewritten commits. OntoTree and Shape are what the unsigned
// rehearsal of that replay found, which the real one must match.
type step struct {
	Branch string `json:"branch"`
	Base   string `json:"base,omitempty"`
	// Dir is where Branch is checked out, or empty for a throwaway worktree,
	// which is Temp while it exists.
	Dir      string   `json:"dir,omitempty"`
	Temp     string   `json:"temp,omitempty"`
	From     int      `json:"from"`
	Fork     string   `json:"fork,omitempty"`
	Kept     int      `json:"kept,omitempty"`
	OntoTree string   `json:"ontoTree,omitempty"`
	Shape    []string `json:"shape,omitempty"`
	Fixups   bool     `json:"fixups,omitempty"`
	// NewFrom is the parent of the commits the step rewrote, once it has run.
	NewFrom string `json:"newFrom,omitempty"`

	// While planning: the step's commits before and after its rehearsal.
	from, tip, rehearsedFrom, rehearsedTip string
}

// Plan signs several branches in one pass, each from wherever it is checked
// out, and prints what it will do before the first key touch. Every check that
// can refuse runs first, including an unsigned rehearsal of every fork's
// replay. With Options.Squash, the named stacks are squashed first, together
// (squashFirst), which refuses a fork whose sibling is not named. With push or setUpstream, every branch that moved
// is pushed at the end, as a single-branch pass pushes (pushAll), and so is
// each named branch that did not move when unpushed picks it.
func Plan(ctx context.Context, base string, names []string, push, setUpstream bool) (_ any, err error) {
	if base != "" && len(names) > 1 {
		return nil, refuse("--base applies to one branch; sign branches with different bases separately")
	}
	if err := squashPushes(ctx, push, setUpstream); err != nil {
		return nil, err
	}
	before, err := localBranches(ctx)
	if err != nil {
		return nil, err
	}
	named, tips, err := namedTips(ctx, names, before)
	if err != nil {
		return nil, err
	}
	sort.Strings(tips)
	pl := &plan{Key: named[0], Push: push, SetUpstream: setUpstream, Squash: options(ctx).Squash, Results: map[string]any{}}
	before, moves, err := squashTops(ctx, base, tips, before)
	if err != nil {
		return nil, err
	}
	// Until the first step's pending state is saved, a refusal leaves
	// nothing to resume, so the branches go back to what reviewers approved.
	defer func() {
		if !pl.began(ctx) {
			err = undoSquash(ctx, moves, err)
		}
	}()
	if pl.Unsquashed, pl.Backups = unsquashedRefs(moves); pl.Unsquashed != nil {
		pl.Results["unsquashed"] = pl.Unsquashed
	}
	lines, moving, touches, commits, err := pl.prepareSteps(ctx, base, tips, before)
	if err != nil {
		return nil, err
	}

	pushBranches, urls, pushLines, err := pl.preparePush(ctx, named, moving, base)
	if err != nil {
		return nil, err
	}
	touches += urls
	lines = append(lines, pushLines...)
	lines = append(lines, fmt.Sprintf("key touches: up to %d", touches))
	if o := options(ctx); o.Brief {
		announce(o.Err, commits, len(moving), pushBranches, urls, touches)
	} else {
		fmt.Fprintf(o.Err, "git sign-pass plan:\n  %s\n", strings.Join(lines, "\n  "))
	}
	pl.Results["plan"] = lines
	return runPlan(ctx, pl)
}

// prepareSteps adds a step to pl for each of tips that has commits to sign,
// and returns the plan's line for each tip, the branches the steps move,
// and the key touches and signatures they take.
func (pl *plan) prepareSteps(ctx context.Context, base string, tips []string, before map[string]string) (lines, moving []string, touches, commits int, err error) {
	all, err := checkouts(ctx)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	where := map[string]checkout{}
	for _, c := range all {
		where[c.branch] = c
	}
	for _, t := range tips {
		prepared, signs, err := prepareStep(ctx, t, base, before, pl.Steps)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		if prepared == nil {
			pl.Results[t] = map[string]string{"branch": t, "signed": "every commit since the base is already signed"}
			lines = append(lines, fmt.Sprintf("%s: already signed", t))
			continue
		}
		s := *prepared
		stacked, err := s.stacked(ctx, before, where)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		touches += signatures(ctx, s.from, s.tip)
		commits += signs
		moving = append(append(moving, t), stacked...)
		lines = append(lines, describe(s, pl.Steps, signs, stacked))
		pl.Steps = append(pl.Steps, s)
	}
	return lines, moving, touches, commits, nil
}

// began reports whether pl's first step has started signing: its pending
// state is saved, which --resume carries on from, or its result recorded.
func (pl *plan) began(ctx context.Context) bool {
	if pl.Next == 0 {
		return false
	}
	first := pl.Steps[0].Branch
	if _, ok := pl.Results[first]; ok || pl.Next > 1 {
		return true
	}
	path, err := statePath(ctx, "pending", first)
	return err != nil || exists(path)
}

// rehearseStep checks a step that shares nothing with an earlier one, as a
// single-branch pass does, and returns how many commits it signs.
func rehearseStep(ctx context.Context, s *step) (int, error) {
	s.rehearsedFrom, s.rehearsedTip = s.from, s.tip
	n, err := git.In(ctx).Run("rev-list", "--count", s.from+".."+s.tip)
	var count int
	fmt.Sscan(n, &count)
	return count, err
}

// rehearseFork replays a fork's later child onto the rehearsed copy of its
// fork point, unsigned, and checks that the child gains exactly what that
// copy gained over the fork point: nothing, as a pass folds nothing.
func rehearseFork(ctx context.Context, s *step, e *step) (int, error) {
	if _, _, err := RangeStart(ctx, s.from, s.tip, false); err != nil {
		return 0, err
	}
	kept, err := keptCommits(ctx, e.from, s.from)
	if err != nil {
		return 0, err
	}
	s.Fork, s.Kept = s.from, len(kept)
	onto, err := nth(ctx, e.rehearsedFrom, e.rehearsedTip, s.Kept)
	if err != nil {
		return 0, err
	}
	own, err := keptCommits(ctx, s.Fork, s.tip)
	if err != nil {
		return 0, err
	}
	what := fmt.Sprintf("replaying %s onto the signed copy of its fork point %.12s", s.Branch, s.Fork)
	head, err := rehearse(ctx, what, "restack it by hand", s.tip, "--force-rebase", "--no-autosquash", "--onto", onto, s.Fork)
	if err != nil {
		return 0, err
	}
	if err := history.Match(ctx, own, onto, head, s.Branch); err != nil {
		return 0, err
	}
	if gained, err := sameChange(ctx, s.Fork, onto, s.tip, head); err != nil {
		return 0, err
	} else if !gained {
		return 0, refuse("%s would change %s by more than its fork point's signed copy gained; restack it by hand",
			what, s.Branch)
	}
	s.OntoTree = mustTree(ctx, onto)
	if s.Shape, err = fullShape(ctx, onto, head); err != nil {
		return 0, err
	}
	s.rehearsedFrom, s.rehearsedTip = onto, head
	return len(own), nil
}

// sameChange reports whether newTip differs from oldTip exactly as onto
// differs from fork.
func sameChange(ctx context.Context, fork, onto, oldTip, newTip string) (bool, error) {
	if mustTree(ctx, onto) == mustTree(ctx, fork) {
		return mustTree(ctx, newTip) == mustTree(ctx, oldTip), nil
	}
	a, err := patchID(ctx, fork, onto)
	if err != nil {
		return false, err
	}
	b, err := patchID(ctx, oldTip, newTip)
	return a == b, err
}

func patchID(ctx context.Context, from, to string) (string, error) {
	diff, err := git.In(ctx).Bytes(nil, "diff", "--binary", "--no-ext-diff", "--no-textconv", from, to)
	if err != nil {
		return "", err
	}
	out, err := git.In(ctx).Bytes(diff, "patch-id", "--stable")
	if err != nil {
		return "", err
	}
	id, _, _ := strings.Cut(string(out), " ")
	return id, nil
}

// nth is the k-th commit of from..tip, oldest first.
func nth(ctx context.Context, from, tip string, k int) (string, error) {
	out, err := git.In(ctx).Run("rev-list", "--reverse", from+".."+tip)
	if err != nil {
		return "", err
	}
	commits := strings.Fields(out)
	if k < 1 || k > len(commits) {
		return "", fmt.Errorf("%s..%s has no commit %d", from, tip, k)
	}
	return commits[k-1], nil
}

// checkClean refuses a worktree the plan will move a branch in: it must not be
// mid-rebase or bisect, and must have no changes; the worktree a step runs in
// may keep untracked files, as a single-branch pass allows.
func checkClean(ctx context.Context, c checkout, own bool) error {
	if c.busy {
		return refuse("%s is being rebased or bisected in %s; finish that first", c.branch, c.path)
	}
	args := []string{"-C", c.path, "status", "--porcelain"}
	if own {
		args = append(args, "--untracked-files=no")
	}
	dirty, err := git.In(ctx).Run(args...)
	if err != nil {
		return refuse("%s is checked out in %s, which git cannot read: %v", c.branch, c.path, err)
	}
	if dirty == "" {
		return nil
	}
	if own {
		return refuse("%s is checked out in %s, which has uncommitted changes; commit them (unsigned) first", c.branch, c.path)
	}
	return refuse("%s is checked out in %s, which has uncommitted or untracked files; commit them "+
		"(unsigned), stash them or remove them there, then run the pass again", c.branch, c.path)
}

func describe(s step, steps []step, signs int, stacked []string) string {
	where := "in " + s.Dir
	if s.Dir == "" {
		where = "in a throwaway worktree"
	}
	what := fmt.Sprintf("sign %d commit(s) after %.12s", signs, s.from)
	if s.From >= 0 {
		what = fmt.Sprintf("replay its %d commit(s) from fork point %.12s onto that commit's signed copy in %s's "+
			"stack, signing them", signs, s.Fork, steps[s.From].Branch)
	}
	line := fmt.Sprintf("%s: %s, %s", s.Branch, what, where)
	if len(stacked) > 0 {
		line += "; moves " + strings.Join(stacked, ", ")
	}
	return line
}

// runPlan runs the steps from pl.Next on, then the push, each where git
// runs under ctx until a step moves it.
func runPlan(ctx context.Context, pl *plan) (any, error) {
	for pl.Next < len(pl.Steps) {
		s := &pl.Steps[pl.Next]
		pl.Next++
		var err error
		if ctx, err = s.enter(ctx); err != nil {
			return nil, err
		}
		path, err := statePath(ctx, "pending", s.Branch)
		if err != nil {
			return nil, err
		}
		p, early, err := pl.preparePending(ctx, s)
		if err != nil {
			return nil, err
		}
		if early != nil {
			ctx = pl.record(ctx, s, map[string]any{"result": early}, nil)
			continue
		}
		p.Plan = pl
		if err := sign(ctx, p, path); err != nil {
			return nil, err
		}
		result, moved, err := finish(ctx, p, path)
		if err != nil {
			return nil, err
		}
		ctx = pl.record(ctx, s, result, moved)
	}
	ctx, err := mainWorktree(ctx)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"branches": pl.Results}
	if pl.Push || pl.SetUpstream {
		pushed, err := pl.push(ctx)
		if err != nil {
			return nil, err
		}
		result["pushed"] = pushed
	}
	return result, nil
}

// enter is ctx with git aimed at the step's worktree, adding a throwaway one
// when its branch is checked out nowhere.
func (s *step) enter(ctx context.Context) (context.Context, error) {
	if s.Dir != "" {
		return git.At(ctx, s.Dir), nil
	}
	if s.Temp == "" {
		dir, err := stateDir(ctx)
		if err != nil {
			return ctx, err
		}
		if err := os.MkdirAll(filepath.Join(dir, "worktrees"), 0o755); err != nil { //nolint:gosec // holds checkouts of the repository, in its git directory
			return ctx, err
		}
		if s.Temp, err = os.MkdirTemp(filepath.Join(dir, "worktrees"), "pass-"); err != nil {
			return ctx, err
		}
		os.Remove(s.Temp)
		if _, err := git.In(ctx).RunLong(nil, "worktree", "add", "-q", s.Temp, s.Branch); err != nil {
			return ctx, err
		}
	}
	return git.At(ctx, s.Temp), nil
}

// record keeps a finished step's result and removes its throwaway worktree.
// It returns where git runs next: ctx, or the main worktree (mainWorktree)
// where it removed the throwaway one ctx was aimed at.
func (pl *plan) record(ctx context.Context, s *step, result map[string]any, moved map[string]string) context.Context {
	pl.Results[s.Branch] = result
	for b, tip := range moved {
		pl.Moved = append(pl.Moved, b)
		if pl.Signed == nil {
			pl.Signed = map[string]string{}
		}
		pl.Signed[b] = tip
	}
	if s.Temp != "" {
		if main, err := mainWorktree(ctx); err == nil {
			ctx = main
		}
		git.In(ctx).RunLong(nil, "worktree", "remove", s.Temp)
		s.Temp = ""
	}
	return ctx
}

// mainWorktree is ctx with git aimed at the repository's main worktree, so
// nothing runs in a throwaway worktree once it is gone.
func mainWorktree(ctx context.Context) (context.Context, error) {
	main, err := mainWorktreePath(ctx)
	if err != nil {
		return ctx, err
	}
	return git.At(ctx, main), nil
}

// mainWorktreePath is the repository's main worktree, which `git worktree
// list` names first.
func mainWorktreePath(ctx context.Context) (string, error) {
	list, err := git.In(ctx).Run("worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(list, "\n")
	return strings.TrimPrefix(first, "worktree "), nil
}

func (s *step) prepareFork(ctx context.Context, e step) (*pending, error) {

	onto, err := nth(ctx, e.NewFrom, "refs/heads/"+e.Branch, s.Kept)
	if err != nil {
		return nil, err
	}
	if mustTree(ctx, onto) != s.OntoTree {
		return nil, fmt.Errorf("the signed copy of %s's fork point, %s, does not have the files its rehearsal "+
			"had; nothing of %s has been rewritten, so restack it by hand", s.Branch, onto, s.Branch)
	}
	before, err := localBranches(ctx)
	if err != nil {
		return nil, err
	}
	tip := "refs/heads/" + s.Branch
	p := &pending{Branch: s.Branch, Start: onto, Onto: onto, Fork: s.Fork, Fixups: s.Fixups, Shape: s.Shape,
		Before: before, Stacked: stackedIn(ctx, before, s.Branch, s.Fork, tip), Trees: map[string]string{}}
	if p.Lands, err = landings(ctx, before, p.Stacked, s.Fork, s.Fixups); err != nil {
		return nil, err
	}
	for _, b := range append([]string{s.Branch}, p.Stacked...) {
		p.Trees[b] = mustTree(ctx, before[b])
	}
	s.NewFrom = onto
	return p, nil
}

func namedTips(ctx context.Context, names []string, before map[string]string) ([]string, []string, error) {
	var named []string
	for _, n := range names {
		if _, ok := before[n]; !ok {
			return nil, nil, refuse("there is no local branch %s", n)
		}
		if !slices.Contains(named, n) {
			named = append(named, n)
		}
	}
	// A branch inside another named branch's stack moves with it.
	var tips []string
	for _, n := range named {
		inside := false
		for _, m := range named {
			if m != n && git.In(ctx).OK("merge-base", "--is-ancestor", before[n], before[m]) && (before[n] != before[m] || m < n) {
				inside = true
			}
		}
		if !inside {
			tips = append(tips, n)
		}
	}
	return named, tips, nil
}

func prepareStep(ctx context.Context, t, base string, before map[string]string, previous []step) (*step, int, error) {
	s := step{Branch: t, From: -1, tip: before[t]}
	var err error
	b := base
	if b == "" {
		if b, err = DefaultBase(ctx, t); err != nil {
			return nil, 0, err
		}
	}
	start, _, err := RangeStart(ctx, b, s.tip, false)
	if err != nil {
		return nil, 0, err
	}
	if start == "" {
		return nil, 0, nil
	}
	if s.from, err = git.In(ctx).Run("rev-parse", start); err != nil {
		return nil, 0, err
	}
	s.findFork(ctx, previous)
	if merges, _ := git.In(ctx).Run("rev-list", "--merges", s.from+".."+s.tip); merges != "" {
		return nil, 0, refuse("%s's commits to sign include merges, which re-signing would flatten; sign them by hand", t)
	}
	if err := lintMessages(ctx, t, s.from, s.tip); err != nil {
		return nil, 0, err
	}
	var signs int
	if s.From < 0 {
		s.Base = b
		if signs, err = rehearseStep(ctx, &s); err != nil {
			return nil, 0, err
		}
	} else if signs, err = rehearseFork(ctx, &s, &previous[s.From]); err != nil {
		return nil, 0, err
	}
	return &s, signs, nil
}

func (s *step) findFork(ctx context.Context, previous []step) {
	for i, e := range previous {
		m, err := git.In(ctx).Run("merge-base", s.tip, e.tip)
		if err != nil || git.In(ctx).OK("merge-base", "--is-ancestor", m, e.from) {
			continue
		}
		if s.From < 0 || git.In(ctx).OK("merge-base", "--is-ancestor", s.from, m) {
			s.From, s.from = i, m
		}
	}
}

func (s *step) checkWorktrees(ctx context.Context, stacked []string, where map[string]checkout) error {
	if c, ok := where[s.Branch]; ok {
		if err := checkClean(ctx, c, true); err != nil {
			return err
		}
		s.Dir = c.path
	}
	for _, m := range stacked {
		if c, ok := where[m]; ok {
			if err := checkClean(ctx, c, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// preparePush plans the pushes after the steps: it returns how many
// branches go to how many distinct push URLs, one touch each, and the
// plan's lines for them.
func (pl *plan) preparePush(ctx context.Context, named, moving []string, base string) (int, int, []string, error) {
	if !pl.Push && !pl.SetUpstream {
		return 0, 0, nil, nil
	}
	var err error
	var lines []string
	var unmoved []string
	for _, n := range named {
		if !slices.Contains(moving, n) {
			unmoved = append(unmoved, n)
		}
	}
	if pl.Unmoved, pl.Held, err = unpushed(ctx, unmoved, base, pl.SetUpstream, "run the pass again"); err != nil {
		return 0, 0, nil, err
	}
	byRemote, skipped, err := pushTargets(ctx, slices.Concat(moving, pl.Unmoved), pl.SetUpstream, "run the pass again")
	if err != nil {
		return 0, 0, nil, err
	}
	if err := sshmux.Check(ctx, "run the pass again"); err != nil {
		return 0, 0, nil, err
	}
	pushBranches, urls := pushShare(ctx, byRemote)
	remotes := make([]string, 0, len(byRemote))
	for r := range byRemote {
		remotes = append(remotes, r)
	}
	sort.Strings(remotes)
	for _, r := range remotes {
		var bs []string
		for _, t := range byRemote[r] {
			bs = append(bs, t.branch)
		}
		sort.Strings(bs)
		listed, _ := pushURLs(ctx, r, "")
		n := len(slices.Compact(slices.Sorted(slices.Values(listed))))
		lines = append(lines, fmt.Sprintf("push to %s (%d URL(s)): %s", r, n, strings.Join(bs, ", ")))
	}
	for _, b := range slices.Sorted(maps.Keys(skipped)) {
		lines = append(lines, fmt.Sprintf("%s: not pushed, no upstream", b))
	}
	for _, b := range slices.Sorted(maps.Keys(pl.Held)) {
		lines = append(lines, fmt.Sprintf("%s: %s", b, pl.Held[b]))
	}
	return pushBranches, urls, lines, nil
}

func (pl *plan) preparePending(ctx context.Context, s *step) (*pending, map[string]string, error) {
	var p *pending
	var err error
	if s.From < 0 {
		var early map[string]string
		if p, early, err = prepare(ctx, s.Branch, s.Base); err != nil {
			return nil, nil, err
		}
		if early != nil {
			return nil, early, nil
		}
		s.NewFrom = p.Start
	} else {
		if p, err = s.prepareFork(ctx, pl.Steps[s.From]); err != nil {
			return nil, nil, err
		}
	}
	return p, nil, nil
}

func (pl *plan) push(ctx context.Context) (map[string]string, error) {
	branches := slices.Sorted(slices.Values(append(pl.Moved, pl.Unmoved...)))
	pushed, err := pushAll(ctx, pl.Key, pushes{Branches: slices.Compact(branches), SetUpstream: pl.SetUpstream, Squash: pl.Squash,
		Unsquashed: pl.Unsquashed, Backups: pl.Backups, Signed: pl.Signed, Rewrites: pl.Rewrites})
	if err != nil {
		return nil, err
	}
	for b, why := range pl.Held {
		if _, ok := pushed[b]; !ok {
			pushed[b] = why
		}
	}
	return pushed, nil
}

// stacked lists the branches s moves, refusing unless each can be moved.
func (s *step) stacked(ctx context.Context, before map[string]string, where map[string]checkout) ([]string, error) {
	stacked := stackedIn(ctx, before, s.Branch, s.from, s.tip)
	if err := inProgress(ctx, append([]string{s.Branch}, stacked...)); err != nil {
		return nil, err
	}
	return stacked, s.checkWorktrees(ctx, stacked, where)
}
