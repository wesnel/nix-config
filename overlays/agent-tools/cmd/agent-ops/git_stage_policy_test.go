package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitstage"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestGitStageDenials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"valid", `{"/w/task/private":"deny","/w/task/**/*.secret":"deny","~/.ssh/id_*":"deny"}`, true},
		{"empty", `{}`, false},
		{"malformed", `{`, false},
		{"grant", `{"/w/task/private":"read"}`, false},
		{"relative", `{"relative":"deny"}`, false},
		{"special", `{":minimal":"deny"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "policy.json")
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			denials, err := gitStageDenials(path)
			if (err == nil) != tc.valid {
				t.Fatalf("policy valid=%v, want %v: %v", err == nil, tc.valid, err)
			}
			if tc.valid {
				want := []string{"/w/task/**/*.secret", "/w/task/private", "~/.ssh/id_*"}
				if !slices.Equal(denials, want) {
					t.Fatalf("denials %q, want %q", denials, want)
				}
				layout := gitstage.Layout{Worktree: "/w/task", GitDir: "/r/worktrees/task", CommonDir: "/r"}
				e := env.New("/", "HOME=/home/u")
				args, err := gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", e, denials...)
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{"/w/task/**/*.secret", "/w/task/private", "/home/u/.ssh/id_*"} {
					if !strings.Contains(strings.Join(args, " "), `"`+path+`"="deny"`) {
						t.Errorf("profile lost denial %s", path)
					}
				}
				if _, err := gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", e, "/w/task"); err == nil {
					t.Error("profile accepted conflicting read and deny")
				}
				if _, err := gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", env.New("/"), denials...); err == nil {
					t.Error("profile named a home-relative denial without a HOME")
				}
				// A relative HOME fails on HOME itself, not only because
				// the joined path is relative too.
				if _, err := gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", env.New("/", "HOME=u"), denials...); err == nil || !strings.Contains(err.Error(), "absolute HOME") {
					t.Errorf("profile took a relative HOME: %v", err)
				}
			}
		})
	}
	for _, path := range []string{"", "relative", filepath.Join(t.TempDir(), "absent")} {
		if _, err := gitStageDenials(path); err == nil {
			t.Errorf("accepted unavailable policy %q", path)
		}
	}
}

// This opt-in test exercises the installed native sandbox with synthetic
// files. Run with CODEX_NATIVE_STAGE_TEST naming the Codex executable.
func TestGitStageNativeDenials(t *testing.T) {
	launcher := os.Getenv("CODEX_NATIVE_STAGE_TEST")
	if launcher == "" {
		t.Skip("set CODEX_NATIVE_STAGE_TEST to an absolute Codex executable and run outside the session sandbox")
	}
	t.Parallel()
	codex, err := filepath.EvalSymlinks(launcher)
	if err != nil || !filepath.IsAbs(codex) {
		t.Fatalf("native launcher: %s: %v", launcher, err)
	}
	root := realTempDir(t)
	worktree, private := filepath.Join(root, "task"), filepath.Join(root, "private")
	for _, path := range []string{worktree, private, filepath.Join(worktree, "nested"), filepath.Join(root, "home")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ordinary, blocked := filepath.Join(worktree, "ordinary.txt"), filepath.Join(worktree, "blocked.txt")
	nested := filepath.Join(worktree, "nested", "token.secret")
	for _, path := range []string{ordinary, blocked, nested} {
		if err := os.WriteFile(path, []byte("synthetic fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	layout := gitstage.Layout{Worktree: worktree, GitDir: filepath.Join(root, "meta", "task"), CommonDir: filepath.Join(root, "meta")}
	denials := []string{blocked, filepath.Join(worktree, "**", "*.secret")}
	read := func(path string, policy []string) (string, error) {
		t.Helper()
		args, err := gitStageSandbox(layout, private, codex, "/bin/cat", env.New(root, "HOME="+filepath.Join(root, "home")), policy...)
		if err != nil {
			return "", err
		}
		cmd := exec.CommandContext(t.Context(), codex, append(args, "/bin/cat", path)...)
		cmd.Env = []string{"HOME=" + filepath.Join(root, "home"), "CODEX_HOME=" + filepath.Join(root, "home"), "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := read(ordinary, denials); err != nil || !strings.Contains(out, "synthetic fixture") {
		t.Fatalf("ordinary read failed: %v: %s", err, out)
	}
	denied := func(path string) {
		t.Helper()
		out, err := read(path, denials)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !(strings.Contains(out, "Operation not permitted") || strings.Contains(out, "Permission denied")) {
			t.Fatalf("denied read did not fail at filesystem boundary: %v: %s", err, out)
		}
	}
	denied(blocked)
	denied(nested)
	if out, err := read(blocked, nil); err != nil || !strings.Contains(out, "synthetic fixture") {
		t.Fatalf("leaky-profile negative control did not expose the synthetic file: %v: %s", err, out)
	}
	ctx := env.With(t.Context(), env.New(worktree, "HOME="+filepath.Join(root, "home")))
	if err := guard.CheckGitStagePaths(ctx, worktree, []string{"ordinary.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ordinary); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(blocked, ordinary); err != nil {
		t.Fatal(err)
	}
	denied(ordinary)
	t.Log("native denial policy preserved exact paths, globs and a replacement alias; leaky control detected")
}

func TestGitStageCredentialAliases(t *testing.T) {
	t.Parallel()
	for _, hard := range []bool{false, true} {
		t.Run(map[bool]string{false: "symlink", true: "hardlink"}[hard], func(t *testing.T) {
			t.Parallel()
			root := realTempDir(t)
			blocked := filepath.Join(root, "blocked.txt")
			if err := os.WriteFile(blocked, []byte("synthetic fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			link := os.Symlink
			if hard {
				link = os.Link
			}
			if err := link(blocked, filepath.Join(root, "alias.txt")); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(root, "agent-tools", "config.json")
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
				t.Fatal(err)
			}
			data := `{"guard":{"credentialPaths":["` + blocked + `"]}}`
			if err := os.WriteFile(config, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := env.With(t.Context(), env.New(root, append(hostpaths.TestBaked(root, filepath.Join(root, "state")), "HOME="+root)...))
			var out, stderr bytes.Buffer
			if code := gitStage(ctx, root, []string{"alias.txt"}, &out, &stderr); code == 0 || !strings.Contains(stderr.String(), "credential") {
				t.Fatalf("credential alias: exit %d: %s", code, stderr.String())
			}
		})
	}
}
