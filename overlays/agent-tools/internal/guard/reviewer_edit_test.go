package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReviewerEdits holds a headless reviewer's file-tool edits to the
// checkout agent-review made for it and names in ReviewCheckoutVar: inside
// it, through any spelling, the reviewer may write a mutant; through a
// link, into its git directory, or anywhere else, it may not.
func TestReviewerEdits(t *testing.T) {
	t.Parallel()
	ctx, home := fakeHome(t)
	work := filepath.Join(home, ".cache", "pr-review", "ranges", "work")
	tree := filepath.Join(work, "abc-1", "tree")
	other := filepath.Join(work, "def-2", "tree")
	main := filepath.Join(home, "src", "repo")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{filepath.Join(tree, "sub"), other, main, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(tree, ".git"), "gitdir: "+filepath.Join(home, "clone.git", "worktrees", "tree")+"\n")
	for _, f := range []string{filepath.Join(tree, "f.go"), filepath.Join(tree, "n.ipynb"), filepath.Join(other, "f.go"),
		filepath.Join(main, "f.go"), filepath.Join(outside, "h.go"), filepath.Join(home, ".bashrc")} {
		write(f, "package f\n")
	}
	if err := os.Symlink(filepath.Join(other, "f.go"), filepath.Join(tree, "link.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "ldir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(outside, "h.go"), filepath.Join(tree, "hard.go")); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config.json")
	write(config, `{"plans":{"dir":"`+filepath.Join(home, "plans")+`","host":"box"}}`)
	ctx = withVars(ctx, "AGENT_TOOLS_CONFIG="+config, "TMPDIR="+filepath.Join(home, "tmp"))
	edit := func(path string) map[string]any {
		return map[string]any{"file_path": path, "old_string": "package f", "new_string": "package g"}
	}
	for _, c := range []struct {
		name     string
		deny     bool
		tool     string
		input    map[string]any
		checkout string
		agent    string
	}{
		{"absolute path inside", false, "Edit", edit(filepath.Join(tree, "f.go")), tree, ""},
		{"relative path inside", false, "Edit", edit("f.go"), tree, ""},
		{"relative path inside a sub-agent's call", false, "Edit", edit("f.go"), tree, "a1"},
		{"new file inside", false, "Write", map[string]any{"file_path": filepath.Join(tree, "sub", "new_test.go"), "content": "package f\n"}, tree, ""},
		{"multi edit inside", false, "MultiEdit", map[string]any{"file_path": filepath.Join(tree, "f.go"),
			"edits": []map[string]string{{"old_string": "f", "new_string": "g"}}}, tree, ""},
		{"notebook inside", false, "NotebookEdit", map[string]any{"notebook_path": filepath.Join(tree, "n.ipynb"), "new_source": "x"}, tree, ""},
		{"dot-dot escape", true, "Write", map[string]any{"file_path": filepath.Join(tree, "..", "escape.go"), "content": "x"}, tree, ""},
		{"symlinked file", true, "Edit", edit(filepath.Join(tree, "link.go")), tree, ""},
		{"new file under a symlinked dir", true, "Write", map[string]any{"file_path": filepath.Join(tree, "ldir", "new.go"), "content": "x"}, tree, ""},
		{"hard link", true, "Edit", edit(filepath.Join(tree, "hard.go")), tree, ""},
		{"git file", true, "Write", map[string]any{"file_path": filepath.Join(tree, ".git"), "content": "gitdir: /elsewhere\n"}, tree, ""},
		{"nested git dir", true, "Write", map[string]any{"file_path": filepath.Join(tree, "sub", ".git", "hooks", "pre-commit"), "content": "x"}, tree, ""},
		{"main checkout", true, "Edit", edit(filepath.Join(main, "f.go")), tree, ""},
		{"home", true, "Edit", edit(filepath.Join(home, ".bashrc")), tree, ""},
		{"another review's checkout", true, "Edit", edit(filepath.Join(other, "f.go")), tree, ""},
		{"multi edit outside", true, "MultiEdit", map[string]any{"file_path": filepath.Join(main, "f.go"),
			"edits": []map[string]string{{"old_string": "f", "new_string": "g"}}}, tree, ""},
		{"notebook outside", true, "NotebookEdit", map[string]any{"notebook_path": filepath.Join(main, "n.ipynb"), "new_source": "x"}, tree, ""},
		{"no checkout named", true, "Edit", edit(filepath.Join(tree, "f.go")), "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := ctx
			if c.checkout != "" {
				ctx = withVars(ctx, ReviewCheckoutVar+"="+c.checkout)
			}
			data, _ := json.Marshal(map[string]any{"tool_name": c.tool, "cwd": tree, "agent_id": c.agent, "tool_input": c.input})
			var out bytes.Buffer
			mainIn(ctx, []string{"--reviewer"}, bytes.NewReader(data), &out, io.Discard)
			denied := strings.Contains(out.String(), `"permissionDecision":"deny"`)
			if denied != c.deny {
				t.Fatalf("denied %v, want %v: %s", denied, c.deny, out.String())
			}
			// The checkout's .git file is refused to every session first,
			// for a reason of its own.
			if denied && c.checkout != "" && c.name != "git file" && !strings.Contains(out.String(), c.checkout) {
				t.Errorf("the refusal does not name the checkout %s: %s", c.checkout, out.String())
			}
			if c.checkout == "" && !strings.Contains(out.String(), "A reviewer only reads.") {
				t.Errorf("without a checkout, the refusal is not a reader's: %s", out.String())
			}
		})
	}
}
