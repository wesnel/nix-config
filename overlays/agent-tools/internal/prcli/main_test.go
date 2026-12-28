package prcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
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
	for _, flag := range []string{"--top-level", "--replace"} {
		t.Run("retired draft flag/"+flag, func(t *testing.T) {
			t.Parallel()
			ctx, _, _ := posting(t)
			var stdout, stderr bytes.Buffer
			code := Run(ctx, "draft-comment", []string{"1", "--thread", "T1", flag, "--body-file", "-"}, strings.NewReader("Reply"), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), "flag provided but not defined") {
				t.Fatalf("retired flag accepted: exit %d: %s", code, stderr.String())
			}
		})
	}
	t.Run("draft-comment dispatch", func(t *testing.T) {
		t.Parallel()
		ctx, _, _ := posting(t)
		requests := make(chan string, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests <- r.URL.Path
			http.Error(w, "test GitHub refuses", http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)
		ctx = gh.WithAPI(env.With(ctx, env.From(ctx).Set("GH_TOKEN=test-token")), server.URL)
		var stdout, stderr bytes.Buffer
		code := Run(ctx, "draft-comment", []string{"1", "--thread", "T1", "--body-file", "-"}, strings.NewReader("Reply body"), &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		select {
		case path := <-requests:
			if path != "/graphql" {
				t.Errorf("unexpected path %s", path)
			}
		default:
			t.Fatalf("draft did not reach GitHub: %s", stderr.String())
		}
	})
	for _, args := range [][]string{
		{"1", "--body-file", "-"},
		{"1", "--finding", "F1", "--thread", "T1", "--body-file", "-"},
	} {
		t.Run("draft target/"+strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			ctx, _, calls := posting(t)
			var stdout, stderr bytes.Buffer
			code := Run(ctx, "draft-comment", args, strings.NewReader("Review body"), &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), "target") {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			if _, err := os.Stat(calls); err == nil {
				t.Fatal("invalid target reached GitHub")
			}
		})
	}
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
		ctx := git.Fake(t.Context(), checkout(t, dir))
		ctx = env.With(ctx, env.Process().Set("GIT_DIR=/decoy/.git").Without("GIT_WORK_TREE").In(dir))
		var stdout, stderr bytes.Buffer
		if code := Run(ctx, "end", nil, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "GIT_DIR") {
			t.Errorf("exit %d\n%s", code, stderr.String())
		}
	})

	// logs takes --job before another flag, as the logs command a check
	// gives is written, and gets as far as GitHub, which refuses.
	t.Run("logs with --job before --lines", func(t *testing.T) {
		t.Parallel()
		ctx, _, calls := posting(t)
		var stdout, stderr bytes.Buffer
		code := Run(ctx, "logs", []string{"--job", "11", "--lines", "10", "1", "Size"}, strings.NewReader(""), &stdout, &stderr)
		if _, err := os.Stat(calls); code != 1 || err != nil || strings.Contains(stderr.String(), "invalid value") {
			t.Errorf("exit %d, GitHub asked: %v\n%s", code, err == nil, stderr.String())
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
				t.Errorf("merge asked GitHub")
			}
		})
	}
}

// A session review-watch starts reads text a stranger wrote, with no one
// watching: with DraftOnlyEnv set, the one write it has is a pending
// comment.
func TestDraftOnly(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, command string, args ...string) (int, string, bool) {
		ctx, _, calls := posting(t)
		ctx = env.With(ctx, env.From(ctx).Set(DraftOnlyEnv+"=1"))
		var out, errs bytes.Buffer
		code := Run(ctx, command, args, strings.NewReader("Review body"), &out, &errs)
		_, err := os.Stat(calls)
		return code, errs.String(), err == nil
	}
	for command, args := range map[string][]string{
		"open": {"--title", "T", "--body-file", "-"}, "push": nil, "link": {"1", "2"}, "merge": {"1"}, "ready": {"1"},
		"reply": {"T", "--body-file", "-"}, "resolve": {"T"}, "request": {"1"}, "end": {"1"},
		"sign-check": nil, "a-command-added-later": nil,
	} {
		t.Run("refuses "+command, func(t *testing.T) {
			t.Parallel()
			if code, stderr, asked := run(t, command, args...); code != 2 || !strings.Contains(stderr, DraftOnlyEnv) || asked {
				t.Errorf("exit %d, asked GitHub %v: %s", code, asked, stderr)
			}
		})
	}
	// Each gets as far as GitHub, which refuses it.
	for command, args := range map[string][]string{
		"list": {"--repo", "o/r"}, "threads": {"1"}, "ci": {"1"}, "logs": {"1", "Size"},
		"draft-comment": {"1", "--thread", "T", "--body-file", "-"},
	} {
		t.Run("allows "+command, func(t *testing.T) {
			t.Parallel()
			if code, stderr, asked := run(t, command, args...); !asked || strings.Contains(stderr, DraftOnlyEnv) {
				t.Errorf("exit %d, asked GitHub %v: %s", code, asked, stderr)
			}
		})
	}
}

// posting makes a checkout of a GitHub repository, and a GitHub and a gh
// that write what they were asked to a file and fail. It returns a
// context to run in, in the checkout in a review loop with that GitHub and
// that gh on its PATH, the checkout, and the file. The context holds a
// login, since gh.Token asks gh for one only once in a process, and so
// would reach the gh of one test alone.
func posting(t *testing.T) (context.Context, string, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	if err := exefile.Write(filepath.Join(bin, "gh"), "#!/bin/sh\necho \"$*\" >> \"$FAKE_GH_CALLS\"\nexit 1\n"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := os.WriteFile(calls, []byte(r.Method+" "+r.URL.Path+"\n"), 0o600); err != nil {
			t.Error(err)
		}
		http.Error(w, "test GitHub refuses", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	e := env.Process()
	e = e.Set("FAKE_GH_CALLS="+calls, "PATH="+bin+string(os.PathListSeparator)+e.Get("PATH"), "PR_LOOP_SESSION=1", "GH_TOKEN=test-token").In(dir)
	return gh.WithAPI(env.With(git.Fake(t.Context(), checkout(t, dir)), e), server.URL), dir, calls
}

// checkout answers git as git 2.56.0 answered in a new checkout at dir
// whose origin is github.com/o/r, taking a GIT_DIR in the command's
// environment as its git directory, as git does.
func checkout(t *testing.T, dir string) git.Answer {
	return func(_ string, environ []string, _ []byte, args []string) ([]byte, string, int) {
		gitDir := dir + "/.git"
		if i := slices.IndexFunc(environ, func(v string) bool { return strings.HasPrefix(v, "GIT_DIR=") }); i >= 0 {
			gitDir = strings.TrimPrefix(environ[i], "GIT_DIR=")
		}
		switch strings.Join(args, " ") {
		case "rev-parse --show-toplevel":
			return []byte(dir + "\n"), "", 0
		case "rev-parse --absolute-git-dir":
			return []byte(gitDir + "\n"), "", 0
		case "-C " + dir + " rev-parse --absolute-git-dir":
			return []byte(dir + "/.git\n"), "", 0
		case "config --list --show-scope -z":
			return []byte("local\x00core.repositoryformatversion\n0\x00local\x00core.filemode\ntrue\x00" +
				"local\x00core.bare\nfalse\x00local\x00core.logallrefupdates\ntrue\x00local\x00core.ignorecase\ntrue\x00" +
				"local\x00core.precomposeunicode\ntrue\x00local\x00remote.origin.url\nhttps://github.com/o/r.git\x00" +
				"local\x00remote.origin.fetch\n+refs/heads/*:refs/remotes/origin/*\x00" +
				"command\x00core.hookspath\n/dev/null\x00command\x00core.fsmonitor\nfalse\x00"), "", 0
		case "remote -v":
			return []byte("origin\thttps://github.com/o/r.git (fetch)\norigin\thttps://github.com/o/r.git (push)\n"), "", 0
		}
		t.Errorf("unexpected git %q", args)
		return nil, "", 128
	}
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
	// GitHub refuses, so the reply gets that far and no further.
	t.Run("a reply of placeholders is posted", func(t *testing.T) {
		t.Parallel()
		ctx, dir, calls := posting(t)
		file := filepath.Join(dir, "reply.md")
		os.WriteFile(file, []byte("Set NGROK_AUTHTOKEN=$NGROK_AUTHTOKEN and send `Authorization: Bearer <token>`.\n"), 0o644)
		if code, stderr := pr(ctx, "reply", "T", "--body-file", file); code != 1 || strings.Contains(stderr, "refused") || !ghCalled(calls) {
			t.Errorf("exit %d, %s", code, stderr)
		}
	})
	token := "ghp_" + strings.Repeat("a", 36)
	for name, args := range map[string]func(file string) []string{
		"a reply":         func(file string) []string { return []string{"reply", "T", "--body-file", file} },
		"a reply file":    func(file string) []string { return []string{"reply", "--from", file, "--round", "1"} },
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
				t.Error("GitHub was asked")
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
		if code, stderr := pr(ctx, "reply", "--from", file, "--round", "2"); code != 1 || strings.Contains(stderr, "refused") || strings.Contains(stderr, "--round") || !ghCalled(calls) {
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
