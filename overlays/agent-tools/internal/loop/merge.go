package loop

import (
	"bufio"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// shellArg is target, a pull request's number or branch, as an argument
// that fish, zsh and bash all read back as target: a number without its #,
// which starts a comment, and anything else single-quoted. It is false for
// a target holding a quote, a backslash (fish reads \' and \\ inside single
// quotes), a control character, or a leading -, which agent-pr would read
// as a flag.
func shellArg(target string) (string, bool) {
	if n := strings.TrimPrefix(target, "#"); n != "" && strings.Trim(n, "0123456789") == "" {
		return n, true
	}
	if target == "" {
		return "", true
	}
	if strings.HasPrefix(target, "-") || strings.ContainsFunc(target, func(r rune) bool {
		return r == '\'' || r == '\\' || unicode.IsControl(r)
	}) {
		return "", false
	}
	return "'" + target + "'", true
}

// mergeMethods are the merge_method values merge-async takes.
var mergeMethods = []string{"merge", "squash", "rebase"}

// MergeResult is what Merge did.
type MergeResult struct {
	PR      int    `json:"pr"`
	Stack   int    `json:"stack,omitempty"`
	PRs     []int  `json:"prs"`
	Status  string `json:"status,omitempty"`
	UUID    string `json:"uuid,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

// Merge merges target, an open PR by the user named by number or branch
// (default: the current branch's), together with every open PR below it in
// its GitHub stack, as GitHub's merge-async endpoint does for a stacked PR,
// by method (default merge). It shows those PRs on the operator's terminal
// and asks GitHub only once the operator answers y there, pinning the top's
// head to the one shown. It is the operator's: the guard refuses it to
// agents, and it refuses where no terminal can be opened.
func Merge(ctx context.Context, target, method string) (any, error) {
	if method == "" {
		method = "merge"
	}
	if !slices.Contains(mergeMethods, method) {
		return nil, refuse("%q is not a merge method GitHub takes; pass `--method` as one of %s",
			method, strings.Join(mergeMethods, ", "))
	}
	tty, err := openTTY(ctx)
	if err != nil {
		command := "agent-pr merge"
		if method != "merge" {
			command += " --method " + method
		}
		why := "`agent-pr merge` asks the operator on the terminal before merging"
		arg, ok := shellArg(target)
		if !ok {
			why += fmt.Sprintf(", %q cannot be quoted alike for fish, zsh and bash, and N stands for the pull request's number", target)
			arg = "N"
		}
		return nil, noTerminal(ctx, err, why, strings.TrimSpace(command+" "+arg))
	}
	defer tty.Close()
	plan, err := MergePreview(ctx, target)
	if err != nil {
		return nil, err
	}
	result := MergeResult{PR: plan.PR, Stack: plan.Stack, PRs: []int{}}
	for _, pr := range plan.PRs {
		if pr.IsDraft {
			return nil, refuse("#%d is a draft, which GitHub does not merge; run `agent-pr ready %d`, "+
				"then run `agent-pr merge %d` again", pr.Number, plan.PR, plan.PR)
		}
		result.PRs = append(result.PRs, pr.Number)
	}

	fmt.Fprintf(tty, "\n=== Merge into %s, by %s, bottom first:\n", plan.Destination, method)
	for _, pr := range plan.PRs {
		fmt.Fprintf(tty, "  #%d %s: %s (head %s)\n", pr.Number, pr.HeadRefName, pr.Title, pr.HeadRefOid)
	}
	top := plan.PRs[len(plan.PRs)-1]
	fmt.Fprintf(tty, "=== GitHub pins only #%d's head at %s; other members can still change after rechecking. Merge? [y/N] ", top.Number, top.HeadRefOid)
	answer, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && answer == "" {
		return nil, fmt.Errorf("reading the answer: %w", err)
	}
	if strings.TrimSpace(answer) != "y" {
		result.Skipped = "not confirmed"
		return result, nil
	}
	fresh, err := recheckMergePlan(ctx, plan)
	if err != nil {
		return nil, err
	}
	for _, pr := range fresh.PRs {
		if pr.IsDraft {
			return nil, refuse("#%d became a draft after confirmation; run `agent-pr merge-preview %d` again", pr.Number, plan.PR)
		}
	}

	var reply struct {
		Status  string `json:"status"`
		Details struct {
			UUID string `json:"uuid"`
		} `json:"details"`
	}
	// sha makes GitHub refuse the merge if the top moved since it was shown.
	body := map[string]any{"merge_method": method, "sha": top.HeadRefOid}
	if err := mergeREST(ctx, "PUT", fmt.Sprintf("repos/%s/pulls/%d/merge-async", plan.Repository, top.Number), body, &reply); err != nil {
		return nil, fmt.Errorf("asking GitHub to merge #%d: %w", top.Number, err)
	}
	result.Status, result.UUID = reply.Status, reply.Details.UUID
	return result, nil
}

func mergeTargets(repo *Repo, prs map[string]*PR, top *PR, stack *GitHubStack) ([]*PR, string, error) {
	// What GitHub merges: the top and, in a stack, every open PR below it.
	merged := []*PR{top}
	into := top.BaseRefName
	if stack != nil {
		merged, into = nil, stack.Base
		for _, m := range stack.PRs[:position(stack, top.Number)+1] {
			if m.State != "OPEN" {
				continue
			}
			pr := prs[m.Branch]
			if pr == nil || pr.Number != m.PR {
				return nil, "", refuse("#%d is below #%d in GitHub stack #%d and is not an open pull request by %s, so "+
					"agent-pr leaves the stack alone; the operator merges it from GitHub's page instead", m.PR, top.Number, stack.Number, repo.Viewer)
			}
			merged = append(merged, pr)
		}
	}
	return merged, into, nil
}
