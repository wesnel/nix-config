package loop

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/pushguard"
)

// remoteView is what GitHub reports about the head and base of a pull
// request about to be opened.
type remoteView struct {
	Heads map[string]string // branch to its tip, for branches that exist
	PRs   map[string]*PR    // head branch to an open same-repository PR
}

func viewRemote(ctx context.Context, repo *Repo, branch, base string) (*remoteView, error) {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	type ref struct{ Target struct{ Oid string } }
	type prs struct{ Nodes []*PR }
	var data struct {
		Repository struct {
			Head, Base       *ref
			HeadPRs, BasePRs prs
		}
	}
	err := graphQL(ctx, `query($owner: String!, $name: String!, $head: String!, $base: String!, $headRef: String!, $baseRef: String!) {
		repository(owner: $owner, name: $name) {
			head: ref(qualifiedName: $headRef) { target { oid } }
			base: ref(qualifiedName: $baseRef) { target { oid } }
			headPRs: pullRequests(headRefName: $head, states: OPEN, first: 100) { nodes { `+prFields+` } }
			basePRs: pullRequests(headRefName: $base, states: OPEN, first: 100) { nodes { `+prFields+` } }
		}
	}`, map[string]any{"owner": owner, "name": name, "head": branch, "base": base,
		"headRef": "refs/heads/" + branch, "baseRef": "refs/heads/" + base}, &data)
	if err != nil {
		return nil, err
	}
	view := &remoteView{Heads: map[string]string{}, PRs: map[string]*PR{}}
	for b, r := range map[string]*ref{branch: data.Repository.Head, base: data.Repository.Base} {
		if r != nil {
			view.Heads[b] = r.Target.Oid
		}
	}
	// A fork's PR can share a head name with a branch here; it says nothing
	// about this repository's branches.
	for _, pr := range append(data.Repository.HeadPRs.Nodes, data.Repository.BasePRs.Nodes...) {
		if pr != nil && !pr.IsCrossRepository {
			view.PRs[pr.HeadRefName] = pr
		}
	}
	return view, nil
}

// checkOpen is the policy open applies before it writes: a branch that is
// not a default branch and heads no open pull request, which GitHub lacks or
// has at local, the local branch's tip ("" when there is none), based on the
// default branch or on the head of an open pull request by the user in this
// repository. It returns the base's tip on GitHub.
func checkOpen(repo *Repo, view *remoteView, branch, base, local string) (string, error) {
	if branch == repo.Default || branch == "main" || branch == "master" {
		return "", refuse("%s is a default branch; commit the change to a branch of its own (`git switch -c NAME`) and open that", branch)
	}
	if branch == base {
		return "", refuse("%s cannot be its own base; pass the branch it stacks on as `--base`, or leave `--base` out", branch)
	}
	if pr := view.PRs[branch]; pr != nil {
		return "", refuse("%s is already the head of #%d, and open only opens new pull requests; "+
			"its later commits reach GitHub through `git sign-pass --push`, which the operator runs", branch, pr.Number)
	}
	if oid := view.Heads[branch]; oid != "" && local != "" && oid != local {
		return "", refuse("%s is on GitHub at %.12s but at %.12s here, and open opens a pull request for a branch "+
			"GitHub has only when GitHub has it at the local tip; ask the operator to push it with `git sign-pass "+
			"--push`, or to fetch it, then open again", branch, oid, local)
	}
	if base != repo.Default {
		if _, err := checkBranch(repo, view.PRs, base); err != nil {
			return "", refuse("the base must be %s or the head of an open pull request by %s in %s (%v); "+
				"open the base with `agent-pr open` first, or leave `--base` out", repo.Default, repo.Viewer, repo.Slug, err)
		}
	}
	oid := view.Heads[base]
	if oid == "" {
		return "", refuse("%s does not exist on GitHub; open it with `agent-pr open` first, or leave `--base` out", base)
	}
	return oid, nil
}

// checkLocal returns the tip of the local branch and the commits GitHub
// already has that it can be measured against. A stacked branch must contain
// its base as GitHub has it, so the pull request shows only its own commits.
// For a branch onGitHub, its own remote-tracking refs are not among those
// commits, so the pull request's commits are still counted and linted.
func checkLocal(ctx context.Context, repo *Repo, branch, base, baseOid, local string, onGitHub bool) (string, []string, error) {
	var known []string
	if git.In(ctx).OK("cat-file", "-e", baseOid+"^{commit}") {
		known = append(known, baseOid)
	}
	if base != repo.Default {
		if known == nil {
			return "", nil, refuse("%s on GitHub is at %.12s, which is not in this repository; ask the operator to fetch it,"+
				"then open again", base, baseOid)
		}
		if !git.In(ctx).OK("merge-base", "--is-ancestor", baseOid, local) {
			return "", nil, refuse("%s does not contain %.12s, the tip of %s on GitHub; rebase it onto that commit "+
				"with `git -c commit.gpgsign=false rebase`, then open again", branch, baseOid, base)
		}
	}
	names, err := remotesOf(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	if parent, err := unmergedParent(ctx, repo, names, branch, base, local, known); err != nil {
		return "", nil, err
	} else if parent != "" {
		return "", nil, refuse("%s contains commits of %s, a branch on GitHub that %s lacks, so its pull request would carry them; "+
			"open it with `--base %s`", branch, parent, base, parent)
	}
	for _, name := range names {
		if onGitHub {
			known = append(known, "--exclude="+name+"/"+branch)
		}
		known = append(known, "--remotes="+name+"/*")
	}
	count, err := git.In(ctx).Run(append([]string{"rev-list", "--count", local, "--not"}, known...)...)
	if err != nil {
		return "", nil, err
	}
	if n, _ := strconv.Atoi(count); n == 0 {
		return "", nil, refuse("%s has no commits that GitHub lacks, so there is nothing to open; "+
			"commit the change first, or say in the report that nothing changed", branch)
	}
	if err := lintNew(ctx, branch, local, known); err != nil {
		return "", nil, err
	}
	return local, known, nil
}

// unmergedParent names the remote branch, other than branch, base and the
// default branch, that local contains and the base's commits (baseCommits)
// lack: the nearest one, when there are several. It is "" when there is none.
func unmergedParent(ctx context.Context, repo *Repo, remotes []string, branch, base, local string, baseCommits []string) (string, error) {
	baseCommits = fetchedBaseCommits(ctx, remotes, base, baseCommits)
	best, bestCount := "", 0
	for _, name := range remotes {
		refs, err := git.In(ctx).Run("for-each-ref", "--format=%(refname)", "refs/remotes/"+name+"/")
		if err != nil {
			return "", err
		}
		for _, ref := range strings.Fields(refs) {
			short := strings.TrimPrefix(ref, "refs/remotes/"+name+"/")
			if short == "HEAD" || short == branch || short == base || short == repo.Default ||
				!git.In(ctx).OK("merge-base", "--is-ancestor", ref, local) {
				continue
			}
			out, err := git.In(ctx).Run(append([]string{"rev-list", "--count", ref, "--not"}, baseCommits...)...)
			if err != nil {
				return "", err
			}
			// The branch with the most commits beyond the base is the one
			// nearest the head; a tie goes to the first name.
			if n, _ := strconv.Atoi(out); n > bestCount || (n == bestCount && n > 0 && short < best) {
				best, bestCount = short, n
			}
		}
	}
	return best, nil
}

func fetchedBaseCommits(ctx context.Context, remotes []string, base string, baseCommits []string) []string {
	if len(baseCommits) == 0 {
		// The base's tip is not in this checkout; what was fetched of it stands in.
		for _, name := range remotes {
			if git.In(ctx).OK("rev-parse", "--verify", "-q", "refs/remotes/"+name+"/"+base) {
				baseCommits = append(baseCommits, "refs/remotes/"+name+"/"+base)
			}
		}
	}
	return baseCommits
}

// lintNew refuses unless every commit local has and known lacks passes
// history.LintMessage as it stands: the signing pass keeps fixup!, amend!
// and squash! commits and signs each one unchanged, so a fold does not
// mend the message it targets until it is folded in. An amend! or squash!
// carries its body into its target when folded, so the advice for one is
// to make it again without the offending text.
func lintNew(ctx context.Context, branch, local string, known []string) error {
	commits, err := history.Log(ctx, append([]string{local, "--not"}, known...)...)
	if err != nil {
		return err
	}
	for _, c := range commits {
		problems := history.LintMessage(ctx, c.Message)
		if len(problems) == 0 {
			continue
		}
		fix := "unless it is a fold itself, commit an amend! that rewords it " +
			"(`git -c commit.gpgsign=false commit --allow-empty -m 'amend! SUBJECT' -m 'NEW MESSAGE'`); then fold the folds in with " +
			"`git -c commit.gpgsign=false rebase --autosquash --keep-base BASE`"
		if kind, _ := history.Fold(c.Message); kind == history.Amend || kind == history.Squash {
			// --no-autosquash: with rebase.autoSquash set, the rebase would
			// fold this commit, and every review chunk, into its target.
			fold, _, _ := strings.Cut(history.Subject(c.Message), " ")
			fix = "folding it would carry that text into the commit it targets, so make the " + fold +
				" again without that text, rewording it in `git -c commit.gpgsign=false rebase -i --no-autosquash --keep-base BASE`"
		}
		return refuse("%s's commit %q has a message where %s, and the signing pass signs every commit as it stands. "+
			"Fix it before opening: %s, BASE the branch the pull request goes into, and run `agent-pr open` again",
			branch, history.Subject(c.Message), strings.Join(problems, ", and "), fix)
	}
	return nil
}

// remotesOf names the remotes that fetch from repo, origin first.
func remotesOf(ctx context.Context, repo *Repo) ([]string, error) {
	remotes, err := githubRemotes(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for name, slug := range remotes {
		if slug == repo.Slug {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		if (names[i] == "origin") != (names[j] == "origin") {
			return names[i] == "origin"
		}
		return names[i] < names[j]
	})
	return names, nil
}

// setUpstream makes the branch track its copy on GitHub, which is where `git
// sign-pass --push` sends it. Without this a branch started from
// origin/<default> would still track the default branch.
func setUpstream(ctx context.Context, repo *Repo, branch string) error {
	names, err := remotesOf(ctx, repo)
	if err != nil || len(names) == 0 {
		return err
	}
	if _, err := git.In(ctx).Run("config", "branch."+branch+".remote", names[0]); err != nil {
		return err
	}
	_, err = git.In(ctx).Run("config", "branch."+branch+".merge", "refs/heads/"+branch)
	return err
}

// opening is what Open would do, found before it writes anything: open
// branch against base, at local, uploading objects unless GitHub has the
// branch (onGitHub). known are the rev-list arguments, after --not, of the
// commits GitHub has.
type opening struct {
	branch, base, local string
	onGitHub            bool
	objects             *objectSet
	known               []string
}

// planOpen makes every check Open makes before it writes, against view,
// what viewRemote reports for branch and base, and returns what Open would
// do. own checks the signatures of base..tip for a branch GitHub has:
// ownCommits for Open, which proves them in a directory of the protected
// state home, and operatorFormatSigned for agent-pr publication-status, which writes
// nothing.
func planOpen(ctx context.Context, repo *Repo, view *remoteView, branch, base string, own func(ctx context.Context, branch, base, tip string) error) (*opening, error) {
	tip, err := git.In(ctx).Run("rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if err != nil {
		return nil, err
	}
	baseOid, err := checkOpen(repo, view, branch, base, tip)
	if err != nil {
		return nil, err
	}
	o := &opening{branch: branch, base: base, onGitHub: view.Heads[branch] != "", objects: &objectSet{}}
	local, known, err := checkLocal(ctx, repo, branch, base, baseOid, tip, o.onGitHub)
	if err != nil {
		return nil, err
	}
	if o.onGitHub {
		if err := own(ctx, branch, baseOid, local); err != nil {
			return nil, err
		}
	}
	o.local, o.known = local, known
	if !o.onGitHub {
		// The API bypasses git's pre-push hooks, so the check git-push-guard
		// makes is made here.
		absent := strings.Repeat("0", 40)
		update := pushguard.Update{LocalRef: "refs/heads/" + branch, Local: local, RemoteRef: "refs/heads/" + branch, Remote: absent}
		if err := pushguard.Check(context.WithoutCancel(ctx), "https://github.com/"+repo.Slug, []pushguard.Update{update}, pushguard.GitHub()); err != nil {
			return nil, err
		}
		if o.objects, err = missingObjects(ctx, []string{local}, known); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// dryRun is Open's result for a dry run that would do o.
func (o *opening) dryRun() map[string]any {
	return map[string]any{"wouldOpen": map[string]any{"branch": o.branch, "base": o.base, "head": o.local, "draft": true,
		"onGitHub": o.onGitHub}, "objects": o.objects.counts()}
}

// Open pushes a branch GitHub does not have through the API, as Push does,
// and opens it as a draft pull request against base (default: the default
// branch). A branch GitHub already has at the local tip, with no open pull
// request and verified operator-key signatures (checkOpen, ownCommits), it opens
// as it is: nothing is uploaded, and a failure to open leaves the branch on
// GitHub, since open did not create it. It never marks the pull request ready
// for review. A dry run says what it would open, with onGitHub, and the
// objects it would upload.
func Open(ctx context.Context, branch, base, title, body string, dryRun bool) (any, error) {
	if strings.TrimSpace(title) == "" {
		return nil, errors.New("open needs --title")
	}
	if err := checkPublic(ctx, "the pull request's title and description", title+"\n\n"+body, nil, "run `agent-pr open` again"); err != nil {
		return nil, err
	}
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		if branch, err = currentBranch(ctx); err != nil {
			return nil, err
		}
	}
	if base == "" {
		base = repo.Default
	}
	view, err := viewRemote(ctx, repo, branch, base)
	if err != nil {
		return nil, err
	}
	o, err := planOpen(ctx, repo, view, branch, base, ownCommits)
	if err != nil {
		return nil, err
	}
	if dryRun {
		return o.dryRun(), nil
	}
	local := o.local

	calls, refID, err := o.createBranch(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	var opened struct {
		CreatePullRequest struct {
			PullRequest struct {
				Number  int
				URL     string
				IsDraft bool
			}
		}
	}
	err = graphQL(ctx, `mutation($input: CreatePullRequestInput!) {
		createPullRequest(input: $input) { pullRequest { number url isDraft } }
	}`, map[string]any{"input": map[string]any{"repositoryId": repo.ID, "baseRefName": base, "headRefName": branch,
		"title": title, "body": body, "draft": true}}, &opened)
	if err != nil && refID == "" {
		return nil, fmt.Errorf("opening the pull request failed, and %s stays on GitHub as it was: %w", branch, err)
	}
	if err != nil {
		// Without a pull request the branch open created is outside every
		// later check, so it is taken back down.
		undo := graphQL(ctx, `mutation($input: DeleteRefInput!) { deleteRef(input: $input) { clientMutationId } }`,
			map[string]any{"input": map[string]any{"refId": refID}}, nil)
		if undo != nil {
			return nil, fmt.Errorf("opening the pull request failed (%w), and deleting %s from GitHub again failed too: %v", err, branch, undo)
		}
		return nil, fmt.Errorf("opening the pull request failed, so %s was deleted from GitHub again: %w", branch, err)
	}
	pr := opened.CreatePullRequest.PullRequest
	recordOpened(ctx, branch, pr.URL)
	if err := recordTracking(ctx, repo, branch, local); err != nil {
		return nil, err
	}
	if err := setUpstream(ctx, repo, branch); err != nil {
		return nil, err
	}
	if !pr.IsDraft {
		return nil, refuse("GitHub opened #%d (%s) ready for review although a draft was asked for; tell the operator", pr.Number, pr.URL)
	}
	result := map[string]any{"pr": pr.Number, "url": pr.URL, "draft": pr.IsDraft, "branch": branch, "base": base,
		"head": local, "apiCalls": calls + 1}
	for k, v := range stackOpened(ctx, repo, branch, base, pr.Number) {
		result[k] = v
	}
	return result, nil
}

func (o *opening) createBranch(ctx context.Context, repo *Repo, branch string) (int, string, error) {
	local := o.local
	var err error
	calls, refID := 0, ""
	if !o.onGitHub {
		if calls, err = o.objects.upload(ctx, repo.Slug); err != nil {
			return 0, "", err
		}
		var created struct {
			CreateRef struct{ Ref struct{ ID string } }
		}
		err = graphQL(ctx, `mutation($input: CreateRefInput!) { createRef(input: $input) { ref { id } } }`,
			map[string]any{"input": map[string]any{"repositoryId": repo.ID, "name": "refs/heads/" + branch, "oid": local}}, &created)
		if err != nil {
			return 0, "", err
		}
		calls, refID = calls+1, created.CreateRef.Ref.ID
	}
	return calls, refID, nil
}
