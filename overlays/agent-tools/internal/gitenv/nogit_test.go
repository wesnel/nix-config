package gitenv

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
)

// After Isolate in TestMain, the git a test starts, itself or through the
// code under test with this process's PATH, is the banned git beside the
// test binary, which TestWriteBan runs. It is not run here, since the checks
// that run the tests fail on any call it records.
func TestIsolateBansGit(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(exe), "nogit", "git")
	t.Run("exec", func(t *testing.T) {
		t.Parallel()
		if got, err := exec.LookPath("git"); got != want {
			t.Errorf("git on PATH is %s (%v), want %s", got, err, want)
		}
	})
	t.Run("an Env with this process's PATH", func(t *testing.T) {
		t.Parallel()
		e := env.New(t.TempDir(), env.Process().Environ()...)
		if got, err := e.LookPath("git"); got != want {
			t.Errorf("git on the Env's PATH is %s (%v), want %s", got, err, want)
		}
	})
}

// With a calls file named, the banned git appends each command it is run
// with, and the directory it ran in, to that file, even run with an
// environment of its own, so a check finds the git a test ran whatever the
// code under test did with the failure.
func TestWriteBan(t *testing.T) {
	t.Parallel()
	t.Run("records each call in the calls file", func(t *testing.T) {
		t.Parallel()
		dir, calls := filepath.Join(t.TempDir(), "nogit"), filepath.Join(t.TempDir(), "calls")
		if err := writeBan(dir, calls); err != nil {
			t.Fatal(err)
		}
		work := t.TempDir()
		runBanned(t, dir, work, "status", "--porcelain")
		runBanned(t, dir, work, "rev-parse", "HEAD")
		real, err := filepath.EvalSymlinks(work)
		if err != nil {
			t.Fatal(err)
		}
		want := real + ": git status --porcelain\n" + real + ": git rev-parse HEAD\n"
		if got, _ := os.ReadFile(calls); string(got) != want {
			t.Errorf("calls file holds\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("a later write naming none keeps recording", func(t *testing.T) {
		t.Parallel()
		dir, calls := filepath.Join(t.TempDir(), "nogit"), filepath.Join(t.TempDir(), "calls")
		if err := writeBan(dir, calls); err != nil {
			t.Fatal(err)
		}
		// As a child of the test binary given a bare environment writes it.
		if err := writeBan(dir, ""); err != nil {
			t.Fatal(err)
		}
		runBanned(t, dir, t.TempDir(), "status")
		if got, _ := os.ReadFile(calls); !strings.HasSuffix(string(got), ": git status\n") {
			t.Errorf("calls file holds %q, want the call to git status", got)
		}
	})
	t.Run("a relative calls file is refused", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "nogit")
		if err := writeBan(dir, "calls"); err == nil {
			t.Error("writeBan named a relative calls file, want an error")
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v, want nothing written", dir, err)
		}
	})
	t.Run("none named, none recorded", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "nogit")
		if err := writeBan(dir, ""); err != nil {
			t.Fatal(err)
		}
		runBanned(t, dir, t.TempDir(), "status")
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "git" {
			t.Errorf("%s holds %v, want the banned git alone", dir, entries)
		}
	})
}

// runBanned runs the banned git in dir with args, in work, with an empty
// environment, and fails t unless it fails as banned.
func runBanned(t *testing.T, dir, work string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), filepath.Join(dir, "git"), args...)
	cmd.Dir, cmd.Env = work, []string{}
	out, err := cmd.CombinedOutput()
	command := "git " + strings.Join(args, " ")
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 97 {
		t.Fatalf("%s: %v, want exit status 97, which git never returns\n%s", command, err, out)
	}
	if want := "gitenv: a test ran `" + command + "`: answer it with git.Fake (internal/git)\n"; string(out) != want {
		t.Errorf("%s printed\n%s\nwant %q", command, out, want)
	}
}
