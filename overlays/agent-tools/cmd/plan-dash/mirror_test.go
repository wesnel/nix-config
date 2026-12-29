package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/export"
	"github.com/wesnel/agent-tools/internal/plans"
)

func TestMirrorReminder(t *testing.T) {
	ctx, _ := setUp(t)
	// The reminder reads everything from its context, so the process
	// environment holds none of this test's settings.
	ctx = env.With(ctx, env.From(ctx).Set("CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=owner"))
	file := env.From(ctx).Get("AGENT_TOOLS_CONFIG")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	config["agentPlans"] = map[string]bool{"enable": true}
	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.New(ctx, plans.NewOptions{Title: "Reminder", Slug: "reminder", Goal: "Show the owning session its plan.", Sessions: []string{"codex:owner"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, event string
		want        bool
	}{
		{"owner", `{"hook_event_name":"UserPromptSubmit","session_id":"owner"}`, true},
		{"other session", `{"hook_event_name":"UserPromptSubmit","session_id":"other"}`, false},
		{"subagent", `{"hook_event_name":"UserPromptSubmit","session_id":"owner","agent_id":"child"}`, false},
		{"tool completion", `{"hook_event_name":"PostToolUse","session_id":"owner"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			mirrorRemind(ctx, strings.NewReader(tc.event), &out)
			if got := strings.Contains(out.String(), "plan-mirrors"); got != tc.want {
				t.Fatalf("reminder=%t want %t: %s", got, tc.want, out.String())
			}
		})
	}
}

func TestRefresh(t *testing.T) {
	t.Run("reports the bytes of the page it holds", func(t *testing.T) {
		t.Parallel()
		ctx := spaceConfigured(t)
		c, err := plans.Load(env.From(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.New(ctx, plans.NewOptions{Title: "Refreshed", Slug: "refreshed", Goal: "Fill the page."}, time.Now()); err != nil {
			t.Fatal(err)
		}
		html, err := export.Mirror(ctx, c, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		seedSpace(t, ctx, export.MirrorRevision(html))
		first := refreshOnce(t, ctx)
		var got struct {
			Status, Page, Block string
			Bytes               int
		}
		if first.code != 0 || json.Unmarshal([]byte(first.stdout), &got) != nil {
			t.Fatalf("refresh printed %+v", first)
		}
		if got.Status != "unchanged" || got.Page != "page_test" || got.Block != "block_test" || got.Bytes != len(html) {
			t.Errorf("refresh reported %+v, want unchanged page_test block_test of %d bytes", got, len(html))
		}
		again := refreshOnce(t, ctx)
		if again.code != 0 || again.stdout != "" || again.stderr != "" {
			t.Errorf("a second refresh with the same result printed %+v, want nothing", again)
		}
	})
	// Codex scripts that answer each request of a publish in turn. A first
	// publish starts a thread and makes block_new; a later one resumes
	// thread_test and replaces block_test, whose hash matches what
	// seedSpace records.
	for _, tc := range []struct {
		status, block, codex string
		seeded               bool
	}{
		{"created", "block_new", `#!/bin/sh
read -r _; echo '{"id":1,"result":{}}'
read -r _
read -r _; echo '{"id":2,"result":{"thread":{"id":"thread_new"}}}'
read -r _; echo '{"id":3,"result":{}}'
read -r req; printf '%s\n' "$req" >"$0.request"; echo '{"id":4,"result":{"structuredContent":{"edit":{"operation_results":[{"status":"applied","created_block_ids":["block_new"],"affected_blocks":[{"block_id":"block_new","hash":"hash_new"}]}]}}}}'
cat >/dev/null
`, false},
		{"replaced", "block_test", `#!/bin/sh
read -r _; echo '{"id":1,"result":{}}'
read -r _
read -r _; echo '{"id":2,"result":{"thread":{"id":"thread_test"}}}'
read -r _; echo '{"id":3,"result":{"structuredContent":{"content":{"page_id":"page_test","blocks":[{"id":"block_test","hash":"hash_test"}]}}}}'
read -r req; printf '%s\n' "$req" >"$0.request"; echo '{"id":4,"result":{"structuredContent":{"edit":{"operation_results":[{"status":"applied","affected_blocks":[{"block_id":"block_test","hash":"hash_new"}]}]}}}}'
cat >/dev/null
`, true},
	} {
		t.Run("reports the bytes of a page it "+tc.status, func(t *testing.T) {
			t.Parallel()
			ctx := withCodex(t, spaceConfigured(t), tc.codex)
			if tc.seeded {
				seedSpace(t, ctx, "stale")
			}
			c, err := plans.Load(env.From(ctx))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.New(ctx, plans.NewOptions{Title: "Published", Slug: "published", Goal: "Fill the page."}, time.Now()); err != nil {
				t.Fatal(err)
			}
			html, err := export.Mirror(ctx, c, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			first := refreshOnce(t, ctx)
			var got struct {
				Status, Block, Revision string
				Bytes                   int
			}
			if first.code != 0 || json.Unmarshal([]byte(first.stdout), &got) != nil {
				t.Fatalf("refresh printed %+v", first)
			}
			if got.Status != tc.status || got.Block != tc.block || got.Bytes != len(html) || got.Revision != export.MirrorRevision(html) {
				t.Errorf("refresh reported %+v, want %s %s of %d bytes, revision %s", got, tc.status, tc.block, len(html), export.MirrorRevision(html))
			}
			// The bytes it reports are those it sent.
			bin, _, _ := strings.Cut(env.From(ctx).Get("PATH"), string(os.PathListSeparator))
			var sent struct {
				Params struct {
					Arguments struct {
						HTML string `json:"html"`
					} `json:"arguments"`
				} `json:"params"`
			}
			if data, err := os.ReadFile(filepath.Join(bin, "codex.request")); err != nil || json.Unmarshal(data, &sent) != nil || len(sent.Params.Arguments.HTML) != got.Bytes {
				t.Errorf("the publication sent %d bytes of html (%v), want the %d reported", len(sent.Params.Arguments.HTML), err, got.Bytes)
			}
		})
	}
	t.Run("reports an unconfigured page once, and again once configured", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setUp(t)
		first, second := refreshOnce(t, ctx), refreshOnce(t, ctx)
		if first.code != 0 || !strings.Contains(first.stdout, `"status":"unconfigured"`) {
			t.Fatalf("first refresh printed %+v, want unconfigured", first)
		}
		if second.code != 0 || second.stdout != "" || second.stderr != "" {
			t.Errorf("a second unconfigured refresh printed %+v, want nothing", second)
		}
		// The same state directory, now with a page configured.
		configured := spaceConfiguredFrom(t, ctx)
		seedSpace(t, configured, "stale")
		third := refreshOnce(t, configured)
		if third.code != 1 || third.stderr == "" {
			t.Errorf("a refresh with a page configured printed %+v, want its failure", third)
		}
	})
	t.Run("reports an unchanged failure once and keeps its exit status", func(t *testing.T) {
		t.Parallel()
		ctx := spaceConfigured(t)
		c, err := plans.Load(env.From(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.New(ctx, plans.NewOptions{Title: "Unpublished", Slug: "unpublished", Goal: "Fail to publish."}, time.Now()); err != nil {
			t.Fatal(err)
		}
		first, second := refreshOnce(t, ctx), refreshOnce(t, ctx)
		if first.code != 1 || first.stdout != "" || !strings.HasPrefix(first.stderr, "plan-dash: ") {
			t.Fatalf("first refresh printed %+v, want exit 1 and its error", first)
		}
		if second.code != 1 || second.stdout != "" || second.stderr != "" {
			t.Errorf("a second refresh failing alike printed %+v, want exit 1 and nothing", second)
		}
	})
	t.Run("reports a page of other content and the same size", func(t *testing.T) {
		t.Parallel()
		ctx := spaceConfigured(t)
		file, first := holdPlan(t, ctx, "Refreshed A")
		if got := refreshOnce(t, ctx); got.code != 0 || !strings.Contains(got.stdout, `"status":"unchanged"`) {
			t.Fatalf("first refresh printed %+v, want unchanged", got)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, bytes.ReplaceAll(data, []byte("Refreshed A"), []byte("Refreshed B")), 0o600); err != nil {
			t.Fatal(err)
		}
		if second := seedMirror(t, ctx); len(second) != len(first) || bytes.Equal(second, first) {
			t.Fatalf("pages of %d and %d bytes, want the same size and other content", len(first), len(second))
		}
		if got := refreshOnce(t, ctx); got.code != 0 || !strings.Contains(got.stdout, `"status":"unchanged"`) {
			t.Errorf("a refresh holding other content printed %+v, want it reported", got)
		}
	})
	t.Run("a busy refresh neither prints nor replaces the outcome", func(t *testing.T) {
		t.Parallel()
		ctx := spaceConfigured(t)
		holdPlan(t, ctx, "Refreshed")
		if got := refreshOnce(t, ctx); got.code != 0 || !strings.Contains(got.stdout, `"status":"unchanged"`) {
			t.Fatalf("first refresh printed %+v, want unchanged", got)
		}
		saved, err := os.ReadFile(agentplans.RefreshStateFile(env.From(ctx)))
		if err != nil {
			t.Fatal(err)
		}
		release := holdRefreshLock(t, ctx)
		busy := refreshOnce(t, ctx)
		release()
		if busy.code != 0 || busy.stdout != "" || busy.stderr != "" {
			t.Errorf("a busy refresh printed %+v, want nothing", busy)
		}
		if after, err := os.ReadFile(agentplans.RefreshStateFile(env.From(ctx))); err != nil || !bytes.Equal(after, saved) {
			t.Errorf("a busy refresh left the outcome %q (%v), want it kept as %q", after, err, saved)
		}
		if got := refreshOnce(t, ctx); got.code != 0 || got.stdout != "" || got.stderr != "" {
			t.Errorf("an unchanged refresh after a busy one printed %+v, want nothing", got)
		}
	})
	t.Run("a busy refresh of an unconfigured page neither prints nor keeps an outcome", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setUp(t)
		release := holdRefreshLock(t, ctx)
		busy := refreshOnce(t, ctx)
		release()
		if busy.code != 0 || busy.stdout != "" || busy.stderr != "" {
			t.Errorf("a busy refresh printed %+v, want nothing", busy)
		}
		if _, err := os.Stat(agentplans.RefreshStateFile(env.From(ctx))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a busy refresh kept an outcome (%v), want none", err)
		}
	})
}

// holdRefreshLock takes the lock a refresh holds, as another refresh would,
// and returns what releases it.
func holdRefreshLock(t *testing.T, ctx context.Context) func() {
	t.Helper()
	if err := os.MkdirAll(agentplans.Dir(env.From(ctx)), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(agentplans.Dir(env.From(ctx)), "refresh.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return func() { syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }
}

// holdPlan makes a plan with one open follow-up titled title, and records
// page_test as holding the aggregate with it, as seedMirror does. It returns
// the plan's file and the aggregate.
func holdPlan(t *testing.T, ctx context.Context, title string) (string, []byte) {
	t.Helper()
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		t.Fatal(err)
	}
	made, err := c.New(ctx, plans.NewOptions{Title: "Held", Slug: "held", Goal: "Fill the page."}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	followup := "** Follow-ups\n*** TODO " + title + "\n:PROPERTIES:\n:CUSTOM_ID: F1\n:END:\n"
	if err := os.WriteFile(made.Plan, bytes.Replace(data, []byte("** Follow-ups\n"), []byte(followup), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	return made.Plan, seedMirror(t, ctx)
}

// seedMirror records page_test as holding the aggregate of ctx's plans, and
// returns that aggregate.
func seedMirror(t *testing.T, ctx context.Context) []byte {
	t.Helper()
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		t.Fatal(err)
	}
	html, err := export.Mirror(ctx, c, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	seedSpace(t, ctx, export.MirrorRevision(html))
	return html
}

func TestRefreshUnkeptOutcome(t *testing.T) {
	t.Parallel()
	ctx, _ := setUp(t)
	// A directory where the outcome goes cannot be replaced by a file.
	if err := os.MkdirAll(filepath.Join(agentplans.RefreshStateFile(env.From(ctx)), "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := refreshOnce(t, ctx)
	// One line in all: the launchd job logs both streams to one file.
	if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, `"status":"unconfigured"`) || !strings.Contains(got.stderr, "keeping the refresh outcome") {
		t.Errorf("refresh that cannot keep its outcome printed %+v, want one line of the outcome and why it was not kept, and exit 1", got)
	}
}

func TestRefreshErrorOfLines(t *testing.T) {
	t.Parallel()
	var out, errout bytes.Buffer
	file := filepath.Join(t.TempDir(), "refresh.json")
	code := reportChanged(file, refreshResult{}, errors.Join(errors.New("publish failed"), errors.New("state not saved")), &out, &errout)
	if want := "plan-dash: publish failed; state not saved\n"; code != 1 || out.String() != "" || errout.String() != want {
		t.Errorf("reportChanged printed %q %q exit %d, want %q exit 1", out.String(), errout.String(), code, want)
	}
}

func TestRefreshErrorOfOtherLines(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "refresh.json")
	var out, errout bytes.Buffer
	reportChanged(file, refreshResult{}, errors.New("first\nsecond"), &out, &errout)
	errout.Reset()
	// The same line once joined, but another error.
	code := reportChanged(file, refreshResult{}, errors.New("first; second"), &out, &errout)
	if want := "plan-dash: first; second\n"; code != 1 || errout.String() != want {
		t.Errorf("a changed error printed %q exit %d, want %q exit 1", errout.String(), code, want)
	}
}

type refreshRun struct {
	code           int
	stdout, stderr string
}

// refreshOnce runs plan-dash refresh, and fails t where it prints more than
// one line to stdout or to stderr: the launchd log takes each result as one.
func refreshOnce(t *testing.T, ctx context.Context) refreshRun {
	t.Helper()
	var out, errout bytes.Buffer
	code := run(ctx, []string{"refresh"}, &out, &errout)
	got := refreshRun{code, out.String(), errout.String()}
	for _, s := range []string{got.stdout, got.stderr} {
		if strings.Count(strings.TrimSuffix(s, "\n"), "\n") != 0 {
			t.Errorf("refresh printed %q, want one line", s)
		}
	}
	return got
}

// spaceConfigured is setUp's context with Space page page_test configured
// and a codex on PATH that exits once it has read the initialize request,
// so a publish that reaches it fails, always with "ended during
// initialize", rather than reaching the network. Exiting before the read
// fails the request's write instead, as a broken pipe, on some runs.
func spaceConfigured(t *testing.T) context.Context {
	t.Helper()
	ctx, _ := setUp(t)
	return spaceConfiguredFrom(t, ctx)
}

// spaceConfiguredFrom configures page_test and the exiting codex in the
// setUp context ctx.
func spaceConfiguredFrom(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	file := env.From(ctx).Get("AGENT_TOOLS_CONFIG")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	config["agentPlans"] = map[string]string{"spacePage": "page_test"}
	if data, err = json.Marshal(config); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return withCodex(t, ctx, "#!/bin/sh\nread -r _\nexit 1\n")
}

// withCodex is ctx with script run as codex, ahead of any other on PATH.
func withCodex(t *testing.T, ctx context.Context, script string) context.Context {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exefile.Write(filepath.Join(bin, "codex"), script); err != nil {
		t.Fatal(err)
	}
	e := env.From(ctx)
	return env.With(ctx, e.Set("PATH="+bin+string(os.PathListSeparator)+e.Get("PATH")))
}

// seedSpace records block_test on page_test as holding revision, as a
// publish of it would have.
func seedSpace(t *testing.T, ctx context.Context, revision string) {
	t.Helper()
	data, err := json.Marshal(map[string]string{"page": "page_test", "thread": "thread_test", "block": "block_test", "blockHash": "hash_test", "revision": revision})
	if err != nil {
		t.Fatal(err)
	}
	file := agentplans.SpaceStateFile(env.From(ctx))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
