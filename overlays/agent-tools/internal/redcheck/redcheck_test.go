package redcheck

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

const (
	goTest = "go test ./..."
	goVet  = "go vet ./..."
)

var goTests = []string{"**/*_test.go"}

// goSuite is the module's Go tests as the one suite, with build as its
// build command.
func goSuite(build string) []Suite {
	return []Suite{{Name: "go", Test: goTest, Build: build, TestFiles: goTests}}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Two suites are equal only where every field is.
func TestSuiteEqual(t *testing.T) {
	s := Suite{Name: "go", Test: goTest, Build: goVet, TestFiles: []string{"a", "b"}}
	if !s.Equal(Suite{Name: "go", Test: goTest, Build: goVet, TestFiles: []string{"a", "b"}}) {
		t.Error("a copy is not equal")
	}
	for name, o := range map[string]Suite{
		"name":       {Name: "sh", Test: goTest, Build: goVet, TestFiles: []string{"a", "b"}},
		"test":       {Name: "go", Test: "true", Build: goVet, TestFiles: []string{"a", "b"}},
		"build":      {Name: "go", Test: goTest, TestFiles: []string{"a", "b"}},
		"test files": {Name: "go", Test: goTest, Build: goVet, TestFiles: []string{"b", "a"}},
	} {
		if s.Equal(o) {
			t.Errorf("another %s is equal", name)
		}
	}
}

// A range's exit status is the one its worst commit's verdict calls for,
// as a commit's verdict is its worst suite's: the two rank verdicts alike,
// in any order.
func TestRanking(t *testing.T) {
	verdicts := []string{FailsAsAsserted, FailsWithoutChange, FailsToBuildWithoutChange, PassesWithoutChange,
		FailsWithChange, NoTestFiles, NoCodeChange}
	for _, a := range verdicts {
		for _, b := range verdicts {
			r := &Result{Commits: []*Check{{Verdict: a}, {Verdict: b}}}
			w := Worst([]*SuiteCheck{{Verdict: a}, {Verdict: b}})
			if r.Exit() != Exit(w) {
				t.Errorf("%s then %s: the range exits %d, the worst suite %s calls for %d", a, b, r.Exit(), w, Exit(w))
			}
		}
	}
	mixed := &Result{Commits: []*Check{{Verdict: NoTestFiles}, {Verdict: PassesWithoutChange}, {Verdict: FailsAsAsserted}}}
	if mixed.Exit() != ExitDisproven {
		t.Errorf("exit 4, then 3, then 0: %d, want 3", mixed.Exit())
	}
}

// A commit's subject is reported as git log prints it, without the
// whitespace that ends it. git answers for a commit with one parent that
// changes no test file, so red-check reports it without building anything.
func TestSubject(t *testing.T) {
	const (
		commit = "917e48ce76508b6a95fd98a4949174187df371c7"
		parent = "08665511b39e8b1c2a8f4d0e6b7c5a3f1e2d9c4b"
	)
	for _, c := range []struct{ name, subject, want string }{
		{"a plain subject", "Add the parser", "Add the parser"},
		{"a subject ending in whitespace", "Add the parser  ", "Add the parser"},
		{"a subject starting with whitespace", " Add the parser", " Add the parser"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			diff := []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", parent, commit}
			// The filtered diff comes first: Script answers with the first
			// reply whose args begin the command's, and the unfiltered
			// diff's args begin the filtered one's.
			ctx := git.Fake(env.With(t.Context(), env.New(t.TempDir())), gittest.Script(t,
				gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
				gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: "/repo/.git\n"},
				gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: commit + "\n"},
				gittest.Reply{Args: []string{"-C", "/repo", "log", "-1", "--format=%P%n%s", commit}, Stdout: parent + "\n" + c.subject + "\n"},
				gittest.Reply{Args: append(slices.Clone(diff), "--", ":(glob)**/*_test.go")},
				gittest.Reply{Args: diff, Stdout: "parser.go\x00"},
			))
			r, err := Do(ctx, "HEAD", Options{Dir: "/repo", Suites: goSuite("")})
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Commits) != 1 {
				t.Fatalf("%d commits; want 1", len(r.Commits))
			}
			if got := r.Commits[0].Subject; got != c.want {
				t.Errorf("subject %q; want %q", got, c.want)
			}
			if got := r.Commits[0].Verdict; got != NoTestFiles {
				t.Errorf("verdict %s; want %s", got, NoTestFiles)
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	// refused fails t unless err is a refusal saying each of says.
	refused := func(t *testing.T, err error, says ...string) {
		t.Helper()
		if r := (refusal.Refusal{}); !errors.As(err, &r) {
			t.Fatalf("%v, not a refusal", err)
		}
		for _, s := range says {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("the refusal does not say %q: %v", s, err)
			}
		}
	}

	// Each refusal names the suite and what it lacks, before git runs:
	// git is answered for no command.
	for _, c := range []struct {
		name   string
		suites []Suite
		says   []string
	}{
		{"no suites", nil, []string{"no test suites"}},
		{"no test command", []Suite{{Name: "go", TestFiles: goTests}}, []string{`"go"`, "no test command"}},
		{"no test files", []Suite{{Name: "go", Test: goTest}}, []string{`"go"`, "no test file globs"}},
		{"an empty test file glob", []Suite{{Name: "go", Test: goTest, TestFiles: []string{""}}}, []string{`"go"`, "empty test file glob"}},
		{"no name", []Suite{{Test: goTest, TestFiles: goTests}}, []string{"suite 1", "no name"}},
		{"two of one name", []Suite{goSuite("")[0], {Name: "go", Test: "true", TestFiles: []string{"*.sh"}}},
			[]string{"suite 2", `"go"`, "suite 1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Do(git.Fake(t.Context(), gittest.Script(t)), "HEAD", Options{Dir: "/repo", Suites: c.suites})
			refused(t, err, c.says...)
		})
	}

	// git answers as 2.56.0 did a repository whose HEAD is its root commit:
	// an empty line of parents, then the subject. A subject of one word or
	// several must not be read as parents, so the commit is refused as a root
	// commit, never as a merge or tested against its subject's words.
	const root = "917e48ce76508b6a95fd98a4949174187df371c7"
	found := []gittest.Reply{
		{Args: []string{"-C", "/repo", "rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
		{Args: []string{"-C", "/repo", "rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: "/repo/.git\n"},
		{Args: []string{"-C", "/repo", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: root + "\n"},
	}
	for _, c := range []struct{ name, log string }{
		{"root commit with an empty message", "\n\n"},
		{"root commit with a one-word subject", "\nInitial\n"},
		{"root commit with a subject of several words", "\nAdd the parser\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			log := gittest.Reply{Args: []string{"-C", "/repo", "log", "-1", "--format=%P%n%s", root}, Stdout: c.log}
			ctx := git.Fake(t.Context(), gittest.Script(t, append(slices.Clone(found), log)...))
			_, err := Do(ctx, "HEAD", Options{Dir: "/repo", Suites: goSuite("")})
			refused(t, err, "is a root commit")
		})
	}

	// --fixups picks fixups out of a range, so it is refused before the
	// commit is looked up.
	t.Run("--fixups without a range", func(t *testing.T) {
		t.Parallel()
		ctx := git.Fake(t.Context(), gittest.Script(t, found[:2]...))
		_, err := Do(ctx, "HEAD", Options{Dir: "/repo", Suites: goSuite(""), Fixups: true})
		refused(t, err, "--fixups")
	})
}
