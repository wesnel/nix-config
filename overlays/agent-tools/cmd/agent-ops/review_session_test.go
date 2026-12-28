package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/reviewwatch"
)

// TestReviewSession holds the session review-watch starts, its MCP server,
// permissions and prompt, to the tools this server has.
func TestReviewSession(t *testing.T) {
	t.Parallel()
	const repo = "ngrok-private/r"
	head := strings.Repeat("a", 40)
	tree := t.TempDir()
	dir := filepath.Join(tree, ".review-watch")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"red-check.json", "comment.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	request := reviewwatch.Host{Program: "/nix/store/x/bin/review-watch"}.Request(
		reviewwatch.Job{Repo: repo, Number: 7, Head: head, Session: "s", Clone: tree},
		reviewwatch.Ready{Worktree: tree, Base: strings.Repeat("b", 40)})
	option := func(name string) string {
		i := slices.Index(request.Args, name)
		if i < 0 || i+1 == len(request.Args) {
			t.Fatalf("no %s in %q", name, request.Args)
		}
		return request.Args[i+1]
	}
	allowed := strings.Split(option("--allowedTools"), ",")
	denied := strings.Split(option("--disallowedTools"), ",")
	rule := func(tool string) string { return "mcp__agent_ops__" + tool }
	var config struct {
		MCPServers map[string]struct{ Env map[string]string }
	}
	if err := json.Unmarshal([]byte(option("--mcp-config")), &config); err != nil {
		t.Fatal(err)
	}

	// The calls the prompt gives, in order, with the words the session
	// chooses filled in.
	type call struct {
		tool string
		args map[string]any
	}
	var calls []call
	for _, m := range regexp.MustCompile(`mcp__agent_ops__(\w+) (\{.*?\})`).FindAllStringSubmatch(request.Prompt, -1) {
		c := call{tool: m[1]}
		filled := strings.NewReplacer("FILE", "comment.md", "ID", "F1", "OUTCOME", "propose").Replace(m[2])
		if err := json.Unmarshal([]byte(filled), &c.args); err != nil {
			t.Fatalf("%s: %v", m[0], err)
		}
		calls = append(calls, c)
	}
	if len(calls) == 0 {
		t.Fatalf("the prompt calls no tool:\n%s", request.Prompt)
	}

	// serve runs a tool with the environment the session gives its server,
	// and says how often it asked GitHub, which a test must not reach.
	serve := func(t *testing.T, tool string, args map[string]any) (string, int64) {
		t.Helper()
		vars := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GH_TOKEN=test-token"}
		for name, value := range config.MCPServers["agent_ops"].Env {
			vars = append(vars, name+"="+value)
		}
		var asked atomic.Int64
		github := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			if err := json.NewEncoder(rw).Encode(map[string]any{"data": map[string]any{
				"viewer": map[string]any{"login": "reviewer"},
				"repository": map[string]any{"nameWithOwner": repo, "pullRequest": map[string]any{
					"url": "https://github.com/" + repo + "/pull/7", "headRefOid": head, "baseRefName": "main",
					"author": map[string]any{"login": "author"}}}}}); err != nil {
				t.Error(err)
			}
		}))
		defer github.Close()
		// A real clone's origin would need a network to be fetched from.
		ctx := git.Fake(t.Context(), func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
			if slices.Equal(args, []string{"remote", "-v"}) {
				return []byte("origin\thttps://github.com/" + repo + ".git (fetch)\n"), "", 0
			}
			return nil, notARepo, 128
		})
		ctx = gh.WithAPI(env.With(ctx, env.New(tree, vars...)), github.URL)
		result, err := json.Marshal(callTool(ctx, tool, args, ""))
		if err != nil {
			t.Fatal(err)
		}
		return string(result), asked.Load()
	}

	t.Run("calls each tool as the server takes it, allowed to", func(t *testing.T) {
		t.Parallel()
		var called []string
		for _, c := range calls {
			called = append(called, c.tool)
			i := slices.IndexFunc(mcpTools, func(tool mcpTool) bool { return tool.name == c.tool })
			if i < 0 {
				t.Errorf("the prompt calls %s, which the server lacks", c.tool)
				continue
			}
			if _, worktree, err := mcpTools[i].check(t.Context(), c.args); err != nil || worktree == "" {
				t.Errorf("%s %v runs in %q: %v", c.tool, c.args, worktree, err)
			}
			if !slices.Contains(allowed, rule(c.tool)) {
				t.Errorf("%s is not allowed: %q", c.tool, allowed)
			}
		}
		if want := []string{"agent_review", "agent_review_show", "agent_review_settle", "agent_pr_draft_comment"}; !slices.Equal(called, want) {
			t.Errorf("the prompt calls %q, want %q", called, want)
		}
	})

	t.Run("drafts a finding's comment", func(t *testing.T) {
		t.Parallel()
		// It gets as far as the pull request's reviews, of which there are
		// none here.
		last := calls[len(calls)-1]
		if result, asked := serve(t, last.tool, last.args); !strings.Contains(result, "#7 has no review range") || asked == 0 {
			t.Errorf("%s %v, after %d requests: %s", last.tool, last.args, asked, result)
		}
	})

	t.Run("has a server that refuses to push", func(t *testing.T) {
		t.Parallel()
		result, asked := serve(t, "agent_pr_push", map[string]any{"worktree": tree})
		if !strings.Contains(result, "AGENT_PR_DRAFT_ONLY holds this session to drafting comments") || asked != 0 {
			t.Errorf("after %d requests: %s", asked, result)
		}
	})

	t.Run("is denied each approved tool that acts, but those", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile("approved-tools.json")
		if err != nil {
			t.Fatal(err)
		}
		var classes map[string][]string
		if err := json.Unmarshal(data, &classes); err != nil {
			t.Fatal(err)
		}
		// Claude Code's settings allow these classes, and agent_spawn. They
		// allow none of the review loop's tools, which dontAsk then refuses.
		for _, tool := range slices.Concat(classes["routine"], classes["claude"], []string{"agent_spawn"}) {
			if slices.Contains(allowed, rule(tool)) == slices.Contains(denied, rule(tool)) {
				t.Errorf("%s is in neither or both of opsAllowed and opsDenied, in internal/reviewwatch/session.go", tool)
			}
		}
	})
}
