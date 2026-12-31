package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrashScratch(t *testing.T) {
	t.Parallel()
	ctx, root := fakeHome(t)
	scratch := filepath.Join(root, "scratch")
	ctx = withVars(ctx, "TMPDIR="+scratch)
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{scratch, outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "config.json")
	if err := os.WriteFile(config, []byte(`{"plans":{"dir":"`+filepath.Join(root, "plans")+`","host":"box"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx = withVars(ctx, "AGENT_TOOLS_CONFIG="+config)
	for _, test := range []struct {
		name, dir string
		deny      bool
	}{
		{"reviewer outside scratch", outside, true},
		{"reviewer in scratch", scratch, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "agent_id": "reviewer", "cwd": test.dir, "tool_input": map[string]string{"command": "trash-scratch new"}})
			var out bytes.Buffer
			mainIn(ctx, []string{"--reviewer"}, bytes.NewReader(data), &out, io.Discard)
			if denied := strings.Contains(out.String(), `"permissionDecision":"deny"`); denied != test.deny {
				t.Errorf("denied %v, want %v: %s", denied, test.deny, out.String())
			}
		})
	}
}

// TestTrashScratchLinks covers a path that names one file and leads to
// another: trash-scratch moves the one it leads to.
func TestTrashScratchLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "app", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join("app", ".env"), "notes"} {
		if err := os.WriteFile(filepath.Join(dir, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"secret": filepath.Join("app", ".env"), "sub": filepath.Join("app", "sub"), "plain": "notes",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".env", filepath.Join(dir, "app", "config")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, path string
		deny       bool
	}{
		{"link to a .env file", "secret", true},
		{"link beside where a linked directory leads", "sub/../config", true},
		{"link to an ordinary file", "plain", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			reason := judge(guardCtx(t), dir, "trash-scratch "+test.path)
			if denied := strings.Contains(reason, "credential"); denied != test.deny || !test.deny && reason != "" {
				t.Errorf("denied %v, want %v: %q", denied, test.deny, reason)
			}
		})
	}
}

func TestTrashAdvice(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		claude, onPath bool
		want, not      string
	}{
		// Claude Code's sandbox keeps plain trash from the Trash, so its
		// shell is sent to the tool wherever trash is.
		{"Claude Code's shell", true, true, "`trash_scratch` tool", "trash PATH"},
		{"Claude Code's shell without ordinary trash", true, false, "`trash_scratch` tool", "trash PATH"},
		{"ordinary trash", false, true, "trash PATH", "trash_scratch"},
		{"no recoverable route", false, false, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := guardCtx(t)
			if test.claude {
				ctx = context.WithValue(ctx, claudeSandboxKey{}, true)
			}
			if test.onPath {
				ctx = withTrash(t, ctx)
			}
			reason := judge(ctx, t.TempDir(), "rm new")
			if test.want == "" {
				if reason != "" {
					t.Errorf("unexpected refusal: %s", reason)
				}
			} else if !strings.Contains(reason, test.want) || strings.Contains(reason, test.not) || !saysInstead(reason) {
				t.Errorf("refusal does not name recovery %q alone: %s", test.want, reason)
			}
		})
	}
	// The hook itself marks Claude Code's shell, and no other: Codex's
	// carries a turn.
	for _, c := range []struct{ name, turn, want string }{
		{"Claude Code's hook", "", "`trash_scratch` tool"},
		{"Codex's hook", `"turn_id":"t",`, "trash PATH"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := withTrash(t, guardCtx(t))
			event := `{"tool_name":"Bash",` + c.turn + `"cwd":"` + t.TempDir() + `","tool_input":{"command":"rm new"}}`
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, strings.NewReader(event), &out, io.Discard)
			if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), c.want) {
				t.Errorf("want a denial naming %q: %s", c.want, out.String())
			}
		})
	}
}
