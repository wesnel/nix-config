package prcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/gitenv/gitenvtest"
	"github.com/wesnel/agent-tools/internal/loop"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestReadyDispatch(t *testing.T) {
	for _, cause := range []error{errors.New("GitHub unavailable"), refusal.New("head changed")} {
		t.Run(cause.Error(), func(t *testing.T) {
			// Not parallel: it replaces runReady for the package.
			ctx, _, _ := posting(t)
			old := runReady
			t.Cleanup(func() { runReady = old })
			called := false
			runReady = func(_ context.Context, target string) (any, error) {
				called = true
				if target != "3" {
					t.Errorf("ready target %q, want 3", target)
				}
				return loop.ReadyResult{PR: 3, Ready: []int{1}}, cause
			}
			var stdout, stderr bytes.Buffer
			code := Run(ctx, "ready", []string{"3"}, strings.NewReader(""), &stdout, &stderr)
			var got loop.ReadyResult
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.PR != 3 || len(got.Ready) != 1 || got.Ready[0] != 1 {
				t.Fatalf("partial progress missing: stdout %q, error %v", stdout.String(), err)
			}
			var refused refusal.Refusal
			wantCode := 1
			if errors.As(cause, &refused) {
				wantCode = 2
			}
			if !called || code != wantCode || !strings.Contains(stderr.String(), cause.Error()) {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
		})
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"merge-preview", "ready"} {
		t.Run(command+" rejects extra targets", func(t *testing.T) {
			t.Parallel()
			ctx, _, _ := posting(t)
			var stdout, stderr bytes.Buffer
			if code := Run(ctx, command, []string{"3", "4"}, strings.NewReader(""), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), command+" takes at most one PR") {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
		})
	}
	// A command run from a worktree that GIT_DIR, set by a git hook or
	// `rebase --exec` elsewhere, does not name is refused before it reads or
	// writes either repository.
	t.Run("GIT_DIR names another repository", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cmd := exec.Command("git", "init", "-q", "-b", "main")
		cmd.Dir, cmd.Env = dir, gitenv.Without(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		_, decoy := gitenvtest.DecoyEnv(t)
		ctx := env.With(t.Context(), env.Process().Set(decoy...).Without("GIT_WORK_TREE").In(dir))
		var stdout, stderr bytes.Buffer
		if code := Run(ctx, "end", nil, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "GIT_DIR") {
			t.Errorf("exit %d\n%s", code, stderr.String())
		}
	})

	// merge reads --method wherever it is given, and refuses before asking
	// anything of GitHub or the terminal.
	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"a method after the PR": {[]string{"3", "--method", "fast-forward"}, 2, `"fast-forward" is not a merge method`},
		"two PRs":               {[]string{"3", "4"}, 1, "merge takes at most one PR"},
	} {
		t.Run("merge/"+name, func(t *testing.T) {
			t.Parallel()
			ctx, _, calls := posting(t)
			var stdout, stderr bytes.Buffer
			if code := Run(ctx, "merge", c.args, strings.NewReader(""), &stdout, &stderr); code != c.code || !strings.Contains(stderr.String(), c.want) {
				t.Errorf("exit %d\n%s", code, stderr.String())
			}
			if _, err := os.Stat(calls); err == nil {
				t.Errorf("merge ran gh")
			}
		})
	}
}

// posting makes a checkout of a GitHub repository, and a gh that records
// each call in a file and fails. It returns a context to run in, in the
// checkout in a bots-mode loop with that gh on its PATH, the checkout, and
// the file.
func posting(t *testing.T) (context.Context, string, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, gitenv.Without(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$*\" >> \"$FAKE_GH_CALLS\"\nexit 1\n"), 0o755)
	e := env.Process()
	e = e.Set("FAKE_GH_CALLS="+calls, "PATH="+bin+string(os.PathListSeparator)+e.Get("PATH"), "PR_LOOP_MODE=bots").In(dir)
	return env.With(t.Context(), e), dir, calls
}

// agent-pr may run outside the sandbox with the operator's login, so text
// it posts holds no secret's shape.
func TestOutgoingText(t *testing.T) {
	t.Parallel()
	ghCalled := func(calls string) bool {
		_, err := os.Stat(calls)
		return err == nil
	}
	pr := func(ctx context.Context, args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := Run(ctx, args[0], args[1:], strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}
	// The fake gh fails, so the reply gets as far as GitHub and no further.
	t.Run("a reply of placeholders is posted", func(t *testing.T) {
		t.Parallel()
		ctx, dir, _ := posting(t)
		file := filepath.Join(dir, "reply.md")
		os.WriteFile(file, []byte("Set NGROK_AUTHTOKEN=$NGROK_AUTHTOKEN and send `Authorization: Bearer <token>`.\n"), 0o644)
		if code, stderr := pr(ctx, "reply", "T", "--body-file", file); code != 1 || strings.Contains(stderr, "refused") {
			t.Errorf("exit %d, %s", code, stderr)
		}
	})
	token := "ghp_" + strings.Repeat("a", 36)
	for name, args := range map[string]func(file string) []string{
		"a reply":         func(file string) []string { return []string{"reply", "T", "--body-file", file} },
		"a reply file":    func(file string) []string { return []string{"reply", "--from", file, "--round", "1"} },
		"a draft":         func(file string) []string { return []string{"draft", "T", "--outcome", "fix", "--body-file", file} },
		"an open's body":  func(file string) []string { return []string{"open", "--title", "T", "--body-file", file} },
		"an open's title": func(string) []string { return []string{"open", "--title", "Drop " + token, "--body-file", "body.md"} },
	} {
		t.Run("refused/a token in "+name, func(t *testing.T) {
			t.Parallel()
			ctx, dir, calls := posting(t)
			file := filepath.Join(dir, "token.md")
			os.WriteFile(file, []byte("=== thread T fix\nThe token "+token+" is gone.\n"), 0o644)
			code, stderr := pr(ctx, args(file)...)
			if code != 2 || !strings.Contains(stderr, "GitHub token") || strings.Contains(stderr, token) {
				t.Errorf("exit %d, %s", code, stderr)
			}
			if ghCalled(calls) {
				t.Error("gh was called")
			}
		})
	}

	// The round goes into each finding the file settles, so a reply file
	// without one posts nothing; with one it gets as far as GitHub.
	t.Run("a reply file's round", func(t *testing.T) {
		ctx, dir, calls := posting(t)
		file := filepath.Join(dir, "replies.md")
		os.WriteFile(file, []byte("=== thread T fix resolve\nFixed in \"Check the input\".\n"), 0o644)
		if code, stderr := pr(ctx, "reply", "--from", file); code != 2 || !strings.Contains(stderr, "--round N") || ghCalled(calls) {
			t.Errorf("without --round: exit %d, %s", code, stderr)
		}
		if code, stderr := pr(ctx, "reply", "--from", file, "--round", "2"); code != 1 || strings.Contains(stderr, "refused") || strings.Contains(stderr, "--round") {
			t.Errorf("with --round: exit %d, %s", code, stderr)
		}
	})

	t.Run("refused/a lease without its SHA", func(t *testing.T) {
		t.Parallel()
		ctx, _, calls := posting(t)
		if code, stderr := pr(ctx, "push", "--lease", "x", "x"); code != 1 || !strings.Contains(stderr, "BRANCH=SHA") || ghCalled(calls) {
			t.Errorf("exit %d, %s", code, stderr)
		}
	})
}
