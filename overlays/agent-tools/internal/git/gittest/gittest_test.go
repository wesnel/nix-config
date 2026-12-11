package gittest

import (
	"fmt"
	"os"
	"slices"
	"strings"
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

	t.Run("a reply an earlier one shadows fails the test", func(t *testing.T) {
		t.Parallel()
		f := &failures{TB: t}
		Script(f,
			Reply{Args: []string{"rev-parse"}, Stdout: "first\n"},
			Reply{Args: []string{"status"}},
			Reply{Args: []string{"rev-parse", "HEAD"}, Stdout: head + "\n"},
		)
		if len(f.said) != 1 || !strings.Contains(f.said[0], `["rev-parse" "HEAD"]`) || !strings.Contains(f.said[0], `["rev-parse"] `) {
			t.Errorf("shadowed reply failed the test with %q, want one failure naming both replies", f.said)
		}
	})

	t.Run("a reply overriding a later one of the same args answers", func(t *testing.T) {
		t.Parallel()
		f := &failures{TB: t}
		answer := Script(f,
			Reply{Args: []string{"status"}, Code: 1},
			Reply{Args: []string{"status"}},
		)
		if _, _, code := answer("/repo", nil, nil, []string{"status", "--porcelain"}); code != 1 {
			t.Errorf("overridden status: code %d, want 1", code)
		}
		if len(f.said) != 0 {
			t.Errorf("an override failed the test: %q", f.said)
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

func TestOver(t *testing.T) {
	t.Parallel()
	args := func(replies []Reply) []string {
		var all []string
		for _, r := range replies {
			all = append(all, strings.Join(r.Args, " "))
		}
		return all
	}
	replies := Over(
		[]Reply{
			{Args: []string{"rev-parse", "--verify", "-q"}, Code: 1},
			{Args: []string{"status"}, Code: 1},
		},
		[]Reply{
			{Args: []string{"rev-parse", "--verify", "-q", "a.go^{commit}"}},
			{Args: []string{"status"}},
			{Args: []string{"rev-parse"}},
			{Args: []string{"diff"}},
		},
	)
	want := []string{"rev-parse --verify -q", "status", "rev-parse", "diff"}
	if got := args(replies); !slices.Equal(got, want) {
		t.Errorf("Over kept %q, want %q", got, want)
	}
	f := &failures{TB: t}
	Script(f, replies...)
	if len(f.said) != 0 {
		t.Errorf("a script of Over's replies failed the test: %q", f.said)
	}
}
