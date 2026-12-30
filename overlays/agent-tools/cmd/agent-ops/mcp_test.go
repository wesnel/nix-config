package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitgrant"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/plans"
)

// serveMCPEnv names the fake GitHub's URL in a fixture's environment: the
// server start runs takes it as its GitHub.
const serveMCPEnv = "PR_LOOP_TEST_SERVE_MCP"

// notARepo is what git 2.56.0 says, exiting 128, to a command that needs a
// repository run outside one.
const notARepo = "fatal: not a git repository (or any of the parent directories): .git\n"

// checkout answers git as git 2.56.0 answered in a new checkout at repo,
// whose origin is github.com/o/r where origin is set and which has no
// remote otherwise, and outside any repository everywhere else. It answers
// only the commands the tests' tools run, failing t on any other.
func checkout(t *testing.T, repo string, origin bool) git.Answer {
	// The command scope is the hardened -c options every command runs
	// with, which git lists after the repository's own.
	command := "command\x00core.hookspath\n/dev/null\x00command\x00core.fsmonitor\nfalse\x00"
	config := "local\x00core.repositoryformatversion\n0\x00local\x00core.filemode\ntrue\x00" +
		"local\x00core.bare\nfalse\x00local\x00core.logallrefupdates\ntrue\x00local\x00core.ignorecase\ntrue\x00" +
		"local\x00core.precomposeunicode\ntrue\x00"
	remotes := ""
	if origin {
		config += "local\x00remote.origin.url\nhttps://github.com/o/r.git\x00" +
			"local\x00remote.origin.fetch\n+refs/heads/*:refs/remotes/origin/*\x00"
		remotes = "origin\thttps://github.com/o/r.git (fetch)\norigin\thttps://github.com/o/r.git (push)\n"
	}
	config += command
	return func(dir string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		// A git.Command's args hold the -c options In's leave out.
		for len(args) > 2 && (args[0] == "-c" || args[0] == "-C") {
			if args[0] == "-C" {
				dir = args[1]
			}
			args = args[2:]
		}
		line := strings.Join(args, " ")
		if dir != repo && !strings.HasPrefix(dir, repo+string(filepath.Separator)) {
			switch line {
			case "rev-parse --show-toplevel":
				return nil, notARepo, 128
			case "config --list --show-scope -z":
				return []byte(command), "", 0
			}
			t.Errorf("unexpected git %q in %s, outside the checkout", args, dir)
			return nil, notARepo, 128
		}
		switch {
		case line == "rev-parse --show-toplevel":
			return []byte(repo + "\n"), "", 0
		case line == "rev-parse --absolute-git-dir", line == "rev-parse --path-format=absolute --git-common-dir":
			return []byte(repo + "/.git\n"), "", 0
		case line == "rev-parse --path-format=absolute --git-dir --git-common-dir":
			// The main checkout, whose two directories are one.
			return []byte(repo + "/.git\n" + repo + "/.git\n"), "", 0
		case line == "rev-parse --is-inside-work-tree":
			return []byte("true\n"), "", 0
		case line == "remote -v":
			return []byte(remotes), "", 0
		case line == "config --list --show-scope -z":
			return []byte(config), "", 0
		case strings.HasPrefix(line, "rev-parse --verify -q refs/heads/"):
			// The checkout has no branch the tests name.
			return nil, "", 1
		}
		t.Errorf("unexpected git %q in %s", args, dir)
		return nil, "", 128
	}
}

// fakeToken is the login the fake gh prints for `gh auth token`; no tool
// result may hold it.
const fakeToken = "gho_fakeloginfakeloginfakeloginfake0001"

// fakeGitHub stands in for api.github.com, which a test must not reach. It
// answers the GraphQL that reading a pull request's review threads and a
// user's profile make, for the viewer "me" in o/r, and refuses a request
// without the fake login's token. Read by its ID, thread T1 of open pull
// request 1 by "me" holds the bot's comment alone and T2 holds that and
// the viewer's reply; resolved is the threads it was told to resolve.
type fakeGitHub struct {
	url   string
	calls atomic.Int32

	mu       sync.Mutex
	resolved []string
}

// resolutions is the IDs of the threads f was told to resolve, in order.
func (f *fakeGitHub) resolutions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resolved)
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+fakeToken {
			http.Error(w, `{"message": "Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		var req struct {
			Query     string
			Variables struct{ ID string }
		}
		json.NewDecoder(r.Body).Decode(&req)
		var data string
		switch {
		case strings.Contains(req.Query, "resolveReviewThread"):
			f.mu.Lock()
			f.resolved = append(f.resolved, req.Variables.ID)
			f.mu.Unlock()
			data = `{"resolveReviewThread": {"thread": {"isResolved": true}}}`
		case strings.Contains(req.Query, "node(id: $id)"):
			comments := `{"author": {"login": "copilot-pull-request-reviewer", "__typename": "Bot"}, "body": "Rename this.",
				"url": "https://github.com/o/r/pull/1#discussion_r1", "createdAt": "2026-10-20T10:00:00Z", "state": "SUBMITTED"}`
			count := 1
			if req.Variables.ID == "T2" {
				comments += `, {"author": {"login": "me", "__typename": "User"}, "body": "Renamed.",
					"url": "https://github.com/o/r/pull/1#discussion_r2", "createdAt": "2026-10-20T11:00:00Z", "state": "SUBMITTED"}`
				count = 2
			}
			data = fmt.Sprintf(`{"node": {"isResolved": false,
				"pullRequest": {"number": 1, "state": "OPEN", "author": {"login": "me"}, "repository": {"nameWithOwner": "o/r"}},
				"comments": {"totalCount": %d, "pageInfo": {"hasNextPage": false, "endCursor": "1"}, "nodes": [%s]}}}`, count, comments)
		case strings.Contains(req.Query, "viewer { login }"):
			data = `{"viewer": {"login": "me"}, "repository": {"id": "R", "nameWithOwner": "o/r", "defaultBranchRef": {"name": "main"}}}`
		case strings.Contains(req.Query, "search(query"):
			data = `{"search":{"nodes":[{"id":"PR_123","number":123,"headRefName":"feature","headRefOid":"abc","baseRefName":"main","author":{"login":"me"},"isDraft":true}]}}`
		case strings.Contains(req.Query, "stack {"):
			data = `{"repository":{"pullRequest":{"stack":null}}}`
		case strings.Contains(req.Query, "mergeable mergeStateStatus reviewDecision"):
			data = `{"repository":{"pullRequest":{"headRefOid":"abc","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","reviewDecision":"APPROVED","commits":{"nodes":[{"commit":{"oid":"abc","statusCheckRollup":null}}]}}}}`
		case strings.Contains(req.Query, "reviewThreads(first: 50"):
			data = `{"repository": {"pullRequest": {"reviewThreads": {"pageInfo": {"hasNextPage": false}, "nodes": [
				{"id": "T1", "isResolved": false, "isOutdated": false, "path": "a.go", "line": 3, "comments": {
					"totalCount": 1, "pageInfo": {"hasNextPage": false, "endCursor": "1"}, "nodes": [
						{"author": {"login": "copilot-pull-request-reviewer", "__typename": "Bot"}, "body": "Rename this.",
						 "url": "https://github.com/o/r/pull/1#discussion_r1", "createdAt": "2026-10-20T10:00:00Z"}]}}]}}}}`
		case strings.Contains(req.Query, "user(login:"):
			data = `{"user": {"name": "Ada Lovelace", "pronouns": "she/her"}}`
		default:
			http.Error(w, "unexpected query: "+req.Query, http.StatusBadRequest)
			return
		}
		io.WriteString(w, `{"data": `+data+`}`)
	}))
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

// fakeGh stands in for gh, whose login the server reads: it prints the fake
// login for `gh auth token` and fails anything else.
const fakeGh = `#!/bin/sh
if [ "$1 $2" = "auth token" ]; then echo "` + fakeToken + `"; exit 0; fi
echo "fake gh: unexpected $*" >&2; exit 1
`

// fakeClaude stands in for claude, a reviewer that costs money and reaches
// outside the machine: as the agent --agent names, it prints
// $FAKE_CLAUDE_LOG/AGENT-out and writes its environment to AGENT-env there.
const fakeClaude = `#!/bin/sh
agent= prev=
for a in "$@"; do
  if [ "$prev" = --agent ]; then agent=$a; fi
  prev=$a
done
env > "$FAKE_CLAUDE_LOG/$agent-env"
cat "$FAKE_CLAUDE_LOG/$agent-out"
`

// mcpFixture is a checkout of o/r, and the environment a server started for
// it gets. Its git is checkout's answers, or git's where a test sets one.
type mcpFixture struct {
	// plan is a plan in the fixture's plans directory, whose goal git
	// delegate reads.
	repo, log, plan string
	github          *fakeGitHub
	env             []string
	git             git.Answer
}

// newMCPFixture makes the checkout, a PATH whose gh and claude are the
// fakes, review bots, review records and agent-tools' config of its own,
// and an environment of only what Codex hands a stdio server (HOME, PATH,
// TMPDIR and the like) and those.
func newMCPFixture(t *testing.T) *mcpFixture {
	t.Helper()
	f := &mcpFixture{github: newFakeGitHub(t), log: t.TempDir()}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.repo = repo
	bin, home, tmp := t.TempDir(), t.TempDir(), t.TempDir()
	exefile.Write(filepath.Join(bin, "gh"), fakeGh)
	exefile.Write(filepath.Join(bin, "claude"), fakeClaude)
	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, []byte(`{"bots": {"copilot": {"login": "^copilot", "request": {"reviewer": "@copilot"}}}}`), 0o644)
	planConfig := plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
	created, err := planConfig.New(git.Fake(t.Context(), checkout(t, f.repo, true)), plans.NewOptions{Title: "Grow the code", Slug: "grow",
		Goal: "Grow the code to three lines."}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.plan = created.Plan
	agentTools := filepath.Join(t.TempDir(), "agent-tools.json")
	data, _ := json.Marshal(map[string]any{"plans": planConfig, "delegate": map[string]any{
		"agents": "/store/review-agents.json", "settings": "/store/reviewer-settings.json"}})
	os.WriteFile(agentTools, data, 0o644)
	// The fake claude runs env and cat, which a Linux build sandbox has
	// only where coreutils is, not in /usr/bin or /bin.
	path := []string{bin}
	for _, tool := range []string{"env", "cat"} {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		path = append(path, filepath.Dir(found))
	}
	f.env = []string{
		"HOME=" + home, "TMPDIR=" + tmp, "LANG=C",
		"PATH=" + strings.Join(append(path, "/usr/bin", "/bin"), string(os.PathListSeparator)),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e",
		"XDG_STATE_HOME=" + t.TempDir(), "XDG_CACHE_HOME=" + t.TempDir(),
		"PR_LOOP_CONFIG=" + config, "AGENT_TOOLS_CONFIG=" + agentTools, "FAKE_CLAUDE_LOG=" + f.log,
		serveMCPEnv + "=" + f.github.url,
	}
	os.WriteFile(filepath.Join(f.repo, "code.txt"), []byte("a\nb\nc\n"), 0o644)
	return f
}

// mcpClient talks to one server process as Codex does: one JSON-RPC
// message a line each way.
type mcpClient struct {
	in   io.WriteCloser
	out  *bufio.Reader
	next int
}

// context is what a server of f runs under: a directory of its own with
// only f's environment, its git answered by f.git, or by checkout without
// one, and its GitHub the URL serveMCPEnv names in f.env.
func (f *mcpFixture) context(t *testing.T) context.Context {
	t.Helper()
	var api string
	for _, entry := range f.env {
		if url, ok := strings.CutPrefix(entry, serveMCPEnv+"="); ok {
			api = url
		}
	}
	ctx := gh.WithAPI(env.With(t.Context(), env.New(t.TempDir(), f.env...)), api)
	if f.git != nil {
		return git.Fake(ctx, f.git)
	}
	return git.Fake(ctx, checkout(t, f.repo, true))
}

// start serves f in this process, under f.context, over pipes the client
// holds as Codex holds the server's standard input and output.
func (f *mcpFixture) start(t *testing.T) *mcpClient {
	t.Helper()
	ctx := f.context(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := serveMCP(ctx, inR, outW)
		outW.CloseWithError(err)
		done <- err
	}()
	t.Cleanup(func() {
		inW.Close()
		// A failed test may leave replies unread, which the server would
		// wait to write for good.
		go io.Copy(io.Discard, outR)
		if err := <-done; err != nil {
			t.Errorf("server: %v", err)
		}
	})
	return &mcpClient{in: inW, out: bufio.NewReader(outR)}
}

type rpcReply struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// await is the next value on ch. A server that has deadlocked sends none,
// and the test then fails naming what it waited for. The limit is there
// only for that: it is far above any run's length, and nothing is timed
// against it.
func await[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Minute):
		t.Fatalf("still waiting for %s", what)
		panic("unreachable")
	}
}

// send writes one message to the server, which reads it before send
// returns.
func (c *mcpClient) send(t *testing.T, message map[string]any) {
	t.Helper()
	message["jsonrpc"] = "2.0"
	line, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := c.in.Write(append(line, '\n'))
		written <- err
	}()
	if err := await(t, "the server to read "+string(line), written); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
}

// request sends a request without waiting for its reply, and returns its
// ID.
func (c *mcpClient) request(t *testing.T, method string, params any) int {
	t.Helper()
	c.next++
	c.send(t, map[string]any{"id": c.next, "method": method, "params": params})
	return c.next
}

// receive is the next line the server writes, and io.EOF once it has
// stopped serving.
func (c *mcpClient) receive(t *testing.T) ([]byte, error) {
	t.Helper()
	type read struct {
		line []byte
		err  error
	}
	got := make(chan read, 1)
	go func() {
		line, err := c.out.ReadBytes('\n')
		got <- read{line, err}
	}()
	r := await(t, "the server's next reply", got)
	return r.line, r.err
}

// reply is the server's next reply, which must be to request id.
func (c *mcpClient) reply(t *testing.T, id int) rpcReply {
	t.Helper()
	line, err := c.receive(t)
	if err != nil {
		t.Fatalf("no reply to request %d: %v", id, err)
	}
	var r rpcReply
	if err := json.Unmarshal(line, &r); err != nil || r.ID != id {
		t.Fatalf("the reply is %q, want one to request %d: %v", line, id, err)
	}
	return r
}

// call sends a request and returns its reply.
func (c *mcpClient) call(t *testing.T, method string, params any) rpcReply {
	t.Helper()
	return c.reply(t, c.request(t, method, params))
}

// toolResult is a tools/call result: what the command printed on stdout,
// the first content, and every content joined.
type toolResult struct {
	out, text string
	isError   bool
}

// tool calls name with args, as Codex does, giving its thread in _meta.
func (c *mcpClient) tool(t *testing.T, name string, args map[string]any) toolResult {
	t.Helper()
	r := c.call(t, "tools/call", map[string]any{"name": name, "arguments": args, "_meta": map[string]any{"threadId": "thread-1"}})
	if r.Error != nil {
		t.Fatalf("%s: error %+v", name, r.Error)
	}
	var result struct {
		Content []struct{ Type, Text string }
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(r.Result, &result); err != nil {
		t.Fatalf("%s: result %s: %v", name, r.Result, err)
	}
	var texts []string
	for _, c := range result.Content {
		if c.Type != "text" {
			t.Fatalf("%s: content of type %q", name, c.Type)
		}
		texts = append(texts, c.Text)
	}
	out := toolResult{text: strings.Join(texts, "\n"), isError: result.IsError}
	if len(texts) > 0 {
		out.out = texts[0]
	}
	if strings.Contains(out.text, fakeToken) {
		t.Fatalf("%s: the result holds the login's token: %s", name, out.text)
	}
	return out
}

// The server Codex runs outside its sandbox: each operation a typed tool,
// with the operator's GitHub login read by the server and never returned.
func TestMCP(t *testing.T) {
	t.Run("git stage rejects changed paths", func(t *testing.T) {
		state := realTempDir(t)
		t.Setenv(hostpaths.TestStateHomeEnv, state)
		f := newMCPFixture(t)
		f.env = append(f.env, hostpaths.TestStateHomeEnv+"="+state)
		data, err := json.Marshal(map[string]any{"worktree": f.repo, "paths": []string{"allowed"}})
		if err != nil {
			t.Fatal(err)
		}
		token, err := gitgrant.Issue(gitgrant.Record{Tool: "mcp__agent_ops__git_stage", Session: "thread-1", Call: "call", Arguments: data})
		if err != nil {
			t.Fatal(err)
		}
		c := f.start(t)
		result := c.tool(t, "git_stage", map[string]any{"worktree": f.repo, "paths": []string{"other"}, "authorization": token})
		if !result.isError || !strings.Contains(result.text, "authorization") {
			t.Fatalf("changed paths: %+v", result)
		}
		again := c.tool(t, "git_stage", map[string]any{"worktree": f.repo, "paths": []string{"allowed"}, "authorization": token})
		if !again.isError || !strings.Contains(again.text, "authorization") {
			t.Fatalf("replay after changed paths: %+v", again)
		}
	})
	t.Run("git stage refuses without hook authorization", func(t *testing.T) {
		f := newMCPFixture(t)
		c := f.start(t)
		r := c.tool(t, "git_stage", map[string]any{"worktree": f.repo, "paths": []string{"README.md"}})
		if !r.isError || !strings.Contains(r.text, "authorization") {
			t.Fatalf("stage without authorization: %+v", r)
		}
	})
	t.Run("initialize", func(t *testing.T) {
		t.Parallel()
		c := newMCPFixture(t).start(t)
		r := c.call(t, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "codex", "version": "0.165.0"}})
		var result struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			Capabilities    map[string]json.RawMessage `json:"capabilities"`
			ServerInfo      struct{ Name string }      `json:"serverInfo"`
		}
		json.Unmarshal(r.Result, &result)
		if result.ProtocolVersion != "2025-06-18" || result.Capabilities["tools"] == nil || result.ServerInfo.Name != "agent_ops" {
			t.Errorf("initialize: %s %+v", r.Result, r.Error)
		}
	})

	t.Run("discover observation kind", func(t *testing.T) {
		t.Parallel()
		c := newMCPFixture(t).start(t)
		r := c.call(t, "tools/list", map[string]any{})
		var listed struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Properties map[string]struct{ Enum []string }
				}
			}
		}
		if err := json.Unmarshal(r.Result, &listed); err != nil {
			t.Fatal(err)
		}
		for _, tool := range listed.Tools {
			if tool.Name != "agent_plan_log" {
				continue
			}
			kinds := tool.InputSchema.Properties["kind"].Enum
			if !slices.Contains(kinds, "observed") || slices.Contains(kinds, "acknowledged") {
				t.Fatalf("discoverable agent event kinds: %v", kinds)
			}
			return
		}
		t.Fatal("agent_plan_log missing")
	})

	// The server offers every tool it defines, and trash_scratch only where
	// its registration names the binary: Claude Code's does, Codex's not.
	t.Run("tools/list", func(t *testing.T) {
		t.Parallel()
		want := []string{"git_stage", "agent_spawn", "agent_review", "agent_review_ask", "agent_review_availability", "agent_review_settle", "agent_review_show",
			"git_task_worktree", "github_file", "github_pr_diff", "github_pr_search", "github_pr_view", "github_profile",
			"agent_pr_ci", "agent_pr_draft_comment", "agent_pr_end", "agent_pr_link", "agent_pr_list", "agent_pr_logs", "agent_pr_merge_preview", "agent_pr_publication_status", "agent_pr_open", "agent_pr_push",
			"agent_pr_reply", "agent_pr_request", "agent_pr_resolve", "agent_pr_sign_check", "agent_pr_stack", "agent_pr_status", "agent_pr_threads",
			"agent_pr_wait"}
		want = append(want, strings.Fields("agent_plan_new agent_plan_log agent_plan_set agent_plan_unfile agent_plan_ask agent_plan_decide agent_plan_followup agent_plan_step agent_plan_part agent_plan_edit agent_plan_after agent_plan_section agent_plan_visual agent_plan_digest agent_plan_brag agent_plan_reference agent_plan_link agent_plan_postpone agent_plan_carry agent_plan_pickup agent_plan_withdraw agent_plan_sign_id agent_plan_sign_result agent_plan_workstream_new agent_plan_workstream_list agent_plan_find agent_plan_status agent_plan_waiting agent_plan_acknowledge agent_plan_audit")...)
		for _, tc := range []struct {
			name string
			env  []string
			want []string
		}{
			{"without the trash-scratch binary", nil, want},
			{"with the trash-scratch binary", []string{"AGENT_OPS_TRASH_SCRATCH=/store/bin/trash-scratch"}, append(slices.Clone(want), "trash_scratch")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newMCPFixture(t)
				f.env = append(f.env, tc.env...)
				c := f.start(t)
				r := c.call(t, "tools/list", map[string]any{})
				var result struct {
					Tools []struct {
						Name        string
						InputSchema struct {
							Type                 string
							Properties           map[string]json.RawMessage
							Required             []string
							AdditionalProperties *bool `json:"additionalProperties"`
						} `json:"inputSchema"`
					}
				}
				if err := json.Unmarshal(r.Result, &result); err != nil {
					t.Fatalf("tools/list: %s: %v", r.Result, err)
				}
				var names []string
				for _, tool := range result.Tools {
					names = append(names, tool.Name)
					s := tool.InputSchema
					if s.Type != "object" || s.AdditionalProperties == nil || *s.AdditionalProperties {
						t.Errorf("%s: schema takes properties it does not name: %+v", tool.Name, s)
					}
					if wantWorktree := !strings.HasPrefix(tool.Name, "github_") && tool.Name != "agent_pr_list"; slices.Contains(s.Required, "worktree") != wantWorktree {
						t.Errorf("%s: requires worktree: %v, want %v", tool.Name, !wantWorktree, wantWorktree)
					}
				}
				slices.Sort(names)
				want := slices.Sorted(slices.Values(tc.want))
				if !slices.Equal(names, want) {
					t.Errorf("tools %q, want %q", names, want)
				}
			})
		}
	})

	t.Run("publication status returns a decision for each branch", func(t *testing.T) {
		f := newMCPFixture(t)
		c := f.start(t)
		r := c.tool(t, "agent_pr_publication_status", map[string]any{"worktree": f.repo, "branches": []string{"absent-a", "absent-b"}})
		var steps []struct{ Kind, Branch, Why string }
		if err := json.Unmarshal([]byte(r.out), &steps); err != nil || r.isError || len(steps) != 2 {
			t.Fatalf("result %+v: %v", r, err)
		}
		for i, branch := range []string{"absent-a", "absent-b"} {
			if step := steps[i]; step.Kind != "blocked" || step.Branch != branch || !strings.Contains(step.Why, "no local branch") {
				t.Errorf("decision for %s: %+v", branch, step)
			}
		}
	})

	t.Run("merge preview routes the target to GitHub", func(t *testing.T) {
		f := newMCPFixture(t)
		c := f.start(t)
		r := c.tool(t, "agent_pr_merge_preview", map[string]any{"worktree": f.repo, "target": "123"})
		var plan struct {
			PR                      int
			Repository, Destination string
			PRs                     []struct {
				Number             int
				IsDraft            bool
				Mergeable, CIState string
			}
		}
		if err := json.Unmarshal([]byte(r.out), &plan); err != nil || r.isError || plan.PR != 123 || plan.Repository != "o/r" || plan.Destination != "main" || len(plan.PRs) != 1 || !plan.PRs[0].IsDraft || plan.PRs[0].Mergeable != "MERGEABLE" || plan.PRs[0].CIState != "UNKNOWN" {
			t.Fatalf("preview %+v: result %+v, error %v", plan, r, err)
		}
	})

	t.Run("agent_pr_threads reads with the server's own login", func(t *testing.T) {
		f := newMCPFixture(t)
		c := f.start(t)
		r := c.tool(t, "agent_pr_threads", map[string]any{"worktree": f.repo, "pr": 1})
		var threads []struct{ ID, Reviewer string }
		if err := json.Unmarshal([]byte(r.out), &threads); err != nil || r.isError ||
			len(threads) != 1 || threads[0].ID != "T1" || threads[0].Reviewer != "copilot" {
			t.Errorf("result %+v: %v", r, err)
		}
	})

	t.Run("github_profile", func(t *testing.T) {
		t.Parallel()
		c := newMCPFixture(t).start(t)
		r := c.tool(t, "github_profile", map[string]any{"login": "ada"})
		var profile struct{ Login, Name, Pronouns string }
		if err := json.Unmarshal([]byte(r.out), &profile); err != nil || r.isError ||
			profile != (struct{ Login, Name, Pronouns string }{"ada", "Ada Lovelace", "she/her"}) {
			t.Errorf("result %+v: %v", r, err)
		}
	})

	// A call the tool cannot take as given is refused before the server
	// reaches GitHub, saying what to change.
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f := newMCPFixture(t)
		outside := filepath.Join(filepath.Dir(f.repo), "replies.md")
		os.WriteFile(outside, []byte("=== thread T1\nDone.\n"), 0o644)
		t.Cleanup(func() { os.Remove(outside) })
		os.Symlink(outside, filepath.Join(f.repo, "link.md"))
		os.WriteFile(filepath.Join(f.repo, "replies.md"), []byte("=== thread T1 fix\nDone.\n"), 0o644)
		c := f.start(t)
		for _, tc := range []struct {
			name, tool string
			args       map[string]any
			says       string
		}{
			{"an argument the tool does not take", "agent_pr_threads", map[string]any{"worktree": f.repo, "pr": 1, "repo": "x/y"}, "repo"},
			{"a missing argument", "agent_pr_threads", map[string]any{"worktree": f.repo}, "pr"},
			{"an argument of another type", "agent_pr_threads", map[string]any{"worktree": f.repo, "pr": "1"}, "pr"},
			{"a value that reads as a flag", "agent_pr_stack", map[string]any{"worktree": f.repo, "target": "--help"}, "target"},
			{"a relative worktree", "agent_pr_status", map[string]any{"worktree": "."}, "worktree"},
			{"a file outside the worktree", "agent_pr_reply", map[string]any{"worktree": f.repo, "replies_file": outside, "round": 1}, "worktree"},
			{"a file that leaves the worktree by ..", "agent_pr_reply", map[string]any{"worktree": f.repo, "replies_file": "../replies.md", "round": 1}, "worktree"},
			{"a link out of the worktree", "agent_pr_reply", map[string]any{"worktree": f.repo, "replies_file": "link.md", "round": 1}, "worktree"},
			{"a reply file without its round", "agent_pr_reply", map[string]any{"worktree": f.repo, "replies_file": "replies.md"}, "round"},
			{"a tool it does not have", "gh_api", map[string]any{"worktree": f.repo}, "gh_api"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := c.tool(t, tc.tool, tc.args)
				if !r.isError || !strings.Contains(r.text, tc.says) {
					t.Errorf("result %+v, want an error naming %q", r, tc.says)
				}
			})
		}
		// The tool refuses replies outside a loop session before GitHub is called.
		r := c.tool(t, "agent_pr_reply", map[string]any{"worktree": f.repo, "replies_file": "replies.md", "round": 1})
		if !r.isError || !strings.Contains(r.text, "review-loop session") || strings.Contains(r.text, "/dev/tty") ||
			!strings.Contains(r.text, "agent_pr_draft_comment") {
			t.Errorf("a reply outside a loop: %+v", r)
		}
		if n := f.github.calls.Load(); n != 0 {
			t.Errorf("GitHub was called %d times", n)
		}
	})
}

// A wait for a signing pass holds the server, so it always has a limit well
// under the day the command waits by default.
func TestSignResultTool(t *testing.T) {
	t.Parallel()
	const id = "20261116105936-retro.ngrok.1a2b3c4d"
	i := slices.IndexFunc(mcpTools, func(tool mcpTool) bool { return tool.name == "agent_plan_sign_result" })
	if i < 0 {
		t.Fatal("no tool agent_plan_sign_result")
	}
	tool, worktree := mcpTools[i], t.TempDir()
	for _, tc := range []struct {
		name string
		args map[string]any
		want string // the command line, or "" for a refusal
	}{
		{"checks first without waiting", map[string]any{"id": id}, "sign-result --check " + id},
		{"waits four minutes by default", map[string]any{"id": id, "wait": true}, "sign-result --check --wait --timeout=240s " + id},
		{"waits as long as asked", map[string]any{"id": id, "wait": true, "timeout": 600.0}, "sign-result --check --wait --timeout=600s " + id},
		{"refuses to wait over ten minutes", map[string]any{"id": id, "wait": true, "timeout": 601.0}, ""},
		{"refuses a timeout of nothing", map[string]any{"id": id, "wait": true, "timeout": 0.0}, ""},
		{"needs an ID", map[string]any{"wait": true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.args["worktree"] = worktree
			args, _, err := tool.check(t.Context(), tc.args)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("took %v as %q", tc.args, tool.argv(args))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(tool.argv(args), " "); got != tc.want {
				t.Errorf("runs %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSignResultSchema(t *testing.T) {
	t.Parallel()
	i := slices.IndexFunc(mcpTools, func(tool mcpTool) bool { return tool.name == "agent_plan_sign_result" })
	properties := mcpTools[i].schema()["properties"].(map[string]any)
	timeout := properties["timeout"].(map[string]any)
	if timeout["minimum"] != 1 || timeout["maximum"] != 600 {
		t.Errorf("timeout is %v, want an integer from 1 to 600", timeout)
	}
	if _, ok := properties["check"]; ok {
		t.Error("takes check, whose command prints no outcome")
	}
}

// Reading a result marks it delivered, so the next prompt no longer says
// it. A wait can outlive the call that asked for it, so only a call that
// does not wait reads.
func TestSignResultRun(t *testing.T) {
	t.Parallel()
	const line = "sign-pass ID signed: 2 signed\n"
	for _, tc := range []struct {
		name          string
		argv          []string
		ended, broken bool
		code          int
		out           string
		delivered     bool
	}{
		{name: "reads an ended pass", argv: []string{"sign-result", "--check", "ID"}, ended: true, out: line, delivered: true},
		{name: "says that a waited pass ended, leaving its result unread", ended: true,
			argv: []string{"sign-result", "--check", "--wait", "--timeout=240s", "ID"},
			out:  "the pass has ended; call again without wait to read its result\n"},
		{name: "a pass still open is no error", argv: []string{"sign-result", "--check", "ID"}, code: 3},
		{name: "a wait that times out is no error", argv: []string{"sign-result", "--check", "--wait", "--timeout=240s", "ID"}, code: 3},
		{name: "a failure stays one", argv: []string{"sign-result", "--check", "ID"}, broken: true, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			delivered := false
			// Stands in for agent-plan, which is not built beside a test
			// binary: it answers as sign-result does.
			plan := func(_ context.Context, argv []string, stdout, stderr io.Writer) int {
				switch {
				case tc.broken:
					io.WriteString(stderr, "agent-plan: open log: permission denied\n")
					return 1
				case !tc.ended:
					return 1
				case !slices.Contains(argv, "--check"):
					delivered = true
					io.WriteString(stdout, line)
				}
				return 0
			}
			var stdout, stderr strings.Builder
			tools := planTools(plan)
			i := slices.IndexFunc(tools, func(tool mcpTool) bool { return tool.name == "agent_plan_sign_result" })
			code := tools[i].run(t.Context(), tc.argv, &stdout, &stderr)
			if code != tc.code || stdout.String() != tc.out || delivered != tc.delivered {
				t.Errorf("exit %d, %q, delivered %v; want exit %d, %q, delivered %v",
					code, stdout.String(), delivered, tc.code, tc.out, tc.delivered)
			}
			if tc.code != 0 && stderr.Len() == 0 {
				t.Error("does not say why there is no result")
			}
		})
	}
}

// A tool call runs in its worktree, for its thread, through its context's
// Env alone: the server's own directory and variables are as they were for
// the calls after it.
func TestCallTool(t *testing.T) {
	t.Parallel()
	worktree, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := os.Getwd()
	thread, threadSet := os.LookupEnv("CODEX_THREAD_ID")
	// git answers only in the worktree, which has no remote, unlike this
	// test's own checkout: the stack is refused there, before anything
	// reaches GitHub.
	ctx := git.Fake(env.With(t.Context(), env.Process()), checkout(t, worktree, false))
	r := callTool(ctx, "agent_pr_stack", map[string]any{"worktree": worktree}, "thread-of-the-call")
	if text := fmt.Sprint(r["content"]); !strings.Contains(text, "found []") {
		t.Errorf("the call did not run in its worktree: %s", text)
	}
	if now, _ := os.Getwd(); now != dir {
		t.Errorf("the call moved this process from %s to %s", dir, now)
	}
	if now, set := os.LookupEnv("CODEX_THREAD_ID"); now != thread || set != threadSet {
		t.Errorf("the call left CODEX_THREAD_ID=%q (set %v) in this process", now, set)
	}
}

// TestCallSession checks which session a tool runs as, which is the one
// agent-plan and the rest take from their environment. The server's
// harness is this test's parent, the process that started it, so its
// record under a home of the test's own is the calling session's.
func TestCallSession(t *testing.T) {
	t.Parallel()
	// probe prints the session its command would take for its own, and
	// each variable that names one.
	probe := mcpTool{name: "probe", noWorktree: true,
		argv: func(mcpArgs) []string { return nil },
		run: func(ctx context.Context, _ []string, stdout, _ io.Writer) int {
			e := env.From(ctx)
			harness, id := plans.EnvSession(e)
			fmt.Fprintf(stdout, "session=%s:%s claude=%s codex=%s", harness, id,
				e.Get("CLAUDE_CODE_SESSION_ID"), e.Get("CODEX_THREAD_ID"))
			return 0
		}}
	live, dead := time.Now(), time.Unix(1, 0)
	cases := []struct {
		name string
		// written is when the harness's record was last written, zero for
		// a harness with none.
		written  time.Time
		threadID string
		want     string
	}{
		{"the session in the harness's record, not the one the server started with", live, "",
			"session=claude:now claude=now codex="},
		{"no session where the harness has no record", time.Time{}, "",
			"session=: claude= codex="},
		{"no session where the record is older than the harness, so another process's", dead, "",
			"session=: claude= codex="},
		{"the Codex thread a call carries, whatever record there is", live, "thread-1",
			"session=codex:thread-1 claude= codex=thread-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			if !tc.written.IsZero() {
				sessions := filepath.Join(home, ".claude", "sessions")
				if err := os.MkdirAll(sessions, 0o755); err != nil {
					t.Fatal(err)
				}
				file := filepath.Join(sessions, fmt.Sprintf("%d.json", os.Getppid()))
				record := fmt.Sprintf(`{"pid": %d, "sessionId": "now", "cwd": %q}`, os.Getppid(), home)
				if err := os.WriteFile(file, []byte(record), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(file, tc.written, tc.written); err != nil {
					t.Fatal(err)
				}
			}
			// The server's own environment names the session and thread
			// its harness started it in, which a clear or a resume has
			// since replaced.
			ctx := env.With(t.Context(), env.New(home, "HOME="+home,
				"CLAUDE_CODE_SESSION_ID=at-start", "CODEX_THREAD_ID=at-start"))
			r := probe.call(ctx, map[string]any{}, tc.threadID)
			content, _ := r["content"].([]any)
			if len(content) == 0 {
				t.Fatalf("the call gave no output: %v", r)
			}
			first, _ := content[0].(map[string]any)
			if got := first["text"]; got != tc.want {
				t.Errorf("the tool ran as %q, want %q", got, tc.want)
			}
		})
	}
}
