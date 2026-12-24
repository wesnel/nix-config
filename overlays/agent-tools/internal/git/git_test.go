package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// decoy is an environment naming a repository other than the one a test
// aims git at, as a git hook's or alias's does.
var decoy = []string{"GIT_DIR=/decoy/.git", "GIT_WORK_TREE=/decoy", "GIT_INDEX_FILE=/decoy/.git/index"}

// located reports whether vars hold any of gitenv.Location.
func located(vars []string) bool {
	return slices.ContainsFunc(vars, func(kv string) bool {
		return slices.ContainsFunc(decoy, func(d string) bool { return kv == d })
	})
}

func TestRun(t *testing.T) {
	t.Parallel()
	// A command aimed at a directory runs without the environment's
	// repository, so git acts on the one there.
	t.Run("aimed at a directory ignores the environment", func(t *testing.T) {
		t.Parallel()
		r := &recorder{}
		ctx := faked(t, r, "/work", decoy...)
		if _, err := In(ctx).Run("-C", "/work/repo", "config", "test.c", "1"); err != nil {
			t.Fatal(err)
		}
		if c := r.only(t); located(c.env) {
			t.Errorf("Run -C kept the environment's repository: %q", c.env)
		}
		if _, err := In(ctx).RunEnv([]string{"GIT_AUTHOR_NAME=T"}, "-C", "/work/repo", "config", "test.env", "1"); err != nil {
			t.Fatal(err)
		}
		if c := r.only(t); located(c.env) || !slices.Contains(c.env, "GIT_AUTHOR_NAME=T") {
			t.Errorf("RunEnv -C ran with %q", c.env)
		}
		if code := Attached(ctx, nil, "-C", "/work/repo", "config", "test.attached", "1"); code != 0 {
			t.Fatalf("attached: exit %d", code)
		}
		if c := r.only(t); located(c.env) {
			t.Errorf("Attached -C kept the environment's repository: %q", c.env)
		}
		if _, err := In(At(ctx, "/work/repo")).Run("config", "test.dir", "1"); err != nil {
			t.Fatal(err)
		}
		if c := r.only(t); located(c.env) || c.dir != "/work/repo" {
			t.Errorf("At ran in %s with %q", c.dir, c.env)
		}
	})

	// Without -C or At, git finds the repository the environment names.
	t.Run("discovery honours the environment", func(t *testing.T) {
		t.Parallel()
		r := &recorder{}
		if _, err := In(faked(t, r, "/work", decoy...)).Run("rev-parse", "--absolute-git-dir"); err != nil {
			t.Fatal(err)
		}
		if c := r.only(t); !located(c.env) {
			t.Errorf("an untargeted command ran without the environment's repository: %q", c.env)
		}
	})

	// Every command In runs starts with the hardened prefix, which keeps
	// the repository's hooks and fsmonitor from running. The options are
	// spelled out here, not read from hardened, so dropping or changing one
	// fails the test.
	t.Run("hardened", func(t *testing.T) {
		t.Parallel()
		cmd := In(env.With(t.Context(), env.New("/work"))).command(t.Context(), nil, "status")
		want := []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "status"}
		if !slices.Equal(cmd.Args, want) {
			t.Errorf("command line %q, want %q", cmd.Args, want)
		}
	})

	// The git that runs is the one on the Env's PATH, not the process's.
	t.Run("found on the Env's PATH", func(t *testing.T) {
		t.Parallel()
		bin := t.TempDir()
		fake := "#!/bin/sh\necho fake git \"$#\"\necho fake >&2\n"
		if err := exefile.Write(filepath.Join(bin, "git"), fake); err != nil {
			t.Fatal(err)
		}
		ctx := env.With(t.Context(), env.New(t.TempDir(), "PATH="+bin))
		if got, err := In(ctx).Run("status"); err != nil || got != "fake git 5" {
			t.Errorf("Run ran %q, %v; want the fake git on the Env's PATH", got, err)
		}
		var stderr bytes.Buffer
		if code := AttachedQuiet(ctx, nil, os.Stdin, &stderr, "status"); code != 0 || stderr.String() != "fake\n" {
			t.Errorf("AttachedQuiet: exit %d, %q; want the fake git on the Env's PATH", code, stderr.String())
		}
		missing := env.With(t.Context(), env.New(t.TempDir(), "PATH="+t.TempDir()))
		if _, err := In(missing).Run("status"); !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("with no git on the Env's PATH: %v", err)
		}
	})
}

// A repository an agent can write can stall git: a FIFO where git reads its
// config blocks it until something writes there. Each method that runs
// within Timeout or LongTimeout ends such a command at its deadline, with
// an error that says so. The cases shorten those package variables, so
// they and the test run one at a time, before the parallel tests resume.
func TestDeadline(t *testing.T) {
	short := func(t *testing.T, d *time.Duration) {
		t.Helper()
		old := *d
		*d = 50 * time.Millisecond
		t.Cleanup(func() { *d = old })
	}
	// ends is what call ended with, run where git stalls.
	ends := func(t *testing.T, call func(w Where) error) error {
		t.Helper()
		r := &recorder{code: Stalled}
		done := make(chan error, 1)
		go func() { done <- call(In(faked(t, r, "/work/repo"))) }()
		select {
		case err := <-done:
			r.only(t)
			return err
		// Only a broken test waits this long: the deadline is 50ms.
		case <-time.After(30 * time.Second):
			t.Fatal("a stalled git outlived its deadline")
			return nil
		}
	}
	cases := []struct {
		name  string
		limit *time.Duration
		call  func(w Where) error
	}{
		{"Run", &Timeout, func(w Where) error { _, err := w.Run("rev-parse", "HEAD"); return err }},
		{"RunEnv", &Timeout, func(w Where) error {
			_, err := w.RunEnv([]string{"GIT_AUTHOR_NAME=T"}, "rev-parse", "HEAD")
			return err
		}},
		{"Bytes", &Timeout, func(w Where) error { _, err := w.Bytes(nil, "rev-parse", "HEAD"); return err }},
		{"RunLong", &LongTimeout, func(w Where) error { _, err := w.RunLong(nil, "rev-parse", "HEAD"); return err }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			short(t, c.limit)
			if err := ends(t, c.call); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("a stalled git ended with %v, want its deadline", err)
			}
		})
	}
	t.Run("OK", func(t *testing.T) {
		short(t, &Timeout)
		ok := false
		ends(t, func(w Where) error { ok = w.OK("rev-parse", "HEAD"); return nil })
		if ok {
			t.Error("a stalled git counted as success")
		}
	})
}

// Toplevel finds the worktree as git does, and refuses one the environment
// gives another git directory.
func TestToplevel(t *testing.T) {
	t.Parallel()
	// git answers as it does in /repo/sub, with the environment naming
	// gitDir, and the worktree's own git directory being /repo/.git.
	git := func(gitDir string) Answer {
		return func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
			switch {
			case slices.Equal(args, []string{"rev-parse", "--show-toplevel"}):
				return []byte("/repo\n"), "", 0
			case slices.Equal(args, []string{"rev-parse", "--absolute-git-dir"}):
				return []byte(gitDir + "\n"), "", 0
			case slices.Equal(args, []string{"-C", "/repo", "rev-parse", "--absolute-git-dir"}):
				return []byte("/repo/.git\n"), "", 0
			}
			t.Errorf("unscripted git %q", args)
			return nil, "", 128
		}
	}
	under := func(t *testing.T, answer Answer) Where {
		t.Helper()
		return In(Fake(env.With(t.Context(), env.New("/repo/sub", noGit(t))), answer))
	}

	t.Run("its own git directory", func(t *testing.T) {
		t.Parallel()
		w := under(t, git("/repo/.git"))
		if top, err := w.Toplevel(); err != nil || top != "/repo" {
			t.Errorf("Toplevel: %q, %v", top, err)
		}
		if err := w.CheckLocation(); err != nil {
			t.Errorf("CheckLocation: %v", err)
		}
	})

	// GIT_DIR naming another repository, or the repository's own config
	// putting the worktree elsewhere: git names a git directory other than
	// the worktree's own.
	t.Run("another git directory", func(t *testing.T) {
		t.Parallel()
		w := under(t, git("/decoy/.git"))
		_, err := w.Toplevel()
		if _, ok := err.(refusal.Refusal); !ok || !refusal.SaysInstead(err.Error()) {
			t.Errorf("Toplevel: %v, want a refusal", err)
		}
		if err := w.CheckLocation(); err == nil {
			t.Error("CheckLocation accepted another git directory")
		}
	})

	// Aimed at a directory, git finds the worktree there, and there is
	// nothing to check: only --show-toplevel runs.
	t.Run("aimed at a directory", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stdout: "/repo\n"}
		w := In(At(faked(t, r, "/work", decoy...), "/repo/sub"))
		if top, err := w.Toplevel(); err != nil || top != "/repo" {
			t.Errorf("Toplevel: %q, %v", top, err)
		}
		if c := r.only(t); !slices.Equal(c.args, []string{"rev-parse", "--show-toplevel"}) {
			t.Errorf("ran %q", c.args)
		}
	})

	// Outside a repository there is nothing to check.
	t.Run("outside a repository", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stderr: "fatal: not a git repository (or any of the parent directories): .git\n", code: 128}
		if err := In(faked(t, r, "/tmp")).CheckLocation(); err != nil {
			t.Errorf("CheckLocation: %v", err)
		}
	})
}
