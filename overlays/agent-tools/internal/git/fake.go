package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"

	"github.com/wesnel/agent-tools/internal/env"
)

// Answer answers a git command in place of git, for a test: dir is the
// directory the command runs in; env is the command's Env as set up, which
// is the whole environment of In's commands but nil for a Command whose
// caller set Env to nil, where git would inherit this process's; stdin is
// what the command was given to read, or nil when that is nothing or this
// process's own standard input, as Attached gives; and args is the command
// line after the program: for In's commands, without the hardened prefix
// they start with, and for a Command, as given.
// It returns what git would write to standard output and standard error,
// and git's exit code, or Stalled.
type Answer func(dir string, env []string, stdin []byte, args []string) (stdout []byte, stderr string, code int)

// Stalled is the code an Answer returns for a git that does not end, as
// one reading a FIFO where its config should be does not. The command,
// having written the answer's output, runs until its context is done, and
// then ends as a git killed there does: ExitCode reports -1, and its error
// says "signal: killed". A command whose context never ends never ends.
const Stalled = -1

type fakeKey struct{}

// Fake is ctx with every git command this package runs under it answered
// by answer, which runs in the caller's goroutine, in this process, and
// starts nothing. That covers the commands of In(ctx) and At, those that
// BytesContext, Attached, AttachedStderr and AttachedQuiet run, and each
// Command. The command is set up as it would be to run git, and then:
//
//   - a nonzero code is an error that ExitCode reports, which says "exit
//     status N" as *exec.ExitError does; a zero code is no error;
//   - stdout reaches the command's Stdout, or Output's result, or the
//     reader StdoutPipe gave; stderr reaches its Stderr, or follows stdout
//     in CombinedOutput's result, and is dropped where neither is set;
//   - a writer's error is the command's error when the code is zero, as
//     exec's copying to a writer makes it;
//   - a ctx already done when the command would start is the command's
//     error, and answer is not called; nothing stops answer once called,
//     and the command ends once it returns, so only a Stalled command
//     reaches the end of its ctx; Watching's functions are not called;
//   - git need not be on PATH, and StdinPipe and StderrPipe are refused.
//
// A test's answer fails the test for a command it was not written for;
// gittest.Script is one that does.
func Fake(ctx context.Context, answer Answer) context.Context {
	return context.WithValue(ctx, fakeKey{}, answer)
}

// fakeOf is the Answer Fake gave ctx, or nil.
func fakeOf(ctx context.Context) Answer {
	answer, _ := ctx.Value(fakeKey{}).(Answer)
	return answer
}

// ExitCode is the exit code of the program whose ending err reports, and
// whether err reports one: an *exec.ExitError, or a Fake's nonzero code.
func ExitCode(err error) (int, bool) {
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		return exit.ExitCode(), true
	}
	return 0, false
}

// exitError is a Fake's nonzero code.
type exitError struct{ code int }

func (e *exitError) Error() string {
	if e.code == Stalled {
		return "signal: killed"
	}
	return "exit status " + strconv.Itoa(e.code)
}
func (e *exitError) ExitCode() int { return e.code }

// Cmd is a git command, set up and run as the *exec.Cmd it holds is. Under
// a Fake, Run, Output, CombinedOutput, Start, Wait and StdoutPipe answer it
// as Fake says, and Process stays nil; without one, they are exec's own.
type Cmd struct {
	*exec.Cmd
	ctx    context.Context
	answer Answer
	// prefix is how many of Args after the program the answer is not
	// given: the hardened prefix of In's commands.
	prefix int
	// pipe and reader are StdoutPipe's ends under a Fake, done carries a
	// started command's error to Wait, and waited is whether Wait took it.
	pipe   *io.PipeWriter
	reader *io.PipeReader
	done   chan error
	waited bool
}

// Command is git with exactly args on the PATH of ctx's Env, in its
// directory and with its environment, killed when ctx is done, as
// env.Command makes it. Unlike In(ctx)'s commands it is not hardened: the
// caller gives every option.
func Command(ctx context.Context, args ...string) *Cmd {
	return &Cmd{Cmd: env.Command(ctx, "git", args...), ctx: ctx, answer: fakeOf(ctx)}
}

// Run is exec.Cmd's Run, or Fake's answer.
func (c *Cmd) Run() error {
	if c.answer == nil {
		return c.Cmd.Run()
	}
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// Output is exec.Cmd's Output, or Fake's answer.
func (c *Cmd) Output() ([]byte, error) {
	if c.answer == nil {
		return c.Cmd.Output()
	}
	if c.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return out.Bytes(), err
}

// CombinedOutput is exec.Cmd's CombinedOutput, or Fake's answer.
func (c *Cmd) CombinedOutput() ([]byte, error) {
	if c.answer == nil {
		return c.Cmd.CombinedOutput()
	}
	if c.Stdout != nil || c.Stderr != nil {
		return nil, errors.New("exec: Stdout or Stderr already set")
	}
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	return out.Bytes(), err
}

// StdoutPipe is exec.Cmd's StdoutPipe, or under a Fake a reader of the
// answer's stdout, which Wait closes.
func (c *Cmd) StdoutPipe() (io.ReadCloser, error) {
	if c.answer == nil {
		return c.Cmd.StdoutPipe()
	}
	if c.Stdout != nil || c.pipe != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	c.reader, c.pipe = io.Pipe()
	return c.reader, nil
}

// StdinPipe is exec.Cmd's StdinPipe; a Fake refuses it, since its answer
// takes the whole of stdin before the command starts.
func (c *Cmd) StdinPipe() (io.WriteCloser, error) {
	if c.answer == nil {
		return c.Cmd.StdinPipe()
	}
	return nil, errors.New("git.Fake cannot answer a command fed through StdinPipe")
}

// StderrPipe is exec.Cmd's StderrPipe; a Fake refuses it.
func (c *Cmd) StderrPipe() (io.ReadCloser, error) {
	if c.answer == nil {
		return c.Cmd.StderrPipe()
	}
	return nil, errors.New("git.Fake cannot answer a command read through StderrPipe")
}

// Start is exec.Cmd's Start, or under a Fake the answer, whose stdout a
// StdoutPipe reader receives as it reads.
func (c *Cmd) Start() error {
	if c.answer == nil {
		return c.Cmd.Start()
	}
	if c.done != nil {
		return errors.New("exec: already started")
	}
	if err := c.ctx.Err(); err != nil {
		return err
	}
	var stdin []byte
	if c.Stdin != nil && c.Stdin != os.Stdin {
		var err error
		if stdin, err = io.ReadAll(c.Stdin); err != nil {
			return err
		}
	}
	args := c.Args[1+c.prefix:]
	stdout, stderr, code := c.answer(c.Dir, slices.Clone(c.Env), stdin, slices.Clone(args))
	var exit error
	if code != 0 {
		exit = &exitError{code}
	}
	c.done = make(chan error, 1)
	// Stdout first, so CombinedOutput has stderr after it.
	var failed error
	if c.pipe == nil && c.Stdout != nil {
		_, failed = c.Stdout.Write(stdout)
	}
	if c.Stderr != nil {
		if _, err := io.WriteString(c.Stderr, stderr); failed == nil {
			failed = err
		}
	}
	if exit == nil {
		exit = failed
	}
	go c.finish(stdout, code, exit)
	return nil
}

// finish ends a started command under a Fake: it writes stdout to a
// StdoutPipe reader, keeps a Stalled command running until its ctx is
// done, closes the pipe and hands the command's error to Wait.
func (c *Cmd) finish(stdout []byte, code int, exit error) {
	var err error
	if c.pipe != nil {
		// A reader that closed early, as Wait does, drops the rest.
		if _, err = c.pipe.Write(stdout); errors.Is(err, io.ErrClosedPipe) {
			err = nil
		}
	}
	if code == Stalled {
		<-c.ctx.Done()
	}
	if c.pipe != nil {
		c.pipe.Close()
	}
	c.done <- errors.Join(exit, err)
}

// Wait is exec.Cmd's Wait, or under a Fake the answer's error, once a
// StdoutPipe reader has what it read, the rest being dropped; called again,
// it is an error, as exec's is.
func (c *Cmd) Wait() error {
	if c.answer == nil {
		return c.Cmd.Wait()
	}
	if c.done == nil {
		return errors.New("exec: not started")
	}
	if c.waited {
		return errors.New("exec: Wait was already called")
	}
	c.waited = true
	if c.reader != nil {
		// As exec's Wait closes the pipe, which drops what the caller did
		// not read.
		c.reader.Close()
	}
	return <-c.done
}
