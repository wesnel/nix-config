package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
)

// The tools that stand in for the commands Claude Code ran outside its
// sandbox from the shell, each called over stdio as a harness calls it.
func TestShellTools(t *testing.T) {
	t.Parallel()

	t.Run("agent_pr_resolve", func(t *testing.T) {
		t.Parallel()
		t.Run("resolves a thread the viewer answered last", func(t *testing.T) {
			t.Parallel()
			f := newMCPFixture(t)
			r := f.start(t).tool(t, "agent_pr_resolve", map[string]any{"worktree": f.repo, "thread": "T2"})
			var out struct{ Resolved string }
			if err := json.Unmarshal([]byte(r.out), &out); err != nil || r.isError || out.Resolved != "T2" {
				t.Errorf("result %+v: %v", r, err)
			}
			if got := f.github.resolutions(); !slices.Equal(got, []string{"T2"}) {
				t.Errorf("resolved %q, want T2 alone", got)
			}
		})
		t.Run("refuses a thread whose last comment is the bot's", func(t *testing.T) {
			t.Parallel()
			f := newMCPFixture(t)
			r := f.start(t).tool(t, "agent_pr_resolve", map[string]any{"worktree": f.repo, "thread": "T1"})
			// Naming the bot shows the thread was read before the refusal.
			if !r.isError || !strings.Contains(r.text, "copilot-pull-request-reviewer") {
				t.Errorf("result %+v, want a refusal naming the thread's last author", r)
			}
			if got := f.github.resolutions(); len(got) != 0 {
				t.Errorf("resolved %q, want none", got)
			}
		})
	})

	t.Run("agent_review_availability", func(t *testing.T) {
		t.Parallel()
		f := newMCPFixture(t)
		c := f.start(t)
		status := func(args map[string]any) map[string]string {
			t.Helper()
			args["worktree"] = f.repo
			r := c.tool(t, "agent_review_availability", args)
			var out map[string]string
			if err := json.Unmarshal([]byte(r.out), &out); err != nil || r.isError {
				t.Fatalf("result %+v: %v", r, err)
			}
			return out
		}
		if got := status(map[string]any{}); got["claude"] != "available" || got["codex"] != "available" {
			t.Errorf("status %q, want both providers available", got)
		}
		if got := status(map[string]any{"disable": "codex"}); got["claude"] != "available" || !strings.Contains(got["codex"], "disabled") {
			t.Errorf("status after disabling codex %q, want codex alone disabled", got)
		}
		// The hold is kept: a later call that names no provider still sees it.
		if got := status(map[string]any{}); !strings.Contains(got["codex"], "disabled") {
			t.Errorf("status on the next call %q, want codex still disabled", got)
		}
		if got := status(map[string]any{"clear": "codex"}); got["codex"] != "available" {
			t.Errorf("status after clearing codex %q, want it available", got)
		}
	})

	// The prompt export's own path needs a range of a real repository,
	// which internal/review's TestPrintPrompt covers; here agent-review's
	// own answers show that the flags reach it.
	t.Run("agent_review passes the prompt export's flags on", func(t *testing.T) {
		t.Parallel()
		f := newMCPFixture(t)
		c := f.start(t)
		r := c.tool(t, "agent_review", map[string]any{"worktree": f.repo, "source": "main..feature", "out": "/tmp/prompt.md"})
		if !r.isError || !strings.Contains(r.text, "--out names the file --print-prompt writes") {
			t.Errorf("out alone: result %+v, want agent-review's refusal of --out without --print-prompt", r)
		}
		// agent-review prints its usage for --print-prompt with two types.
		r = c.tool(t, "agent_review", map[string]any{"worktree": f.repo, "source": "main..feature",
			"print_prompt": true, "reviewer": []string{"security", "compat"}})
		if !r.isError || !strings.Contains(r.text, "usage: agent-review") {
			t.Errorf("print_prompt with two reviewers: result %+v, want agent-review's usage", r)
		}
	})

	t.Run("agent_review_ask prints its prompt", func(t *testing.T) {
		t.Parallel()
		f := newMCPFixture(t)
		question := filepath.Join(f.repo, "question.md")
		if err := os.WriteFile(question, []byte("Is three lines enough?\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r := f.start(t).tool(t, "agent_review_ask", map[string]any{"worktree": f.repo, "question": question,
			"paths": []string{"code.txt"}, "reviewer": "codex", "print_prompt": true})
		if r.isError || !strings.Contains(r.out, "Is three lines enough?") || !strings.Contains(r.out, "## File: code.txt") ||
			!strings.Contains(r.out, "a\nb\nc\n") {
			t.Errorf("result %+v, want the question and code.txt's lines", r)
		}
	})

	t.Run("agent_review_ask refuses a credential among its paths", func(t *testing.T) {
		t.Parallel()
		f := newMCPFixture(t)
		for name, text := range map[string]string{"question.md": "Is three lines enough?\n", ".env": "TOKEN=made-up\n"} {
			if err := os.WriteFile(filepath.Join(f.repo, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		r := f.start(t).tool(t, "agent_review_ask", map[string]any{"worktree": f.repo, "question": "question.md",
			"paths": []string{"code.txt", ".env"}, "reviewer": "codex", "print_prompt": true})
		if !r.isError || !strings.Contains(r.text, "credential") || strings.Contains(r.text, "made-up") {
			t.Errorf("result %+v, want a refusal naming a credential and nothing of .env", r)
		}
	})

	t.Run("git_task_worktree", func(t *testing.T) {
		t.Parallel()
		const commit = "4720fbbbf96e074ced04a6161ea07e42e5515691"
		f := newMCPFixture(t)
		// git lists a checkout with no .git as no main checkout.
		if err := os.Mkdir(filepath.Join(f.repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		type added struct {
			dir  string
			args []string
			lfs  bool
		}
		var adds []added
		rest := checkout(t, f.repo, true)
		// Real git is not run in this module's tests: these are git
		// 2.56.0's answers to what making a task worktree asks, in a
		// checkout whose only branch is main, with origin/main at commit.
		f.git = func(dir string, e []string, stdin []byte, args []string) ([]byte, string, int) {
			in, own := dir, args
			for len(own) > 2 && (own[0] == "-c" || own[0] == "-C") {
				if own[0] == "-C" {
					in = own[1]
				}
				own = own[2:]
			}
			line := strings.Join(own, " ")
			switch {
			case line == "check-ref-format --branch add-run-loop":
				return []byte("add-run-loop\n"), "", 0
			case line == "rev-parse --verify --quiet --symbolic-full-name --end-of-options origin/main":
				return []byte("refs/remotes/origin/main\n"), "", 0
			case line == "rev-parse --verify --quiet --end-of-options refs/remotes/origin/main^{commit}":
				return []byte(commit + "\n"), "", 0
			case line == "worktree list --porcelain -z":
				return []byte("worktree " + f.repo + "\x00HEAD " + commit + "\x00branch refs/heads/main\x00\x00"), "", 0
			case line == "rev-parse --verify --quiet refs/heads/add-run-loop":
				return nil, "", 1
			case line == "check-ignore -q -- .claude/worktrees/add-run-loop":
				return nil, "", 0
			case strings.HasPrefix(line, "worktree add "):
				mu.Lock()
				adds = append(adds, added{dir: in, args: own[2:], lfs: slices.Contains(e, "GIT_LFS_SKIP_SMUDGE=1")})
				mu.Unlock()
				return nil, "", 0
			}
			return rest(dir, e, stdin, args)
		}
		r := f.start(t).tool(t, "git_task_worktree", map[string]any{"worktree": f.repo, "branch": "add-run-loop", "base": "origin/main"})
		target := filepath.Join(f.repo, ".claude", "worktrees", "add-run-loop")
		var out struct{ Branch, Base, Commit, Worktree string }
		want := struct{ Branch, Base, Commit, Worktree string }{"add-run-loop", "refs/remotes/origin/main", commit, target}
		if err := json.Unmarshal([]byte(r.out), &out); err != nil || r.isError || out != want {
			t.Errorf("result %+v: %v, want %+v", r, err, want)
		}
		// What follows making one, as the command prints it.
		if !strings.Contains(r.text, "EnterWorktree") {
			t.Errorf("result %+v, want the next steps", r)
		}
		mu.Lock()
		defer mu.Unlock()
		wantAdds := []added{{dir: f.repo, args: []string{"--no-track", "-b", "add-run-loop", target, commit}, lfs: true}}
		if !slices.EqualFunc(adds, wantAdds, func(a, b added) bool {
			return a.dir == b.dir && a.lfs == b.lfs && slices.Equal(a.args, b.args)
		}) {
			t.Errorf("worktrees added %+v, want %+v", adds, wantAdds)
		}
	})

	t.Run("trash_scratch", func(t *testing.T) {
		t.Parallel()
		// fixture is one whose server is registered with a trash-scratch
		// that writes where it ran, as which session and with which paths
		// to the file returned, and refuses the path "held".
		fixture := func(t *testing.T) (*mcpFixture, string) {
			t.Helper()
			f := newMCPFixture(t)
			log := filepath.Join(t.TempDir(), "calls")
			bin := filepath.Join(t.TempDir(), "trash-scratch")
			script := fmt.Sprintf("#!/bin/sh\n"+
				"{ echo \"cwd=$(pwd -P)\"; echo \"claude=$CLAUDE_CODE_SESSION_ID\"; echo \"codex=$CODEX_THREAD_ID\";\n"+
				"  for a in \"$@\"; do echo \"path=$a\"; done; } > %s\n"+
				"if [ \"$1\" = held ]; then echo 'trash-scratch: refused: held is not scratch' >&2; exit 2; fi\n"+
				"echo trashed\n", log)
			if err := exefile.Write(bin, script); err != nil {
				t.Fatal(err)
			}
			f.env = append(f.env, "AGENT_OPS_TRASH_SCRATCH="+bin)
			return f, log
		}
		t.Run("runs the registered binary in the worktree as the caller", func(t *testing.T) {
			t.Parallel()
			f, log := fixture(t)
			r := f.start(t).tool(t, "trash_scratch", map[string]any{"worktree": f.repo, "paths": []string{"out.json", "/tmp/build dir"}})
			if r.isError || r.out != "trashed\n" {
				t.Errorf("result %+v, want the binary's output", r)
			}
			got, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			// The client's calls carry Codex thread thread-1.
			if want := "cwd=" + f.repo + "\nclaude=\ncodex=thread-1\npath=out.json\npath=/tmp/build dir\n"; string(got) != want {
				t.Errorf("the binary ran as\n%s\nwant\n%s", got, want)
			}
		})
		t.Run("reports the binary's refusal", func(t *testing.T) {
			t.Parallel()
			f, _ := fixture(t)
			r := f.start(t).tool(t, "trash_scratch", map[string]any{"worktree": f.repo, "paths": []string{"held"}})
			if !r.isError || !strings.Contains(r.text, "exit 2") || !strings.Contains(r.text, "refused: held is not scratch") {
				t.Errorf("result %+v, want the binary's refusal and status 2", r)
			}
		})
		// A relative name would run whatever the worktree holds under it,
		// which the session can write.
		t.Run("runs no binary a registration names by a relative path", func(t *testing.T) {
			t.Parallel()
			f, log := fixture(t)
			last := len(f.env) - 1
			script, err := os.ReadFile(strings.TrimPrefix(f.env[last], "AGENT_OPS_TRASH_SCRATCH="))
			if err != nil {
				t.Fatal(err)
			}
			if err := exefile.Write(filepath.Join(f.repo, "trash-scratch"), string(script)); err != nil {
				t.Fatal(err)
			}
			f.env[last] = "AGENT_OPS_TRASH_SCRATCH=./trash-scratch"
			r := f.start(t).tool(t, "trash_scratch", map[string]any{"worktree": f.repo, "paths": []string{"out.json"}})
			if !r.isError || !strings.Contains(r.text, "must be an absolute path") {
				t.Errorf("result %+v, want a refusal of the relative registration", r)
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Errorf("the worktree's trash-scratch ran: %v", err)
			}
		})
		// Codex's registration names no binary, so its server has no such
		// tool; the first case shows the call reaches one that is named.
		t.Run("is no tool of a server registered without the binary", func(t *testing.T) {
			t.Parallel()
			f := newMCPFixture(t)
			r := f.start(t).tool(t, "trash_scratch", map[string]any{"worktree": f.repo, "paths": []string{"out.json"}})
			if !r.isError || !strings.Contains(r.text, "no tool trash_scratch") {
				t.Errorf("result %+v, want no such tool", r)
			}
		})
	})
}

// firstWrite closes seen at the first write to it.
type firstWrite struct {
	once sync.Once
	seen chan struct{}
}

func (w *firstWrite) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.seen) })
	return len(p), nil
}

func TestRunChild(t *testing.T) {
	t.Parallel()

	// A plan tool's agent-plan holds git's index lock as a file while it
	// catches the plans up, and removes it when told to stop; a kill
	// would leave the lock behind.
	t.Run("a cancelled call's child is told to stop before it is killed", func(t *testing.T) {
		t.Parallel()
		sleep, err := exec.LookPath("sleep")
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		stopped := filepath.Join(dir, "stopped")
		// The child says when its handler is set and then waits. Told to
		// stop, it records that and exits; a kill runs no handler.
		program := filepath.Join(dir, "child")
		script := fmt.Sprintf("#!/bin/sh\n"+
			"trap 'kill $waiting; echo stopped > \"$1\"; exit 0' TERM\n"+
			"%s 300 > /dev/null 2>&1 &\n"+
			"waiting=$!\n"+
			"echo ready\n"+
			"wait $waiting\n", sleep)
		if err := exefile.Write(program, script); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(env.With(t.Context(), env.New(dir, "PATH=/usr/bin:/bin")))
		defer cancel()
		ready := &firstWrite{seen: make(chan struct{})}
		ended := make(chan int, 1)
		go func() { ended <- runChild(ctx, "child", program, []string{stopped}, ready, io.Discard) }()
		await(t, "the child to set its handler", ready.seen)
		cancel()
		await(t, "the cancelled child to end", ended)
		if _, err := os.Stat(stopped); err != nil {
			t.Errorf("the child ended without being told to stop: %v", err)
		}
	})
}

// The prompt export's flags, as agent-review takes them.
func TestReviewPromptArgv(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tool string
		args mcpArgs
		want []string
	}{
		{"agent_review", mcpArgs{"source": "main..feature", "plan": "grow", "reviewer": []string{"security"}, "print_prompt": true, "out": "/tmp/prompt.md"},
			[]string{"--reviewer", "security", "--plan", "grow", "--print-prompt", "--out", "/tmp/prompt.md", "main..feature"}},
		{"agent_review", mcpArgs{"source": "main..feature", "plan": "grow"}, []string{"--plan", "grow", "main..feature"}},
		{"agent_review_ask", mcpArgs{"question": "/repo/q.md", "paths": []string{"a.go"}, "print_prompt": true},
			[]string{"ask", "--print-prompt", "--question", "/repo/q.md", "a.go"}},
		{"agent_review_ask", mcpArgs{"question": "/repo/q.md", "paths": []string{"a.go"}}, []string{"ask", "--question", "/repo/q.md", "a.go"}},
	} {
		t.Run(tc.tool+" "+strings.Join(tc.want, " "), func(t *testing.T) {
			t.Parallel()
			i := slices.IndexFunc(mcpTools, func(tool mcpTool) bool { return tool.name == tc.tool })
			if i < 0 {
				t.Fatalf("no tool %s", tc.tool)
			}
			if got := mcpTools[i].argv(tc.args); !slices.Equal(got, tc.want) {
				t.Errorf("argv %q, want %q", got, tc.want)
			}
		})
	}
}

// A tool reads its file argument outside the caller's sandbox, in a
// worktree the caller names, so the server refuses a file the guard counts
// a credential before the tool's command runs. The keys here are made up,
// under a directory the test's own config names as credentials.
func TestCredentialFile(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree, keys := filepath.Join(root, "worktree"), filepath.Join(root, "worktree", "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{
		filepath.Join(worktree, "items.md"): "An ordinary file.\n",
		filepath.Join(worktree, ".env"):     "TOKEN=made-up\n",
		filepath.Join(keys, "token"):        "made-up-key\n",
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"link.md": "keys/token", "notes.md": ".env", ".env.local": "items.md"} {
		if err := os.Symlink(filepath.Join(worktree, target), filepath.Join(worktree, link)); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "config.json")
	if err := os.WriteFile(config, []byte(`{"guard": {"credentialPaths": ["`+keys+`/"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := env.With(t.Context(), env.New(worktree, "HOME="+root, "XDG_STATE_HOME="+filepath.Join(root, "state"),
		"AGENT_TOOLS_CONFIG="+config))
	// text is all a call's result says, and whether it is an error.
	text := func(r map[string]any) (string, bool) {
		isError, _ := r["isError"].(bool)
		return fmt.Sprint(r["content"]), isError
	}

	// probe stands for any tool with a file argument: it prints the file
	// its command would read.
	probe := mcpTool{name: "probe", params: []mcpParam{{name: "items", kind: file}},
		argv: func(a mcpArgs) []string { return []string{a.str("items")} },
		run: func(_ context.Context, argv []string, stdout, _ io.Writer) int {
			fmt.Fprint(stdout, "read "+argv[0])
			return 0
		}}
	t.Run("an ordinary file reaches the command", func(t *testing.T) {
		t.Parallel()
		got, isError := text(probe.call(ctx, map[string]any{"worktree": worktree, "items": "items.md"}, ""))
		if isError || !strings.Contains(got, "read "+filepath.Join(worktree, "items.md")) {
			t.Errorf("result %q (error %v), want the command reading items.md", got, isError)
		}
	})
	for _, tc := range []struct{ name, worktree, file string }{
		{"a file under a credential path", worktree, "keys/token"},
		{"a link to a credential", worktree, "link.md"},
		{"a .env file", worktree, ".env"},
		{"an ordinary name that leads to a .env file", worktree, "notes.md"},
		{"a .env name that leads to an ordinary file", worktree, ".env.local"},
		{"a file in a worktree that is a credential directory", keys, "token"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			got, isError := text(probe.call(ctx, map[string]any{"worktree": tc.worktree, "items": tc.file}, ""))
			if !isError || !strings.Contains(got, "credential") || strings.Contains(got, "read ") {
				t.Errorf("result %q (error %v), want a refusal naming a credential before the command runs", got, isError)
			}
		})
	}

	// The review tools' files are such arguments: a reason is stored in the
	// review record and printed back, and items go into a reviewer's prompt.
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"agent_review_settle", map[string]any{"source": "main..feature", "finding": "F1", "outcome": "rebut", "reason_file": "keys/token"}},
		{"agent_review", map[string]any{"source": "main..feature", "plan": "grow", "items": "keys/token", "print_prompt": true}},
	} {
		t.Run(tc.tool+" refuses a credential", func(t *testing.T) {
			t.Parallel()
			tc.args["worktree"] = worktree
			got, isError := text(callTool(ctx, tc.tool, tc.args, ""))
			if !isError || !strings.Contains(got, "refused") || !strings.Contains(got, "credential") {
				t.Errorf("result %q (error %v), want the server's refusal naming a credential", got, isError)
			}
		})
	}
}

// A flag a skill gives an agent-plan command is the tool's argument of its
// name, so the tool runs the command the skill names.
func TestPlanFlags(t *testing.T) {
	t.Parallel()
	worktree, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		want       []string
	}{
		{"a retro proposal's kind", "agent_plan_edit", map[string]any{"plan": "grow", "item": "Q3", "kind": "retro"},
			[]string{"edit", "--kind=retro", "grow", "Q3"}},
		{"the plan chosen for the session", "agent_plan_find", map[string]any{"chosen": true},
			[]string{"find", "--chosen"}},
		{"every plan of the session", "agent_plan_find", map[string]any{},
			[]string{"find"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			i := slices.IndexFunc(mcpTools, func(tool mcpTool) bool { return tool.name == tc.tool })
			if i < 0 {
				t.Fatalf("no tool %s", tc.tool)
			}
			tc.args["worktree"] = worktree
			args, _, err := mcpTools[i].check(t.Context(), tc.args)
			if err != nil {
				t.Fatalf("check: %v", err)
			}
			if got := mcpTools[i].argv(args); !slices.Equal(got, tc.want) {
				t.Errorf("argv %q, want %q", got, tc.want)
			}
		})
	}
}

// A recording's tape is the one file a plan tool reads, so it lies in the
// worktree like every other tool's file.
func TestPlanVisualTape(t *testing.T) {
	t.Parallel()
	i := slices.IndexFunc(mcpTools, func(tool mcpTool) bool { return tool.name == "agent_plan_visual" })
	if i < 0 {
		t.Fatal("no tool agent_plan_visual")
	}
	visual := mcpTools[i]
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(root, "worktree")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(worktree, "demo.tape"), filepath.Join(root, "outside.tape")} {
		if err := os.WriteFile(file, []byte("Type \"agent-pr status\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("passes a tape in the worktree to agent-plan", func(t *testing.T) {
		t.Parallel()
		args, _, err := visual.check(t.Context(), map[string]any{
			"worktree": worktree, "plan": "grow", "branch": "feature", "caption": "The status table", "tape": "demo.tape",
		})
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		want := []string{"visual", "--branch=feature", "--caption=The status table", "--tape=" + filepath.Join(worktree, "demo.tape"), "grow"}
		if got := visual.argv(args); !slices.Equal(got, want) {
			t.Errorf("argv %q, want %q", got, want)
		}
	})

	t.Run("refuses a tape outside the worktree", func(t *testing.T) {
		t.Parallel()
		_, _, err := visual.check(t.Context(), map[string]any{
			"worktree": worktree, "plan": "grow", "branch": "feature", "caption": "The status table",
			"tape": filepath.Join(root, "outside.tape"),
		})
		if err == nil || !strings.Contains(err.Error(), "outside the worktree") {
			t.Errorf("check: %v, want a refusal of a file outside the worktree", err)
		}
	})
}
