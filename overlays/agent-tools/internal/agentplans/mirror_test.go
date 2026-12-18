package agentplans

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestMain(m *testing.M) { gitenv.Isolate(); os.Exit(m.Run()) }

func mirrorHome(t *testing.T, harness, id string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(hostpaths.TestConfigHomeEnv, filepath.Join(dir, "config"))
	t.Setenv(hostpaths.TestStateHomeEnv, filepath.Join(dir, "state"))
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if harness == "codex" {
		t.Setenv("CODEX_THREAD_ID", id)
	} else {
		t.Setenv("CLAUDE_CODE_SESSION_ID", id)
	}
	config := filepath.Join(dir, "config", "agent-tools", "config.json")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"agentPlans":{"claudePage":"https://claude.ai/artifact/aggregate"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_TOOLS_CONFIG", config)
}

func TestMirrorPreparation(t *testing.T) {
	mirrorHome(t, "codex", "one")
	m, err := PrepareMirror("codex:one", "plan", "Current plan", "first", []byte("first"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Backend != "space" || m.Page != "" || m.Pending != nil {
		t.Fatalf("new mirror: %+v", m)
	}
	n, err := PrepareMirror("codex:one", "plan", "Current plan", "second", []byte("second"))
	if err != nil {
		t.Fatal(err)
	}
	if m.File != n.File || m.CreateKey != n.CreateKey || m.Hash == n.Hash {
		t.Fatalf("unstable preparation: %+v -> %+v", m, n)
	}
	if _, err := PrepareMirror("codex:other", "plan", "Current plan", "other", []byte("other")); err == nil {
		t.Fatal("another session prepared")
	}
	if _, err := PrepareMirror("codex:one", "plan", "other", "other", []byte("other")); err == nil {
		t.Fatal("title rebound")
	}
	t.Setenv("CODEX_THREAD_ID", "two")
	other, err := PrepareMirror("codex:two", "plan", "Current plan", "third", []byte("third"))
	if err != nil {
		t.Fatal(err)
	}
	if other.File == m.File || other.CreateKey == m.CreateKey {
		t.Fatal("sessions share state or creation key")
	}
	t.Setenv("CODEX_THREAD_ID", "one")
	b, err := os.ReadFile(n.File)
	if err != nil || string(b) != "second" {
		t.Fatalf("first session changed: %s %v", b, err)
	}
}

func TestAggregateOwner(t *testing.T) {
	mirrorHome(t, "claude", "one")
	current, err := PrepareMirror("claude:one", "plan", "Current plan", "current", []byte("current"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareAggregate("claude:one", "all", []byte("all")); err == nil {
		t.Fatal("unowned aggregate prepared")
	}
	for range 2 {
		if status, err := ClaimAggregate("claude:one"); err != nil || status != "claimed" {
			t.Fatalf("claim: %s %v", status, err)
		}
	}
	agg, err := PrepareAggregate("claude:one", "all", []byte("all"))
	if err != nil {
		t.Fatal(err)
	}
	if agg.File == current.File || agg.Page != "https://claude.ai/artifact/aggregate" || agg.Title != "All open plan items" {
		t.Fatalf("aggregate: %+v", agg)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "two")
	if status, err := ClaimAggregate("claude:two"); err != nil || status != "busy" {
		t.Fatalf("other claim: %s %v", status, err)
	}
	if _, err := PrepareAggregate("claude:two", "other", []byte("other")); err == nil {
		t.Fatal("other owner prepared")
	}
	if err := ReleaseAggregate("claude:two"); err == nil {
		t.Fatal("other owner released")
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "one")
	in, _ := json.Marshal(map[string]any{"url": agg.Page, "file_path": agg.File, "capabilities": map[string]any{}})
	if err := BeginMirror("claude:one", "Artifact", "publish", in); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseAggregate("claude:one"); err == nil {
		t.Fatal("pending aggregate released")
	}
	if _, err := PrepareAggregate("claude:one", "replacement", []byte("replacement")); err == nil {
		t.Fatal("pending aggregate overwritten")
	}
	event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "publish", "tool_input": json.RawMessage(in), "tool_response": artifactReceipt(agg.File, "https://claude.ai/artifact/aggregate")})
	if err := RecordMirror(event); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseAggregate("claude:one"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "two")
	if status, err := ClaimAggregate("claude:two"); err != nil || status != "claimed" {
		t.Fatalf("claim after release: %s %v", status, err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "one")
	loaded, err := LoadMirror("claude:one")
	if err != nil || loaded.Pending != nil || loaded.File != current.File {
		t.Fatalf("aggregate altered current: %+v %v", loaded, err)
	}
}

// artifactReceipt is the structured result the Artifact tool returned for a
// publish in Claude Code transcripts (toolUseResult), less its version fields.
func artifactReceipt(file, url string) map[string]any {
	return map[string]any{"url": url, "path": file, "artifact_id": "900c7103-d9ee-47e7-b8f6-9b7b84dd730b", "title": "Current plan", "updated": false, "owned": true, "audience": "owner", "seq": 1}
}

func TestMirrorArtifact(t *testing.T) {
	t.Run("refused arguments", func(t *testing.T) {
		mirrorHome(t, "claude", "one")
		m, err := PrepareMirror("claude:one", "plan", "Current plan", "snapshot", []byte("snapshot"))
		if err != nil {
			t.Fatal(err)
		}
		for name, args := range map[string]map[string]any{
			"arbitrary target":    {"url": "https://claude.ai/artifact/other", "file_path": m.File},
			"arbitrary source":    {"file_path": "/tmp/unprepared.html"},
			"database capability": {"file_path": m.File, "capabilities": map[string]any{"db": true}},
			"legacy command":      {"command": "publish", "file_path": m.File},
			"other action":        {"action": "delete", "file_path": m.File},
			"free description":    {"file_path": m.File, "description": "not from the snapshot"},
			"free label":          {"file_path": m.File, "label": "draft"},
			"title override":      {"file_path": m.File, "title": "Current plan"},
			"icon sentence":       {"file_path": m.File, "icon": "two words"},
			"pin":                 {"file_path": m.File, "pin": true},
		} {
			t.Run(name, func(t *testing.T) {
				in, _ := json.Marshal(args)
				if err := BeginMirror("claude:one", "Artifact", "call", in); err == nil {
					t.Fatal("unprepared Artifact write allowed")
				}
			})
		}
		loaded, err := LoadMirror("claude:one")
		if err != nil || loaded.Pending != nil {
			t.Fatalf("refused write left pending state: %+v %v", loaded, err)
		}
	})
	for name, args := range map[string]map[string]any{
		"file alone":         {},
		"tool's own options": {"action": "publish", "capabilities": map[string]any{}, "icon": "checklist"},
	} {
		t.Run(name, func(t *testing.T) {
			mirrorHome(t, "claude", "one")
			m, err := PrepareMirror("claude:one", "plan", "Current plan", "snapshot", []byte("snapshot"))
			if err != nil {
				t.Fatal(err)
			}
			args["file_path"] = m.File
			in, _ := json.Marshal(args)
			if err := BeginMirror("claude:one", "Artifact", "call", in); err != nil {
				t.Fatal(err)
			}
			for receipt, response := range map[string]any{
				"unknown":         map[string]any{"unknown": "success"},
				"another file":    artifactReceipt("/tmp/other.html", "https://claude.ai/artifact/current"),
				"not an artifact": artifactReceipt(m.File, "https://example.com/artifact/current"),
				"tool error text": "Error: refused",
			} {
				event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "call", "tool_input": json.RawMessage(in), "tool_response": response})
				if err := RecordMirror(event); err == nil {
					t.Fatalf("%s Artifact receipt accepted", receipt)
				}
			}
			loaded, err := LoadMirror("claude:one")
			if err != nil || loaded.Pending == nil {
				t.Fatalf("unknown outcome lost pending state: %+v %v", loaded, err)
			}
			event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "call", "tool_input": json.RawMessage(in), "tool_response": artifactReceipt(m.File, "https://claude.ai/artifact/current")})
			if err := RecordMirror(event); err != nil {
				t.Fatal(err)
			}
			loaded, err = LoadMirror("claude:one")
			if err != nil || loaded.Pending != nil || loaded.Page != "https://claude.ai/artifact/current" || loaded.PublishedHash != m.Hash {
				t.Fatalf("published Artifact not bound: %+v %v", loaded, err)
			}
		})
	}
}

// TestMirrorArtifactReceipt covers the PostToolUse half of a publish. Claude
// Code does not hand PostToolUse the tool_input bytes it handed PreToolUse:
// in every transcript of 2026-12-15..18 the receipt for a matching call ID was
// refused, so the receipt is matched by the fields that pick the destination.
func TestMirrorArtifactReceipt(t *testing.T) {
	publish := func(t *testing.T) Mirror {
		t.Helper()
		mirrorHome(t, "claude", "one")
		m, err := PrepareMirror("claude:one", "plan", "Current plan", "snapshot", []byte("snapshot"))
		if err != nil {
			t.Fatal(err)
		}
		// The input as the model sent it, compact and in its own key order.
		pre := []byte(`{"file_path":"` + m.File + `","icon":"plan"}`)
		if err := BeginMirror("claude:one", "Artifact", "call", pre); err != nil {
			t.Fatal(err)
		}
		return m
	}
	record := func(post string, m Mirror) error {
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "call", "tool_input": json.RawMessage(post), "tool_response": artifactReceipt(m.File, "https://claude.ai/artifact/current")})
		return RecordMirror(event)
	}
	for name, post := range map[string]string{
		"keys reordered and spaced": `{"icon": "plan", "file_path": "%s"}`,
		"tool defaults filled in":   `{"action":"publish","file_path":"%s","icon":"plan"}`,
	} {
		t.Run(name, func(t *testing.T) {
			m := publish(t)
			if err := record(strings.Replace(post, "%s", m.File, 1), m); err != nil {
				t.Fatalf("receipt for the published call refused: %v", err)
			}
			loaded, err := LoadMirror("claude:one")
			if err != nil || loaded.Pending != nil || loaded.Page != "https://claude.ai/artifact/current" || loaded.PublishedHash != m.Hash {
				t.Fatalf("published Artifact not bound: %+v %v", loaded, err)
			}
		})
	}
	for field, post := range map[string]string{
		"file_path": `{"file_path":"/tmp/other.html","icon":"plan"}`,
		"url":       `{"file_path":"%s","url":"https://claude.ai/artifact/other"}`,
	} {
		t.Run("another "+field+" keeps the reason", func(t *testing.T) {
			m := publish(t)
			if err := record(strings.Replace(post, "%s", m.File, 1), m); err == nil {
				t.Fatalf("receipt naming another %s accepted", field)
			}
			_, err := PrepareMirror("claude:one", "plan", "Current plan", "next", []byte("next"))
			if err == nil || !strings.Contains(err.Error(), "receipt "+field) {
				t.Fatalf("pending snapshot does not say why the receipt was refused: %v", err)
			}
		})
	}
	t.Run("a tool error keeps the reason", func(t *testing.T) {
		m := publish(t)
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "call", "tool_input": map[string]any{"file_path": m.File, "icon": "plan"}, "tool_response": "Error: refused"})
		if err := RecordMirror(event); err == nil {
			t.Fatal("tool error accepted as a receipt")
		}
		_, err := PrepareMirror("claude:one", "plan", "Current plan", "next", []byte("next"))
		if err == nil || !strings.Contains(err.Error(), "receipt refused: mirror receipt is uncertain") {
			t.Fatalf("pending snapshot does not say why the receipt was refused: %v", err)
		}
	})
}

func TestMirrorRevision(t *testing.T) {
	for _, scope := range []string{"current", "aggregate"} {
		t.Run(scope, func(t *testing.T) {
			mirrorHome(t, "claude", "one")
			if scope == "aggregate" {
				if _, err := ClaimAggregate("claude:one"); err != nil {
					t.Fatal(err)
				}
			}
			prepare := func(revision, html string) Mirror {
				t.Helper()
				var m Mirror
				var err error
				if scope == "aggregate" {
					m, err = PrepareAggregate("claude:one", revision, []byte(html))
				} else {
					m, err = PrepareMirror("claude:one", "plan", "Current plan", revision, []byte(html))
				}
				if err != nil {
					t.Fatal(err)
				}
				return m
			}
			first := prepare("revision-one", "content one; refreshed at 10:00")
			args := map[string]any{"file_path": first.File, "capabilities": map[string]any{}}
			url := first.Page
			if url != "" {
				args["url"] = url
			} else {
				url = "https://claude.ai/artifact/current"
			}
			input, _ := json.Marshal(args)
			if err := BeginMirror("claude:one", "Artifact", "publish", input); err != nil {
				t.Fatal(err)
			}
			var pendingErr error
			if scope == "aggregate" {
				_, pendingErr = PrepareAggregate("claude:one", "revision-one", []byte("new timestamp"))
			} else {
				_, pendingErr = PrepareMirror("claude:one", "plan", "Current plan", "revision-one", []byte("new timestamp"))
			}
			if pendingErr == nil {
				t.Fatal("same revision bypassed pending publication")
			}
			event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "publish", "tool_input": json.RawMessage(input), "tool_response": artifactReceipt(first.File, url)})
			if err := RecordMirror(event); err != nil {
				t.Fatal(err)
			}
			repeated := prepare("revision-one", "content one; refreshed at 10:01")
			b, err := os.ReadFile(repeated.File)
			if err != nil || string(b) != "content one; refreshed at 10:00" || repeated.Hash != first.Hash || repeated.Revision != "revision-one" || repeated.PublishedHash != first.Hash || repeated.Page != url {
				t.Fatalf("same revision replaced timestamp: %q %+v %v", b, repeated, err)
			}
			changed := prepare("revision-two", "content two; refreshed at 10:02")
			b, err = os.ReadFile(changed.File)
			if err != nil || string(b) != "content two; refreshed at 10:02" || changed.Hash == first.Hash || changed.Revision != "revision-two" {
				t.Fatalf("changed revision reused snapshot: %q %+v %v", b, changed, err)
			}
			if err := os.WriteFile(changed.File, []byte("corrupt"), 0600); err != nil {
				t.Fatal(err)
			}
			repaired := prepare("revision-two", "content two; refreshed at 10:03")
			b, err = os.ReadFile(repaired.File)
			if err != nil || string(b) != "content two; refreshed at 10:03" || repaired.Hash == changed.Hash {
				t.Fatalf("corrupted snapshot reused: %q %+v %v", b, repaired, err)
			}
			if scope == "aggregate" {
				if err := ReleaseAggregate("claude:one"); err != nil {
					t.Fatal(err)
				}
				t.Setenv("CLAUDE_CODE_SESSION_ID", "two")
				if _, err := ClaimAggregate("claude:two"); err != nil {
					t.Fatal(err)
				}
				transferred, err := PrepareAggregate("claude:two", "revision-two", []byte("content two; refreshed at 10:04"))
				if err != nil || transferred.Session != "claude:two" || transferred.Hash != repaired.Hash {
					t.Fatalf("owner transition failed: %+v %v", transferred, err)
				}
				b, err = os.ReadFile(transferred.File)
				if err != nil || string(b) != "content two; refreshed at 10:03" {
					t.Fatalf("owner transition replaced bytes: %q %v", b, err)
				}
			}
		})
	}
}

func TestMirrorPlanTransition(t *testing.T) {
	mirrorHome(t, "claude", "one")
	first, err := PrepareMirror("claude:one", "plan-A", "Current plan", "A", []byte("plan A"))
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]any{"file_path": first.File, "capabilities": map[string]any{}})
	if err := BeginMirror("claude:one", "Artifact", "publish-A", input); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareMirror("claude:one", "plan-B", "Current plan", "B", []byte("plan B")); err == nil {
		t.Fatal("pending publication allowed plan transition")
	}
	event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": "one", "tool_name": "Artifact", "tool_use_id": "publish-A", "tool_input": json.RawMessage(input), "tool_response": artifactReceipt(first.File, "https://claude.ai/artifact/current")})
	if err := RecordMirror(event); err != nil {
		t.Fatal(err)
	}
	next, err := PrepareMirror("claude:one", "plan-B", "Current plan", "B", []byte("plan B"))
	if err != nil {
		t.Fatalf("same session cannot advance to next plan: %v", err)
	}
	if next.Plan != "plan-B" || next.Page != "https://claude.ai/artifact/current" || next.File != first.File || next.CreateKey != first.CreateKey || next.PublishedHash != first.Hash || next.Hash == first.Hash {
		t.Fatalf("plan transition changed destination or lost publication state: %+v", next)
	}
	if _, err := PrepareMirror("claude:one", "plan-C", "Changed title", "C", []byte("plan C")); err == nil {
		t.Fatal("plan transition changed fixed title")
	}
}
