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
	t.Run("snapshot PLAN names one of a session's plans", func(t *testing.T) {
		ctx, _ := setUp(t)
		ctx = env.With(ctx, env.From(ctx).Set("CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=mirror-session"))
		mirrorReadsProcess(t, ctx)
		c, err := plans.Load(env.From(ctx))
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, slug := range []string{"first", "second"} {
			p, err := c.New(ctx, plans.NewOptions{Title: "The " + slug + " plan", Slug: slug, Goal: "Show it.", Sessions: []string{"codex:mirror-session"}}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, p.File)
		}
		var out, errout bytes.Buffer
		if code := run(ctx, []string{"snapshot"}, &out, &errout); code != 1 || !strings.Contains(errout.String(), "session matches 2 plans") {
			t.Fatalf("snapshot without PLAN exit %d: %s %s", code, out.String(), errout.String())
		}
		out.Reset()
		errout.Reset()
		if code := run(ctx, []string{"snapshot", files[0]}, &out, &errout); code != 0 {
			t.Fatalf("snapshot PLAN exit %d: %s", code, errout.String())
		}
		var result struct{ File, Plan string }
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(result.File)
		if err != nil || result.Plan != files[0] || !strings.Contains(string(data), "The first plan") {
			t.Errorf("snapshot PLAN: %+v, read %v, html %s", result, err, data)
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

func TestRetiredCommands(t *testing.T) {
	ctx, _ := setUp(t)
	// Invalid configuration keeps the retired watch out of its polling loop.
	if err := os.WriteFile(env.From(ctx).Get("AGENT_TOOLS_CONFIG"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"watch"}, {"page"}, {"page", "published"}, {"prime"}, {"space"}, {"export"},
		{"claim"}, {"release"}, {"snapshot", "--open"}} {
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
		if code := run(ctx, args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "refresh") {
			t.Errorf("%q: exit %d: %s", args, code, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "refresh") ||
		!strings.Contains(stdout.String(), "snapshot") || strings.Contains(stdout.String(), "  watch ") ||
		strings.Contains(stdout.String(), "  export ") || strings.Contains(stdout.String(), "  claim ") ||
		strings.Contains(stdout.String(), "--open") {
		t.Errorf("--help: exit %d: %s", code, stdout.String())
	}
}
