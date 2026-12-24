package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/plans"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

func TestMirrorCLI(t *testing.T) {
	t.Run("unconfigured refresh needs no network", func(t *testing.T) {
		ctx, _ := setUp(t)
		ctx = env.With(ctx, env.From(ctx).Set("FAKE_GH_FAIL=1"))
		mirrorReadsProcess(t, ctx)
		var out, errout bytes.Buffer
		code := run(ctx, []string{"refresh"}, &out, &errout)
		if code != 0 || !strings.Contains(out.String(), `"status":"unconfigured"`) {
			t.Fatalf("refresh exit %d: %s %s", code, out.String(), errout.String())
		}
	})
	t.Run("snapshot selects exactly the session plan", func(t *testing.T) {
		ctx, _ := setUp(t)
		ctx = env.With(ctx, env.From(ctx).Set("CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=mirror-session"))
		mirrorReadsProcess(t, ctx)
		c, err := plans.Load(env.From(ctx))
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.New(ctx, plans.NewOptions{Title: "Selected plan", Slug: "selected", Goal: "Show the session's plan.", Sessions: []string{"codex:mirror-session"}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var out, errout bytes.Buffer
		code := run(ctx, []string{"snapshot"}, &out, &errout)
		if code != 0 {
			t.Fatalf("snapshot exit %d: %s", code, errout.String())
		}
		var result struct{ File, Hash, Plan string }
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(result.File)
		if err != nil || result.Plan != p.File || result.Hash == "" || !strings.Contains(string(data), "Selected plan") {
			t.Fatalf("snapshot: %+v, read %v, html %s", result, err, data)
		}
	})
}

// mirrorReadsProcess sets in this process's environment, for the rest of
// the test, the variables of ctx's Env that agentplans' mirror code reads
// from the process rather than from a context: the config, the state
// directory and the session.
func mirrorReadsProcess(t *testing.T, ctx context.Context) {
	t.Helper()
	e := env.From(ctx)
	for _, name := range []string{"AGENT_TOOLS_CONFIG", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Setenv(name, e.Get(name))
	}
}

// fakeGh answers `gh api graphql` with one pull request of the operator's,
// or fails where $FAKE_GH_FAIL is set.
const fakeGh = `#!/bin/sh
if [ -n "$FAKE_GH_FAIL" ]; then echo "fake gh: down" >&2; exit 1; fi
echo '{"data": {"viewer": {"login": "alice"},
  "mine": {"issueCount": 1, "nodes": [{"number": 7, "isDraft": true, "repository": {"nameWithOwner": "o/r"},
    "commits": {"nodes": []}, "reviewThreads": {"nodes": []}}]},
  "requested": {"issueCount": 0, "nodes": []}}}'
`

// setUp is t's context with an Env of the test's own: fakeGh on its PATH,
// a config naming a plans directory, and cache and state directories,
// the last of which it returns too.
func setUp(t *testing.T) (context.Context, string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(bin, 0o755)
	exefile.Write(filepath.Join(bin, "gh"), fakeGh)
	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, []byte(`{"plans": {"dir": "`+filepath.Join(t.TempDir(), "agents")+`", "host": "box"}}`), 0o644)
	state := t.TempDir()
	e := env.Process()
	e = e.Set("PATH="+bin+string(os.PathListSeparator)+e.Get("PATH"), "FAKE_GH_FAIL=", "AGENT_TOOLS_CONFIG="+config,
		"XDG_CACHE_HOME="+t.TempDir(), "XDG_STATE_HOME="+state)
	return env.With(git.Fake(t.Context(), outsideRepository(t)), e), state
}

// outsideRepository answers git as it answers in a plans directory outside
// any repository: rev-parse --show-toplevel fails, and the plans code reads
// that as no repository. Any other command fails t.
func outsideRepository(t *testing.T) git.Answer {
	t.Helper()
	return func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		if slices.Contains(args, "rev-parse") && slices.Contains(args, "--show-toplevel") {
			return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
		}
		t.Errorf("git %q has no answer outside a repository", args)
		return nil, "fatal: unscripted", 128
	}
}

// withVars is ctx with each "NAME=value" of vars set in its Env.
func withVars(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

// export writes the page's documents under the state directory, and its
// GitHub cache, and nowhere else.
func TestExport(t *testing.T) {
	t.Parallel()
	ctx, state := setUp(t)
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"export"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	out := filepath.Join(state, "agent-plans", "out")
	var got struct {
		Dir          string   `json:"dir"`
		GitHub       bool     `json:"github"`
		PullRequests int      `json:"pullRequests"`
		Plans        int      `json:"plans"`
		Documents    []string `json:"documents"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.Dir != out || !got.GitHub || got.PullRequests != 1 || got.Plans != 0 ||
		strings.Join(got.Documents, " ") != "github/status meta/sync today/digest" {
		t.Errorf("printed %s (%v)", stdout.String(), err)
	}
	data, err := os.ReadFile(filepath.Join(out, "github", "status.json"))
	if err != nil || !strings.Contains(string(data), `"repo": "o/r"`) {
		t.Errorf("github/status.json: %s (%v)", data, err)
	}
	if _, err := os.Stat(filepath.Join(out, "meta", "sync.json")); err != nil {
		t.Error(err)
	}
	entries, _ := os.ReadDir(state)
	for _, e := range entries {
		if e.Name() != "agent-plans" && e.Name() != "plan-dash" {
			t.Errorf("wrote %s", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(state, "plan-dash", "github.json")); err != nil {
		t.Errorf("the GitHub cache: %v", err)
	}

	// Where the fetch fails with nothing cached, the rest is still written,
	// and the command fails.
	failing := t.TempDir()
	ctx = withVars(ctx, "XDG_STATE_HOME="+failing, "FAKE_GH_FAIL=1")
	stdout.Reset()
	stderr.Reset()
	if code := run(ctx, []string{"export"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "fake gh: down") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(failing, "agent-plans", "out", "meta", "sync.json")); err != nil {
		t.Error(err)
	}
}

// export names each plan's document it wrote, for the session to put on the
// page.
func TestExportPlanDocuments(t *testing.T) {
	t.Parallel()
	ctx, _ := setUp(t)
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		t.Fatal(err)
	}
	made, err := c.New(ctx, plans.NewOptions{Title: "Loop", Slug: "loop", Goal: "Run it."}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Open(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"export"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"plans/`+p.Name+`"`) {
		t.Errorf("export: exit %d: %s%s", code, stdout.String(), stderr.String())
	}
}

func TestRetiredCommands(t *testing.T) {
	ctx, _ := setUp(t)
	// Invalid configuration keeps the retired watch out of its polling loop.
	if err := os.WriteFile(env.From(ctx).Get("AGENT_TOOLS_CONFIG"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"watch"}, {"page"}, {"page", "published"}, {"prime"}, {"space"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out, errout bytes.Buffer
			if code := run(ctx, args, &out, &errout); code != 2 || out.Len() != 0 || !strings.Contains(errout.String(), "snapshot") {
				t.Errorf("retired command %q: exit %d, stdout=%q, stderr=%q", args, code, out.String(), errout.String())
			}
		})
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	ctx, _ := setUp(t)
	for _, args := range [][]string{{}, {"serve"}, {"export", "now"}, {"export", "--out", "x"},
		{"watch", "--poll"}, {"watch", "ws://x"}, {"prime", "--url", "x"}, {"page", "now"}, {"page", "published", "x"},
		{"page", "--out", "x"}, {"space", "page_x"}, {"space", "publish"}} {
		var stdout, stderr bytes.Buffer
		if code := run(ctx, args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "export") {
			t.Errorf("%q: exit %d: %s", args, code, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "export") ||
		!strings.Contains(stdout.String(), "snapshot") || strings.Contains(stdout.String(), "  watch ") {
		t.Errorf("--help: exit %d: %s", code, stdout.String())
	}
}
