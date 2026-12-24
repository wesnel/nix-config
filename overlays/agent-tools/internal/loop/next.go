package loop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/signpass"
)

// NextStep is a branch's publication step, as agent-pr publication-status reports it. Its
// type is the branch's state: Done, ToOpen, ToSign, ToPush or Blocked, each
// with Kind naming it in the JSON.
type NextStep interface {
	text() string
}

// Done: publication is complete, for Why; PR is the open pull request, if any.
type Done struct {
	Kind   string `json:"kind"` // "complete"
	Branch string `json:"branch"`
	Why    string `json:"why"`
	PR     int    `json:"pr,omitempty"`
}

// ToOpen: the session opens the branch's draft pull request with Command,
// once it has written the title and the description's file.
type ToOpen struct {
	Kind     string `json:"kind"` // "open"
	Branch   string `json:"branch"`
	Why      string `json:"why"`
	Command  string `json:"command"`
	OnGitHub bool   `json:"onGitHub"`
}

// ToSign: the operator signs the branch's commits and pushes them with
// Command, whose ID the session mints first with Notify. Bodiless is the
// subject of each fixup! commit the pass would sign with no body, which
// review would read with nothing to say what it changes or why.
type ToSign struct {
	Kind     string   `json:"kind"` // "sign"
	Branch   string   `json:"branch"`
	Why      string   `json:"why"`
	Command  string   `json:"command"`
	Notify   string   `json:"notify"`
	PR       int      `json:"pr,omitempty"`
	Bodiless []string `json:"bodiless,omitempty"`
}

// ToPush: the operator pushes the branch, signed already, with Command; when
// that is a sign-pass, Notify mints its ID first.
type ToPush struct {
	Kind    string `json:"kind"` // "push"
	Branch  string `json:"branch"`
	Why     string `json:"why"`
	Command string `json:"command"`
	Notify  string `json:"notify,omitempty"`
	PR      int    `json:"pr,omitempty"`
}

// Blocked: no step can be taken until what Why says is done.
type Blocked struct {
	Kind   string `json:"kind"` // "blocked"
	Branch string `json:"branch"`
	Why    string `json:"why"`
}

func (s Done) text() string    { return s.Branch + ": publication complete: " + s.Why + "\n" }
func (s Blocked) text() string { return s.Branch + ": blocked: " + s.Why + "\n" }
func (s ToOpen) text() string {
	return fmt.Sprintf("%s: open: %s; open its draft pull request:\n  %s\n", s.Branch, s.Why, s.Command)
}
func (s ToSign) text() string {
	text := fmt.Sprintf("%s: sign: %s; mint the ID, then hand the operator the pass:\n  %s\n  %s\n", s.Branch, s.Why, s.Notify, s.Command)
	if n := len(s.Bodiless); n > 0 {
		noun := "fixup"
		if n > 1 {
			noun = "fixups"
		}
		text += fmt.Sprintf("  warning: %d %s with no body: %s; before handing over the pass, describe them, and outside a review loop regroup them, as the signing-pass skill's Commits says\n",
			n, noun, strings.Join(s.Bodiless, "; "))
	}
	return text
}
func (s ToPush) text() string {
	if s.Notify == "" {
		return fmt.Sprintf("%s: push: %s; hand the operator:\n  %s\n", s.Branch, s.Why, s.Command)
	}
	return fmt.Sprintf("%s: push: %s; mint the ID, then hand the operator the pass:\n  %s\n  %s\n", s.Branch, s.Why, s.Notify, s.Command)
}

// FormatNext is steps as agent-pr publication-status prints them without --json.
func FormatNext(steps []NextStep) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString(s.text())
	}
	return b.String()
}

// Next is the single next step for each of branches (default: the current
// branch), from what this repository and GitHub hold now. It only reads, so
// the guard runs it as a read: where the branch starts and what is left to
// sign come from the signing pass (signpass.DefaultBase,
// signpass.RangeStart), where a pass pushes it from signpass.DestinationOf,
// the worktree the pass runs in from worktrees, GitHub's branch and pull request from viewRemote, and whether open would
// take it from planOpen, Open's dry run. It runs no signature verifier,
// which writes in its home: a push it proposes is checked by the pass
// (signpass.OperatorSigned), and a branch already on GitHub it opens only
// with every commit signed in the protected operator profile's format
// (operatorFormatSigned), which open proves before it opens. A branch
// GitHub lacks is opened unsigned.
// Policy refusals become the branch's Blocked step rather than an error.
func Next(ctx context.Context, branches []string) ([]NextStep, error) {
	return nextSteps(ctx, branches, readApprovals)
}

// nextSteps is Next, reading pull requests' approvals with read.
func nextSteps(ctx context.Context, branches []string, read approvalsReader) ([]NextStep, error) {
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	if len(branches) == 0 {
		b, err := currentBranch(ctx)
		if err != nil {
			return nil, err
		}
		branches = []string{b}
	}
	run := &stackReads{read: read, approved: map[int]prApproval{}, prs: map[string]int{}}
	// worktrees reads git's worktree list once per call, and only when a
	// step needs it.
	var list *signpass.Worktrees
	worktrees := func() (*signpass.Worktrees, error) {
		if list != nil {
			return list, nil
		}
		var err error
		list, err = signpass.ListWorktrees(ctx)
		return list, err
	}
	var steps []NextStep
	for _, b := range branches {
		run.row = len(steps)
		step, err := next(ctx, repo, run, b, worktrees)
		var r Refusal
		if errors.As(err, &r) {
			step, err = Blocked{Kind: "blocked", Branch: b, Why: r.Error()}, nil
		}
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	// A later row may have read, for a stack member, another pull request
	// than the one whose approval an earlier row's squash counted.
	for _, s := range run.squashes {
		if waiting := run.waiting(s.order); len(waiting) > 0 {
			steps[s.row] = awaitingApproval(s.branch, s.pr, waiting)
		}
	}
	return steps, nil
}

// next is branch's step, or the refusal that blocks it.
func next(ctx context.Context, repo *Repo, run *stackReads, branch string, worktrees func() (*signpass.Worktrees, error)) (NextStep, error) {
	tip, err := git.In(ctx).Run("rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if err != nil {
		return nil, refuse("no local branch %s; name a branch that `git branch --list` shows", branch)
	}
	base, err := signpass.DefaultBase(ctx, branch)
	if err != nil {
		return nil, err
	}
	n, err := git.In(ctx).Run("rev-list", "--count", base+".."+tip)
	if err != nil {
		return nil, err
	}
	empty := n == "0"
	start, folds, err := signpass.RangeStart(ctx, base, tip, false)
	if err != nil {
		return nil, err
	}
	unsigned := start != ""
	view, err := viewRemote(ctx, repo, branch, repo.Default)
	if err != nil {
		return nil, err
	}
	onGitHub := view.Heads[branch]
	pr, err := ownPR(repo, view, branch)
	if err != nil {
		return nil, err
	}
	run.prs[branch] = pr
	if empty && (onGitHub == "" || onGitHub == tip) {
		return Done{Kind: "complete", Branch: branch, Why: "it has no commits since it left the default branch"}, nil
	}
	// gap is why the operator's push, not agent-pr open, creates the
	// branch on GitHub; nextOpen gives none with a step or an error.
	var gap string
	if onGitHub == "" || onGitHub == tip && pr == 0 {
		var step NextStep
		if step, gap, err = nextOpen(ctx, repo, view, branch); gap == "" {
			return step, err
		}
	}

	dest, err := nextDestination(ctx, branch, onGitHub, tip)
	if err != nil {
		return nil, err
	}
	if empty {
		return Done{Kind: "complete", Branch: branch, Why: "it has no commits since it left the default branch"}, nil
	}
	if !unsigned && onGitHub == tip && !folds {
		return Done{Kind: "complete", Branch: branch, Why: fmt.Sprintf("GitHub has its signed tip, in #%d", pr), PR: pr}, nil
	}
	where, err := passWorktree(worktrees, branch)
	if err != nil {
		return nil, err
	}
	pass := fmt.Sprintf("git sign-pass -C %s %s --notify ID %s", shellQuote(where), dest.Flag, shellQuote(branch))
	notify := "agent-plan sign-id --branch " + shellQuote(branch)
	switch {
	case unsigned:
		return nextSign(ctx, ToSign{Kind: "sign", Branch: branch, Why: cmp.Or(gap, "it has commits to sign"), Command: pass, Notify: notify, PR: pr}, start, tip)
	case onGitHub == tip:
		return nextSquash(ctx, repo, run, branch, pr, dest, where)
	default:
		return ToPush{Kind: "push", Branch: branch, Why: cmp.Or(gap, "GitHub is behind its signed tip"), Command: pass, Notify: notify, PR: pr}, nil
	}
}

// ownPR is the number of branch's open pull request in view, 0 for none.
// Every incomplete step pushes to the pull request's branch, which the
// loop does only to the viewer's own, so another's is refused.
func ownPR(repo *Repo, view *remoteView, branch string) (int, error) {
	if view.PRs[branch] == nil {
		return 0, nil
	}
	p, err := checkBranch(repo, view.PRs, branch)
	if err != nil {
		return 0, err
	}
	return p.Number, nil
}

// nextSign is step with the fixups in start..tip that have no body.
func nextSign(ctx context.Context, step ToSign, start, tip string) (NextStep, error) {
	bodiless, err := bodilessFixups(ctx, start, tip)
	if err != nil {
		return nil, err
	}
	step.Bodiless = bodiless
	return step, nil
}

// bodilessFixups is the subject of each fixup! commit in start..tip whose
// message says nothing beyond its subject and trailers, in one git log.
func bodilessFixups(ctx context.Context, start, tip string) ([]string, error) {
	commits, err := commitsBetween(ctx, start, tip)
	if err != nil {
		return nil, err
	}
	var bodiless []string
	for _, c := range commits {
		if kind, _ := fold(c.Message); kind == history.Fixup && history.Body(c.Message) == "" {
			bodiless = append(bodiless, subject(c.Message))
		}
	}
	return bodiless, nil
}

// passWorktree is the worktree a pass of branch runs in, from the listing
// worktrees reads (signpass.Worktrees.Of).
func passWorktree(worktrees func() (*signpass.Worktrees, error), branch string) (string, error) {
	list, err := worktrees()
	if err != nil {
		return "", err
	}
	return list.Of(branch)
}

// nextSquash is the step of branch, signed and on GitHub at its tip in pull
// request pr, while it holds fixup!, amend! or squash! commits, which review
// reads as chunks: complete until every pull request of its stack is
// approved at its head, and then the operator's git sign-pass --squash,
// which folds them for the whole stack at once, top branches named, run in
// the worktree top. It hands over no squash when the listing of open pull
// requests is cut short, since an unlisted one could be a branch above
// those listed, which a squash naming the listed tops would strand. The
// command expects each branch of the stack at the head its approval is of
// (git sign-pass --expect), which the pass checks against the local branch
// before it touches the key, so a branch that moves after its approval is
// read, during this run or after it, is not squashed. The approvals are
// read once a run, so each counts only for the pull request its branch's
// own step reads, which nextSteps checks again once the steps after this
// one have read theirs.
func nextSquash(ctx context.Context, repo *Repo, run *stackReads, branch string, pr int, dest signpass.Destination, top string) (NextStep, error) {
	prs, err := run.openPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	if _, err := checkBranch(repo, prs.byHead, branch); err != nil {
		return nil, err
	}
	if prs.count > len(prs.byHead) {
		return nil, refuse("GitHub lists %d of %d open pull requests by %s, so the stack of #%d may hold more; "+
			"its fixups stay until the squash can see the whole stack", len(prs.byHead), prs.count, repo.Viewer, pr)
	}
	order := stackOrder(prs.byHead, branch)
	numbers := make([]int, len(order))
	for i, b := range order {
		numbers[i] = prs.byHead[b].Number
	}
	if err := run.approvals(ctx, repo, numbers); err != nil {
		return nil, err
	}
	if waiting := run.waiting(order); len(waiting) > 0 {
		return awaitingApproval(branch, pr, waiting), nil
	}
	var tops []string
	for _, b := range order {
		if !slices.ContainsFunc(order, func(c string) bool { return prs.byHead[c].BaseRefName == b }) {
			tops = append(tops, b)
		}
	}
	if dest.Flag != "--push" {
		return nil, refuse("%s has no upstream of its own name, which `git sign-pass --squash` pushes to; run "+
			"`git branch --set-upstream-to=%s/%s %s`, then run `agent-pr publication-status` again",
			branch, shellQuote(dest.Remote), shellQuote(branch), shellQuote(branch))
	}
	quoted := make([]string, len(tops))
	notify := "agent-plan sign-id"
	for i, b := range tops {
		quoted[i] = shellQuote(b)
		notify += " --branch " + quoted[i]
	}
	var expect strings.Builder
	for i, b := range order {
		expect.WriteString(" --expect " + shellQuote(b+"="+run.approved[numbers[i]].Head))
	}
	run.squashes = append(run.squashes, squashRow{row: run.row, branch: branch, pr: pr, order: order})
	return ToSign{Kind: "sign", Branch: branch, PR: pr, Notify: notify,
		Why: "every pull request of its stack is approved at its head, so its fixups are folded",
		Command: fmt.Sprintf("git sign-pass -C %s --push --squash%s --notify ID %s", shellQuote(top), expect.String(),
			strings.Join(quoted, " "))}, nil
}

// prApproval is what GitHub says of a pull request's approval: its head
// commit, its review decision ("" where its base requires no review), its
// state (OPEN, CLOSED or MERGED), and the commits that the latest reviews
// approving it, one per user with write access, are of.
type prApproval struct {
	Head, Decision, State string
	Approved              []string
}

// atHead is whether the pull request is approved at its current head: it is
// open, its review decision, if its base requires review, is APPROVED, and
// the latest review of someone with write access is an approval of the head
// commit. A closed one's approval counts for no pull request, since an open
// one that replaced it at the same head was not reviewed.
func (a prApproval) atHead() bool {
	if a.Head == "" || a.State != "OPEN" || a.Decision != "" && a.Decision != "APPROVED" {
		return false
	}
	return slices.Contains(a.Approved, a.Head)
}

// approvalsReader reads the approvals of the pull requests numbered in
// repo, by number; one missing from GitHub is missing from the map.
type approvalsReader func(ctx context.Context, repo *Repo, numbers []int) (map[int]prApproval, error)

// readApprovals is the approvalsReader that asks GitHub, in one query
// whatever the count. A pull request with more writers' reviews than one
// page holds gets no approved commits, since a review left unread could
// request changes.
func readApprovals(ctx context.Context, repo *Repo, numbers []int) (map[int]prApproval, error) {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	var fields strings.Builder
	for _, n := range numbers {
		fmt.Fprintf(&fields, `pr%d: pullRequest(number: %d) { headRefOid state reviewDecision
			latestOpinionatedReviews(first: 100, writersOnly: true) { nodes { state commit { oid } } pageInfo { hasNextPage } } }
		`, n, n)
	}
	var data struct {
		Repository map[string]*struct {
			HeadRefOid, State, ReviewDecision string
			LatestOpinionatedReviews          struct {
				Nodes []struct {
					State  string
					Commit *struct{ Oid string }
				}
				PageInfo struct{ HasNextPage bool }
			}
		}
	}
	err := graphQL(ctx, `query($owner: String!, $name: String!) {
		repository(owner: $owner, name: $name) { `+fields.String()+` }
	}`, map[string]any{"owner": owner, "name": name}, &data)
	if err != nil {
		return nil, err
	}
	got := map[int]prApproval{}
	for _, n := range numbers {
		p := data.Repository[fmt.Sprintf("pr%d", n)]
		if p == nil {
			continue
		}
		a := prApproval{Head: p.HeadRefOid, Decision: p.ReviewDecision, State: p.State}
		if p.LatestOpinionatedReviews.PageInfo.HasNextPage {
			got[n] = a
			continue
		}
		for _, r := range p.LatestOpinionatedReviews.Nodes {
			if r.State == "APPROVED" && r.Commit != nil {
				a.Approved = append(a.Approved, r.Commit.Oid)
			}
		}
		got[n] = a
	}
	return got, nil
}

// awaitingApproval is branch's step, in pull request pr, while the pull
// requests waiting of its stack are not approved at their heads.
func awaitingApproval(branch string, pr int, waiting []string) Done {
	return Done{Kind: "complete", Branch: branch, PR: pr, Why: fmt.Sprintf("GitHub has its signed tip, in #%d, "+
		"whose fixups stay until %s is approved at its head", pr, strings.Join(waiting, " and "))}
}

// stackReads is what one run of Next reads of GitHub for its squashes,
// each once however many branches it names: the viewer's open pull
// requests, and each pull request's approval, read with read. It keeps
// the number of the pull request each branch's step read for it (0 for
// none), and each squash handed over, by its row, the index of its step, so
// that a squash whose stack a later step finds in another pull request is
// withdrawn.
type stackReads struct {
	read     approvalsReader
	listed   *prListing
	approved map[int]prApproval
	prs      map[string]int
	row      int
	squashes []squashRow
}

// squashRow is the squash handed over at step row, for branch in pull
// request pr, of the stack order.
type squashRow struct {
	row    int
	branch string
	pr     int
	order  []string
}

// waiting is each pull request of the stack order, by its number, not
// approved at the head read with its approval. A branch whose step read
// another pull request than the listing, or none, waits on that one, whose
// approval was not read.
func (s *stackReads) waiting(order []string) []string {
	var waiting []string
	for _, b := range order {
		n := s.listed.byHead[b].Number
		if viewed, stepped := s.prs[b]; stepped && viewed != n {
			if viewed == 0 {
				waiting = append(waiting, "a pull request of "+b)
			} else {
				waiting = append(waiting, fmt.Sprintf("#%d", viewed))
			}
			continue
		}
		if !s.approved[n].atHead() {
			waiting = append(waiting, fmt.Sprintf("#%d", n))
		}
	}
	return waiting
}

func (s *stackReads) openPRs(ctx context.Context, repo *Repo) (*prListing, error) {
	if s.listed == nil {
		listed, err := listOpenPRs(ctx, repo)
		if err != nil {
			return nil, err
		}
		s.listed = listed
	}
	return s.listed, nil
}

// approvals reads the approval of each of numbers not read already, in one
// call of s.read.
func (s *stackReads) approvals(ctx context.Context, repo *Repo, numbers []int) error {
	var unread []int
	for _, n := range numbers {
		if _, ok := s.approved[n]; !ok {
			unread = append(unread, n)
		}
	}
	if len(unread) > 0 {
		got, err := s.read(ctx, repo, unread)
		if err != nil {
			return err
		}
		for _, n := range unread {
			s.approved[n] = got[n]
		}
	}
	return nil
}

func nextDestination(ctx context.Context, branch, onGitHub, tip string) (signpass.Destination, error) {
	retry := "run `agent-pr publication-status` again"
	dest, err := signpass.DestinationOf(ctx, branch, retry)
	if err != nil {
		return dest, err
	}
	if dest.Tracking != onGitHub {
		return dest, refuse("%s/%s is at %.12s here but GitHub has %s at %.12s; run `git fetch %s %s`, then %s",
			dest.Remote, branch, dest.Tracking, branch, onGitHub, shellQuote(dest.Remote), shellQuote(branch), retry)
	}
	if onGitHub != "" && onGitHub != tip && !git.In(ctx).OK("merge-base", "--is-ancestor", onGitHub, tip) {
		return dest, refuse("GitHub's %s, at %.12s, has history the local branch does not contain; fetch with "+
			"`git fetch %s %s`, then reconcile the histories by hand and %s", branch, onGitHub,
			shellQuote(dest.Remote), shellQuote(branch), retry)
	}
	return dest, nil
}

// nextOpen is the open step for branch, or, with no step, why agent-pr
// open could not create it on GitHub, which the operator's push can.
func nextOpen(ctx context.Context, repo *Repo, view *remoteView, branch string) (NextStep, string, error) {
	o, err := planOpen(ctx, repo, view, branch, repo.Default, operatorFormatSigned)
	if err != nil {
		return nil, "", err
	}
	why := "GitHub does not have it"
	if o.onGitHub {
		why = "GitHub has it at its tip, with no pull request"
	} else if gap := workflowGap(ctx, o); gap != "" {
		return nil, gap, nil
	}
	return ToOpen{Kind: "open", Branch: branch, Why: why, OnGitHub: o.onGitHub,
		Command: "agent-pr open --title TITLE --body-file FILE " + shellQuote(branch)}, "", nil
}

// workflowGap is why GitHub would refuse agent-pr open's createRef for o, a
// branch GitHub lacks, or "" where it would not. GitHub refuses a token
// without the workflow scope a branch whose new commits change a file under
// .github/workflows/, and a token it lists no scopes for may lack it. A
// failure to tell is a reason too: the operator's push creates the branch
// whatever it changes, and the other branches keep their steps.
func workflowGap(ctx context.Context, o *opening) string {
	// :(top) anchors the pathspec at the top of the tree; git reads a bare
	// one from the directory the command runs in. --full-history walks a
	// merge's every parent: git's default follows only a parent the merge
	// is TREESAME to, which skips a side line whose workflow change a later
	// commit or the merge (-s ours) undid, and GitHub still checks it.
	args := append(append([]string{"rev-list", "-1", "--full-history", o.local, "--not"}, o.known...), "--", ":(top).github/workflows/")
	// A caller's GIT_LITERAL_PATHSPECS=1 would make git read ":(top)" as
	// part of a path, which matches nothing, and the step say open.
	changed, err := git.In(ctx).RunEnv([]string{"GIT_LITERAL_PATHSPECS=0"}, args...)
	if err != nil {
		return fmt.Sprintf("GitHub does not have it, and finding whether its new commits change .github/workflows/ failed (%v), "+
			"so the operator's push creates it", err)
	}
	if changed == "" {
		return ""
	}
	granted, known, err := scopes(ctx)
	if known && slices.Contains(granted, "workflow") && err == nil {
		return ""
	}
	lack := "agent-pr's GitHub token lacks the workflow scope"
	switch {
	case err != nil:
		lack = fmt.Sprintf("reading agent-pr's GitHub token's scopes failed (%v), so it may lack the workflow scope", err)
	case !known:
		lack = "GitHub lists no scopes for agent-pr's GitHub token, which may lack the workflow scope"
	}
	return fmt.Sprintf("GitHub does not have it, and its commit %.12s changes .github/workflows/; %s, "+
		"without which GitHub refuses to create the branch, so the operator's push creates it", changed, lack)
}
