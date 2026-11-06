package loop

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
)

// stacksVersion is the REST API version GitHub serves stacks under.
const stacksVersion = "2026-03-10"

// stacksREST changes stacks; tests replace it to fake GitHub.
var stacksREST = func(ctx context.Context, method, path string, body, out any) error {
	return gh.RESTVersion(ctx, stacksVersion, method, path, body, out)
}

// Link puts open PRs by the user, named by number or branch bottom first and
// each based on the one before, into one GitHub stack: onto the top of the
// stack the lowest is already in or is based on, or else into a new one.
// PRs already in that stack, in that order, are left as they are.
func Link(ctx context.Context, targets []string) (any, error) {
	if len(targets) == 0 {
		return nil, errors.New("link takes the PRs to stack, bottom first; see agent-pr --help")
	}
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	prs, err := openPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	var chain []*PR
	for _, t := range targets {
		branch, err := prBranch(repo, prs, t)
		if err != nil {
			return nil, err
		}
		pr, err := checkBranch(repo, prs, branch)
		if err != nil {
			return nil, err
		}
		chain = append(chain, pr)
	}
	return link(ctx, repo, prs, chain)
}

// StackEntry describes one PR of a stack.
type StackEntry struct {
	Branch    string   `json:"branch"`
	PR        int      `json:"pr"`
	Base      string   `json:"base"`
	Draft     bool     `json:"draft"`
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	RemoteOid string   `json:"remoteOid"`
	LocalOid  string   `json:"localOid,omitempty"`
	Children  []string `json:"children"`
}

// Stack describes the stack of open PRs containing target, a PR or its
// branch (default: HEAD), as their bases chain them, and GitHub's record of
// the stack target is in.
func Stack(ctx context.Context, target string) (any, error) {
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	prs, err := openPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	branch, err := prBranch(repo, prs, target)
	if err != nil {
		return nil, err
	}
	record, err := githubStack(ctx, repo, prs[branch].Number)
	if err != nil {
		return nil, err
	}
	order := stackOrder(prs, branch)
	linear := true
	var entries []StackEntry
	for _, b := range order {
		pr := prs[b]
		entry := StackEntry{Branch: b, PR: pr.Number, Base: pr.BaseRefName, Draft: pr.IsDraft,
			Title: pr.Title, URL: pr.URL, RemoteOid: pr.HeadRefOid, Children: []string{}}
		if oid, err := git.Run("rev-parse", "--verify", "-q", "refs/heads/"+b); err == nil {
			entry.LocalOid = oid
		}
		for _, c := range order {
			if prs[c].BaseRefName == b {
				entry.Children = append(entry.Children, c)
			}
		}
		linear = linear && len(entry.Children) <= 1
		entries = append(entries, entry)
	}
	return map[string]any{"repo": repo.Slug, "linear": linear, "stack": entries, "github": record}, nil
}

// link puts chain, bottom first, into one GitHub stack, as Link describes.
func link(ctx context.Context, repo *Repo, prs map[string]*PR, chain []*PR) (map[string]any, error) {
	target, k, err := linkTarget(ctx, repo, prs, chain)
	if err != nil {
		return nil, err
	}
	if k > 0 && k == len(chain) {
		return map[string]any{"stack": target.Number, "added": []int{}}, nil
	}
	added := []int{}
	for _, pr := range chain[k:] {
		added = append(added, pr.Number)
	}
	body := map[string]any{"pull_requests": added}
	if target == nil {
		if len(added) < 2 {
			return nil, refuse("#%d is in no GitHub stack, and neither is a pull request it is based on, so it would be "+
				"a stack of one; name the pull requests to stack bottom first, as `agent-pr link LOWER UPPER`", added[0])
		}
		var created struct{ Number int }
		if err := stackWrite(ctx, "POST", fmt.Sprintf("repos/%s/stacks", repo.Slug), body, &created); err != nil {
			return nil, err
		}
		return map[string]any{"stack": created.Number, "added": added, "created": true}, nil
	}
	// Adding changes the whole stack, so each of its open PRs must be one
	// the loop may write to.
	for _, m := range target.PRs {
		if pr := prs[m.Branch]; m.State == "OPEN" && (pr == nil || pr.Number != m.PR) {
			return nil, refuse("GitHub stack #%d holds #%d, which is not an open pull request by %s, so agent-pr leaves "+
				"the stack alone; name the stack in the report for the operator", target.Number, m.PR, repo.Viewer)
		}
	}
	if err := stackWrite(ctx, "POST", fmt.Sprintf("repos/%s/stacks/%d/add", repo.Slug, target.Number), body, nil); err != nil {
		return nil, err
	}
	return map[string]any{"stack": target.Number, "added": added}, nil
}

func checkStackChain(chain []*PR) error {
	for i := 1; i < len(chain); i++ {
		below, pr := chain[i-1], chain[i]
		if pr.BaseRefName != below.HeadRefName {
			return refuse("#%d is based on %s, not on %s, the branch of #%d, and a GitHub stack is a chain of pull requests "+
				"each based on the one below; name them bottom first, or change the base with `gh pr edit %d --base %s` "+
				"once %s is rebased onto %s", pr.Number, pr.BaseRefName, below.HeadRefName, below.Number,
				pr.Number, below.HeadRefName, pr.HeadRefName, below.HeadRefName)
		}
	}
	return nil
}

func linkTarget(ctx context.Context, repo *Repo, prs map[string]*PR, chain []*PR) (*GitHubStack, int, error) {
	if err := checkStackChain(chain); err != nil {
		return nil, 0, err
	}
	stacks := make([]*GitHubStack, len(chain))
	for i, pr := range chain {
		var err error
		if stacks[i], err = githubStack(ctx, repo, pr.Number); err != nil {
			return nil, 0, err
		}
	}
	// chain[:k] is already in a stack, and chain[k:] is to be added.
	k := 0
	for k < len(chain) && stacks[k] != nil {
		k++
	}
	for i := k; i < len(chain); i++ {
		if stacks[i] != nil {
			return nil, 0, refuse("#%d is in GitHub stack #%d, but #%d below it is in none, and a stack is a single line; "+
				"`agent-pr stack %d` shows it, and unstacking is the operator's call", chain[i].Number, stacks[i].Number,
				chain[k].Number, chain[i].Number)
		}
	}
	var target *GitHubStack
	if k > 0 {
		target = stacks[0]
		if err := checkStackPrefix(target, stacks, chain, k); err != nil {
			return nil, 0, err
		}
	} else if below := prs[chain[0].BaseRefName]; below != nil {
		s, err := githubStack(ctx, repo, below.Number)
		if err != nil {
			return nil, 0, err
		}
		if s != nil {
			if at := position(s, below.Number); at+1 != len(s.PRs) {
				return nil, 0, refuse(aboveTop, below.Number, s.PRs[at+1].PR, s.Number, below.Number, s.Number)
			}
			target = s
		}
	}
	return target, k, nil
}

func checkStackPrefix(target *GitHubStack, stacks []*GitHubStack, chain []*PR, k int) error {
	at := position(target, chain[0].Number)
	for i := 1; i < k; i++ {
		if stacks[i].Number != target.Number || at+i >= len(target.PRs) || target.PRs[at+i].PR != chain[i].Number {
			return refuse("#%d and #%d are not next to each other in one GitHub stack; `agent-pr stack %d` shows "+
				"GitHub's stacks, and unstacking is the operator's call", chain[i-1].Number, chain[i].Number, chain[i].Number)
		}
	}
	if k == len(chain) {
		return nil
	}
	if top := chain[k-1]; at+k != len(target.PRs) { //nolint:gosec // linkTarget calls this only with 0 < k <= len(chain).
		return refuse(aboveTop, top.Number, target.PRs[at+k].PR, target.Number, top.Number, target.Number)
	}
	return nil
}

// aboveTop is the refusal to stack onto a PR that is not its stack's top.
const aboveTop = "#%d has #%d above it in GitHub stack #%d, and a stack is a single line; base the pull request on " +
	"the top of that stack instead of #%d, or name the stack (#%d) in the report for the operator"

// position is where number is in s, or -1.
func position(s *GitHubStack, number int) int {
	for i, m := range s.PRs {
		if m.PR == number {
			return i
		}
	}
	return -1
}

// stackWrite changes a stack, trying once more when GitHub answers 409
// because another request is changing the stack.
func stackWrite(ctx context.Context, method, path string, body, out any) error {
	err := stacksREST(ctx, method, path, body, out)
	var status *gh.StatusError
	if errors.As(err, &status) && status.Code == 409 {
		sleep(2 * time.Second)
		err = stacksREST(ctx, method, path, body, out)
	}
	return err
}

// stackOpened puts the PR numbered number, which open has just opened for
// branch on base, into the GitHub stack of the PR whose head is base. It
// returns what to add to open's result: the stack, or why the PR is in none
// and how to stack it later, since the PR stays open either way.
func stackOpened(ctx context.Context, repo *Repo, branch, base string, number int) map[string]any {
	if base == repo.Default {
		return nil
	}
	command := fmt.Sprintf("agent-pr link %s %d", base, number)
	later := func(err error) map[string]any {
		reason := err.Error()
		if !strings.Contains(reason, command) {
			reason += "; the pull request is open, in no GitHub stack, and `" + command + "` stacks it later"
		}
		return map[string]any{"unstacked": reason}
	}
	prs, err := openPRs(ctx, repo)
	if err != nil {
		return later(err)
	}
	below, err := checkBranch(repo, prs, base)
	if err != nil {
		return later(err)
	}
	command = fmt.Sprintf("agent-pr link %d %d", below.Number, number)
	opened := &PR{Number: number, HeadRefName: branch, BaseRefName: base}
	opened.Author.Login = repo.Viewer
	// Search may not list a PR this new.
	prs[branch] = opened
	stacked, err := link(ctx, repo, prs, []*PR{below, opened})
	if err != nil {
		return later(err)
	}
	return map[string]any{"stack": stacked}
}

// GitHubStack is GitHub's record of a stack of pull requests, which GitHub
// shows on each of them and merges from the bottom.
type GitHubStack struct {
	Number int           `json:"number"`
	Base   string        `json:"base"`
	PRs    []StackMember `json:"prs"`
}

// StackMember is one pull request of a GitHubStack.
type StackMember struct {
	PR     int    `json:"pr"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	URL    string `json:"url"`
}

// prBranch is the head branch of target, one of prs named by number or by
// branch, or by default the current branch.
func prBranch(repo *Repo, prs map[string]*PR, target string) (string, error) {
	if target == "" {
		var err error
		if target, err = currentBranch(); err != nil {
			return "", err
		}
	} else if n, ok := prNumber(target); ok {
		for b, pr := range prs {
			if pr.Number == n {
				return b, nil
			}
		}
		return "", refuse("#%d is not an open pull request by %s in %s; name one that is, as `agent-pr stack` lists them",
			n, repo.Viewer, repo.Slug)
	}
	if prs[target] == nil {
		return "", refuse(notHead, target, repo.Viewer)
	}
	return target, nil
}

// githubStack is the stack GitHub has pull request number in, bottom first,
// or nil.
func githubStack(ctx context.Context, repo *Repo, number int) (*GitHubStack, error) {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	var data struct {
		Repository struct {
			PullRequest struct {
				Stack *struct {
					Number      int
					BaseRefName string
					Entries     struct {
						Nodes []struct {
							Position    int
							PullRequest struct {
								Number      int
								HeadRefName string
								BaseRefName string
								State       string
								IsDraft     bool
								URL         string
							}
						}
					}
				}
			}
		}
	}
	err := graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!) {
		repository(owner: $owner, name: $name) { pullRequest(number: $number) {
			stack { number baseRefName entries(first: 100) { nodes { position
				pullRequest { number headRefName baseRefName state isDraft url } } } }
		} }
	}`, map[string]any{"owner": owner, "name": name, "number": number}, &data)
	if err != nil || data.Repository.PullRequest.Stack == nil {
		return nil, err
	}
	s := data.Repository.PullRequest.Stack
	nodes := s.Entries.Nodes
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Position < nodes[j].Position })
	stack := &GitHubStack{Number: s.Number, Base: s.BaseRefName, PRs: []StackMember{}}
	for _, n := range nodes {
		pr := n.PullRequest
		stack.PRs = append(stack.PRs, StackMember{PR: pr.Number, Branch: pr.HeadRefName, Base: pr.BaseRefName,
			State: pr.State, Draft: pr.IsDraft, URL: pr.URL})
	}
	return stack, nil
}
