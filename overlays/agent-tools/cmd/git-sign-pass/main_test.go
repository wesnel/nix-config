package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/gitenv/gitenvtest"
)

// TestMain runs main instead of the tests when asked to, so a test can run
// this program as the test binary.
func TestMain(m *testing.M) {
	// Command subprocesses inherit isolated user paths.
	if os.Getenv("GIT_SIGN_PASS_RUN_MAIN") == "1" {
		main()
	}
	gitenv.Isolate()
	cleanup := gitenvtest.IsolateUser()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// run runs this program in dir with args, and returns its exit status and
// stderr.
func run(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(gitenv.Without(os.Environ()), "GIT_SIGN_PASS_RUN_MAIN=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stderr.String()
}

// -C DIR runs the pass in DIR, as git's own -C does; a DIR that does not
// exist is refused before any git runs.
func TestDirFlag(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	code, stderr := run(t, t.TempDir(), exe, "-C", filepath.Join(t.TempDir(), "missing"))
	if code == 0 || !strings.Contains(stderr, "missing") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

// --expect takes BRANCH=OID, OID a full object ID, each branch once, and
// only beside --squash and without --resume; anything else is a usage error,
// exit 2, before the pass reads any repository (here, none).
func TestExpectFlag(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	oid := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"no OID", "want BRANCH=OID", []string{"--push", "--squash", "--expect", "feat"}},
		{"no branch", "want BRANCH=OID", []string{"--push", "--squash", "--expect", "=" + oid}},
		{"a short OID", `"abc1234" is not a full object ID`, []string{"--push", "--squash", "--expect", "feat=abc1234"}},
		{"an uppercase OID", "is not a full object ID", []string{"--push", "--squash", "--expect", "feat=" + strings.ToUpper(oid)}},
		{"a branch named twice", "feat is named twice", []string{"--push", "--squash", "--expect", "feat=" + oid, "--expect", "feat=" + oid}},
		{"without --squash", "--expect needs --squash, and not --resume", []string{"--push", "--expect", "feat=" + oid}},
		{"with --resume", "--expect needs --squash, and not --resume", []string{"--resume", "--push", "--squash", "--expect", "feat=" + oid}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stderr := run(t, t.TempDir(), append([]string{exe}, tc.args...)...)
			if code != 2 || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "usage: git sign-pass") {
				t.Errorf("exit %d, want 2 with %q and the usage\n%s", code, tc.want, stderr)
			}
		})
	}
}
