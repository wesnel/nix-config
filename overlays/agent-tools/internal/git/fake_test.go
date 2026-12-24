package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
)

// call is one command a recorder answered.
type call struct {
	dir   string
	env   []string
	stdin []byte
	args  []string
}

// recorder answers every command with stdout, stderr and code, and keeps
// what each was given.
type recorder struct {
	stdout, stderr string
	code           int

	mu    sync.Mutex
	calls []call
}

func (r *recorder) answer(dir string, env []string, stdin []byte, args []string) ([]byte, string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call{dir, env, stdin, args})
	return []byte(r.stdout), r.stderr, r.code
}

// only is the one command r answered.
func (r *recorder) only(t *testing.T) call {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) != 1 {
		t.Fatalf("answered %d commands, want 1: %v", len(r.calls), r.calls)
	}
	c := r.calls[0]
	r.calls = nil
	return c
}

// noGit is a PATH entry whose git logs its args and exits 97, and fails
// the test at its end if anything ran that git, or if its log cannot be
// read to tell.
func noGit(t *testing.T) string {
	t.Helper()
	bin, log := loggingGit(t)
	t.Cleanup(func() {
		switch ran, err := os.ReadFile(log); {
		case err == nil:
			t.Errorf("a git process ran under the Fake: %s", ran)
		case !errors.Is(err, fs.ErrNotExist):
			t.Errorf("cannot tell whether a git process ran under the Fake: %v", err)
		}
	})
	return "PATH=" + bin
}

// loggingGit is a directory holding a git that appends its args to log,
// which it creates, and exits 97. The directory's name has a space and a
// quote, so every test using it shows the script quotes the log's path.
func loggingGit(t *testing.T) (bin, log string) {
	t.Helper()
	bin = filepath.Join(t.TempDir(), "no git's bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(bin, "log")
	quoted := "'" + strings.ReplaceAll(log, "'", `'\''`) + "'"
	script := "#!/bin/sh\necho \"$@\" >>" + quoted + "\nexit 97\n"
	if err := exefile.Write(filepath.Join(bin, "git"), script); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// The git noGit puts on PATH logs where noGit's cleanup reads.
func TestLoggingGit(t *testing.T) {
	t.Parallel()
	bin, log := loggingGit(t)
	err := exec.Command(filepath.Join(bin, "git"), "status", "--short").Run()
	if code, ok := ExitCode(err); !ok || code != 97 {
		t.Errorf("the logging git ended with %v, want exit status 97", err)
	}
	if ran, err := os.ReadFile(log); err != nil || string(ran) != "status --short\n" {
		t.Errorf("its log: %q, %v; want the args it was given", ran, err)
	}
}

// failingWriter fails every write with err.
type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// faked is the test's context, in dir with vars and a PATH whose git fails
// the test, with r answering git.
func faked(t *testing.T, r *recorder, dir string, vars ...string) context.Context {
	t.Helper()
	return Fake(env.With(t.Context(), env.New(dir, append([]string{noGit(t)}, vars...)...)), r.answer)
}

const tree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// TestFake checks that every way this package runs git goes to the Fake's
// answer, with what the command would have been given, and starts nothing.
func TestFake(t *testing.T) {
	t.Parallel()

	t.Run("In's commands", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stdout: tree + "\n"}
		ctx := faked(t, r, "/work/repo", "KEEP=1")
		w := In(ctx)
		if got, err := w.Run("rev-parse", "HEAD^{tree}"); err != nil || got != tree {
			t.Errorf("Run: %q, %v", got, err)
		}
		if c := r.only(t); c.dir != "/work/repo" || !slices.Equal(c.args, []string{"rev-parse", "HEAD^{tree}"}) ||
			!slices.Contains(c.env, "KEEP=1") || c.stdin != nil {
			t.Errorf("Run gave the answer %+v", c)
		}
		if _, err := w.Bytes([]byte("blob\n"), "hash-object", "--stdin"); err != nil {
			t.Error(err)
		}
		if c := r.only(t); string(c.stdin) != "blob\n" {
			t.Errorf("Bytes gave the answer stdin %q", c.stdin)
		}
		for name, run := range map[string]func(extra []string, args ...string) (string, error){"RunEnv": w.RunEnv, "RunLong": w.RunLong} {
			if _, err := run([]string{"GIT_AUTHOR_NAME=T"}, "commit-tree", tree); err != nil {
				t.Error(err)
			}
			if c := r.only(t); !slices.Contains(c.env, "GIT_AUTHOR_NAME=T") {
				t.Errorf("%s gave the answer the environment %q", name, c.env)
			}
		}
		if !w.OK("rev-parse", "--verify", "HEAD") {
			t.Error("OK: false for code 0")
		}
		r.only(t)
	})

	t.Run("a nonzero code", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stderr: "fatal: no upstream configured for branch 'main'\n", code: 128}
		ctx := faked(t, r, "/work/repo")
		_, err := In(ctx).Run("rev-parse", "@{upstream}")
		if code, ok := ExitCode(err); !ok || code != 128 {
			t.Errorf("ExitCode(%v) = %d, %v; want 128", err, code, ok)
		}
		if err == nil || !strings.Contains(err.Error(), "exit status 128: fatal: no upstream") {
			t.Errorf("Run's error %v does not say the code and git's stderr", err)
		}
		if In(ctx).OK("rev-parse", "@{upstream}") {
			t.Error("OK: true for code 128")
		}
		if code := Attached(ctx, nil, "rev-parse", "@{upstream}"); code != 128 {
			t.Errorf("Attached: %d, want 128", code)
		}
	})

	t.Run("BytesContext with WithEnv", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stdout: "ok\n"}
		ctx := WithEnv(faked(t, r, "/work/repo"), "GIT_OBJECT_DIRECTORY=/tmp/objects")
		if out, err := BytesContext(ctx, []byte("data"), "hash-object", "-w", "--stdin"); err != nil || string(out) != "ok\n" {
			t.Errorf("BytesContext: %q, %v", out, err)
		}
		if c := r.only(t); !slices.Contains(c.env, "GIT_OBJECT_DIRECTORY=/tmp/objects") || string(c.stdin) != "data" {
			t.Errorf("BytesContext gave the answer %+v", c)
		}
	})

	t.Run("attached", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stderr: "error: gpg failed to sign the data\n", code: 1}
		ctx := faked(t, r, "/work/repo")
		var errs bytes.Buffer
		code, said := AttachedStderr(ctx, nil, strings.NewReader("typed\n"), &errs, "commit", "--amend", "--no-edit")
		if code != 1 || said != r.stderr || errs.String() != r.stderr {
			t.Errorf("AttachedStderr: %d, %q, wrote %q", code, said, errs.String())
		}
		if c := r.only(t); string(c.stdin) != "typed\n" {
			t.Errorf("AttachedStderr gave the answer stdin %q", c.stdin)
		}
		watched := Watching(KillingTree(ctx), func(int) { t.Error("Watching's started ran with no process") }, nil)
		errs.Reset()
		if code := AttachedQuiet(watched, nil, nil, &errs, "commit", "--amend", "--no-edit"); code != 1 || errs.String() != r.stderr {
			t.Errorf("AttachedQuiet: %d, wrote %q", code, errs.String())
		}
		r.only(t)
	})

	t.Run("Command", func(t *testing.T) {
		t.Parallel()
		r := &recorder{stdout: "main\n", stderr: "warning: refname 'main' is ambiguous.\n"}
		ctx := faked(t, r, "/work")
		args := []string{"-C", "/work/repo", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "rev-parse", "--abbrev-ref", "HEAD"}
		cmd := Command(ctx, args...)
		cmd.Dir = "/elsewhere"
		cmd.Env = []string{"ONLY=1"}
		if out, err := cmd.Output(); err != nil || string(out) != "main\n" {
			t.Errorf("Output: %q, %v", out, err)
		}
		if c := r.only(t); !slices.Equal(c.args, args) || c.dir != "/elsewhere" || !slices.Equal(c.env, []string{"ONLY=1"}) {
			t.Errorf("Command gave the answer %+v; want its args, Dir and Env as set", c)
		}
		if out, err := Command(ctx, args...).CombinedOutput(); err != nil || string(out) != r.stdout+r.stderr {
			t.Errorf("CombinedOutput: %q, %v", out, err)
		}
		r.only(t)
		cmd = Command(ctx, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil || stdout.String() != r.stdout || stderr.String() != r.stderr {
			t.Errorf("Run: %v, wrote %q and %q", err, stdout.String(), stderr.String())
		}
		r.only(t)
		cmd = Command(ctx, args...)
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		read, _ := io.ReadAll(pipe)
		if err := cmd.Wait(); err != nil || string(read) != r.stdout || cmd.Process != nil {
			t.Errorf("StdoutPipe read %q, Wait: %v, Process %v", read, err, cmd.Process)
		}
		r.only(t)
		if _, err := Command(ctx, "cat-file", "--batch").StdinPipe(); err == nil {
			t.Error("StdinPipe: no error under a Fake")
		}
	})

	// As exec's: a second Wait is an error, not a wait for an end already
	// taken.
	t.Run("Wait twice", func(t *testing.T) {
		t.Parallel()
		cmd := Command(faked(t, &recorder{}, "/work/repo"), "status")
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		again := make(chan error, 1)
		go func() { again <- cmd.Wait() }()
		select {
		case err := <-again:
			if err == nil {
				t.Error("a second Wait: no error")
			}
		// Only a broken Fake waits this long: the second Wait has nothing
		// to wait for.
		case <-time.After(10 * time.Second):
			t.Fatal("a second Wait blocked")
		}
	})

	// As exec's: a writer's error is the command's when git succeeded, and
	// git's own failure comes first.
	t.Run("a writer that fails", func(t *testing.T) {
		t.Parallel()
		full := errors.New("disk full")
		for name, set := range map[string]func(c *Cmd, w io.Writer){
			"Stdout": func(c *Cmd, w io.Writer) { c.Stdout = w },
			"Stderr": func(c *Cmd, w io.Writer) { c.Stderr = w },
		} {
			cmd := Command(faked(t, &recorder{stdout: "out", stderr: "err"}, "/work/repo"), "status")
			set(cmd, failingWriter{full})
			if err := cmd.Run(); !errors.Is(err, full) {
				t.Errorf("%s failing under a git that succeeded: %v, want its error", name, err)
			}
			cmd = Command(faked(t, &recorder{stdout: "out", stderr: "err", code: 1}, "/work/repo"), "status")
			set(cmd, failingWriter{full})
			if code, ok := ExitCode(cmd.Run()); !ok || code != 1 {
				t.Errorf("%s failing under a git that failed: code %d, %v; want git's 1", name, code, ok)
			}
		}
	})

	// A Stalled answer is a git that never ends: it runs until its
	// context is done, and then ends as one killed there does.
	t.Run("a stalled command", func(t *testing.T) {
		t.Parallel()
		r := &recorder{code: Stalled}
		ctx, cancel := context.WithTimeout(faked(t, r, "/work/repo"), 50*time.Millisecond)
		defer cancel()
		ended := make(chan error, 1)
		go func() { _, err := BytesContext(ctx, nil, "status"); ended <- err }()
		select {
		case err := <-ended:
			if code, ok := ExitCode(err); ctx.Err() == nil || !ok || code != -1 || !strings.Contains(err.Error(), "signal: killed") {
				t.Errorf("BytesContext ended with %v (context: %v), want a git killed at its deadline", err, ctx.Err())
			}
		// Only a broken Fake waits this long: the deadline is 50ms.
		case <-time.After(10 * time.Second):
			t.Fatal("a stalled command outlived its context")
		}
		r.only(t)

		ctx, cancel = context.WithCancel(faked(t, r, "/work/repo"))
		cmd := Command(ctx, "cat-file", "--batch-check")
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		read := make(chan []byte, 1)
		go func() { out, _ := io.ReadAll(pipe); read <- out }()
		select {
		case out := <-read:
			t.Fatalf("StdoutPipe of a stalled command ended before its context: %q", out)
		case <-time.After(20 * time.Millisecond):
		}
		cancel()
		select {
		case out := <-read:
			if len(out) != 0 {
				t.Errorf("StdoutPipe of a stalled command read %q", out)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("StdoutPipe of a stalled command outlived its context")
		}
		if code, ok := ExitCode(cmd.Wait()); !ok || code != -1 {
			t.Errorf("Wait of a stalled command: code %d, %v; want -1", code, ok)
		}
		r.only(t)
	})

	t.Run("a context already done", func(t *testing.T) {
		t.Parallel()
		r := &recorder{}
		ctx, cancel := context.WithCancel(faked(t, r, "/work/repo"))
		cancel()
		if _, err := BytesContext(ctx, nil, "status"); !errors.Is(err, context.Canceled) {
			t.Errorf("BytesContext: %v, want context.Canceled", err)
		}
		if err := Command(ctx, "status").Run(); !errors.Is(err, context.Canceled) {
			t.Errorf("Command: %v, want context.Canceled", err)
		}
		if len(r.calls) != 0 {
			t.Errorf("answered %v", r.calls)
		}
	})
}

// ExitCode reads exec's exit errors as well as a Fake's codes.
func TestExitCode(t *testing.T) {
	t.Parallel()
	err := exec.Command("sh", "-c", "exit 3").Run()
	if code, ok := ExitCode(err); !ok || code != 3 {
		t.Errorf("ExitCode(%v) = %d, %v; want 3", err, code, ok)
	}
	if code, ok := ExitCode(errors.New("exec: \"git\": executable file not found in $PATH")); ok {
		t.Errorf("ExitCode of a failure to start: %d, %v", code, ok)
	}
}
