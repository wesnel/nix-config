package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/env"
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
		var out, errout bytes.Buffer
		code := run(ctx, []string{"refresh"}, &out, &errout)
		var got struct {
			Status, Page, Block string
			Bytes               int
		}
		if code != 0 || json.Unmarshal(out.Bytes(), &got) != nil {
			t.Fatalf("refresh exit %d: %s %s", code, out.String(), errout.String())
		}
		if got.Status != "unchanged" || got.Page != "page_test" || got.Block != "block_test" || got.Bytes != len(html) {
			t.Errorf("refresh reported %+v, want unchanged page_test block_test of %d bytes", got, len(html))
		}
	})
}

// spaceConfigured is setUp's context with Space page page_test configured
// and a codex on PATH that exits at once, so a publish that reaches it
// fails rather than reaching the network.
func spaceConfigured(t *testing.T) context.Context {
	t.Helper()
	ctx, _ := setUp(t)
	e := env.From(ctx)
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := e.Get("AGENT_TOOLS_CONFIG")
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
	return env.With(ctx, e.Set("PATH="+bin+string(os.PathListSeparator)+e.Get("PATH")))
}

// seedSpace records block_test on page_test as holding revision, as a
// publish of it would have.
func seedSpace(t *testing.T, ctx context.Context, revision string) {
	t.Helper()
	data, err := json.Marshal(map[string]string{"page": "page_test", "thread": "thread_test", "block": "block_test", "revision": revision})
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
