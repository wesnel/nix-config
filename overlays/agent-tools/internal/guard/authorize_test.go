package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/plans"
)

// TestAuthorizeGitStage checks that the recheck of a git_stage call opens
// the worktree's repository in the Env of its context, and so asks a
// git.Fake there.
func TestAuthorizeGitStage(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	if err := os.Mkdir(filepath.Join(worktree, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var ran [][]string
	ctx := git.Fake(guardCtx(t), func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, args)
		return nil, "fatal: not a git repository", 128
	})
	err := AuthorizeGitStage(ctx, "session", "", worktree)
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(ran, func(args []string) bool { return slices.Contains(args, "rev-parse") }) {
		t.Errorf("the Fake on the recheck's context answered %q, want git rev-parse in %s; the recheck said %v", ran, worktree, err)
	}
}

func TestGitStageOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, agent, owner  string
		associated, allowed bool
	}{
		{name: "main unassociated scratch"},
		{name: "child unowned scratch", agent: "child"},
		{name: "main associated scratch", associated: true, allowed: true},
		{name: "child assigned scratch", agent: "child", owner: "child", associated: true, allowed: true},
		{name: "child another owner", agent: "child", owner: "sibling", associated: true},
		{name: "main delegated scratch", owner: "child", associated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			r := newRepo(t, filepath.Join(root, "main"), "base")
			worktree := filepath.Join(root, "task")
			r.add(worktree, "task")
			ctx := withVars(withRepos(t, guardCtx(t), []*repo{r}), "TMPDIR="+root)
			conf := plans.Config{Dir: filepath.Join(root, "plans"), Host: "box"}
			config := filepath.Join(root, "agent-tools", "config.json")
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(map[string]any{"plans": conf})
			if err != nil {
				t.Fatal(err)
			}
			write(t, config, string(data))
			ctx = withVars(ctx, hostpaths.TestBaked(root, filepath.Join(root, "state"))...)
			if tc.associated {
				made, err := conf.New(ctx, plans.NewOptions{Title: "Task", Slug: "task", Worktrees: []string{worktree}, Sessions: []string{"codex:session"}}, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				if tc.owner != "" {
					p, err := conf.Open(made.Plan)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := p.SetOwner(worktree, tc.owner, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = AuthorizeGitStage(ctx, "session", tc.agent, worktree)
			if (err == nil) != tc.allowed {
				t.Errorf("staging allowed=%v, want %v: %v", err == nil, tc.allowed, err)
			}
			in := input{ToolName: gitStageTool, SessionID: "session", AgentID: tc.agent}
			edits := []editPath{{path: worktree}}
			if reason := checkOwner(ctx, in, edits, &conf, nil); (reason == "") != tc.allowed {
				t.Errorf("hook staging allowed=%v, want %v: %s", reason == "", tc.allowed, reason)
			}
			if !tc.associated {
				in.ToolName = "Edit"
				if reason := checkOwner(ctx, in, edits, &conf, nil); reason != "" {
					t.Errorf("ordinary scratch editing refused: %s", reason)
				}
			}
		})
	}
}

func TestGitStageCredentialPaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{".env", "nested/.env.production", "README.md"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			ctx := guardCtx(t)
			data, err := json.Marshal(map[string]any{"worktree": t.TempDir(), "paths": []string{path}})
			if err != nil {
				t.Fatal(err)
			}
			_, _, reason := editPaths(ctx, input{ToolName: gitStageTool, ToolInput: data})
			want := ""
			if path != "README.md" {
				want = secretRead
			}
			if reason != want {
				t.Fatalf("stage path decision %q, want %q", reason, want)
			}
		})
	}
}
