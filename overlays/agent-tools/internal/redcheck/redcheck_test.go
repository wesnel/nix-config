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

// {packages} is the test files' directories, each once, sorted, relative
// to the top of the checkout and quoted for sh.
func TestPackages(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		files []string
		want  string
	}{
		{"the top", []string{"calc_test.go"}, `'.'`},
		{"each directory once", []string{"b/x_test.go", "a/b/y_test.go", "b/z_test.go", "w_test.go"}, `'.' './a/b' './b'`},
		{"a quote", []string{"it's/x_test.go"}, `'./it'\''s'`},
		{"a fixture names the package above its testdata", []string{"p/testdata/in/x.txt", "testdata/y.txt"}, `'.' './p'`},
		{"the outermost testdata", []string{"a/testdata/b/testdata/c.txt"}, `'./a'`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := Suite{Test: "go test {packages}", Build: "go vet {packages} && go vet {packages}"}.withPackages(c.files)
			if s.Test != "go test "+c.want || s.Build != "go vet "+c.want+" && go vet "+c.want {
				t.Errorf("test %q, build %q, want %s", s.Test, s.Build, c.want)
			}
		})
	}
}

const (
	parentID = "65466ef3987feacd87816cacc0b4860d5e7572f5"
	commitID = "7fe69db7736739fb1a5898367c264a3b490eb5ad"
)

// change is HEAD, commitID, as git answers for it: the paths it changes
// from its parent, parentID; those of them the suite's test file globs
// select; and those of the selected it deletes.
type change struct {
	changed, tests, deleted []string
}

// nulled is git's -z list of paths: each followed by a NUL.
func nulled(paths []string) string {
	var s strings.Builder
	for _, p := range paths {
		s.WriteString(p + "\x00")
	}
	return s.String()
}

// check runs Do on HEAD of /repo, the change, with suite. git answers as
// 2.56.0 did a repository of that change, whose git directory cannot be
// written, as in Claude Code's sandbox. Do makes its checkouts under
// TMPDIR, and the commands run in those directories, which no git fills.
// In place of the tree checkout writes, checking the commit out there
// writes a file named fixed, which a test command reads as the change being
// there, once the checkout's alternates file names the repository's
// objects. Do leaves nothing in TMPDIR.
func (c change) check(t *testing.T, suite Suite) *Result {
	t.Helper()
	common, tmp := t.TempDir(), t.TempDir()
	if err := os.Chmod(common, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(common, 0o755) }) //nolint:errcheck,gosec // lets TempDir's cleanup remove it
	diff := []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff"}
	script := gittest.Script(t,
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: common + "\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: commitID + "\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "log", "-1", "--format=%P%n%s", commitID}, Stdout: parentID + "\nChange it\n"},
		// The suite's globs follow --; the longest prefix comes first.
		gittest.Reply{Args: append(slices.Clone(diff), "--diff-filter=D", parentID, commitID, "--"), Stdout: nulled(c.deleted)},
		gittest.Reply{Args: append(slices.Clone(diff), parentID, commitID, "--"), Stdout: nulled(c.tests)},
		gittest.Reply{Args: append(slices.Clone(diff), parentID, commitID), Stdout: nulled(c.changed)},
		// A SHA-256 repository, whose objects only a SHA-256 checkout reads.
		gittest.Reply{Args: []string{"-C", common, "rev-parse", "--show-object-format"}, Stdout: "sha256\n"},
		gittest.Reply{Args: []string{"-C", "WT", "init", "--object-format=sha256", "--quiet"}},
		gittest.Reply{Args: []string{"-C", "WT", "restore", "--source", commitID, "--staged", "--worktree", "--"}},
		gittest.Reply{Args: []string{"-C", "WT", "checkout", "--quiet", "--force", "--detach"}},
		gittest.Reply{Args: []string{"-C", "WT", "clean", "-ffdxq"}},
	)
	worktrees := filepath.Join(tmp, "red-check-")
	answer := func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
		if len(args) > 1 && args[0] == "-C" && strings.HasPrefix(args[1], worktrees) {
			wt := args[1]
			args = append([]string{"-C", "WT"}, args[2:]...)
			// The checkout finds the commit only through an alternates
			// file naming the repository's objects.
			alternates, _ := os.ReadFile(filepath.Join(wt, ".git", "objects", "info", "alternates"))
			if slices.Equal(args[2:], []string{"checkout", "--quiet", "--force", "--detach", commitID}) &&
				string(alternates) == filepath.Join(common, "objects")+"\n" {
				write(t, wt, "fixed", "")
			}
		}
		return script(dir, environ, stdin, args)
	}
	ctx := env.With(t.Context(), env.From(t.Context()).Set("TMPDIR="+tmp))
	r, err := Do(git.Fake(ctx, answer), "HEAD", Options{Dir: "/repo", Suites: []Suite{suite}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Commits) != 1 {
		t.Fatalf("%d commits checked, want 1", len(r.Commits))
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("TMPDIR holds %d entries after Do, want none", len(left))
	}
	return r
}

// packaged is a suite whose commands say the {packages} they are given; its
// tests fail without the change and pass with it.
var packaged = Suite{Name: "go", Test: "echo test {packages}; test -e fixed", Build: "echo build {packages}", TestFiles: goTests}

func TestVerdict(t *testing.T) {
	t.Parallel()

	// A suite whose commands name {packages} runs only the directories of
	// the test files the commit changes, so a package elsewhere that fails
	// either way leaves the verdict alone; and a test file the commit
	// deletes asserts nothing in either run, so its directory is left out,
	// even one the commit removes. A fixture under testdata belongs to the
	// package above it, and counts as a test file: where it is a commit's
	// only test file, the commit is still checked.
	for _, c := range []struct {
		name     string
		change   change
		packages string
	}{
		{"a package outside the change", change{
			changed: []string{"calc.go", "calc_test.go"},
			tests:   []string{"calc_test.go"},
		}, "."},
		{"a package the change removes", change{
			changed: []string{"a/a.go", "a/a_test.go", "calc.go", "calc_test.go"},
			tests:   []string{"a/a_test.go", "calc_test.go"},
			deleted: []string{"a/a_test.go"},
		}, "."},
		{"a fixture the change adds", change{
			changed: []string{"calc.go", "calc_test.go", "testdata/sums.txt"},
			tests:   []string{"calc_test.go", "testdata/sums.txt"},
		}, "."},
		{"a fixture the change changes", change{
			changed: []string{"p/p.go", "p/testdata/cases.txt"},
			tests:   []string{"p/testdata/cases.txt"},
		}, "./p"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := c.change.check(t, packaged)
			check := r.Commits[0]
			if check.Verdict != FailsAsAsserted || r.Exit() != ExitProven || len(check.Suites) != 1 {
				t.Fatalf("verdict %s (%q), exit %d, suites %+v", check.Verdict, check.Why, r.Exit(), check.Suites)
			}
			s := check.Suites[0]
			if !slices.Equal(s.TestFiles, c.change.tests) {
				t.Errorf("test files %q, want %q", s.TestFiles, c.change.tests)
			}
			for run, got := range map[string]*Run{"build": s.Build, "test": s.Without, "test with the change": s.With} {
				want := strings.Fields(run)[0] + " " + c.packages
				if got == nil || got.Output != want {
					t.Errorf("%s ran %+v, want output %q", run, got, want)
				}
			}
		})
	}

	// Where the commit deletes every test file a suite selects, {packages}
	// names nothing, so a suite whose commands hold it gives no verdict
	// rather than run what the commit did not change.
	t.Run("every test file the change deletes", func(t *testing.T) {
		t.Parallel()
		deletes := change{
			changed: []string{"a/a.go", "a/a_test.go"},
			tests:   []string{"a/a_test.go"},
			deleted: []string{"a/a_test.go"},
		}
		for name, suite := range map[string]Suite{
			"in both commands":     packaged,
			"in the test command":  {Name: "go", Test: packaged.Test, TestFiles: goTests},
			"in the build command": {Name: "go", Test: "echo test; test -e fixed", Build: packaged.Build, TestFiles: goTests},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := deletes.check(t, suite)
				// The explanation names the deletion, not only an unchanged test.
				if c := r.Commits[0]; len(c.Suites) != 0 || c.Verdict != NoTestFiles || r.Exit() != ExitUnproven ||
					!strings.Contains(c.Why, "deletes") {
					t.Errorf("verdict %s (%q), exit %d, suites %+v", c.Verdict, c.Why, r.Exit(), c.Suites)
				}
			})
		}
		// A suite without {packages} runs the commit, the deleted test file
		// among its test files.
		t.Run("without {packages}", func(t *testing.T) {
			t.Parallel()
			r := deletes.check(t, Suite{Name: "go", Test: "test -e fixed", Build: "true", TestFiles: goTests})
			c := r.Commits[0]
			if c.Verdict != FailsAsAsserted || len(c.Suites) != 1 || !slices.Equal(c.Suites[0].TestFiles, []string{"a/a_test.go"}) {
				t.Errorf("verdict %s (%q), suites %+v", c.Verdict, c.Why, c.Suites)
			}
		})
	})

	// A commit that changes no suite's test files says so.
	t.Run("no test files", func(t *testing.T) {
		t.Parallel()
		r := change{changed: []string{"calc.go"}}.check(t, packaged)
		c := r.Commits[0]
		if c.Verdict != NoTestFiles || r.Exit() != ExitUnproven || len(c.Suites) != 0 ||
			c.Why != "no test files changed, or the commit deletes every test file of each suite whose commands hold {packages}" {
			t.Errorf("verdict %s (%q), exit %d, suites %+v", c.Verdict, c.Why, r.Exit(), c.Suites)
		}
	})
}

// Scratch repositories go under the context's TMPDIR, else /tmp.
func TestScratchParent(t *testing.T) {
	t.Parallel()
	t.Run("TMPDIR", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if got := scratchParent(env.With(t.Context(), env.New(dir, "TMPDIR="+dir))); got != dir {
			t.Errorf("scratchParent = %q, want %q", got, dir)
		}
	})
	t.Run("no TMPDIR", func(t *testing.T) {
		t.Parallel()
		if got := scratchParent(env.With(t.Context(), env.New(t.TempDir()))); got != "/tmp" {
			t.Errorf("scratchParent = %q, want /tmp", got)
		}
	})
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
			diff := []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff"}
			// The diff of the test files comes before that of every file:
			// Script answers with the first reply whose args begin the
			// command's, and the second's args begin the first's.
			ctx := git.Fake(env.With(t.Context(), env.New(t.TempDir())), gittest.Script(t,
				gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
				gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: "/repo/.git\n"},
				gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: commit + "\n"},
				gittest.Reply{Args: []string{"-C", "/repo", "log", "-1", "--format=%P%n%s", commit}, Stdout: parent + "\n" + c.subject + "\n"},
				gittest.Reply{Args: append(slices.Clone(diff), "--diff-filter=D", parent, commit, "--", ":(glob)**/*_test.go")},
				gittest.Reply{Args: append(slices.Clone(diff), parent, commit, "--", ":(glob)**/*_test.go")},
				gittest.Reply{Args: append(slices.Clone(diff), parent, commit), Stdout: "parser.go\x00"},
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
