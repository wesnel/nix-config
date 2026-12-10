package gittest

import (
	"fmt"
	"os"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// failures stands in for a test, keeping the failures Script reports.
type failures struct {
	testing.TB
	said []string
}

func (f *failures) Helper() {}

func (f *failures) Errorf(format string, args ...any) {
	f.said = append(f.said, fmt.Sprintf(format, args...))
}

func TestScript(t *testing.T) {
	t.Parallel()
	const head = "9fceb02d0ae598e95dc970b74767f19372d61af8"
	script := func(f *failures) func(...string) (string, string, int) {
		answer := Script(f,
			Reply{Args: []string{"rev-parse", "HEAD"}, Stdout: head + "\n"},
			Reply{Args: []string{"rev-parse"}, Stderr: "fatal: ambiguous argument\n", Code: 128},
		)
		return func(args ...string) (string, string, int) {
			stdout, stderr, code := answer("/repo", nil, nil, args)
			return string(stdout), stderr, code
		}
	}

	t.Run("the first reply whose args begin the command's", func(t *testing.T) {
		t.Parallel()
		f := &failures{TB: t}
		git := script(f)
		if out, _, code := git("rev-parse", "HEAD", "--"); out != head+"\n" || code != 0 {
			t.Errorf("rev-parse HEAD: %q, %d", out, code)
		}
		if _, said, code := git("rev-parse", "main"); said != "fatal: ambiguous argument\n" || code != 128 {
			t.Errorf("rev-parse main: %q, %d", said, code)
		}
		if len(f.said) != 0 {
			t.Errorf("scripted commands failed the test: %q", f.said)
		}
	})

	t.Run("an unscripted command fails the test", func(t *testing.T) {
		t.Parallel()
		f := &failures{TB: t}
		if _, _, code := script(f)("status", "--porcelain"); code != 128 {
			t.Errorf("unscripted status: code %d, want 128", code)
		}
		if want := `git ["status" "--porcelain"] has no scripted reply`; len(f.said) != 1 || f.said[0] != want {
			t.Errorf("unscripted status failed the test with %q, want %q", f.said, want)
		}
	})
}
