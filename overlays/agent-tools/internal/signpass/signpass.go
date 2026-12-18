// Package signpass re-signs a branch's unsigned commits with the hardware
// key, for any repository and any workflow. It signs fixup!, amend! and
// squash! commits as commits of their own, and with Options.Squash folds
// them into the commits they name first.
package signpass

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/refusal"
	"github.com/wesnel/agent-tools/internal/sshmux"
)

// BackupRef holds each branch's unsigned tip while a pass is in progress.
const BackupRef = "refs/sign-pass/backup/"

var refuse = refusal.New

// pending is a signing pass that has started and not finished, so --resume can
// verify and push it.
type pending struct {
	Branch string            `json:"branch"`
	Start  string            `json:"start"` // parent of the oldest commit re-signed
	Shape  []string          `json:"shape"` // tree, author and message per commit, when nothing is squashed
	Before map[string]string `json:"before"`
	// When the rebase squashes fixups, which only a pass an earlier build
	// started does: the commits that remain. Trees are the files of the
	// branches in the range, which the pass changes only by folding into a
	// branch's commits fixups it does not contain: on a branch below the
	// tip, or on any branch of a fork's later child. They stay so --resume
	// can finish such a pass.
	Squash bool              `json:"squash,omitempty"`
	Kept   []history.Commit  `json:"kept,omitempty"`
	Trees  map[string]string `json:"trees,omitempty"`
	// Stacked are the other branches inside the range, which must all move.
	Stacked []string `json:"stacked,omitempty"`
	// Lands is where each stacked branch belongs once the pass is done: the
	// Lands[b]-th commit after Start (see landings).
	Lands map[string]int `json:"lands,omitempty"`
	// Worktrees are where stacked branches are checked out, by branch. Each is
	// detached for the rebase, since --update-refs skips a branch checked out
	// anywhere, and switched back to its branch afterwards.
	Worktrees map[string]string `json:"worktrees,omitempty"`
	// Dir is the worktree the rebase runs in.
	Dir string `json:"dir"`
	// GitPID is the process ID of the last git the pass started there
	// (marking).
	GitPID int `json:"gitPid,omitempty"`
	// For a fork's later child (see plan): the rebase replays Fork..Branch onto
	// Onto, the signed copy of Fork, autosquashing when Fixups, and Shape is
	// what the unsigned rehearsal of that produced. Start is then Onto.
	Onto   string `json:"onto,omitempty"`
	Fork   string `json:"fork,omitempty"`
	Fixups bool   `json:"fixups,omitempty"`
	// Plan is the rest of a multi-branch pass, which --resume carries on with.
	Plan *plan `json:"plan,omitempty"`
	// Unsquashed names, by branch, the ref holding its tip from before
	// squashFirst folded it; its push, resumed or not, checks every URL as
	// a squash's must (pushes.Squash).
	Unsquashed map[string]string `json:"unsquashed,omitempty"`
	// Backups are the earlier copies those refs held (pushes.Backups).
	Backups map[string]string `json:"backups,omitempty"`

	// The push flags this run of a single-branch pass has, which the command
	// it prints for resuming repeats.
	push, setUpstream bool
	// rewrites are what finish left for the push to record (pushes.Rewrites).
	rewrites []commitRewrites
}

// resume is the command that resumes p.
func (p *pending) resume(ctx context.Context) string {
	if p.Plan != nil {
		return resumeCommand(ctx, p.Branch, p.Plan.Push, p.Plan.SetUpstream)
	}
	return resumeCommand(ctx, p.Branch, p.push, p.setUpstream)
}

// checkout is another worktree's branch: checked out there, or being rebased
// or bisected there (busy), which --update-refs skips either way.
type checkout struct {
	path, branch string
	busy         bool
	// gone is a worktree whose directory is missing, which git lists
	// until `git worktree prune`, and keeps listing while it is locked,
	// as one on an unmounted volume is.
	gone bool
}

// otherCheckouts lists the branches every worktree but this one holds.
func otherCheckouts(ctx context.Context) ([]checkout, error) {
	here, err := git.In(ctx).Toplevel()
	if err != nil {
		return nil, err
	}
	here, _ = filepath.EvalSymlinks(here)
	all, err := checkouts(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(c checkout) bool {
		resolved, _ := filepath.EvalSymlinks(c.path)
		return resolved == here
	}), nil
}

// Worktrees is one reading of `git worktree list`, read once for every
// branch a command names.
type Worktrees struct {
	main string
	held map[string]checkout
}

// ListWorktrees reads the repository's worktrees.
func ListWorktrees(ctx context.Context) (*Worktrees, error) {
	list, err := git.In(ctx).Run("worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return &Worktrees{main: firstWorktree(list), held: held(parseCheckouts(ctx, list))}, nil
}

// Of is the worktree a pass of branch runs in, for the `-C` of a command
// handed to the operator: the one Plan runs it in, from the same map, and
// the repository's main worktree when no worktree has branch. It refuses
// as Plan does (holder) while a worktree holding branch is gone.
func (w *Worktrees) Of(branch string) (string, error) {
	c, ok, err := holder(w.held, branch)
	if err != nil {
		return "", err
	}
	if ok {
		return c.path, nil
	}
	return w.main, nil
}

// held maps each branch to the worktree holding it that a pass runs it in,
// the last git lists, or to one that is gone while any is, for holder to
// refuse.
func held(all []checkout) map[string]checkout {
	where := map[string]checkout{}
	for _, c := range all {
		if prev, ok := where[c.branch]; ok && prev.gone {
			continue
		}
		where[c.branch] = c
	}
	return where
}

// holder is the worktree where, from held, has branch in, if any. It
// refuses a worktree whose directory is gone: git keeps the branch checked
// out there until its record is pruned, so the pass can neither enter it
// nor check the branch out anywhere else.
func holder(where map[string]checkout, branch string) (checkout, bool, error) {
	c, ok := where[branch]
	if ok && c.gone {
		return c, ok, refuse("%s is checked out in %s, whose directory is gone; run `git worktree prune` (after `git worktree unlock %s` if git lists it locked), then run this again", branch, c.path, c.path)
	}
	return c, ok, nil
}

// firstWorktree is the repository's main worktree, which list, `git
// worktree list --porcelain`'s output, names first.
func firstWorktree(list string) string {
	first, _, _ := strings.Cut(list, "\n")
	return strings.TrimPrefix(first, "worktree ")
}

// checkouts lists the branches every worktree holds.
func checkouts(ctx context.Context) ([]checkout, error) {
	list, err := git.In(ctx).Run("worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseCheckouts(ctx, list), nil
}

// parseCheckouts reads list, `git worktree list --porcelain`'s output.
func parseCheckouts(ctx context.Context, list string) []checkout {
	var found []checkout
	for _, block := range strings.Split(list, "\n\n") {
		var c checkout
		detached := false
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "worktree "); ok {
				c.path = v
			}
			if v, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
				c.branch = v
			}
			detached = detached || line == "detached"
			c.gone = c.gone || strings.HasPrefix(line, "prunable")
		}
		if c.path == "" {
			continue
		}
		if fi, err := os.Stat(c.path); err != nil || !fi.IsDir() {
			c.gone = true
		}
		if detached {
			c.branch, c.busy = busyBranch(ctx, c.path), true
		}
		if c.branch != "" {
			found = append(found, c)
		}
	}
	return found
}

// busyBranch is the branch a detached worktree is rebasing or bisecting, if
// any; git lists such a worktree as detached but still counts the branch as
// checked out there.
func busyBranch(ctx context.Context, path string) string {
	for _, name := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "BISECT_START"} {
		file, err := git.In(ctx).Run("-C", path, "rev-parse", "--path-format=absolute", "--git-path", name)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		b := strings.TrimPrefix(strings.TrimSpace(string(data)), "refs/heads/")
		if git.In(ctx).OK("-C", path, "rev-parse", "--verify", "-q", "refs/heads/"+b) {
			return b
		}
	}
	return ""
}

// detach takes each stacked branch's worktree off its branch, at the same
// commit, so the rebase can move the branch. The worktrees must be clean:
// a change or an untracked file there could make switching back fail once
// keys have been touched. Ignored files may stay; reattach checks
// that none is in the way.
func detach(ctx context.Context, p *pending, checkouts []checkout) error {
	var mine []checkout
	for _, c := range checkouts {
		if !slices.Contains(p.Stacked, c.branch) {
			continue
		}
		if c.busy {
			return refuse("%s is being rebased or bisected in %s; finish that first", c.branch, c.path)
		}
		dirty, err := git.In(ctx).Run("-C", c.path, "status", "--porcelain")
		if err != nil {
			return refuse("%s is checked out in %s, which git cannot read: %v", c.branch, c.path, err)
		}
		if dirty != "" {
			return refuse("%s is checked out in %s, which has uncommitted or untracked files; commit them "+
				"(unsigned), stash them or remove them there, then run the pass again", c.branch, c.path)
		}
		mine = append(mine, c)
	}
	p.Worktrees = map[string]string{}
	for _, c := range mine {
		if _, err := git.In(ctx).RunLong(nil, "-C", c.path, "switch", "-q", "--detach"); err != nil {
			reattach(ctx, p)
			return err
		}
		p.Worktrees[c.branch] = c.path
	}
	return nil
}

// reattach switches each detached worktree back to its branch, wherever the
// rebase has moved it. It refuses rather than lose anything: when the
// worktree has left the commit it was detached at, or when the branch's new
// files would land on a file already there.
func reattach(ctx context.Context, p *pending) error {
	branches := make([]string, 0, len(p.Worktrees))
	for b := range p.Worktrees {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	for _, b := range branches {
		path := p.Worktrees[b]
		if head, _ := git.In(ctx).Run("-C", path, "symbolic-ref", "-q", "HEAD"); head == "refs/heads/"+b {
			continue
		}
		if head, _ := git.In(ctx).Run("-C", path, "rev-parse", "HEAD"); head != p.Before[b] {
			return refuse("%s was detached from %s for the pass and is now at %s; switch it back to %s by hand, "+
				"keeping what you need, then run `%s`", path, b, head, b, p.resume(ctx))
		}
		added, err := git.In(ctx).Bytes(nil, "diff", "-z", "--name-only", "--no-renames", "--diff-filter=A", p.Before[b], "refs/heads/"+b)
		if err != nil {
			return err
		}
		for _, f := range strings.Split(string(added), "\x00") {
			if _, err := os.Lstat(filepath.Join(path, f)); f != "" && err == nil {
				return refuse("switching %s back to %s would overwrite %s there; move it away, then run "+
					"`%s`", path, b, f, p.resume(ctx))
			}
		}
		if _, err := git.In(ctx).RunLong(nil, "-C", path, "switch", "-q", b); err != nil {
			return refuse("switching %s back to %s failed (%v); fix that, then run `%s`", path, b, err, p.resume(ctx))
		}
	}
	return nil
}

func stateDir(ctx context.Context) (string, error) {
	common, err := git.In(ctx).Run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(common, "sign-pass"), nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// RangeStart is the parent of the oldest commit the pass has to rewrite: the
// oldest unsigned commit, or, with squash, an older one that a fixup!,
// amend! or squash! folds into; or "" when base..tip has nothing to rewrite.
// It also reports whether base..tip holds anything to fold, whether or not
// it is signed, and refuses a fold whose target is not in base..tip. A
// commit is unsigned when its object has no signature header for the
// repository's object format, the one git reads (gpgsig, or gpgsig-sha256
// in a SHA-256 repository): no verifier runs, so agent-pr next, which only
// reads, can call it.
func RangeStart(ctx context.Context, base, tip string, squash bool) (string, bool, error) {
	commits, err := readRange(ctx, base, tip)
	if err != nil {
		return "", false, err
	}
	oldest, folds := len(commits), false
	for i, c := range commits {
		if c.unsigned && i < oldest {
			oldest = i
		}
		target, err := foldTarget(commits, i)
		if err != nil {
			return "", false, err
		}
		if target >= 0 {
			folds = true
			if squash && target < oldest {
				oldest = target
			}
		}
	}
	if oldest == len(commits) {
		return "", folds, nil
	}
	return commits[oldest].sha + "^", folds, nil
}

type rangeCommit struct {
	sha, subject string
	unsigned     bool
}

// readRange is base..tip, oldest first, each commit unsigned when its object
// has no signature header for the repository's object format (RangeStart).
func readRange(ctx context.Context, base, tip string) ([]rangeCommit, error) {
	format, err := objectGit(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	header := "\ngpgsig "
	if format == "sha256" {
		header = "\ngpgsig-sha256 "
	}
	out, err := objectGit(ctx, "log", "--reverse", "--format=%H%x00%s", base+".."+tip)
	if err != nil {
		return nil, err
	}
	var commits []rangeCommit
	for _, line := range strings.Split(out, "\n") {
		if f := strings.SplitN(line, "\x00", 2); len(f) == 2 {
			raw, err := objectGit(ctx, "cat-file", "commit", f[0])
			if err != nil {
				return nil, err
			}
			headers, _, _ := strings.Cut(raw, "\n\n")
			commits = append(commits, rangeCommit{f[0], f[1], !strings.Contains("\n"+headers, header)})
		}
	}
	return commits, nil
}

func foldTarget(commits []rangeCommit, i int) (int, error) {
	kind, target := history.Fold(commits[i].subject)
	if kind == history.Kept {
		return -1, nil
	}
	for j := i - 1; j >= 0; j-- {
		if k, _ := history.Fold(commits[j].subject); k == history.Kept && commits[j].subject == target {
			return j, nil
		}
	}
	return -1, refuse("%q folds into a commit that is not on this branch; retarget it", commits[i].subject)
}

// rehearseSquash squashes from..tip onto onto (from itself, or a copy of it
// with its files) unsigned in a throwaway worktree, and checks the commits
// that remain and the files at the tip, so a conflict or a change shows up
// before any key touch. It returns the squashed tip.
func rehearseSquash(ctx context.Context, from, onto, tip string, kept []history.Commit) (string, error) {
	head, err := rehearse(ctx, "squashing", "retarget that fixup at a later commit", tip,
		"-i", "--autosquash", "--force-rebase", "--onto", onto, from)
	if err != nil {
		return "", err
	}
	if err := history.Match(ctx, kept, onto, head, tip); err != nil {
		return "", err
	}
	if a, _ := git.In(ctx).Run("rev-parse", head+"^{tree}"); a != mustTree(ctx, tip) {
		return "", refuse("squashing would change the files at %s", tip)
	}
	return head, nil
}

// rehearse runs an unsigned rebase of tip in a throwaway worktree and returns
// where it ends; its commits outlive the worktree. what and fix word a
// refusal.
func rehearse(ctx context.Context, what, fix, tip string, args ...string) (string, error) {
	dir, err := stateDir(ctx)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // holds checkouts of the repository, in its git directory
		return "", err
	}
	scratch, err := os.MkdirTemp(dir, "rehearsal-")
	if err != nil {
		return "", err
	}
	os.Remove(scratch)
	if _, err := git.In(ctx).RunLong(nil, "worktree", "add", "--detach", scratch, tip); err != nil {
		return "", err
	}
	defer func() {
		git.In(ctx).RunLong(nil, "-C", scratch, "rebase", "--abort")
		git.In(ctx).RunLong(nil, "worktree", "remove", "--force", scratch)
	}()
	if _, err := git.In(ctx).RunLong(history.NoEditor, append([]string{"-C", scratch, "-c", "commit.gpgsign=false",
		"-c", "rebase.updateRefs=false", "rebase"}, args...)...); err != nil {
		if m := history.CouldNotApply.FindStringSubmatch(err.Error()); m != nil {
			return "", refuse("%s conflicts at %s %q: %s", what, m[1], m[2], fix)
		}
		return "", refuse("%s failed: %v", what, err)
	}
	return git.In(ctx).Run("-C", scratch, "rev-parse", "HEAD")
}

func mustTree(ctx context.Context, rev string) string {
	tree, _ := git.In(ctx).Run("rev-parse", rev+"^{tree}")
	return tree
}

// save records the pass for --resume and keeps the unsigned tip.
func save(ctx context.Context, p *pending, path, branch string) error {
	if _, err := git.In(ctx).Run("update-ref", BackupRef+branch, "refs/heads/"+branch); err != nil {
		return err
	}
	return writeJSON(path, p)
}

func writeJSON(path string, v any) error {
	data, _ := json.MarshalIndent(v, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // the pass's branches and steps, in the git directory
		return err
	}
	return os.WriteFile(path, data, 0o644) //nolint:gosec // the pass's branches and steps, in the git directory
}

// readJSON reports false when path does not exist.
func readJSON(path string, v any) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, v)
}

// statePath is where a pass on branch keeps its state of one kind: "pending"
// while signing, from the first touch until every commit is verified, and
// "push" from then until its branches are pushed. Each pass has its own, so a
// pass on one branch never waits on another.
func statePath(ctx context.Context, kind, branch string) (string, error) {
	dir, err := stateDir(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, kind, branch+".json"), nil
}

// pushes are the branches a signed pass has still to push and, once the push
// is planned (planPush), each push URL's share of it. Checked are those the
// pass did not move, as unpushed checked them. Squash is set for a pass that
// squashed (Options.Squash), whose push URLs must each hold every branch.
// Unsquashed names, by branch, the ref keeping the tip that the squash
// folded, which reviewers approved: planning the push leases each such
// branch on that tip rather than on its remote-tracking ref, which a fetch
// while signing may have moved. Backups are, by branch, the copies of an
// earlier squash those refs held, which a snapshot refusing the squash
// before any push puts back (unsquash), but only onto a branch still at the
// tip the pass signed, by branch in Signed. Rewrites are the rewrites of
// the squashed branches, which the plans get only once every URL has the
// branches, as an undone squash leaves the commits reviewers saw.
type pushes struct {
	Branches    []string               `json:"branches"`
	SetUpstream bool                   `json:"setUpstream,omitempty"`
	Squash      bool                   `json:"squash,omitempty"`
	Unsquashed  map[string]string      `json:"unsquashed,omitempty"`
	Backups     map[string]string      `json:"backups,omitempty"`
	Signed      map[string]string      `json:"signed,omitempty"`
	Rewrites    []commitRewrites       `json:"rewrites,omitempty"`
	URLs        []urlPush              `json:"urls,omitempty"`
	Skipped     map[string]string      `json:"skipped,omitempty"`
	Checked     map[string]checkedPush `json:"checked,omitempty"`
}

// checkedPush is a branch whose signatures unpushed checked: at Tip, to be
// pushed leased on Lease. Its push goes only from there.
type checkedPush struct {
	Tip   string `json:"tip"`
	Lease string `json:"lease"`
}

// urlPush is what one push URL receives: Refs, one push each, in order, or
// for a squash one atomic push (pushURL), whichever of the remotes sharing
// the URL each tracks. Remote is the first of those remotes, and the remote
// of each ref that names none, as state saved before refs named theirs has
// it. Done is set once the URL has them all. NeedsSnapshot is set only for
// new plans; false, including in legacy state, preserves the saved Old.
type urlPush struct {
	Remote        string    `json:"remote"`
	URL           string    `json:"url"`
	Refs          []refPush `json:"refs"`
	Done          bool      `json:"done,omitempty"`
	NeedsSnapshot bool      `json:"needsSnapshot,omitempty"`
}

// refPush sends New to refs/heads/Branch, leased on Old: what the URL held
// when that URL was first observed, or the original remote-tracking
// expectation in legacy state. Empty means the URL must not have the branch.
// Remote is the remote whose tracking ref the push moves (urlPush.remote).
// With Publish, the remote's branch becomes Branch's upstream once every
// URL has it. Done is set once this URL has it.
type refPush struct {
	Branch  string `json:"branch"`
	Remote  string `json:"remote,omitempty"`
	New     string `json:"new"`
	Old     string `json:"old"`
	Publish bool   `json:"publish,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

// remote is the remote r tracks at u: its own, or u's in older state.
func (u urlPush) remote(r refPush) string {
	if r.Remote != "" {
		return r.Remote
	}
	return u.Remote
}

// inProgress refuses when a signing pass that has not finished involves any of
// branches: rebasing them again would leave its --resume nothing to verify.
func inProgress(ctx context.Context, branches []string) error {
	dir, err := stateDir(ctx)
	if err != nil {
		return err
	}
	root := filepath.Join(dir, "pending")
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		var other pending
		if _, err := readJSON(path, &other); err != nil {
			return err
		}
		for _, b := range append([]string{other.Branch}, other.Stacked...) {
			if slices.Contains(branches, b) {
				return refuse("a signing pass on %s, which also moves %s, is in progress; finish it with "+
					"`%s --resume %s`, or remove %s", other.Branch, b, self(ctx), quote(other.Branch), path)
			}
		}
		return nil
	})
}

// fullShape is a commit as re-signing must leave it: files, author and
// message, everything except the signature and the committer's time.
func fullShape(ctx context.Context, base, tip string) ([]string, error) {
	out, err := git.In(ctx).Run("log", "--reverse", "--format=%T%x00%an <%ae> %at%x00%B%x01", base+".."+tip)
	if err != nil {
		return nil, err
	}
	var shape []string
	for _, c := range strings.Split(out, "\x01") {
		if c = strings.Trim(c, "\n"); c != "" {
			shape = append(shape, c)
		}
	}
	return shape, nil
}

// refChange is a branch another session moved during a pass, from tip Old to
// New, which is empty when the branch was deleted.
type refChange struct {
	Old string `json:"old"`
	New string `json:"new"`
}

func localBranches(ctx context.Context) (map[string]string, error) {
	out, err := git.In(ctx).Run("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	branches := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, oid, ok := strings.Cut(line, " "); ok {
			branches[name] = oid
		}
	}
	return branches, nil
}

// DefaultBase is where branch left the default branch: the remote's when there
// is one, and otherwise the local one, unless that is the branch being signed.
func DefaultBase(ctx context.Context, branch string) (string, error) {
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master",
		"refs/heads/main", "refs/heads/master"} {
		if ref == "refs/heads/"+branch {
			continue
		}
		if git.In(ctx).OK("rev-parse", "--verify", "-q", ref) {
			return git.In(ctx).Run("merge-base", "refs/heads/"+branch, ref)
		}
	}
	return "", refuse("cannot tell where %s starts; pass --base REF", branch)
}

// Run re-signs every commit from the oldest unsigned one on the current
// branch to its tip, with the hardware key, leaving each commit's files,
// author and message exactly as they were, fixup!, amend! and squash! commits
// included; with Options.Squash it first folds those into the commits they
// name (squashFirst). Branches stacked inside that range move with it, and so
// does any other worktree they are checked out in, which must be clean. With
// push, every branch that moved and has an upstream is pushed to its own name
// at each of its remote's push URLs in turn, one branch per push, bottom up
// (a squash's in one atomic push), guarded by the commit its
// remote-tracking ref names (one the squash moved:
// by its tip kept under unsquashedRef, which reviewers approved; a URL's
// snapshot refusing that before any push undoes the squash, unless a branch
// moved since the pass signed it, when every branch is kept and the error
// asks for --resume, as a refusal at a push itself does), after checking
// every destination before the first touch; with setUpstream as well, so is every
// branch that moved and has none (see planPush). With nothing to sign, push
// and setUpstream push the branch as it is when unpushed picks it
// (pushUnmoved). When the key refuses a
// signature or an SSH login, on a terminal the pass asks whether to retry
// that step (retryTouch).
//
// The signing state lasts until every commit is verified; a push that fails
// after that leaves only the branches each URL still lacks, which --resume
// pushes.
func Run(ctx context.Context, base string, resume, push, setUpstream bool) (any, error) {
	if err := squashPushes(ctx, push, setUpstream); err != nil {
		return nil, err
	}
	branch, err := git.In(ctx).Run("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, err
	}
	if rm := rebaseMerge(ctx); resume && exists(rm) {
		return nil, stoppedRebase(ctx, rm, push, setUpstream)
	}
	if branch == "HEAD" {
		return nil, refuse("HEAD is detached; switch to the branch to sign")
	}
	path, err := statePath(ctx, "pending", branch)
	if err != nil {
		return nil, err
	}
	var p *pending
	var early any
	if resume {
		p, early, err = resumePass(ctx, branch, path, push, setUpstream)
	} else {
		p, early, err = startPass(ctx, branch, base, path, push, setUpstream)
	}
	if err != nil || p == nil {
		return early, err
	}

	result, moved, err := finish(ctx, p, path)
	if err != nil {
		return nil, err
	}
	if p.Plan != nil {
		return runPlan(p.Plan.record(ctx, &p.Plan.Steps[p.Plan.Next-1], result, moved), p.Plan)
	}
	squashed := len(p.Unsquashed) > 0
	if squashed {
		result["squashed"], result["unsquashed"] = true, p.Unsquashed
	}
	if !push && !setUpstream {
		// No push follows to unsquash, so the rewrites finish deferred are
		// final now.
		todo := pushes{Rewrites: p.rewrites}
		todo.recordRewrites(ctx)
		return result, nil
	}
	pushed, err := pushAll(ctx, p.Branch, pushes{Branches: slices.Sorted(maps.Keys(moved)), SetUpstream: setUpstream,
		Squash: squashed || options(ctx).Squash, Unsquashed: p.Unsquashed, Backups: p.Backups, Signed: moved, Rewrites: p.rewrites})
	if err != nil {
		return nil, err
	}
	result["pushed"] = pushed
	return result, nil
}

// Resume finishes the pass on branch from wherever its rebase ran, or retries
// its push.
func Resume(ctx context.Context, branch string, push, setUpstream bool) (any, error) {
	path, err := statePath(ctx, "pending", branch)
	if err != nil {
		return nil, err
	}
	var p pending
	found, err := readJSON(path, &p)
	if err != nil {
		return nil, err
	}
	if !found {
		return retryPush(ctx, branch, setUpstream)
	}
	if p.Dir != "" {
		ctx = git.At(ctx, p.Dir)
	}
	return Run(ctx, "", true, push, setUpstream)
}

// prepare checks a pass on branch from base and records what it must leave,
// touching nothing; early is the result when there is nothing to sign.
func prepare(ctx context.Context, branch, base string) (p *pending, early map[string]string, err error) {
	tip := "refs/heads/" + branch
	if base == "" {
		if base, err = DefaultBase(ctx, branch); err != nil {
			return nil, nil, err
		}
	}
	start, _, err := RangeStart(ctx, base, tip, false)
	if err != nil {
		return nil, nil, err
	}
	if start == "" {
		return nil, map[string]string{"branch": branch, "signed": "every commit since the base is already signed"}, nil
	}
	if merges, _ := git.In(ctx).Run("rev-list", "--merges", start+".."+tip); merges != "" {
		return nil, nil, refuse("the commits to sign include merges, which re-signing would flatten; sign them by hand")
	}
	if err := lintMessages(ctx, branch, start, tip); err != nil {
		return nil, nil, err
	}
	before, err := localBranches(ctx)
	if err != nil {
		return nil, nil, err
	}
	p = &pending{Branch: branch, Start: start, Before: before, Stacked: stackedIn(ctx, before, branch, start, tip)}
	if err := inProgress(ctx, append([]string{branch}, p.Stacked...)); err != nil {
		return nil, nil, err
	}
	if p.Lands, err = landings(ctx, before, p.Stacked, start, false); err != nil {
		return nil, nil, err
	}
	p.Shape, err = fullShape(ctx, start, tip)
	return p, nil, err
}

// landings counts, for each stacked branch, the commits in from..its tip
// that the signing rebase leaves, so the branch belongs on the signed copy
// of the last of them: every commit, or, when the rebase autosquashes
// (fold, a step an earlier build saved with Fixups), what the folds leave.
func landings(ctx context.Context, before map[string]string, stacked []string, from string, fold bool) (map[string]int, error) {
	lands := map[string]int{}
	for _, b := range stacked {
		kept, err := keptCommits(ctx, from, before[b])
		if err != nil {
			return nil, err
		}
		if fold {
			kept = history.Squashed(kept)
		}
		lands[b] = len(kept)
	}
	return lands, nil
}

// landing is the k-th commit of from..tip, oldest first, or from when k is 0.
func landing(ctx context.Context, from, tip string, k int) (string, error) {
	if k == 0 {
		return git.In(ctx).Run("rev-parse", from)
	}
	return nth(ctx, from, tip, k)
}

// stackedIn lists the branches other than branch whose tips lie in from..tip.
func stackedIn(ctx context.Context, before map[string]string, branch, from, tip string) []string {
	var stacked []string
	for b, oid := range before {
		if b != branch && git.In(ctx).OK("merge-base", "--is-ancestor", oid, tip) && !git.In(ctx).OK("merge-base", "--is-ancestor", oid, from) {
			stacked = append(stacked, b)
		}
	}
	sort.Strings(stacked)
	return stacked
}

// keptCommits are the commits a signing rebase of from..tip leaves: all of
// them, as it folds nothing (squashFirst folds before it).
func keptCommits(ctx context.Context, from, tip string) ([]history.Commit, error) {
	return history.Between(ctx, from, tip)
}

// lintMessages refuses unless every message from..tip passes
// history.LintMessage, as it will be signed. The pass keeps an amend!, so
// the command the refusal gives folds one in, unsigned.
func lintMessages(ctx context.Context, branch, from, tip string) error {
	kept, err := keptCommits(ctx, from, tip)
	if err != nil {
		return err
	}
	// from may be SHA^, which a shortened SHA would lose the ^ of.
	short, err := git.In(ctx).Run("rev-parse", "--short=12", from)
	if err != nil {
		return err
	}
	return lintCommits(ctx, branch, kept, ", then fold it in with `git -c commit.gpgsign=false rebase --autosquash "+short+"`")
}

// lintCommits refuses unless the message of every commit of kept, as it
// will be signed, passes history.LintMessage. fold follows the amend!
// command the refusal gives: how to fold the amend! in, when the pass will
// not.
func lintCommits(ctx context.Context, branch string, kept []history.Commit, fold string) error {
	for _, c := range kept {
		if problems := history.LintMessage(ctx, c.Message); len(problems) > 0 {
			return refuse("%s's commit %q would be signed with a message where %s. Reword it with an amend! commit, "+
				"`git -c commit.gpgsign=false commit --allow-empty -m 'amend! SUBJECT' -m 'NEW MESSAGE'`%s, and run the pass again",
				branch, history.Subject(c.Message), strings.Join(problems, ", and "), fold)
		}
	}
	return nil
}

// sign detaches the worktrees the pass moves, records it, and rebases with the
// key, in the current worktree.
func sign(ctx context.Context, p *pending, path string) error {
	checkouts, err := otherCheckouts(ctx)
	if err != nil {
		return err
	}
	if p.Dir, err = git.In(ctx).Toplevel(); err != nil {
		return err
	}
	if err := detach(ctx, p, checkouts); err != nil {
		return err
	}
	if err := save(ctx, p, path, p.Branch); err != nil {
		reattach(ctx, p)
		return err
	}
	return rebase(ctx, p)
}

// signatures is how many the rebase of from..tip asks the key for: one per
// commit, fixups included, which a pass signs as commits of their own; a
// rebase that autosquashes (Fixups) signs every step of a fold as well.
func signatures(ctx context.Context, from, tip string) int {
	n, _ := git.In(ctx).Run("rev-list", "--count", from+".."+tip)
	var count int
	fmt.Sscan(n, &count)
	return count
}

// rebase runs the pass's rebase with the key, from the start. When the key
// refuses a signature, on a terminal it asks whether to retry (retryTouch),
// and does so from where the rebase stopped (readyRetry); otherwise it
// returns an error that says how to carry on.
func rebase(ctx context.Context, p *pending) error {
	o := options(ctx)
	args := p.rebaseArgs(ctx)
	// The first attempt must not be bounded: the operator may take any time
	// to reach the key, and a key waiting on its PIN is theirs to answer.
	ctx = marking(ctx, p)
	code, stderr := runGit(ctx, history.NoEditor, p.Branch, args...)
	aborted := false
	retry := &retrier{}
	folded := false
	for code != 0 && refusedByKey.MatchString(stderr) {
		restart, step, err := readyRetry(ctx)
		if err != nil {
			break
		}
		// A refusal in a fold undoes the rebase (readyRetry), and signing it
		// all again is for the operator to choose, on a terminal.
		if folded = restart && step != ""; folded && !o.interactive() {
			aborted = true
			break
		}
		what := p.retryDescription(ctx, folded)
		rctx, done, again := retry.next(ctx, what, step, stderr)
		if !again {
			aborted = restart
			break
		}
		if args, rctx, err = oneStep(args, rctx, restart); err != nil {
			done()
			return err
		}
		if restart {
			code, stderr = runGit(rctx, history.NoEditor, p.Branch, args...)
		} else {
			code, stderr = runGit(rctx, history.NoEditor, p.Branch, "rebase", "--continue")
		}
		done()
		if code, stderr, err = settle(ctx, p, retry, code, stderr); err != nil {
			return err
		}
	}
	if code == 0 {
		return nil
	}
	return rebaseStopped(ctx, p, retry, stderr, aborted, folded)
}

func touches(n int) string {
	if n == 1 {
		return "1 touch"
	}
	return fmt.Sprintf("%d touches", n)
}

// carryOn is how the operator carries on with p's stopped rebase, and what
// --resume does besides finishing it, with the touches that needs.
func carryOn(ctx context.Context, p *pending) (cont, also string) {
	cont = "git rebase --continue"
	if p.Plan != nil {
		cont = "git -C " + quote(p.Dir) + " rebase --continue"
	}
	var does []string
	if len(p.Worktrees) > 0 {
		does = append(does, "switches the worktrees detached for the pass back to their branches")
	}
	if p.Plan != nil && p.Plan.Next < len(p.Plan.Steps) {
		does = append(does, "signs the plan's other branches after it, up to "+touches(planSignatures(ctx, p.Plan))+" more")
	}
	if len(does) > 0 {
		also = "; --resume also " + strings.Join(does, ", and ")
	}
	return cont, also
}

// planSignatures is how many signatures the steps of pl after the running
// one ask for.
func planSignatures(ctx context.Context, pl *plan) int {
	n := 0
	for _, s := range pl.Steps[pl.Next:] {
		tip := "refs/heads/" + s.Branch
		if s.From >= 0 {
			n += signatures(ctx, s.Fork, tip)
			continue
		}
		base := s.Base
		if base == "" {
			base, _ = DefaultBase(ctx, s.Branch)
		}
		if start, _, err := RangeStart(ctx, base, tip, false); err == nil && start != "" {
			n += signatures(ctx, start, tip)
		}
	}
	return n
}

// rangeSignatures is how many signatures p's rebase asks for from its start.
func rangeSignatures(ctx context.Context, p *pending) int {
	from := p.Start
	if p.Onto != "" {
		from = p.Fork
	}
	return signatures(ctx, from, "refs/heads/"+p.Branch)
}

// todoSignatures is how many signatures the stopped rebase still asks for:
// one per step left that makes a commit.
func todoSignatures(ctx context.Context) int {
	n := 0
	for _, line := range todoLines(rebaseMerge(ctx)) {
		if f := strings.Fields(line); len(f) > 0 &&
			slices.Contains([]string{"pick", "p", "reword", "r", "edit", "e", "fixup", "f", "squash", "s"}, f[0]) {
			n++
		}
	}
	return n
}

func rebaseMerge(ctx context.Context) string {
	rm, _ := git.In(ctx).Run("rev-parse", "--path-format=absolute", "--git-path", "rebase-merge")
	return rm
}

// stopAfterFirst is a sequence editor that puts a break after the first step.
const stopAfterFirst = `f() { awk 'NR==1{print;print "break";next}1' "$1" >"$1.sign-pass" && mv "$1.sign-pass" "$1"; }; f`

// oneStep makes a retry run only the step it retries: a --continue stops at
// a break oneStep puts after the step git put back, and a restart, made
// interactive, at the break stopAfterFirst puts after the first. A retry
// runs where an interrupt from the terminal cannot reach it (retrier.next),
// so the steps after it must run as the first attempt did (settle).
func oneStep(args []string, ctx context.Context, restart bool) ([]string, context.Context, error) {
	if !restart {
		rm := rebaseMerge(ctx)
		return args, ctx, writeTodo(rm, slices.Insert(todoLines(rm), 1, "break"))
	}
	if !slices.Contains(args, "-i") {
		args = slices.Insert(slices.Clone(args), 1, "-i")
	}
	return args, git.WithEnv(ctx, "GIT_SEQUENCE_EDITOR="+stopAfterFirst), nil
}

// settle finishes a retry. One that was killed (retrier.killed) before git
// exited at its break left git mid-step: settle readies the rebase for `git
// rebase --continue` or undoes it (recoverKilled), and returns an error that
// says how to carry on. One that stopped at the break after its step
// carries on without a bound, in the foreground, as the first attempt did;
// one that failed before the break loses the break, so the rebase carries on
// past it later.
func settle(ctx context.Context, p *pending, r *retrier, code int, stderr string) (int, string, error) {
	if r.killed != "" && code != 0 {
		return code, stderr, recoverKilled(ctx, p, r)
	}
	rm := rebaseMerge(ctx)
	if !exists(rm) {
		return code, stderr, nil
	}
	if code != 0 {
		return code, stderr, dropBreak(rm)
	}
	code, stderr = runGit(ctx, history.NoEditor, p.Branch, "rebase", "--continue")
	return code, stderr, nil
}

// recoverKilled readies a rebase whose retry r killed mid-step. A pick there
// is put back at the head of the todo list, its staged changes dropped, as
// readyRetry does when the key refuses, so the signatures before
// it stand. Anything else is undone: a step of a fold leaves state behind
// that putting it back would fold twice, and while nothing is rewritten a
// --continue would not sign the first commit (readyRetry).
func recoverKilled(ctx context.Context, p *pending, r *retrier) error {
	what := "the retried signature " + r.killed
	unlock := r.locked()
	cont, also := carryOn(ctx, p)
	rm := rebaseMerge(ctx)
	if !exists(rm) {
		return fmt.Errorf("%s; run `%s`%s", what, p.resume(ctx), unlock)
	}
	if back, err := putBack(ctx, rm); err != nil {
		return err
	} else if back {
		return fmt.Errorf("%s, so the pass stopped it, and git and the programs it started in their process group "+
			"with it, and put that step back; the commits before it stay signed%s. Run `%s` (touching the key when "+
			"it blinks, up to %s), then `%s`%s. The unsigned branch is kept as %s%s", what, unlock, cont,
			touches(todoSignatures(ctx)), p.resume(ctx), also, BackupRef, p.Branch)
	}
	if _, err := git.In(ctx).RunLong(nil, "rebase", "--abort"); err != nil {
		return fmt.Errorf("%s, and undoing the rebase failed (%v); run `git rebase --abort`, then `%s`%s",
			what, err, p.resume(ctx), unlock)
	}
	return fmt.Errorf("%s, so the pass stopped it, and git and the programs it started in their process group "+
		"with it, and undid the rebase: nothing on %s is signed yet%s. Run `%s`, touching the key when it blinks "+
		"(up to %s), to sign from the start%s. The unsigned branch is kept as %s%s", what, p.Branch, unlock,
		p.resume(ctx), touches(rangeSignatures(ctx, p)), also, BackupRef, p.Branch)
}

// markerFile is the file in a rebase's state (rebase-merge) that marks it as
// a signing pass's, naming the unsigned tip the pass started from
// (marking). Git removes it with the rest of that state when the rebase
// ends or is aborted.
const markerFile = "sign-pass"

// marking is ctx marked so that each git started for p under it records its
// process ID in p's saved state, and marks the rebase that git leaves
// stopped as p's. The mark is written only once git has ended: written while
// git ends a rebase, it would keep git from removing the rebase's state.
func marking(ctx context.Context, p *pending) context.Context {
	rm := rebaseMerge(ctx)
	path, err := statePath(ctx, "pending", p.Branch)
	started := func(pid int) {
		if p.GitPID = pid; err == nil {
			writeJSON(path, p)
		}
	}
	ended := func(int) {
		if exists(rm) {
			os.WriteFile(filepath.Join(rm, markerFile), []byte(p.Before[p.Branch]+"\n"), 0o600)
		}
	}
	return git.Watching(ctx, started, ended)
}

// stoppedRebase is the refusal --resume makes on finding the rebase rm holds
// in progress. It changes nothing there, since only the pass that started a
// rebase knows its state (recoverKilled): it refuses outright while a git the
// saved pass started still runs, and otherwise says whether the rebase is
// that pass's, by the mark it left (marking), and how to carry on from it.
func stoppedRebase(ctx context.Context, rm string, push, setUpstream bool) error {
	headName, _ := os.ReadFile(filepath.Join(rm, "head-name"))
	branch, ok := strings.CutPrefix(strings.TrimSpace(string(headName)), "refs/heads/")
	p := &pending{}
	found := false
	if ok {
		path, err := statePath(ctx, "pending", branch)
		if err != nil {
			return err
		}
		if found, err = readJSON(path, p); err != nil {
			return err
		}
	}
	p.push, p.setUpstream = push, setUpstream
	if found && p.GitPID > 0 && syscall.Kill(p.GitPID, 0) == nil {
		return refuse("a git the pass started may still be running on %s's rebase: pid %d. Wait for it to end, or "+
			"end it, then run `%s`", p.Branch, p.GitPID, p.resume(ctx))
	}
	if lock, _ := git.In(ctx).Run("rev-parse", "--path-format=absolute", "--git-path", "index.lock"); exists(lock) {
		return refuse("another git may still be at work on the rebase in progress here: %s exists. Wait for it to "+
			"end; if no git is running there, remove that file. Then run `%s`", lock, resumeCommand(ctx, branch, push, setUpstream))
	}
	if !found {
		return refuse("the rebase in progress here is not one a signing pass left stopped; finish it with `git "+
			"rebase --continue` or undo it with `git rebase --abort`, then run `%s`", resumeCommand(ctx, branch, push, setUpstream))
	}
	cont, also := carryOn(ctx, p)
	abort := strings.Replace(cont, "--continue", "--abort", 1)
	if mark, _ := os.ReadFile(filepath.Join(rm, markerFile)); strings.TrimSpace(string(mark)) != p.Before[p.Branch] {
		return refuse("the rebase in progress on %s is not one this signing pass left stopped: if it is your own, "+
			"finish it with `%s` or undo it with `%s`; if a git the pass started outlived the pass and left it, undo "+
			"it with `%s`. Then run `%s`, which signs from the start if nothing is signed (up to %s)%s", p.Branch,
			cont, abort, abort, p.resume(ctx), touches(rangeSignatures(ctx, p)), also)
	}
	done, _ := os.ReadFile(filepath.Join(rm, "done"))
	lines := strings.Split(strings.TrimSpace(string(done)), "\n")
	last, todo := lines[len(lines)-1], todoLines(rm)
	staged := !git.In(ctx).OK("diff", "--cached", "--quiet")
	switch {
	case last == "break" && !staged, last == todo[0] && !staged && !slices.Contains(todo[1:min(2, len(todo))], "break"):
		return refuse("the pass's rebase is still in progress; run `%s` (touching the key when it blinks, up to %s), "+
			"then `%s`%s", cont, touches(todoSignatures(ctx)), p.resume(ctx), also)
	case last == todo[0] && !staged:
		return refuse("the pass's rebase is still in progress, with a break the pass put after its next step; run "+
			"`%s` twice, as it stops at that break (touching the key when it blinks, up to %s), then `%s`%s",
			cont, touches(todoSignatures(ctx)), p.resume(ctx), also)
	}
	return refuse("the pass's rebase was stopped mid-step, where it cannot carry on; undo it with `%s`, then run "+
		"`%s`, which signs from the start (touching the key when it blinks, up to %s)%s", abort, p.resume(ctx),
		touches(rangeSignatures(ctx, p)), also)
}

// putBack readies a rebase whose git was killed mid-step, which leaves that
// step done but not rescheduled, for `git rebase --continue`, and reports
// whether it did: it takes out a retry's break (oneStep) and, where the step
// is a pick outside a fold and something is rewritten already, puts the step
// back at the head of the todo list, unless git has or had already made
// the step's commit, and drops its staged changes, as readyRetry does for a
// step the key refused.
func putBack(ctx context.Context, rm string) (bool, error) {
	if err := dropBreak(rm); err != nil {
		return false, err
	}
	done, _ := os.ReadFile(filepath.Join(rm, "done"))
	lines := strings.Split(strings.TrimSpace(string(done)), "\n")
	last, todo := lines[len(lines)-1], todoLines(rm)
	onto, _ := os.ReadFile(filepath.Join(rm, "onto"))
	head, _ := git.In(ctx).Run("rev-parse", "HEAD")
	f := strings.Fields(last)
	rescheduled := last == todo[0]
	if rescheduled {
		todo = todo[1:]
	}
	if len(f) == 0 || f[0] != "pick" && f[0] != "p" || inFold(last, todo) || head == strings.TrimSpace(string(onto)) {
		return false, nil
	}
	if !rescheduled && !made(ctx, f[1], head) {
		if err := writeTodo(rm, append([]string{last}, todo...)); err != nil {
			return false, err
		}
	}
	_, err := git.In(ctx).RunLong(nil, "reset", "-q", "--hard")
	return err == nil, err
}

// made reports whether head is the commit a pick of commit makes: the same
// message and the same change.
func made(ctx context.Context, commit, head string) bool {
	msg := func(c string) string { m, _ := git.In(ctx).Run("log", "-1", "--format=%B", c); return m }
	if msg(commit) != msg(head) {
		return false
	}
	a, err := patchID(ctx, commit+"^", commit)
	if err != nil {
		return false
	}
	b, err := patchID(ctx, head+"^", head)
	return err == nil && a == b
}

// inFold reports whether step, with next the steps after it, is part of a
// fold: a fixup, amend or squash step (fixup -C is an amend), or the pick of
// the commit the steps after it fold into.
func inFold(step string, next []string) bool {
	folds := func(line string) bool {
		f := strings.Fields(line)
		return len(f) > 0 && slices.Contains([]string{"fixup", "f", "squash", "s"}, f[0])
	}
	if folds(step) {
		return true
	}
	f := strings.Fields(step)
	return len(f) > 0 && (f[0] == "pick" || f[0] == "p") && len(next) > 0 && folds(next[0])
}

func todoLines(rm string) []string {
	todo, _ := os.ReadFile(filepath.Join(rm, "git-rebase-todo"))
	return strings.Split(strings.TrimRight(string(todo), "\n"), "\n")
}

func writeTodo(rm string, lines []string) error {
	return os.WriteFile(filepath.Join(rm, "git-rebase-todo"), []byte(strings.Join(lines, "\n")+"\n"), 0o600) //nolint:gosec // rm is the rebase state git names in its own git directory

}

// dropBreak takes out the break a retry put among the first two steps
// (oneStep) when git has not reached it.
func dropBreak(rm string) error {
	lines := todoLines(rm)
	for i := 0; i < len(lines) && i < 2; i++ {
		if strings.TrimSpace(lines[i]) == "break" {
			return writeTodo(rm, slices.Delete(lines, i, i+1))
		}
	}
	return nil
}

// readyRetry readies a rebase stopped by a signature the key refused for a
// retry, and reports whether it did so by aborting the rebase, which it does
// while the rebase has rewritten nothing: `git rebase --continue` does not
// keep --force-rebase, so it would fast-forward over commits it should sign.
// Otherwise it puts the step back (putBackPick). A refusal anywhere in a
// fold (inFold) is undone too, with step naming where: git keeps the fold's
// message so far outside the todo list, so a step put back folds a message
// in twice, and the commit that ends a fold with an edited message git makes
// in a git commit of its own, whose refusal it does not reschedule. It
// refuses any other stop, so it never drops a step that will not be redone.
// Otherwise step names the step to retry, the same however often git stops
// at it, and is empty on a restart.
func readyRetry(ctx context.Context) (restart bool, step string, err error) {
	rm, err := git.In(ctx).Run("rev-parse", "--path-format=absolute", "--git-path", "rebase-merge")
	if err != nil {
		return false, "", err
	}
	onto, _ := os.ReadFile(filepath.Join(rm, "onto"))
	if head, _ := git.In(ctx).Run("rev-parse", "HEAD"); head != "" && head == strings.TrimSpace(string(onto)) {
		_, err := git.In(ctx).RunLong(nil, "rebase", "--abort")
		return true, "", err
	}
	last, todo, _ := stoppedAt(rm)
	if inFold(last, todo) {
		_, err := git.In(ctx).RunLong(nil, "rebase", "--abort")
		return true, last, err
	}
	back, err := putBackPick(ctx, rm)
	if err == nil && !back {
		err = fmt.Errorf("the rebase stopped at a step it could not sign that is not a pick: %q", last)
	}
	return false, last, err
}

// stoppedAt is the step the rebase rm holds stopped at, the todo list after
// it, and whether git put the step back at the head of the todo list.
func stoppedAt(rm string) (step string, next []string, rescheduled bool) {
	done, _ := os.ReadFile(filepath.Join(rm, "done"))
	lines := strings.Split(strings.TrimSpace(string(done)), "\n")
	step, next = lines[len(lines)-1], todoLines(rm)
	if rescheduled = step != "" && step == next[0]; rescheduled {
		next = next[1:]
	}
	return step, next, rescheduled
}

// putBackPick readies the rebase rm holds, stopped at a pick whose commit
// git could not write, for `git rebase --continue` to make that commit
// again, and reports whether it did. Git leaves the pick's changes staged,
// where they would stop --continue: before 2.56 it puts the pick back at
// the head of the todo list itself, and from 2.56 it stops after the pick as
// at a conflict, so putBackPick puts it back. The worktree was clean when
// the pass began, so the staged changes are the pick's alone, and
// putBackPick drops them. A pick is the first step of any fold it is in, so
// no fold has begun.
func putBackPick(ctx context.Context, rm string) (bool, error) {
	step, next, rescheduled := stoppedAt(rm)
	if f := strings.Fields(step); len(f) == 0 || f[0] != "pick" && f[0] != "p" {
		return false, nil
	}
	if !rescheduled {
		if err := writeTodo(rm, append([]string{step}, next...)); err != nil {
			return false, err
		}
	}
	_, err := git.In(ctx).RunLong(nil, "reset", "-q", "--hard")
	return err == nil, err
}

// finish verifies a pass whose rebase has ended, switches detached worktrees
// back, and clears its signing state. moved is the branches the pass updates
// that did move: the one it signs and those stacked inside its range, each
// from the tip recorded at the start (Before) to where it is now. Any other
// branch whose ref differs from Before changed because of someone else, such
// as a session committing in its own worktree during the pass; it is in the
// result as changedOutsidePass, with its old and new tips, and is neither
// moved nor pushed.
func finish(ctx context.Context, p *pending, path string) (result map[string]any, moved map[string]string, err error) {
	if err := reattach(ctx, p); err != nil {
		return nil, nil, err
	}
	tips, err := verify(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	after, err := localBranches(ctx)
	if err != nil {
		return nil, nil, err
	}
	moved, outside := changedSince(p.Before, tips, after)
	signed := len(p.Shape)
	if p.Squash {
		signed = len(p.Kept)
	}
	result = map[string]any{"signed": signed, "squashed": p.Squash || p.Fixups, "moved": moved}
	if len(outside) > 0 {
		result["changedOutsidePass"] = outside
	}
	// The commits are signed whatever the plans say: a pass the plans could
	// fail would leave signed branches unpushed over a convenience. A
	// squashed branch's rewrites wait for its push, which can still undo
	// the squash (unsquash).
	r, err := rewritesOf(ctx, p, tips[p.Branch])
	if _, squashed := p.unsquashed()[p.Branch]; err == nil && r != nil && squashed {
		if p.Plan != nil {
			p.Plan.Rewrites = append(p.Plan.Rewrites, *r)
		} else {
			p.rewrites = append(p.rewrites, *r)
		}
	} else if err == nil && r != nil {
		err = r.record(ctx)
	}
	if err != nil {
		warnRewrites(ctx, err)
	}
	if err := os.Remove(path); err != nil {
		return nil, nil, err
	}
	return result, moved, nil
}

// changedSince splits the branches that differ from before: the pass's own,
// at the tips verify checked (so one moved after the check is pushed only
// if planPush finds it still there), into moved; any other, at its tip in
// after, into outside.
func changedSince(before, tips, after map[string]string) (moved map[string]string, outside map[string]refChange) {
	moved, outside = map[string]string{}, map[string]refChange{}
	for b, old := range before {
		if tip, own := tips[b]; own {
			if tip != old {
				moved[b] = tip
			}
		} else if oid := after[b]; oid != old {
			outside[b] = refChange{Old: old, New: oid}
		}
	}
	return moved, outside
}

func warnRewrites(ctx context.Context, err error) {
	fmt.Fprintf(options(ctx).Err, "signed, but could not record the commit rewrites in the plans, whose associations still name the unsigned commits: %v\n", err)
}

// verify refuses unless the pass left its commits as recorded, all signed,
// with every stacked branch moved to where it belongs (Lands). It reads
// each of the pass's branches once, and checks and returns those tips, by
// branch: what the pass may push, whatever moves a branch afterwards.
func verify(ctx context.Context, p *pending) (map[string]string, error) {
	tip, err := git.In(ctx).Run("rev-parse", "-q", "--verify", "refs/heads/"+p.Branch)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", p.Branch, err)
	}
	tips := map[string]string{p.Branch: tip}
	for _, b := range p.Stacked {
		tips[b], _ = git.In(ctx).Run("rev-parse", "-q", "--verify", "refs/heads/"+b)
	}
	if err := verifyHistory(ctx, p, tips); err != nil {
		return nil, err
	}
	// Only a squashing pass that an earlier build started records Trees;
	// the tip of its single stack must keep its files.
	if tree, ok := p.Trees[p.Branch]; ok && p.Onto == "" && mustTree(ctx, tip) != tree {
		return nil, refuse("squashing changed the files on %s; its unsigned version is %s%s", p.Branch, BackupRef, p.Branch)
	}
	return tips, nil
}

// pushAll pushes todo for the pass on branch, planning it first (planPush)
// unless it is planned, and records it as that pass's push state before the
// first push and after each branch's, so --resume pushes each URL only the
// branches it lacks, leased as planned. The pushes to one URL share one SSH
// login (sshmux), closed when pushAll returns, which SIGINT or SIGTERM
// makes it do instead of ending the process. Once every URL has its
// branches, it moves their remote-tracking refs and sets the upstreams, as a
// push to the remote by name would have. pushed is each branch's
// destination, or why it was not pushed.
func pushAll(ctx context.Context, branch string, todo pushes) (pushed map[string]string, err error) {
	path, err := statePath(ctx, "push", branch)
	if err != nil {
		return nil, err
	}
	retry := "run `" + resumeCommand(ctx, branch, true, todo.SetUpstream) + "`"
	if len(todo.URLs) == 0 {
		planned, err := planPush(ctx, todo.Branches, todo.SetUpstream, todo.Signed, retry)
		if err != nil {
			return nil, err
		}
		todo.URLs, todo.Skipped = planned.URLs, planned.Skipped
		if err := todo.leaseReviewed(ctx); err != nil {
			return nil, err
		}
	}
	if err := writeJSON(path, todo); err != nil {
		return nil, err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	mux, err := sshmux.Open(ctx, retry)
	if err != nil {
		return nil, err
	}
	defer mux.Close()
	for i := range todo.URLs {
		if err := pushURL(ctx, &todo, i, path, retry, mux.Env(i)); err != nil {
			return nil, err
		}
	}
	pushed, err = finishPush(ctx, todo)
	if err != nil {
		return nil, err
	}
	todo.recordRewrites(ctx)
	return pushed, os.Remove(path)
}

// recordRewrites records todo.Rewrites in the plans, once every URL has the
// branches, warning of a failure as finish does.
func (todo *pushes) recordRewrites(ctx context.Context) {
	for i := range todo.Rewrites {
		if err := todo.Rewrites[i].record(ctx); err != nil {
			warnRewrites(ctx, err)
		}
	}
}

// leaseReviewed leases each branch of todo.Unsquashed on the tip its ref
// keeps, the one reviewers approved, so each URL's snapshot refuses a URL
// that holds anything else.
func (todo *pushes) leaseReviewed(ctx context.Context) error {
	for i := range todo.URLs {
		for j := range todo.URLs[i].Refs {
			r := &todo.URLs[i].Refs[j]
			ref, ok := todo.Unsquashed[r.Branch]
			if !ok {
				continue
			}
			tip, err := git.In(ctx).Run("rev-parse", "--verify", "-q", ref)
			if err != nil {
				return fmt.Errorf("reading %s, the tip reviewers approved: %w", ref, err)
			}
			r.Old = tip
		}
	}
	return nil
}

// pushedTo says which branches each URL already has, for a push that failed
// partway.
func pushedTo(urls []urlPush) string {
	var done []string
	for _, u := range urls {
		var bs []string
		for _, r := range u.Refs {
			if u.Done || r.Done {
				bs = append(bs, r.Branch)
			}
		}
		if len(bs) > 0 {
			done = append(done, fmt.Sprintf("pushed %s to %s", strings.Join(bs, ", "), u.URL))
		}
	}
	if len(done) == 0 {
		return ""
	}
	return "; " + strings.Join(done, "; ")
}

// planPush decides where branches go (pushTargets) and splits that by push
// URL, each sending the branches' commits as they are now to the branches
// of the same names; remotes that share a URL share its push. A branch in signed goes only at the tip
// the pass signed and verified there: planPush refuses one that has moved.
// The remote-tracking expectations are checked against each URL before its
// first push, then its actual leases are saved. A branch published with
// setUpstream is leased on nothing, so it lands only where the URL has no
// branch of that name. Outside a squash, each branch is pushed on its own,
// bottom up: GitHub starts a pull request's workflows twice when one push
// moves it and its base together. A squash's go in one push (pushURL).
func planPush(ctx context.Context, branches []string, setUpstream bool, signed map[string]string, retry string) (pushes, error) {
	byRemote, skipped, err := pushTargets(ctx, branches, setUpstream, retry)
	if err != nil {
		return pushes{}, err
	}
	todo := pushes{Branches: branches, SetUpstream: setUpstream, Skipped: skipped}
	shared := map[string]bool{}
	for _, remote := range slices.Sorted(maps.Keys(byRemote)) {
		refs, err := localRefs(ctx, remote, byRemote[remote], signed)
		if err != nil {
			return pushes{}, err
		}
		urls, err := pushURLs(ctx, remote, retry)
		if err != nil {
			return pushes{}, err
		}
		for _, url := range urls {
			if todo.addURL(remote, url, refs) {
				shared[url] = true
			}
		}
	}
	for i, u := range todo.URLs {
		if shared[u.URL] {
			todo.URLs[i].Refs = bottomUp(ctx, u.Refs)
		}
	}
	return todo, nil
}

// pushURLs are remote's push URLs, as git lists them; it refuses one git
// would take for an option.
func pushURLs(ctx context.Context, remote, retry string) ([]string, error) {
	out, err := git.In(ctx).Run("remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, url := range strings.Split(out, "\n") {
		if strings.HasPrefix(url, "-") {
			return nil, refuse("%s has a push URL beginning with a dash, %q, which git would take for an option; "+
				"fix it with `git remote set-url --push`, then %s", remote, url, retry)
		}
		if url != "" {
			urls = append(urls, url)
		}
	}
	return urls, nil
}

// addURL puts remote's refs in the push to url. Another remote, or remote
// itself listing the URL twice, may have put branches there already: each
// branch goes there once, and added reports whether a branch joined an
// existing push, whose refs then need ordering again.
func (todo *pushes) addURL(remote, url string, refs []refPush) (added bool) {
	i := slices.IndexFunc(todo.URLs, func(u urlPush) bool { return u.URL == url })
	if i < 0 {
		todo.URLs = append(todo.URLs, urlPush{Remote: remote, URL: url, Refs: slices.Clone(refs), NeedsSnapshot: true})
		return false
	}
	for _, r := range refs {
		if !slices.ContainsFunc(todo.URLs[i].Refs, func(had refPush) bool { return had.Branch == r.Branch }) {
			todo.URLs[i].Refs = append(todo.URLs[i].Refs, r)
			added = true
		}
	}
	return added
}

// localRefs are targets' pushes of their local branches' commits to remote,
// bottom up; it refuses a branch in signed that has moved from the tip
// signed names.
func localRefs(ctx context.Context, remote string, targets []target, signed map[string]string) ([]refPush, error) {
	var refs []refPush
	for _, t := range targets {
		oid, err := git.In(ctx).Run("rev-parse", "--verify", "-q", "refs/heads/"+t.branch)
		if err != nil {
			return nil, err
		}
		if tip, ok := signed[t.branch]; ok && oid != tip {
			return nil, refuse("%s is at %.12s, not at %.12s, the tip this pass signed and verified, so nothing was pushed; "+
				"run the pass again to sign and push what it holds now", t.branch, oid, tip)
		}
		refs = append(refs, refPush{Branch: t.branch, Remote: remote, New: oid, Old: t.lease, Publish: t.publish})
	}
	return bottomUp(ctx, refs), nil
}

// snapshot records the URL's exact old refs once, just before its first push.
// A missing marker in older state preserves the leases that state saved.
// With squash, the URL must hold each branch (acceptSnapshot).
func (u *urlPush) snapshot(ctx context.Context, env []string, squash bool) error {
	args := []string{"ls-remote", "--exit-code", "--refs", u.URL}
	wanted := map[string]bool{}
	for _, r := range u.Refs {
		if !r.Done {
			ref := "refs/heads/" + r.Branch
			args = append(args, ref)
			wanted[ref] = true
		}
	}
	if len(wanted) == 0 {
		u.NeedsSnapshot = false
		return nil
	}
	what := "checking branches at " + u.URL
	retry := &retrier{}
	run := ctx
	var out []byte
	for {
		var err error
		out, err = git.BytesContext(git.WithEnv(run, env...), nil, args...)
		if err == nil {
			break
		}
		if run.Err() != nil {
			return fmt.Errorf("%s: %w: %w", what, run.Err(), err)
		}
		if code, ok := git.ExitCode(err); ok && code == 2 {
			break
		}
		var done context.CancelFunc
		var again bool
		if run, done, again = retry.next(ctx, what, "", err.Error()); !again {
			return fmt.Errorf("%s failed%s: %w", what, retry.locked(), err)
		}
		defer done()
	}
	observed, err := advertisedRefs(out, wanted, what)
	if err != nil {
		return err
	}
	return u.acceptSnapshot(observed, squash)
}

// bottomUp orders refs so that each comes before every ref whose commit
// descends from its own, keeping their order otherwise.
func bottomUp(ctx context.Context, refs []refPush) []refPush {
	left, ordered := slices.Clone(refs), make([]refPush, 0, len(refs))
	for len(left) > 0 {
		next := 0
		for i, r := range left {
			if !slices.ContainsFunc(left, func(o refPush) bool {
				return o.New != r.New && git.In(ctx).OK("merge-base", "--is-ancestor", o.New, r.New)
			}) {
				next = i
				break
			}
		}
		ordered = append(ordered, left[next])
		left = slices.Delete(left, next, next+1)
	}
	return ordered
}

// pushName is the remote pushRef configures for each push, with url as its
// only setting; it is matched as a regular expression, so it holds no
// metacharacters. Git updates no remote-tracking ref for a push to a remote
// without a fetch refspec, where from 2.56 a push to a bare URL moves the
// remote-tracking ref of the one configured remote whose push URLs include
// it; pushAll moves those once every URL has the branches.
const pushName = "git-sign-pass"

// pushNameFree refuses when this repository configures pushName, whose
// settings would join the URL pushRef gives it, ending with retry.
func pushNameFree(ctx context.Context, retry string) error {
	set, _ := git.In(ctx).Run("config", "--name-only", "--get-regexp", `^remote\.`+pushName+`\.`)
	if set == "" {
		return nil
	}
	if retry != "" {
		retry = ", then " + retry
	}
	return refuse("git sign-pass pushes through a remote named %s that it sets up for each push, but this "+
		"repository already configures one (%s); rename it with `git remote rename %s NAME`%s",
		pushName, strings.ReplaceAll(set, "\n", ", "), pushName, retry)
}

// pushRefs pushes refs to url in one push, --atomic when there are more
// than one, each on its own lease, over whatever transport the URL uses
// (for GitHub, SSH and the key) with env added, without touching any
// remote-tracking ref (pushName), once gate lets each. When the key
// refuses, it asks whether to retry (retryTouch). Each ref names its remote.
func pushRefs(ctx context.Context, url string, refs []refPush, env []string) error {
	if err := pushNameFree(ctx, ""); err != nil {
		return err
	}
	o := options(ctx)
	args, err := pushArgs(ctx, url, refs, env, o.Brief)
	if err != nil {
		return err
	}
	var branches []string
	for _, r := range refs {
		branches = append(branches, r.Branch)
	}
	what := fmt.Sprintf("the push of %s to %s", strings.Join(branches, " and "), url)
	retry := &retrier{}
	// The first attempt must not be bounded: the operator may take any time
	// to reach the key, and a key waiting on its PIN is theirs to answer.
	run := ctx
	for {
		if !o.Brief {
			fmt.Fprintf(o.Err, "pushing %s to %s; touch the key if it blinks\n", strings.Join(branches, " and "), url)
		}
		code, stderr := runGit(run, env, "", args...)
		if code == 0 {
			if o.Brief {
				for _, r := range refs {
					fmt.Fprintf(o.Err, "pushed %s -> %s %.7s\n", r.Branch, r.Remote, r.New)
				}
			}
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%s was interrupted", what)
		}
		var done context.CancelFunc
		var again bool
		if run, done, again = retry.next(ctx, what, "", stderr); !again {
			return fmt.Errorf("%s failed%s", what, retry.locked())
		}
		defer done()
	}
}

// pushArgs is git's arguments for pushRefs, once gate lets each of refs.
func pushArgs(ctx context.Context, url string, refs []refPush, env []string, brief bool) ([]string, error) {
	args := []string{"-c", "remote." + pushName + ".url=" + url, "push"}
	if brief {
		args = append(args, "--quiet")
	}
	if len(refs) > 1 {
		args = append(args, "--atomic")
	}
	var specs []string
	for _, r := range refs {
		if err := gate(ctx, url, r, env); err != nil {
			return nil, err
		}
		args = append(args, fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", r.Branch, r.Old))
		specs = append(specs, r.New+":refs/heads/"+r.Branch)
	}
	return append(append(args, pushName), specs...), nil
}

// retryPush pushes what a signed pass on branch has left to push; with
// setUpstream, which the pass ran without, it also publishes the branches
// that pass left unpushed for want of an upstream.
func retryPush(ctx context.Context, branch string, setUpstream bool) (any, error) {
	path, err := statePath(ctx, "push", branch)
	if err != nil {
		return nil, err
	}
	var todo pushes
	found, err := readJSON(path, &todo)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refuse("no signing pass or push is in progress on %s; run `%s` without --resume to start one", branch, self(ctx))
	}
	if o := options(ctx); o.Brief {
		announceTouch(o.Err)
	}
	if setUpstream && !todo.SetUpstream && len(todo.URLs) > 0 && len(todo.Skipped) > 0 {
		more, err := planPush(ctx, slices.Sorted(maps.Keys(todo.Skipped)), true, todo.Signed, "run `"+resumeCommand(ctx, branch, false, true)+"`")
		if err != nil {
			return nil, err
		}
		todo.URLs, todo.Skipped = append(todo.URLs, more.URLs...), more.Skipped
	}
	todo.SetUpstream = todo.SetUpstream || setUpstream
	pushed, err := pushAll(ctx, branch, todo)
	if err != nil {
		return nil, err
	}
	return map[string]any{"pushed": pushed}, nil
}

// target is where one branch is pushed: refs/heads/BRANCH on remote, leased
// on lease, which is empty when the remote must not have the branch yet.
type target struct {
	branch, remote, lease string
	publish               bool
}

// pushTargets decides where each branch goes, or refuses: a branch whose
// upstream is another branch (`git switch -c x origin/main` makes one), and
// any branch that would land on its remote's default branch. Run calls it
// before the first key touch, and planPush again before pushing. Branches
// without an upstream are listed in skipped unless setUpstream; a branch
// tracking another branch is refused either way rather than re-pointed. Each
// refusal ends by saying to retry, how depending on whether keys have been
// touched yet.
func pushTargets(ctx context.Context, branches []string, setUpstream bool, retry string) (map[string][]target, map[string]string, error) {
	if err := pushNameFree(ctx, retry); err != nil {
		return nil, nil, err
	}
	byRemote := map[string][]target{}
	skipped := map[string]string{}
	for _, b := range branches {
		remote, _ := git.In(ctx).Run("config", "--get", "branch."+b+".remote")
		merge, _ := git.In(ctx).Run("config", "--get", "branch."+b+".merge")
		t := target{branch: b, remote: remote}
		switch {
		case remote == "." && merge != "":
			return nil, nil, refuse("%s tracks the local branch %s, so --push has nowhere to send it; drop that with "+
				"`git branch --unset-upstream %s` and use --set-upstream, or set its remote branch with "+
				"`git branch --set-upstream-to=%s %s`; then %s", b, strings.TrimPrefix(merge, "refs/heads/"), quote(b), quote("REMOTE/"+b), quote(b), retry)
		case remote != "" && merge != "":
			if merge != "refs/heads/"+b {
				return nil, nil, wrongPushBranch(ctx, b, remote, merge, retry)
			}
			t.lease, _ = git.In(ctx).Run("rev-parse", "--verify", "-q", "refs/remotes/"+remote+"/"+b)
		case !setUpstream:
			skipped[b] = "not pushed: no upstream"
			continue
		default:
			var err error
			if t.remote, err = pushRemote(ctx, b, retry); err != nil {
				return nil, nil, err
			}
			if git.In(ctx).OK("rev-parse", "--verify", "-q", "refs/remotes/"+t.remote+"/"+b) {
				return nil, nil, refuse("%s has no upstream but %s already has a branch %s; if it is this one, run "+
					"`git branch --set-upstream-to=%s %s`, then %s", b, t.remote, b, quote(t.remote+"/"+b), quote(b), retry)
			}
			// An empty lease pushes only if the remote has no such branch,
			// whatever this repository last fetched.
			t.publish = true
		}
		if slices.Contains(defaultBranches(ctx, t.remote), b) {
			return nil, nil, refuse("%s is %s's default branch, which git sign-pass never pushes to; sign without "+
				"--push and push it yourself if that is intended", b, t.remote)
		}
		byRemote[t.remote] = append(byRemote[t.remote], t)
	}
	return byRemote, skipped, nil
}

// Destination is where a pass that pushes sends a branch: Flag is the push
// flag it needs, --push for a branch whose upstream is its own name on Remote
// or --set-upstream for one with none, and Tracking is the commit of the
// remote-tracking ref the push is leased on, "" when there is none.
type Destination struct {
	Flag, Remote, Tracking string
}

// DestinationOf is branch's Destination, decided as pushTargets decides it,
// or the refusal pushTargets makes for branch, ending with retry. It reads
// only this repository's config and refs.
func DestinationOf(ctx context.Context, branch, retry string) (Destination, error) {
	byRemote, skipped, err := pushTargets(ctx, []string{branch}, false, retry)
	if err != nil {
		return Destination{}, err
	}
	flag := "--push"
	if _, ok := skipped[branch]; ok {
		if byRemote, _, err = pushTargets(ctx, []string{branch}, true, retry); err != nil {
			return Destination{}, err
		}
		flag = "--set-upstream"
	}
	for remote, targets := range byRemote {
		return Destination{Flag: flag, Remote: remote, Tracking: targets[0].lease}, nil
	}
	return Destination{}, fmt.Errorf("no push destination for %s", branch)
}

// unpushed picks, of branches a pass leaves where they are, those a push
// would publish or move forward: each with commits since base (where it left
// the default branch, when base is empty) whose push target has no
// remote-tracking ref of its name or one behind its tip. Of the rest, one
// without an upstream (unless setUpstream) or whose remote has commits its tip
// lacks is in skipped with the reason; one the remote has at its tip, or with
// no commits since base, is in neither. pushTargets checks the branches with
// commits, refusing as it does for a moved branch. Their push, as every
// push, goes only through gate.
func unpushed(ctx context.Context, branches []string, base string, setUpstream bool, retry string) (todo []string, skipped map[string]string, err error) {
	var ahead []string
	for _, b := range branches {
		from := base
		if from == "" {
			if from, err = DefaultBase(ctx, b); err != nil {
				return nil, nil, err
			}
		}
		if n, _ := git.In(ctx).Run("rev-list", "--count", from+"..refs/heads/"+b); n != "" && n != "0" {
			ahead = append(ahead, b)
		}
	}
	byRemote, skipped, err := pushTargets(ctx, ahead, setUpstream, retry)
	if err != nil {
		return nil, nil, err
	}
	for _, targets := range byRemote {
		for _, t := range targets {
			tip, err := git.In(ctx).Run("rev-parse", "refs/heads/"+t.branch)
			if err != nil {
				return nil, nil, err
			}
			switch {
			case t.lease == tip:
			case t.lease == "" || git.In(ctx).OK("merge-base", "--is-ancestor", t.lease, tip):
				todo = append(todo, t.branch)
			default:
				skipped[t.branch] = fmt.Sprintf("not pushed: %s/%s has commits %s lacks", t.remote, t.branch, t.branch)
			}
		}
	}
	sort.Strings(todo)
	return todo, skipped, nil
}

// pushUnmoved is a pass on branch that found nothing to sign, and early its
// result, with push or setUpstream: it pushes branch as pushAll does when
// unpushed picks it, and adds to early, as pushed, where it went or why it
// did not.
func pushUnmoved(ctx context.Context, branch, base string, early map[string]string, setUpstream bool) (any, error) {
	retry := "run the pass again"
	todo, pushed, err := unpushed(ctx, []string{branch}, base, setUpstream, retry)
	if err != nil {
		return nil, err
	}
	if len(todo) > 0 {
		if err := sshmux.Check(ctx, retry); err != nil {
			return nil, err
		}
		if o := options(ctx); o.Brief {
			announceTouch(o.Err)
		}
		done, err := pushAll(ctx, branch, pushes{Branches: todo, SetUpstream: setUpstream})
		if err != nil {
			return nil, err
		}
		maps.Copy(pushed, done)
	}
	if len(pushed) == 0 {
		return early, nil
	}
	result := map[string]any{"pushed": pushed}
	for k, v := range early {
		result[k] = v
	}
	return result, nil
}

// defaultBranches are the names remote's default branch may have: the one
// refs/remotes/REMOTE/HEAD points at, or main and master when this repository
// has not recorded it (`git remote set-head REMOTE --auto` records it).
func defaultBranches(ctx context.Context, remote string) []string {
	if head, err := git.In(ctx).Run("symbolic-ref", "-q", "refs/remotes/"+remote+"/HEAD"); err == nil {
		if name, ok := strings.CutPrefix(head, "refs/remotes/"+remote+"/"); ok {
			return []string{name}
		}
	}
	return []string{"main", "master"}
}

// pushRemote is where a branch without an upstream is published:
// branch.NAME.pushRemote, then remote.pushDefault, then the only remote, then
// origin.
func pushRemote(ctx context.Context, branch, retry string) (string, error) {
	for _, key := range []string{"branch." + branch + ".pushRemote", "remote.pushDefault"} {
		if remote, _ := git.In(ctx).Run("config", "--get", key); remote != "" {
			return remote, nil
		}
	}
	out, err := git.In(ctx).Run("remote")
	if err != nil {
		return "", err
	}
	remotes := strings.Fields(out)
	switch {
	case len(remotes) == 1:
		return remotes[0], nil
	case slices.Contains(remotes, "origin"):
		return "origin", nil
	case len(remotes) == 0:
		return "", refuse("%s has no upstream and there is no remote to publish it to", branch)
	}
	return "", refuse("%s has no upstream and it is not clear which of the remotes %s to publish it to; "+
		"choose with `git config remote.pushDefault REMOTE`, then %s", branch, strings.Join(remotes, ", "), retry)
}

// verifyHistory checks the pass's branches at tips (verify).
func verifyHistory(ctx context.Context, p *pending, tips map[string]string) error {
	tip := tips[p.Branch]
	if p.Squash {
		if err := history.Match(ctx, p.Kept, p.Start, tip, p.Branch); err != nil {
			return err
		}
	} else {
		shape, err := fullShape(ctx, p.Start, tip)
		if err != nil {
			return err
		}
		if strings.Join(shape, "\x02") != strings.Join(p.Shape, "\x02") {
			return refuse("re-signing changed a commit's files, author or message; the unsigned branch is %s%s",
				BackupRef, p.Branch)
		}
	}
	marks, err := git.In(ctx).Run("log", "--format=%h %G?", p.Start+".."+tip)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(marks, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] != "G" && f[1] != "U" {
			return refuse("commit %s has no good signature", f[0])
		}
	}
	return verifyLandings(ctx, p, tips)
}

// verifyLandings checks the stacked branches at tips (verify).
func verifyLandings(ctx context.Context, p *pending, tips map[string]string) error {
	var stale []string
	for _, b := range p.Stacked {
		if tips[b] == p.Before[b] {
			stale = append(stale, b)
		}
	}
	if len(stale) > 0 {
		return refuse("these branches still point at unsigned commits the pass replaced: %s; point each at its signed copy on %s "+
			"(`git branch -f BRANCH COMMIT`, or `git reset --keep COMMIT` where it is checked out), then run "+
			"`%s`", strings.Join(stale, ", "), p.Branch, p.resume(ctx))
	}
	var misplaced []string
	for _, b := range p.Stacked {
		k, ok := p.Lands[b]
		if !ok {
			continue
		}
		want, err := landing(ctx, p.Start, tips[p.Branch], k)
		if err != nil {
			return err
		}
		if tips[b] != want {
			misplaced = append(misplaced, b+" belongs at "+want)
		}
	}
	if len(misplaced) > 0 {
		return refuse("these branches are not on the signed copy of the last commit they keep: %s; point each there "+
			"(`git branch -f BRANCH COMMIT`, or `git reset --keep COMMIT` where it is checked out), then run `%s`",
			strings.Join(misplaced, ", "), p.resume(ctx))
	}
	return nil
}

func finishPush(ctx context.Context, todo pushes) (map[string]string, error) {
	pushed := maps.Clone(todo.Skipped)
	if pushed == nil {
		pushed = map[string]string{}
	}
	for _, u := range todo.URLs {
		for _, r := range u.Refs {
			remote := u.remote(r)
			if _, err := git.In(ctx).Run("update-ref", "refs/remotes/"+remote+"/"+r.Branch, r.New); err != nil {
				return nil, err
			}
			pushed[r.Branch] = remote + " refs/heads/" + r.Branch
			if !r.Publish {
				continue
			}
			if _, err := git.In(ctx).Run("config", "branch."+r.Branch+".remote", remote); err != nil {
				return nil, err
			}
			if _, err := git.In(ctx).Run("config", "branch."+r.Branch+".merge", "refs/heads/"+r.Branch); err != nil {
				return nil, err
			}
			pushed[r.Branch] += ", now its upstream"
		}
	}
	return pushed, nil
}

// pushURL updates todo in place and saves the complete checkpoint after
// taking its snapshot and after each successful push: of one ref, or for a
// squash of every ref left, atomically, as pushing a stack one branch at a
// time would show an upper pull request its base's changes in between,
// which may dismiss its approval.
func pushURL(ctx context.Context, todo *pushes, i int, path, retry string, env []string) error {
	u := &todo.URLs[i]
	if u.NeedsSnapshot && !u.Done {
		// %v, as for a failed push: a refusal wrapped here would be
		// reported without the command that resumes the push.
		if err := u.snapshot(ctx, env, todo.Squash); err != nil {
			resume := fmt.Errorf("%v%s; the branches are signed, so fix the cause and %s", err, pushedTo(todo.URLs), retry)
			return todo.unsquash(ctx, path, err, resume)
		}
		if err := writeJSON(path, todo); err != nil {
			return err
		}
	}
	for _, batch := range u.batches(todo.Squash) {
		var refs []refPush
		for _, j := range batch {
			r := u.Refs[j]
			r.Remote = u.remote(r)
			refs = append(refs, r)
		}
		if err := pushRefs(ctx, u.URL, refs, env); err != nil {
			var r refusal.Refusal
			if errors.As(err, &r) {
				return refuse("%v%s; fix the cause and %s", err, pushedTo(todo.URLs), retry)
			}
			return fmt.Errorf("%v%s; the branches are signed, so fix the cause and %s", err, pushedTo(todo.URLs), retry)
		}
		for _, j := range batch {
			u.Refs[j].Done = true
		}
		if err := writeJSON(path, todo); err != nil {
			return err
		}
	}
	u.Done = true
	return nil
}

// batches are the indexes in u.Refs of the refs left to push, one push
// each: one ref per push, or, with squash, all of them in one.
func (u *urlPush) batches(squash bool) [][]int {
	var batches [][]int
	for j := range u.Refs {
		switch {
		case u.Done || u.Refs[j].Done:
		case squash && len(batches) > 0:
			batches[0] = append(batches[0], j)
		default:
			batches = append(batches, []int{j})
		}
	}
	return batches
}

func advertisedRefs(out []byte, wanted map[string]bool, what string) (map[string]string, error) {
	observed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s returned an unexpected ref advertisement", what)
		}
		oid := fields[0]
		validOID := (len(oid) == 40 || len(oid) == 64) && strings.Trim(oid, "0123456789abcdef") == ""
		if !wanted[fields[1]] || !validOID || observed[fields[1]] != "" {
			return nil, fmt.Errorf("%s returned an unexpected ref advertisement", what)
		}
		observed[fields[1]] = fields[0]
	}
	return observed, nil
}

func rebaseStopped(ctx context.Context, p *pending, retry *retrier, stderr string, aborted, folded bool) error {
	// Whatever kept git from writing a commit, the `git rebase --continue`
	// this prints makes it again.
	if rm := rebaseMerge(ctx); !aborted && unwritten.MatchString(stderr) && exists(rm) {
		if _, err := putBackPick(ctx, rm); err != nil {
			return err
		}
	}
	unlock := retry.locked()
	cont, also := carryOn(ctx, p)
	if aborted {
		what := "the key refused the first signature, usually at a missed touch, so nothing is signed yet"
		if folded {
			what = "the key refused a signature in a fold of fixup!, amend! or squash! commits, which the pass " +
				"does not retry in place, so it undid the rebase: nothing on " + p.Branch + " is signed yet"
		}
		return fmt.Errorf("%s. Run `%s`, touching the key when it blinks (up to %s), to sign from the start%s. "+
			"The unsigned branch is kept as %s%s%s", what, p.resume(ctx), touches(rangeSignatures(ctx, p)), also, BackupRef,
			p.Branch, unlock)
	}
	return fmt.Errorf("the rebase stopped, usually at a missed key touch. Run `%s` "+
		"(touching the key when it blinks, up to %s), then `%s`%s. The unsigned branch is kept as "+
		"%s%s%s", cont, touches(todoSignatures(ctx)), p.resume(ctx), also, BackupRef, p.Branch, unlock)
}

// startPass returns nil pending state when the pass has no signing to finish;
// its result and error then belong directly to Run's caller.
func startPass(ctx context.Context, branch, base, path string, push, setUpstream bool) (_ *pending, _ any, err error) {
	var p *pending
	if exists(path) {
		return nil, nil, refuse("a signing pass on %s is already in progress; finish it with --resume, or remove %s", branch, path)
	}
	if dirty, _ := git.In(ctx).Run("status", "--porcelain", "--untracked-files=no"); dirty != "" {
		return nil, nil, refuse("this worktree has uncommitted changes; commit them (unsigned) first")
	}
	var moves map[string]squashMove
	if options(ctx).Squash {
		if moves, err = squashFirst(ctx, base, []string{branch}); err != nil {
			return nil, nil, err
		}
		// Until the pending state is saved, a refusal leaves nothing to
		// resume, so the branches go back to what reviewers approved.
		defer func() {
			if !exists(path) {
				err = undoSquash(ctx, moves, err)
			}
		}()
	}
	var early map[string]string
	if p, early, err = prepare(ctx, branch, base); err != nil {
		return nil, nil, err
	}
	if early != nil {
		if !push && !setUpstream {
			return nil, early, nil
		}
		result, err := pushUnmoved(ctx, branch, base, early, setUpstream)
		return nil, result, err
	}
	p.push, p.setUpstream = push, setUpstream
	p.Unsquashed, p.Backups = unsquashedRefs(moves)
	if err := p.announcePass(ctx, branch, push, setUpstream); err != nil {
		return nil, nil, err
	}
	if err := sign(ctx, p, path); err != nil {
		return nil, nil, err
	}
	return p, nil, nil
}

func (p *pending) announcePass(ctx context.Context, branch string, push, setUpstream bool) error {
	pushBranches, urls := 0, 0
	if push || setUpstream {
		byRemote, _, err := pushTargets(ctx, append([]string{branch}, p.Stacked...), setUpstream, "run the pass again")
		if err != nil {
			return err
		}
		if err := sshmux.Check(ctx, "run the pass again"); err != nil {
			return err
		}
		pushBranches, urls = pushShare(ctx, byRemote)
	}
	o := options(ctx)
	if o.Brief {
		commits := len(p.Shape)
		if p.Squash {
			commits = len(p.Kept)
		}
		announce(o.Err, commits, 1+len(p.Stacked), pushBranches, urls, signatures(ctx, p.Start, "refs/heads/"+branch)+urls)
	}
	return nil
}

func (p *pending) retryDescription(ctx context.Context, folded bool) string {
	what := "signing " + p.Branch
	if folded {
		what = fmt.Sprintf("signing %s again from the start, up to %s, as a refusal in a fold of fixup!, "+
			"amend! or squash! commits is not retried in place", p.Branch, touches(rangeSignatures(ctx, p)))
	}
	return what
}

func (u *urlPush) acceptSnapshot(observed map[string]string, squash bool) error {
	for _, r := range u.Refs {
		if r.Done {
			continue
		}
		// A squash replaces what reviewers approved, so the URL must hold
		// that.
		if old := observed["refs/heads/"+r.Branch]; squash && (old == "" || r.Publish) {
			return refuse("%s at %s is not there, so no pull request there holds what --squash folded; fetch and "+
				"review that destination before pushing", r.Branch, u.URL)
		}
		// A URL may already hold New: another URL of the same repository
		// pushed it, or another client did. A published branch must still
		// be absent.
		if old := observed["refs/heads/"+r.Branch]; old != "" && old != r.Old && (r.Publish || old != r.New) {
			return refuse("%s at %s changed from the expected %.12s to %.12s; fetch and review that destination before pushing", r.Branch, u.URL, r.Old, old)
		}
	}
	for i := range u.Refs {
		if !u.Refs[i].Done {
			u.Refs[i].Old = observed["refs/heads/"+u.Refs[i].Branch]
		}
	}
	u.NeedsSnapshot = false
	return nil
}

func wrongPushBranch(ctx context.Context, b, remote, merge, retry string) error {
	fix := fmt.Sprintf("`git branch --unset-upstream %s` and use --set-upstream", quote(b))
	if git.In(ctx).OK("rev-parse", "--verify", "-q", "refs/remotes/"+remote+"/"+b) {
		fix = fmt.Sprintf("`git branch --set-upstream-to=%s %s`", quote(remote+"/"+b), quote(b))
	}
	return refuse("%s tracks %s/%s, a different branch, and --push only pushes a branch to its own "+
		"name; point it at its own with %s, then %s", b, remote, strings.TrimPrefix(merge, "refs/heads/"), fix, retry)
}

func resumePass(ctx context.Context, branch, path string, push, setUpstream bool) (*pending, any, error) {
	p := &pending{}
	found, err := readJSON(path, p)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		result, err := retryPush(ctx, branch, setUpstream)
		return nil, result, err
	}
	p.push, p.setUpstream = push, setUpstream
	// A pass whose first signature the key refused rewrote nothing.
	if tip, _ := git.In(ctx).Run("rev-parse", "refs/heads/"+p.Branch); tip == p.Before[p.Branch] {
		if o := options(ctx); o.Brief {
			announceTouch(o.Err)
		}
		if err := rebase(ctx, p); err != nil {
			return nil, nil, err
		}
	}
	return p, nil, nil
}

func (p *pending) rebaseArgs(ctx context.Context) []string {
	upstream := []string{p.Start}
	if p.Onto != "" {
		upstream = []string{"--onto", p.Onto, p.Fork}
	}
	o := options(ctx)
	if !o.Brief {
		count, _ := git.In(ctx).Run("rev-list", "--count", upstream[len(upstream)-1]+"..refs/heads/"+p.Branch)
		fmt.Fprintf(o.Err, "signing %s commits on %s; touch the key for each when it blinks\n", count, p.Branch)
	}
	args := []string{"rebase", "--force-rebase", "--gpg-sign", "--update-refs"}
	if p.Fixups {
		args = append(args, "-i", "--autosquash")
	} else {
		// rebase.autoSquash would fold them otherwise.
		args = append(args, "--no-autosquash")
	}
	args = append(append(args, upstream...), p.Branch)
	return args
}
