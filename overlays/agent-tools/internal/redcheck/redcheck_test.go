package redcheck

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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

// check runs Do on HEAD of /repo, the change, with suite, as do does, git
// adding each worktree it is asked for.
func (c change) check(t *testing.T, suite Suite) *Result {
	t.Helper()
	r, err := c.do(t, suite, t.TempDir(), inTmp(t, t.TempDir()), gittest.Reply{Args: []string{"-C", "/repo", "worktree", "add", "--quiet", "--detach"}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Commits) != 1 {
		t.Fatalf("%d commits checked, want 1", len(r.Commits))
	}
	return r
}

// inTmp is an Env of the test's own, in a directory of its own, whose
// $TMPDIR is tmp and whose $PATH, where the suites' commands find sh, is
// the test's.
func inTmp(t *testing.T, tmp string) env.Env {
	t.Helper()
	return env.New(t.TempDir(), "PATH="+os.Getenv("PATH"), "TMPDIR="+tmp)
}

// do runs Do on HEAD of /repo, the change, with suite, in e. git answers
// as 2.56.0 did a repository of that change, from common, a git directory
// the test makes, since Do adds its worktrees there, add being its answer
// to adding one; the commands run in those directories, or in the shared
// clones Do makes under e's $TMPDIR, which no git fills. In place of the
// tree checkout writes, checking the commit out there writes a file named
// fixed, which a test command reads as the change being there. opts gives
// Do's other options, such as named checks, which run at the change;
// over's replies answer before the usual ones, as gittest.Over says.
func (c change) do(t *testing.T, suite Suite, common string, e env.Env, add gittest.Reply, opts Options, over ...gittest.Reply) (*Result, error) {
	t.Helper()
	diff := []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff"}
	clone := []string{"-C", "/repo", "clone", "--quiet", "--shared", "--no-checkout", "--", common}
	script := gittest.Script(t, gittest.Over(over, []gittest.Reply{
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: common + "\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: commitID + "\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "rev-parse", "--verify", "--end-of-options", "HEAD^^{commit}"}, Stdout: parentID + "\n"},
		gittest.Reply{Args: []string{"-C", "/repo", "log", "-1", "--format=%P%n%s", commitID}, Stdout: parentID + "\nChange it\n"},
		// The suite's globs follow --; the longest prefix comes first.
		gittest.Reply{Args: append(slices.Clone(diff), "--diff-filter=D", parentID, commitID, "--"), Stdout: nulled(c.deleted)},
		gittest.Reply{Args: append(slices.Clone(diff), parentID, commitID, "--"), Stdout: nulled(c.tests)},
		gittest.Reply{Args: append(slices.Clone(diff), parentID, commitID), Stdout: nulled(c.changed)},
		add,
		gittest.Reply{Args: []string{"-C", "/repo", "worktree", "remove", "--force", "--force"}},
		gittest.Reply{Args: clone},
		gittest.Reply{Args: []string{"-C", "WT", "rev-parse", "--path-format=absolute", "--git-dir"}, Stdout: common + "/worktrees/wt\n"},
		gittest.Reply{Args: []string{"-C", "WT", "restore", "--source", commitID, "--staged", "--worktree", "--"}},
		gittest.Reply{Args: []string{"-C", "WT", "checkout", "--quiet", "--detach", parentID}},
		gittest.Reply{Args: []string{"-C", "WT", "checkout", "--quiet", "--detach", commitID}},
		gittest.Reply{Args: []string{"-C", "WT", "checkout", "--quiet", "--force", "--detach", commitID}},
		gittest.Reply{Args: []string{"-C", "WT", "clean", "-ffdxq"}},
	})...)
	// The directories git added a worktree in or cloned into: a command
	// naming any other is unscripted.
	var checkouts []string
	answer := func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
		if len(args) > 1 && args[0] == "-C" && slices.Contains(checkouts, args[1]) {
			wt := args[1]
			args = append([]string{"-C", "WT"}, args[2:]...)
			if slices.Equal(args[2:], []string{"checkout", "--quiet", "--force", "--detach", commitID}) {
				write(t, wt, "fixed", "")
			}
		}
		out, stderr, code := script(dir, environ, stdin, args)
		switch {
		case code != 0:
		case len(args) > len(add.Args) && slices.Equal(args[:len(add.Args)], add.Args):
			checkouts = append(checkouts, args[len(args)-2])
		case len(args) > len(clone) && slices.Equal(args[:len(clone)], clone):
			checkouts = append(checkouts, args[len(args)-1])
		}
		return out, stderr, code
	}
	opts.Dir, opts.Suites = "/repo", []Suite{suite}
	return Do(git.Fake(env.With(t.Context(), e), answer), "HEAD", opts)
}

// lock makes common's worktrees directory one git cannot write, as Claude
// Code's sandbox keeps it.
func lock(t *testing.T, common string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes a directory its mode keeps others from")
	}
	if err := os.Mkdir(filepath.Join(common, "worktrees"), 0o555); err != nil {
		t.Fatal(err)
	}
}

// unkeep makes each directory glob matches writable when the test ends, so
// that its temporary directories can be removed.
func unkeep(t *testing.T, glob string) {
	t.Helper()
	t.Cleanup(func() {
		kept, _ := filepath.Glob(glob)
		for _, k := range kept {
			os.Chmod(k, 0o755)
		}
	})
}

// Each checkout is a worktree in the git directory; where git cannot write
// that, a shared clone under $TMPDIR, which is removed afterwards. The
// result says which, and why it fell back.
func TestCheckout(t *testing.T) {
	t.Parallel()
	fixes := change{changed: []string{"calc.go", "calc_test.go"}, tests: []string{"calc_test.go"}}
	add := gittest.Reply{Args: []string{"-C", "/repo", "worktree", "add", "--quiet", "--detach"}}
	refused := func(common string) gittest.Reply {
		r := add
		r.Code = 128
		r.Stderr = "fatal: could not create directory of '" + common + "/worktrees/wt': Operation not permitted\n"
		return r
	}
	for _, c := range []struct {
		name   string
		locked bool
		add    func(common string) gittest.Reply
		want   string
	}{
		{"a writable git directory", false, func(string) gittest.Reply { return add }, `{"method":"worktree"}`},
		{"an unwritable worktrees directory", true, refused, `{"method":"shared-clone","reason":`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			common, tmp := t.TempDir(), t.TempDir()
			if c.locked {
				lock(t, common)
			}
			r, err := fixes.do(t, packaged, common, inTmp(t, tmp), c.add(common), Options{})
			if err != nil {
				t.Fatal(err)
			}
			if v := r.Commits[0].Verdict; v != FailsAsAsserted {
				t.Errorf("verdict %s, want %s", v, FailsAsAsserted)
			}
			out, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), `"checkout":`+c.want) {
				t.Errorf("result %s, want its checkout to begin %s", out, c.want)
			}
			if c.locked && !strings.Contains(string(out), "Operation not permitted") {
				t.Errorf("result %s, want git's error as the reason", out)
			}
			if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
				t.Errorf("$TMPDIR holds %v (%v) afterwards, want nothing", left, err)
			}
		})
	}

	// A clone is a directory of its own directly in $TMPDIR, so one that
	// another user made there first, as /tmp/red-check can be where
	// $TMPDIR is unset, never holds it.
	t.Run("a red-check directory already in $TMPDIR", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		lock(t, common)
		if err := os.Mkdir(filepath.Join(tmp, "red-check"), 0o777); err != nil {
			t.Fatal(err)
		}
		where := Suite{Name: "go", Test: "pwd -P; test -e fixed", Build: "true", TestFiles: goTests}
		r, err := fixes.do(t, where, common, inTmp(t, tmp), refused(common), Options{})
		if err != nil {
			t.Fatal(err)
		}
		want, err := filepath.EvalSymlinks(tmp)
		if err != nil {
			t.Fatal(err)
		}
		s := r.Commits[0].Suites[0]
		if got := filepath.Dir(strings.TrimSpace(s.Without.Output)); got != want {
			t.Errorf("tests ran in %q, want a directory in %s", s.Without.Output, want)
		}
	})

	// A relative $TMPDIR is the Env's directory's, never the caller's
	// working directory's, which may be the worktree under test.
	t.Run("a relative $TMPDIR", func(t *testing.T) {
		t.Parallel()
		common, dir := t.TempDir(), t.TempDir()
		lock(t, common)
		if err := os.Mkdir(filepath.Join(dir, "tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
		where := Suite{Name: "go", Test: "pwd -P; test -e fixed", Build: "true", TestFiles: goTests}
		e := env.New(dir, "PATH="+os.Getenv("PATH"), "TMPDIR=tmp")
		r, err := fixes.do(t, where, common, e, refused(common), Options{})
		if err != nil {
			t.Fatal(err)
		}
		want, err := filepath.EvalSymlinks(filepath.Join(dir, "tmp"))
		if err != nil {
			t.Fatal(err)
		}
		s := r.Commits[0].Suites[0]
		if got := filepath.Dir(strings.TrimSpace(s.Without.Output)); got != want {
			t.Errorf("tests ran in %q, want a directory in %s", s.Without.Output, want)
		}
	})

	// A relative $TMPDIR not made yet is not made in the Env's directory,
	// which may be the caller's worktree: there is nowhere to clone.
	t.Run("a relative $TMPDIR not made yet", func(t *testing.T) {
		t.Parallel()
		common, dir := t.TempDir(), t.TempDir()
		lock(t, common)
		e := env.New(dir, "PATH="+os.Getenv("PATH"), "TMPDIR=not/yet")
		_, err := fixes.do(t, packaged, common, e, refused(common), Options{})
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("error %v, want no $TMPDIR", err)
		}
		if made, err := os.ReadDir(dir); err != nil || len(made) != 0 {
			t.Errorf("the Env's directory holds %v (%v), want nothing", made, err)
		}
	})

	// An absolute $TMPDIR not made yet is made, its directories for its
	// owner alone, and the clone made in it.
	t.Run("a $TMPDIR not made yet", func(t *testing.T) {
		t.Parallel()
		common := t.TempDir()
		lock(t, common)
		tmp := filepath.Join(t.TempDir(), "not", "yet")
		where := Suite{Name: "go", Test: "pwd -P; test -e fixed", Build: "true", TestFiles: goTests}
		r, err := fixes.do(t, where, common, inTmp(t, tmp), refused(common), Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, made := range []string{filepath.Dir(tmp), tmp} {
			info, err := os.Stat(made)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0o700 {
				t.Errorf("%s has mode %#o, want 0700", made, mode)
			}
		}
		want, err := filepath.EvalSymlinks(tmp)
		if err != nil {
			t.Fatal(err)
		}
		s := r.Commits[0].Suites[0]
		if got := filepath.Dir(strings.TrimSpace(s.Without.Output)); got != want {
			t.Errorf("tests ran in %q, want a directory in %s", s.Without.Output, want)
		}
	})

	// A failure with the git directory writable is not the sandbox's, and
	// a clone would hide it.
	t.Run("another failure", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		fails := add
		fails.Code, fails.Stderr = 128, "fatal: invalid reference: "+parentID+"\n"
		_, err := fixes.do(t, packaged, common, inTmp(t, tmp), fails, Options{})
		if err == nil || !strings.Contains(err.Error(), "invalid reference") {
			t.Errorf("error %v, want git's", err)
		}
		if made, err := os.ReadDir(tmp); err != nil || len(made) != 0 {
			t.Errorf("$TMPDIR holds %v (%v), want no clone", made, err)
		}
	})

	// stuck's tests leave keep, a directory none can remove until unkeep
	// makes it writable again.
	stuck := Suite{Name: "go", Test: "mkdir -p keep/x && chmod 555 keep && test -e fixed", Build: "true", TestFiles: goTests}

	// A clone left behind is an error, not a result: its runs could have
	// read what it still holds.
	t.Run("a clone that cannot be removed", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		lock(t, common)
		unkeep(t, filepath.Join(tmp, "red-check-*", "keep"))
		r, err := fixes.do(t, stuck, common, inTmp(t, tmp), refused(common), Options{})
		if err == nil || !strings.Contains(err.Error(), "keep") {
			t.Errorf("result %+v, error %v, want the failure to remove keep", r, err)
		}
	})

	// A clone left behind is named even where the check failed first.
	t.Run("a clone that cannot be removed after an earlier error", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		lock(t, common)
		unkeep(t, filepath.Join(tmp, "red-check-*", "keep"))
		killed := Options{Checks: []NamedCheck{{Name: "lint", Command: "mkdir -p keep/x && chmod 555 keep && kill -9 $$"}}}
		_, err := fixes.do(t, packaged, common, inTmp(t, tmp), refused(common), killed)
		if err == nil || !strings.Contains(err.Error(), "signal") || !strings.Contains(err.Error(), "keep") {
			t.Errorf("error %v, want the signal and the failure to remove keep", err)
		}
	})

	// A worktree git cannot remove is left as git's record of it says, as
	// it was before shared clones: the result stands.
	t.Run("a worktree that cannot be removed", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root removes a directory its mode keeps others from")
		}
		common, tmp := t.TempDir(), t.TempDir()
		kept := filepath.Join(common, "red-check", "*", "keep")
		unkeep(t, kept)
		remove := gittest.Reply{Args: []string{"-C", "/repo", "worktree", "remove", "--force", "--force"}, Code: 128, Stderr: "fatal: cannot remove\n"}
		r, err := fixes.do(t, stuck, common, inTmp(t, tmp), add, Options{}, remove)
		if err != nil {
			t.Fatal(err)
		}
		if v := r.Commits[0].Verdict; v != "fails-as-asserted" {
			t.Errorf("verdict %s, want fails-as-asserted", v)
		}
		if left, _ := filepath.Glob(kept); len(left) != 1 {
			t.Errorf("worktrees left %v, want the one holding keep", left)
		}
	})

	// A sandbox can keep git from making the worktrees directory in a git
	// directory it otherwise lets git write, which no file mode can show:
	// mkdir stands in for that sandbox.
	t.Run("no worktrees directory and none allowed", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		denied := func(path string, _ os.FileMode) error {
			return &fs.PathError{Op: "mkdir", Path: path, Err: syscall.EPERM}
		}
		r, err := fixes.do(t, packaged, common, inTmp(t, tmp), refused(common), Options{mkdir: denied})
		if err != nil {
			t.Fatal(err)
		}
		if m := r.Checkout; m == nil || m.Method != "shared-clone" {
			t.Errorf("checkout %+v, want shared-clone", m)
		}
	})

	// A worktrees directory another git makes first is as writable as
	// its mode says, and this one's failure is not the sandbox's.
	t.Run("a worktrees directory another git made", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		raced := func(path string, mode os.FileMode) error {
			if err := os.Mkdir(path, mode); err != nil {
				return err
			}
			return &fs.PathError{Op: "mkdir", Path: path, Err: syscall.EEXIST}
		}
		_, err := fixes.do(t, packaged, common, inTmp(t, tmp), refused(common), Options{mkdir: raced})
		if err == nil || !strings.Contains(err.Error(), "could not create directory") {
			t.Errorf("error %v, want git's", err)
		}
		if made, err := os.ReadDir(tmp); err != nil || len(made) != 0 {
			t.Errorf("$TMPDIR holds %v (%v), want no clone", made, err)
		}
	})

	// One another git made and removed again, as its own check of whether
	// it could, was made.
	t.Run("a worktrees directory another git made and removed", func(t *testing.T) {
		t.Parallel()
		common, tmp := t.TempDir(), t.TempDir()
		gone := func(path string, _ os.FileMode) error {
			return &fs.PathError{Op: "mkdir", Path: path, Err: syscall.EEXIST}
		}
		_, err := fixes.do(t, packaged, common, inTmp(t, tmp), refused(common), Options{mkdir: gone})
		if err == nil || !strings.Contains(err.Error(), "could not create directory") {
			t.Errorf("error %v, want git's", err)
		}
		if made, err := os.ReadDir(tmp); err != nil || len(made) != 0 {
			t.Errorf("$TMPDIR holds %v (%v), want no clone", made, err)
		}
	})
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
