package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitstage"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestGitStageCredentialPaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{".env", "nested/.env.production", "denied.txt", "README.md"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			root := realTempDir(t)
			config := filepath.Join(root, "agent-tools", "config.json")
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(map[string]any{"guard": map[string]any{"credentialPaths": []string{filepath.Join(root, "denied.txt")}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config, data, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := env.With(t.Context(), env.New(root, append(hostpaths.TestBaked(root, filepath.Join(root, "state")), "HOME="+root)...))
			var out, stderr bytes.Buffer
			code := gitStage(ctx, root, []string{path}, &out, &stderr)
			want := "credential"
			if path == "README.md" {
				want = "off on this machine"
			}
			if code == 0 || out.Len() != 0 || !strings.Contains(stderr.String(), want) {
				t.Fatalf("exit %d, output %q, error %q; want %s refusal", code, out.String(), stderr.String(), want)
			}
		})
	}
}

// realTempDir is a temporary directory without symlinks on its path, which
// staging requires of its private directory; $TMPDIR may be one, such as
// /tmp on macOS.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// readOnlyDir is a new directory no one may create files in, as Codex's
// sandbox makes the repository for git_stage's probe.
func readOnlyDir(t *testing.T) string {
	t.Helper()
	dir := realTempDir(t)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return dir
}

func TestGitStageProbe(t *testing.T) {
	probe := func(args ...string) (int, string, string) {
		var out, stderr bytes.Buffer
		code := run(t.Context(), "git-stage-probe", args, strings.NewReader(""), &out, &stderr)
		return code, out.String(), stderr.String()
	}
	t.Run("reports confined when only its workspace takes writes", func(t *testing.T) {
		workspace := realTempDir(t)
		code, out, stderr := probe(workspace, readOnlyDir(t), readOnlyDir(t))
		if code != 0 || out != "confined\n" {
			t.Fatalf("exit %d, %q: %s", code, out, stderr)
		}
		if left, _ := os.ReadDir(workspace); len(left) != 0 {
			t.Fatalf("probe left %v in its workspace", left)
		}
	})
	t.Run("refuses a target it can write, and removes what it wrote", func(t *testing.T) {
		writable := realTempDir(t)
		code, out, stderr := probe(realTempDir(t), readOnlyDir(t), writable)
		if code == 0 || out != "" || !strings.Contains(stderr, "lets git_stage's child write "+writable) {
			t.Fatalf("exit %d, %q: %s", code, out, stderr)
		}
		if left, _ := os.ReadDir(writable); len(left) != 0 {
			t.Fatalf("probe left %v in %s", left, writable)
		}
	})
	t.Run("refuses when it cannot write its workspace", func(t *testing.T) {
		code, out, stderr := probe(readOnlyDir(t), readOnlyDir(t))
		if code == 0 || out != "" || !strings.Contains(stderr, "workspace") {
			t.Fatalf("exit %d, %q: %s", code, out, stderr)
		}
	})
	t.Run("refuses a target that does not exist", func(t *testing.T) {
		missing := filepath.Join(realTempDir(t), "missing")
		code, out, stderr := probe(realTempDir(t), missing)
		if code == 0 || out != "" || !strings.Contains(stderr, missing) {
			t.Fatalf("exit %d, %q: %s", code, out, stderr)
		}
	})
}

// TestGitStageSandbox checks the profile git_stage's child runs in, as
// Codex is given it. That Codex enforces it has no test here.
func TestGitStageSandbox(t *testing.T) {
	t.Parallel()
	layout := gitstage.Layout{Worktree: "/w/task", GitDir: "/r/.git/worktrees/task", CommonDir: "/r/.git"}
	args, err := gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", env.New("/", "TMPDIR=/server/tmp/"))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	for _, want := range []string{
		"sandbox ", " -P git-stage ", " -C /p/private --",
		`":workspace_roots"={"."="write"}`,
		`"/w/task"="read"`, `"/r/.git/worktrees/task"="read"`,
		`"/r/.git/HEAD"="read"`, `"/r/.git/config"="read"`, `"/r/.git/refs"="read"`,
		`"/r/.git/packed-refs"="read"`, `"/r/.git/info"="read"`,
		`"/bin/codex"="read"`, `"/bin/agent-ops"="read"`, `"/private/tmp"="deny"`, `"/server/tmp"="deny"`,
		// Denied, not only left out, in case a read above holds it.
		`"/r/.git/objects"="deny"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("profile lacks %s:\n%s", want, line)
		}
	}
	if n := strings.Count(line, `="write"`); n != 1 {
		t.Errorf("profile grants %d writes, want only its workspace:\n%s", n, line)
	}
	for _, never := range []string{`"/r/.git/objects"="read"`, `"/r/.git"=`, `"/r"=`} {
		if strings.Contains(line, never) {
			t.Errorf("profile names %s:\n%s", never, line)
		}
	}
	if args[len(args)-1] != "--" {
		t.Errorf("profile does not end its options: %q", args[len(args)-1])
	}
	// A TOML table holds each key once, or Codex cannot load the profile.
	if args, err = gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", env.New("/")); err != nil {
		t.Fatal(err)
	}
	if line = strings.Join(args, " "); strings.Count(line, `"/tmp"=`) != 1 {
		t.Errorf("profile names /tmp more than once:\n%s", line)
	}
	if _, err := gitStageSandbox(layout, "/p/private", "/tmp", "/bin/agent-ops", env.New("/")); err == nil {
		t.Error("a path both read and denied reached Codex's configuration")
	}
	layout.Worktree = "/w/task\n"
	if _, err := gitStageSandbox(layout, "/p/private", "/bin/codex", "/bin/agent-ops", env.New("/")); err == nil {
		t.Error("a path with a control character reached Codex's configuration")
	}
}
