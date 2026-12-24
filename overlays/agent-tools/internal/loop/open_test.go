package loop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/plans"
)

// fakeOpen answers what Open asks GitHub, for the viewer "me" in o/r with
// the default branch main: the refs and open pull requests viewRemote reads,
// from heads and prs, the viewer's open pull requests openPRs searches for,
// and createRef, createPullRequest and deleteRef, each recorded in calls.
// Its approvals method stands in for readApprovals. It is a fake because a
// test must not reach GitHub.
type fakeOpen struct {
	heads map[string]string // branch to its tip on GitHub
	prs   map[string]int    // head branch to an open same-repository pull request
	// authors is who opened each of prs, "me" where it has none.
	authors map[string]string
	// bases is the base branch of each of prs, main where it has none.
	bases map[string]string
	// reviews is each of prs' review decision and the commit of its one
	// approving review, "" for none; approvalReads counts the calls of
	// approvals.
	reviews       map[string]approval
	approvalReads int
	// unlisted is how many more open pull requests the search counts than
	// it lists, as when they run past its one page.
	unlisted int
	failPR   bool
	calls    []string
	// scopes are what GitHub says the token may do, unknown unless
	// scopesKnown; scopesErr fails reading them, as an unreachable GitHub
	// does, and scopeReads counts the reads.
	scopes      []string
	scopesKnown bool
	scopesErr   error
	scopeReads  int
	// repo is the checkout, and e the Env Open runs in there, which a test
	// changes with set and bake.
	repo *checkout
	e    env.Env
}

// ctx is the test's context with f's Env, git aimed at f's checkout and
// answering as there, and f for GitHub.
func (f *fakeOpen) ctx(t *testing.T) context.Context {
	return f.answering(t, f.repo.answer)
}

// answering is ctx with git's answers from answer.
func (f *fakeOpen) answering(t *testing.T, answer git.Answer) context.Context {
	ctx := git.Fake(git.At(env.With(t.Context(), f.e), f.repo.dir), answer)
	return withOutside(ctx, outside{graphQL: f.graphQL, scopes: f.tokenScopes})
}

func (f *fakeOpen) tokenScopes(context.Context) ([]string, bool, error) {
	f.scopeReads++
	return f.scopes, f.scopesKnown, f.scopesErr
}

// set sets vars, each "NAME=value", on f's Env.
func (f *fakeOpen) set(vars ...string) { f.e = f.e.Set(vars...) }

// bake bakes configHome and stateHome in for the code under test, through
// f's Env, which the loop reads hostpaths from. Empty ones bake nothing in.
// It puts the tests' plans config in configHome: a baked config home makes
// repos.Path ignore AGENT_TOOLS_CONFIG, and without a config there
// plans.Load falls back to the home directory's plans, which agent-pr would
// then record in.
func (f *fakeOpen) bake(t *testing.T, configHome, stateHome string) {
	t.Helper()
	f.set(hostpaths.TestBaked(configHome, stateHome)...)
	if configHome == "" {
		return
	}
	data, err := os.ReadFile(plansConfig)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(configHome, "agent-tools", "config.json")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeOpen) graphQL(_ context.Context, query string, vars map[string]any, out any) error {
	var data any
	switch {
	case strings.Contains(query, "viewer { login }"):
		data = map[string]any{"viewer": map[string]any{"login": "me"},
			"repository": map[string]any{"id": "R", "nameWithOwner": "o/r", "defaultBranchRef": map[string]any{"name": "main"}}}
	case strings.Contains(query, "headPRs:"):
		ref := func(name string) any {
			if oid, ok := f.heads[vars[name].(string)]; ok {
				return map[string]any{"target": map[string]any{"oid": oid}}
			}
			return nil
		}
		prs := func(name string) any {
			nodes := []any{}
			if n, ok := f.prs[vars[name].(string)]; ok {
				author := f.authors[vars[name].(string)]
				if author == "" {
					author = "me"
				}
				nodes = append(nodes, map[string]any{"number": n, "headRefName": vars[name], "author": map[string]any{"login": author}})
			}
			return map[string]any{"nodes": nodes}
		}
		data = map[string]any{"repository": map[string]any{"head": ref("head"), "base": ref("base"),
			"headPRs": prs("head"), "basePRs": prs("base")}}
	case strings.Contains(query, "search(query"):
		nodes := []any{}
		for head, n := range f.prs {
			nodes = append(nodes, f.pr(head, n))
		}
		data = map[string]any{"search": map[string]any{"issueCount": len(nodes) + f.unlisted, "nodes": nodes}}
	case strings.Contains(query, "createRef("):
		f.calls = append(f.calls, "createRef")
		data = map[string]any{"createRef": map[string]any{"ref": map[string]any{"id": "REF"}}}
	case strings.Contains(query, "createPullRequest("):
		f.calls = append(f.calls, "createPullRequest")
		if f.failPR {
			return errors.New("GraphQL: something broke")
		}
		data = map[string]any{"createPullRequest": map[string]any{"pullRequest": map[string]any{
			"number": 7, "url": "https://github.com/o/r/pull/7", "isDraft": true}}}
	case strings.Contains(query, "deleteRef("):
		f.calls = append(f.calls, "deleteRef")
	default:
		return errors.New("unexpected query: " + query)
	}
	if out == nil {
		return nil
	}
	encoded, _ := json.Marshal(data)
	return json.Unmarshal(encoded, out)
}

// approval is a pull request's review decision, as GitHub's reviewDecision
// gives it ("" where its base requires no review), the commit its one
// approving review is of, "" for no approval, and its state, "" for OPEN.
type approval struct{ decision, approvedAt, state string }

// approvals is readApprovals from reviews, for the pull requests numbered
// in prs, counting each call in approvalReads.
func (f *fakeOpen) approvals(_ context.Context, _ *Repo, numbers []int) (map[int]prApproval, error) {
	f.approvalReads++
	got := map[int]prApproval{}
	for head, n := range f.prs {
		if !slices.Contains(numbers, n) {
			continue
		}
		r := f.reviews[head]
		state := r.state
		if state == "" {
			state = "OPEN"
		}
		a := prApproval{Head: f.heads[head], Decision: r.decision, State: state}
		if r.approvedAt != "" {
			a.Approved = []string{r.approvedAt}
		}
		got[n] = a
	}
	return got, nil
}

// pr is the pull request numbered n with head branch, as GitHub gives it.
func (f *fakeOpen) pr(head string, n int) map[string]any {
	author, base := f.authors[head], f.bases[head]
	if author == "" {
		author = "me"
	}
	if base == "" {
		base = "main"
	}
	return map[string]any{"number": n, "headRefName": head, "headRefOid": f.heads[head], "baseRefName": base,
		"author": map[string]any{"login": author}}
}

// TestOpenPushed opens the draft pull request for a branch GitHub already
// has at the local tip, without creating or ever deleting that branch, and
// only when its commits are the operator's.
func TestOpenPushed(t *testing.T) {
	t.Parallel()
	t.Run("missing local branch preserves lookup error", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		_, err := Open(f.ctx(t), "gone", "", "Add feat", "Why it is needed.", false)
		if code, ok := git.ExitCode(err); !ok || code != 1 || len(f.calls) != 0 {
			t.Fatalf("missing local branch: %v, mutations %v", err, f.calls)
		}
	})
	t.Run("refused/unsigned matching author", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		_, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
		var refusal Refusal
		if !errors.As(err, &refusal) || len(f.calls) != 0 {
			t.Fatalf("unsigned branch with matching author: error %v, mutations %v", err, f.calls)
		}
	})
	t.Run("opens it", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		// open records the pull request in a plan, so the plans it reads
		// must be the tests' own, not the home directory's.
		if c, err := plans.Load(f.e); err != nil || !strings.HasPrefix(c.Dir, filepath.Dir(plansConfig)+string(filepath.Separator)) {
			t.Fatalf("plans at %q (%v), outside the tests' %s", c.Dir, err, filepath.Dir(plansConfig))
		}
		result, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
		if err != nil {
			t.Fatal(err)
		}
		r := result.(map[string]any)
		if r["pr"] != 7 || r["draft"] != true || r["apiCalls"] != 1 {
			t.Errorf("result: %v", r)
		}
		if got := strings.Join(f.calls, " "); got != "createPullRequest" {
			t.Errorf("calls: %s", got)
		}
	})

	t.Run("a branch with a chunk opens as a draft", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		f.repo.reply(chunkHistory...)
		f.repo.ref("refs/heads/feat", featChunk.id)
		published(f, "feat")
		result, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
		if err != nil {
			t.Fatal(err)
		}
		if r := result.(map[string]any); r["pr"] != 7 || r["draft"] != true || strings.Join(f.calls, " ") != "createPullRequest" {
			t.Errorf("result: %v, calls %v", r, f.calls)
		}
	})

	t.Run("dry run", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		result, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", true)
		if err != nil {
			t.Fatal(err)
		}
		would := result.(map[string]any)["wouldOpen"].(map[string]any)
		if would["onGitHub"] != true || would["branch"] != "feat" || len(f.calls) != 0 {
			t.Errorf("dry run: %v, calls %v", result, f.calls)
		}
	})

	t.Run("a failed pull request leaves the branch", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		f.failPR = true
		if _, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false); err == nil || strings.Contains(err.Error(), "deleted") {
			t.Errorf("a failed pull request: %v", err)
		}
		if got := strings.Join(f.calls, " "); got != "createPullRequest" {
			t.Errorf("calls: %s", got)
		}
	})

	t.Run("its message is still checked", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.repo.ref("refs/heads/feat", periodID)
		published(f, "feat")
		_, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
		if _, ok := err.(Refusal); !ok || !strings.Contains(err.Error(), "Add x.") || len(f.calls) != 0 {
			t.Errorf("a pushed commit ending in a period: %v, calls %v", err, f.calls)
		}
	})

	// Each case changes the branch or GitHub, and names what the refusal says.
	refused := map[string]struct {
		change func(f *fakeOpen)
		says   string
	}{
		"GitHub's head is not the local tip": {func(f *fakeOpen) {
			f.repo.ref("refs/heads/feat", unpushedID)
		}, "at the local tip"},
		"unsigned commits despite matching author": {func(f *fakeOpen) {
			f.repo.ref("refs/heads/feat", theirsID)
			published(f, "feat")
		}, "no signature"},
		"an open pull request": {func(f *fakeOpen) {
			f.prs["feat"] = 3
		}, "already the head of #3"},
	}
	for name, c := range refused {
		t.Run("refused/"+name, func(t *testing.T) {
			t.Parallel()
			f := pushedOperatorBranch(t)
			c.change(f)
			_, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
			var policy Refusal
			if !errors.As(err, &policy) || !strings.Contains(err.Error(), c.says) || len(f.calls) != 0 {
				t.Errorf("%s: %v, calls %v", name, err, f.calls)
			}
		})
	}
}
