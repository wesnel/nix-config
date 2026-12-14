package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/taskworktree"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

func TestReport(t *testing.T) {
	t.Parallel()
	t.Run("prints the next steps to stderr once made", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := report(taskworktree.Result{Branch: "topic", Worktree: "/w/repo/topic"}, nil, &stdout, &stderr)
		if code != 0 {
			t.Errorf("exit %d, want 0", code)
		}
		// Scripts parse stdout, so it holds the JSON alone.
		var got map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Errorf("stdout %q is not JSON alone: %v", stdout.String(), err)
		}
		if !strings.Contains(stderr.String(), "Next, in Claude Code") {
			t.Errorf("stderr %q holds no next steps", stderr.String())
		}
	})

	t.Run("prints no next steps when it made nothing", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := report(taskworktree.Result{}, errors.New("boom"), &stdout, &stderr)
		if code == 0 {
			t.Error("exit 0 on an error")
		}
		if strings.Contains(stdout.String()+stderr.String(), "Next, in Claude Code") {
			t.Errorf("next steps printed after an error: stdout %q, stderr %q", stdout.String(), stderr.String())
		}
	})
}
