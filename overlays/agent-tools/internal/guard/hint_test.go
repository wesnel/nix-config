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
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/plans"
)

// hinting is a repository with a linked worktree, and a plan, that
// TestBranchHint's cases edit in.
type hinting struct {
	root, main, linked string
	// feature is the linked worktree, on feature.
	feature *worktree
	ctx     context.Context
	t       *testing.T
}

// newHinting makes a repository, main, with a linked worktree on feature,
// under root, and the plan, which names the sessions s1 and s2.
func newHinting(t *testing.T) *hinting {
	t.Helper()
	root := madeReal(t, t.TempDir())
	r := newRepo(t, filepath.Join(root, "main"), "main")
	feature := r.add(filepath.Join(root, "linked"), "feature")
	c := plans.Config{Dir: filepath.Join(root, "agents"), Host: "box"}
	config := filepath.Join(root, "config.json")
	data, _ := json.Marshal(map[string]any{"plans": c})
	os.WriteFile(config, data, 0o644)
	ctx := withRepos(t, withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config), []*repo{r})
	if _, err := c.New(ctx, plans.NewOptions{Title: "Add the loop", Slug: "loop", Sessions: []string{"claude:s1", "claude:s2"}},
		time.Now()); err != nil {
		t.Fatal(err)
	}
	return &hinting{root: root, main: r.main().top, linked: feature.top, feature: feature, ctx: ctx, t: t}
}

// edit runs the baseline hook on a file edit and returns the context it
// adds and its decision.
func (h *hinting) edit(session, tool, path string) (context, decision string) {
	h.t.Helper()
	event, _ := json.Marshal(map[string]any{"session_id": session, "tool_name": tool, "cwd": h.main,
		"tool_input": map[string]string{"file_path": path, "old_string": "a", "new_string": "b", "content": "c"}})
	var out bytes.Buffer
	mainIn(h.ctx, []string{"--baseline"}, bytes.NewReader(event), &out, io.Discard)
	if out.Len() == 0 {
		return "", ""
	}
	var got struct {
		Specific struct {
			Event    string `json:"hookEventName"`
			Decision string `json:"permissionDecision"`
			Context  string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Specific.Event != "PreToolUse" {
		h.t.Fatalf("output %s: %v", out.String(), err)
	}
	return got.Specific.Context, got.Specific.Decision
}

// TestBranchHint covers the context the baseline hook adds when a file
// edit lands in another worktree or branch than the session's last one,
// which the session's plan logs as branch-changed. Each case starts from a
// fresh repository and plan, and makes the edits that come before the one
// it checks.
func TestBranchHint(t *testing.T) {
	t.Parallel()

	t.Run("first edit", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		if c, _ := h.edit("s1", "Edit", filepath.Join(h.main, "a.go")); c != "" {
			t.Errorf("first edit: %q", c)
		}
	})

	t.Run("same branch", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.main, "a.go"))
		if c, _ := h.edit("s1", "Write", filepath.Join(h.main, "sub", "new.go")); c != "" {
			t.Errorf("same branch: %q", c)
		}
	})

	t.Run("another worktree", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.main, "a.go"))
		h.edit("s1", "Write", filepath.Join(h.main, "sub", "new.go"))
		c, d := h.edit("s1", "MultiEdit", filepath.Join(h.linked, "b.go"))
		if d != "" || !strings.Contains(c, "feature in "+h.linked) || !strings.Contains(c, "main in "+h.main) {
			t.Errorf("another worktree: %q %q", c, d)
		}
	})

	t.Run("another session's first edit", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "MultiEdit", filepath.Join(h.linked, "b.go"))
		if c, _ := h.edit("s2", "Edit", filepath.Join(h.main, "a.go")); c != "" {
			t.Errorf("another session's first edit: %q", c)
		}
	})

	t.Run("another branch in the same worktree", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.main, "a.go"))
		h.edit("s1", "MultiEdit", filepath.Join(h.linked, "b.go"))
		h.feature.rename("other")
		if c, _ := h.edit("s1", "Edit", filepath.Join(h.linked, "b.go")); !strings.Contains(c, "other in "+h.linked) {
			t.Errorf("another branch in the same worktree: %q", c)
		}
	})

	// A rebase stopped on a conflict is on the branch it rebases, by
	// either backend.
	for _, backend := range []string{"merge", "apply"} {
		t.Run("a rebase in progress, "+backend, func(t *testing.T) {
			t.Parallel()
			h := newHinting(t)
			h.edit("s1", "Edit", filepath.Join(h.linked, "b.go"))
			h.feature.rebase(backend)
			if c, _ := h.edit("s1", "Edit", filepath.Join(h.linked, "b.go")); c != "" {
				t.Errorf("a rebase in progress: %q", c)
			}
		})
	}

	t.Run("a detached HEAD", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.linked, "b.go"))
		h.feature.detach()
		if c, _ := h.edit("s1", "Edit", filepath.Join(h.linked, "b.go")); !strings.Contains(c, "detached HEAD at "+commitID[:7]) {
			t.Errorf("a detached HEAD: %q", c)
		}
	})

	// A branch git does not give, as when it stalls, is not noted.
	t.Run("no branch from git", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.main, "a.go"))
		h.ctx = withRepos(t, h.ctx, []*repo{h.feature.repo},
			gittest.Reply{Args: []string{"branch", "--show-current"}, Stderr: "fatal: unable to read HEAD\n", Code: 128})
		if c, _ := h.edit("s1", "Edit", filepath.Join(h.linked, "b.go")); c != "" {
			t.Errorf("no branch from git: %q", c)
		}
	})

	t.Run("no session", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("", "Edit", filepath.Join(h.linked, "b.go"))
		if c, _ := h.edit("", "Edit", filepath.Join(h.main, "a.go")); c != "" {
			t.Errorf("no session: %q", c)
		}
	})

	t.Run("outside any repository", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.main, "a.go"))
		if c, _ := h.edit("s1", "Edit", filepath.Join(h.root, "outside.txt")); c != "" {
			t.Errorf("outside any repository: %q", c)
		}
	})

	t.Run("a denial", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.linked, "b.go"))
		if _, d := h.edit("s1", "Edit", filepath.Join(h.main, ".git", "config")); d != "deny" {
			t.Errorf("a denial: %q", d)
		}
	})

	t.Run("a session without a plan", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s9", "Edit", filepath.Join(h.main, "a.go"))
		if c, _ := h.edit("s9", "Edit", filepath.Join(h.linked, "b.go")); c != "" {
			t.Errorf("a session without a plan: %q", c)
		}
	})

	// The plan's log holds each change of branch, and only those.
	t.Run("the plan's log", func(t *testing.T) {
		t.Parallel()
		h := newHinting(t)
		h.edit("s1", "Edit", filepath.Join(h.main, "a.go"))
		h.edit("s1", "Edit", filepath.Join(h.main, "b.go"))
		h.edit("s1", "Edit", filepath.Join(h.linked, "b.go"))
		h.feature.detach()
		h.edit("s1", "Edit", filepath.Join(h.linked, "b.go"))
		h.edit("s2", "Edit", filepath.Join(h.linked, "b.go"))
		c, err := plans.Load(env.New("", "HOME="+h.root, "AGENT_TOOLS_CONFIG="+filepath.Join(h.root, "config.json")))
		if err != nil {
			t.Fatal(err)
		}
		p, _, _ := c.Locate(h.ctx, "s1", "")
		events, _ := p.Events()
		var got []string
		for _, e := range events {
			got = append(got, e.Kind+" "+e.Session+" "+e.Branch+" "+e.Worktree)
		}
		want := []string{"branch-changed s1 main " + h.main, "branch-changed s1 feature " + h.linked,
			"branch-changed s1  " + h.linked, "branch-changed s2  " + h.linked}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}
