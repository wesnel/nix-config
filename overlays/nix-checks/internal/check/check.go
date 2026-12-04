// Package check holds what the nix-checks commands share: counting their
// failures, cleaning up after them, running programs, and running a command
// again as a fake of another program through a symlink.
package check

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Checker counts a command's failures and holds what to remove when it
// exits. Errorf records a failure and goes on; Fatalf records one and
// exits, for a failure that leaves nothing after it worth checking.
type Checker struct {
	failures int
	cleanups []func()
}

// Errorf prints a failure on stderr and counts it.
func (c *Checker) Errorf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "FAIL: "+format+"\n", args...)
	c.failures++
}

// Fatalf prints a failure on stderr, cleans up and exits 1.
func (c *Checker) Fatalf(format string, args ...any) {
	c.Errorf(format, args...)
	c.Exit("")
}

// Cleanup runs f when the command exits through Exit or Fatalf.
func (c *Checker) Cleanup(f func()) {
	c.cleanups = append(c.cleanups, f)
}

// Exit cleans up, then exits 1 with the number of failures, or prints
// passed and exits 0 where there were none.
func (c *Checker) Exit(passed string) {
	for i := len(c.cleanups) - 1; i >= 0; i-- {
		c.cleanups[i]()
	}
	if c.failures > 0 {
		fmt.Fprintf(os.Stderr, "%s: %d checks failed\n", filepath.Base(os.Args[0]), c.failures)
		os.Exit(1)
	}
	fmt.Println(passed)
	os.Exit(0)
}

// TempDir makes a directory under dir (the system's temporary directory
// where dir is ""), removed at exit, and returns its path with every
// symlink resolved, as `cd DIR && pwd -P` gives it.
func (c *Checker) TempDir(dir, pattern string) string {
	made, err := os.MkdirTemp(dir, pattern)
	if err != nil {
		c.Fatalf("making a temporary directory: %v", err)
	}
	c.Cleanup(func() { _ = os.RemoveAll(made) })
	resolved, err := filepath.EvalSymlinks(made)
	if err != nil {
		c.Fatalf("resolving %s: %v", made, err)
	}
	return resolved
}

// Must fails the command where err is not nil, saying what it was doing.
func (c *Checker) Must(err error, what string) {
	if err != nil {
		c.Fatalf("%s: %v", what, err)
	}
}

// WriteFile writes data to path, failing the command where it cannot.
func (c *Checker) WriteFile(path string, data string, perm os.FileMode) {
	c.Must(os.WriteFile(path, []byte(data), perm), "writing "+path)
}

// ReadFile returns path's contents, failing the command where it cannot.
func (c *Checker) ReadFile(path string) string {
	data, err := os.ReadFile(path)
	c.Must(err, "reading "+path)
	return string(data)
}

// Run runs a program and fails the command, with its output, where it
// does not exit 0. It returns stdout without its trailing newlines, as a
// shell's $(...) does.
func (c *Checker) Run(cmd *exec.Cmd) string {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if cmd.Stderr == nil {
		cmd.Stderr = &stderr
	}
	if err := cmd.Run(); err != nil {
		c.Fatalf("%s: %v\n%s%s", strings.Join(cmd.Args, " "), err, stdout.String(), stderr.String())
	}
	return strings.TrimRight(stdout.String(), "\n")
}

// Command is exec.Command run in dir, "" for the current directory.
func Command(dir, name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	return cmd
}

// ExitCode is the status a program exited with: 0 for a nil error, -1
// where it did not run or did not exit.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// RunFake runs the fake this program is named for, where a symlink LinkFake
// made runs it under a name fakes holds, and exits with the fake's status.
// Under any other name it returns. Each command calls it first.
func RunFake(fakes map[string]func(args []string) int) {
	if fake, ok := fakes[filepath.Base(os.Args[0])]; ok {
		os.Exit(fake(os.Args[1:]))
	}
}

// LinkFake makes dir/name a symlink to this program, which RunFake then
// runs as the fake of that name.
func (c *Checker) LinkFake(dir, name string) string {
	self, err := os.Executable()
	c.Must(err, "finding this program")
	link := filepath.Join(dir, name)
	c.Must(os.Symlink(self, link), "linking the fake "+name)
	return link
}

// AppendLine appends line and a newline to the file at path, as a fake
// records its calls. It returns false where it cannot.
func AppendLine(path, line string) bool {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return false
	}
	_, werr := fmt.Fprintln(f, line)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		fmt.Fprintln(os.Stderr, errors.Join(werr, cerr))
		return false
	}
	return true
}

// HasLine reports whether text holds a line equal to want.
func HasLine(text, want string) bool {
	for line := range strings.Lines(text) {
		if strings.TrimSuffix(line, "\n") == want {
			return true
		}
	}
	return false
}
