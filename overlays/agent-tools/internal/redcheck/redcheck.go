// Package redcheck runs named checks at a tip and checks that changed tests
// fail without their commit's other changes and pass with them.
package redcheck

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/redact"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Verdicts, one per checked commit.
const (
	// The tests fail without the change, the build command succeeding there,
	// and pass with it.
	FailsAsAsserted = "fails-as-asserted"
	// The tests fail without the change and pass with it, but with no build
	// command a build failure cannot be told from a failed assertion, so
	// this is no stronger than FailsToBuildWithoutChange.
	FailsWithoutChange = "fails-without-change"
	// The build command fails without the change: the tests need the new
	// code to build, which shows they use it, not that they check it.
	FailsToBuildWithoutChange = "fails-to-build-without-change"
	// The tests pass without the change, so they do not test it.
	PassesWithoutChange = "passes-without-change"
	// The tests fail at the commit itself.
	FailsWithChange = "fails-with-change"
	// The commit changes no suite's test files.
	NoTestFiles = "no-test-files"
	// The commit changes only test files, the suite's or another's, so
	// there is no change to test.
	NoCodeChange = "no-code-change"
)

// DefaultLines is how many lines of each run's output are kept.
const DefaultLines = 40

// OutputCap bounds each command's redacted output in bytes.
const OutputCap = 16 << 10

// Exit statuses for a completed check, worst verdict first.
const (
	ExitProven    = 0
	ExitDisproven = 3
	ExitUnproven  = 4
)

// Messages explains each verdict that is not a pass.
var Messages = map[string]string{
	PassesWithoutChange:       "the new tests do not test this change: they pass without it",
	FailsWithChange:           "the tests fail with the change",
	FailsToBuildWithoutChange: "the tests fail to build without the change, which is weaker evidence than a failed assertion",
	FailsWithoutChange:        "the tests fail without the change, but with no build command given that may be only a failure to build; pass --build or configure one",
	NoTestFiles:               "no test files changed, or the commit deletes every test file of each suite whose commands hold {packages}",
	NoCodeChange:              "only test files changed, so there is no change for them to test",
}

// Exit is the exit status a verdict calls for.
func Exit(verdict string) int {
	switch verdict {
	case FailsAsAsserted:
		return ExitProven
	case PassesWithoutChange, FailsWithChange:
		return ExitDisproven
	}
	return ExitUnproven
}

// Suite is one set of tests: a command and the files that hold its tests.
// A commit runs each suite whose test files it changes.
type Suite struct {
	// Name says which suite a result is of; it is unique among the suites.
	Name string `json:"name"`
	// Test is the test command, run with sh at the top of the checkout. A
	// check replaces each Packages in it and in Build with the directories
	// of the suite's test files the commit changes, so tests elsewhere that
	// fail either way leave the verdict alone.
	Test string `json:"test"`
	// Build, if set, is run where Test fails without the change, to tell a
	// build failure from a failed assertion.
	Build string `json:"build,omitempty"`
	// TestFiles are git pathspec globs (`:(glob)` magic) for files that
	// hold only tests, which a check copies whole.
	TestFiles []string `json:"testFiles,omitempty"`
	// InlineTestFiles are globs, as TestFiles are, for source files that
	// hold their own tests. A check copies only a file's tests onto the
	// parent's code, split by the file's extension (splitters), and
	// refuses an extension it cannot split.
	InlineTestFiles []string `json:"inlineTestFiles,omitempty"`
}

// Packages is the placeholder in a suite's Test and Build for the
// directories of its test files a commit changes and does not delete: each
// once, sorted, as ./DIR relative to the top of the checkout or . for the
// top itself, each quoted for sh, so Packages stands outside any quotes in
// the command. A file under a directory named testdata stands for the
// directory above the outermost one, the Go package that reads it. The
// paths are from the top, so a command that first changes directory cannot
// use them. A commit that deletes every test file of a suite whose commands
// hold Packages gets no verdict from that suite, which would otherwise run
// its commands with no directories.
const Packages = "{packages}"

func (s Suite) usesPackages() bool {
	return strings.Contains(s.Test, Packages) || strings.Contains(s.Build, Packages)
}

// withPackages is s with each Packages in its commands replaced by the
// directories of files, paths relative to the top of the checkout.
func (s Suite) withPackages(files []string) Suite {
	dirs := make([]string, 0, len(files))
	for _, f := range files {
		d := path.Dir(f)
		if parts := strings.Split(d, "/"); slices.Contains(parts, "testdata") {
			d = path.Join(".", path.Join(parts[:slices.Index(parts, "testdata")]...))
		}
		if d != "." {
			d = "./" + d
		}
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	for i, d := range dirs {
		dirs[i] = "'" + strings.ReplaceAll(d, "'", `'\''`) + "'"
	}
	list := strings.Join(dirs, " ")
	s.Test = strings.ReplaceAll(s.Test, Packages, list)
	s.Build = strings.ReplaceAll(s.Build, Packages, list)
	return s
}

// NamedCheck runs once at the reviewed tip, independently of test suites.
type NamedCheck struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

// CheckNamed refuses unnamed, duplicate or empty commands.
func CheckNamed(checks []NamedCheck) error {
	seen := map[string]bool{}
	for _, c := range checks {
		switch {
		case strings.TrimSpace(c.Name) == "":
			return refusal.New("a check has no name; ask the operator to give each check a unique name")
		case seen[c.Name]:
			return refusal.New("duplicate check name %q; ask the operator to give each check a unique name", c.Name)
		case strings.TrimSpace(c.Command) == "":
			return refusal.New("check %q has no command; ask the operator to give it a command", c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

// Equal reports whether s and o are the same suite, every field alike.
func (s Suite) Equal(o Suite) bool {
	return s.Name == o.Name && s.Test == o.Test && s.Build == o.Build && slices.Equal(s.TestFiles, o.TestFiles) &&
		slices.Equal(s.InlineTestFiles, o.InlineTestFiles)
}

// CheckSuites refuses suites that cannot run: none at all, or one without
// a name, a test command or test file globs, or with a name another has.
func CheckSuites(suites []Suite) error {
	if len(suites) == 0 {
		return refusal.New("no test suites are configured, so no test ran; pass `--test CMD --test-files GLOB`, or ask " +
			"the operator to set \"suites\" in the clone's agent settings, .git/info/agents.json")
	}
	seen := map[string]int{}
	for i, s := range suites {
		n := i + 1
		switch {
		case s.Name == "":
			return refusal.New("test suite %d has no name; give each suite a name of its own", n)
		case seen[s.Name] != 0:
			return refusal.New("test suite %d is named %q, as suite %d is; give each suite a name of its own", n, s.Name,
				seen[s.Name])
		case s.Test == "":
			return refusal.New("test suite %d, %q, has no test command; give it \"test\"", n, s.Name)
		case len(s.TestFiles) == 0 && len(s.InlineTestFiles) == 0:
			return refusal.New("test suite %d, %q, has no test file globs; give it \"testFiles\" or \"inlineTestFiles\"", n, s.Name)
		case slices.Contains(s.TestFiles, "") || slices.Contains(s.InlineTestFiles, ""):
			return refusal.New("test suite %d, %q, has an empty test file glob, which would match no file; remove it", n,
				s.Name)
		}
		seen[s.Name] = n
	}
	return nil
}

// Options says what to check and how.
type Options struct {
	// Dir is any directory in the repository; empty means the process's.
	Dir string
	// Suites are the tests to run, each where a commit changes its test
	// files; CheckSuites must accept them.
	Suites []Suite
	Checks []NamedCheck
	// Fixups keeps only a range's fixup!, amend! and squash! commits.
	Fixups bool
	// Lines is how much of the end of each run's output to keep; zero
	// means DefaultLines.
	Lines int
	// Log receives progress lines.
	Log io.Writer
}

// Run is one run of a command in the throwaway checkout.
type Run struct {
	Exit   int    `json:"exit"`
	Output string `json:"output"`
}

// SuiteCheck is the outcome of one suite for one commit.
type SuiteCheck struct {
	// Suite is the suite's name.
	Suite   string `json:"suite"`
	Verdict string `json:"verdict"`
	// Why says what a verdict other than fails-as-asserted lacks.
	Why string `json:"why,omitempty"`
	// TestFiles are the suite's test files the commit changes.
	TestFiles []string `json:"testFiles"`
	// Build is the build command without the change; Without and With are
	// the test command without and with it.
	Build   *Run `json:"buildWithoutChange,omitempty"`
	Without *Run `json:"withoutChange,omitempty"`
	With    *Run `json:"withChange,omitempty"`
}

// Check is the outcome for one commit.
type Check struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
	// Verdict is the worst of its suites' verdicts, the first suite's of
	// those as bad, or no-test-files where it changes no suite's test
	// files; Why is that verdict's.
	Verdict string `json:"verdict"`
	Why     string `json:"why,omitempty"`
	// Suites are the suites whose test files it changes, in the order the
	// result's suites give.
	Suites []*SuiteCheck `json:"suites"`
}

// Result holds per-commit test adequacy, oldest first, and named tip checks.
type Result struct {
	// Suites are the suites the check was given.
	Suites    []Suite    `json:"suites"`
	Commits   []*Check   `json:"commits"`
	TipChecks *TipChecks `json:"tipChecks,omitempty"`
}

// TipChecks records completed named commands at exact resolved endpoints.
type TipChecks struct {
	Base   string        `json:"base"`
	Tip    string        `json:"tip"`
	Checks []CheckResult `json:"checks"`
}

type CheckResult struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Run     *Run   `json:"run"`
}

// UnmarshalJSON requires a completed run; an omitted exit is not a pass.
func (c *CheckResult) UnmarshalJSON(data []byte) error {
	var raw struct {
		Name    string `json:"name"`
		Command string `json:"command"`
		Run     *struct {
			Exit   *int    `json:"exit"`
			Output *string `json:"output"`
		} `json:"run"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.Run == nil || raw.Run.Exit == nil || raw.Run.Output == nil || *raw.Run.Exit < 0 || *raw.Run.Exit > 255 {
		return fmt.Errorf("named check %q has no complete command result", raw.Name)
	}
	c.Name, c.Command = raw.Name, raw.Command
	c.Run = &Run{Exit: *raw.Run.Exit, Output: *raw.Run.Output}
	return nil
}

// worse reports whether verdict calls for a worse exit status than than
// does: disproven is worse than unproven, which is worse than proven.
func worse(verdict, than string) bool {
	rank := map[int]int{ExitProven: 0, ExitUnproven: 1, ExitDisproven: 2}
	return rank[Exit(verdict)] > rank[Exit(than)]
}

// Exit is 3 if any named check failed, otherwise the exit status of the
// worst test-adequacy verdict.
func (r *Result) Exit() int {
	if r.TipChecks != nil {
		for _, c := range r.TipChecks.Checks {
			if c.Run.Exit != 0 {
				return ExitDisproven
			}
		}
	}
	verdict := FailsAsAsserted
	for _, c := range r.Commits {
		if worse(c.Verdict, verdict) {
			verdict = c.Verdict
		}
	}
	return Exit(verdict)
}

// Do checks rev: a commit, against its parent, or a range A..B, each
// non-merge commit in it against its own parent, with each suite whose test
// files it changes. Named checks run once at the resolved tip independently
// of suites and Fixups, each in a fresh checkout. Completed failures do not
// stop later checks; execution errors return no result.
//
// Each suite of each commit is checked in its own detached checkout, a
// repository under ctx's TMPDIR that borrows the checked repository's
// objects, so nothing is written in the repository's git directory. The
// checkout is removed afterwards, also on error or when ctx is cancelled.
// No ref, index or file of the caller's worktrees is touched.
//
// git and the commands run in ctx's Env, from whose directory the
// repository is found where opts.Dir is "".
func Do(ctx context.Context, rev string, opts Options) (*Result, error) {
	if len(opts.Suites) > 0 || len(opts.Checks) == 0 {
		if err := CheckSuites(opts.Suites); err != nil {
			return nil, err
		}
	}
	if err := CheckNamed(opts.Checks); err != nil {
		return nil, err
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.Lines <= 0 {
		opts.Lines = DefaultLines
	}
	var top string
	var err error
	g := git.In(ctx)
	if opts.Dir != "" {
		top, err = g.Run("-C", opts.Dir, "rev-parse", "--show-toplevel")
	} else {
		top, err = g.Toplevel()
	}
	if err != nil {
		return nil, err
	}
	common, err := g.Run("-C", top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	// Once the repository is found, neither these tools' git nor the test
	// command may reach the caller's tree.
	ctx = env.With(ctx, env.From(ctx).Without(gitenv.Location...))
	commits, err := commitsOf(git.In(ctx), top, rev, opts.Fixups)
	if err != nil {
		return nil, err
	}
	result := &Result{Suites: opts.Suites, Commits: []*Check{}}
	if len(opts.Suites) == 0 {
		commits = nil
	}
	for _, c := range commits {
		check, err := checkCommit(ctx, top, common, c, opts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", short(c), err)
		}
		result.Commits = append(result.Commits, check)
	}
	if len(opts.Checks) > 0 {
		result.TipChecks, err = runChecks(ctx, top, common, rev, opts)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func runChecks(ctx context.Context, top, common, rev string, opts Options) (*TipChecks, error) {
	base, tip, ranged := strings.Cut(rev, "..")
	if !ranged {
		base, tip = rev+"^", rev
	}
	if base == "" || tip == "" || strings.HasPrefix(tip, ".") {
		return nil, refusal.New("named checks need a commit or BASE..TIP; pass an explicit range such as `origin/main..HEAD`")
	}
	resolve := func(ref string) (string, error) {
		return git.In(ctx).Run("-C", top, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	}
	var err error
	if base, err = resolve(base); err != nil {
		return nil, err
	}
	if tip, err = resolve(tip); err != nil {
		return nil, err
	}
	result := &TipChecks{Base: base, Tip: tip, Checks: []CheckResult{}}
	for _, check := range opts.Checks {
		fmt.Fprintf(opts.Log, "git-red-check: %s: check %s\n", short(tip), check.Name)
		out, err := runCheck(ctx, common, tip, check.Command, opts.Lines)
		if err != nil {
			return nil, fmt.Errorf("check %q: %w", check.Name, err)
		}
		result.Checks = append(result.Checks, CheckResult{Name: check.Name, Command: check.Command, Run: out})
	}
	return result, nil
}

func runCheck(ctx context.Context, common, tip, command string, lines int) (*Run, error) {
	wt, err := addScratch(ctx, common, tip)
	if err != nil {
		return nil, err
	}
	defer wt.remove()
	out, err := run(ctx, wt.path, command, lines)
	if err == nil && out.Exit < 0 {
		return nil, fmt.Errorf("command terminated by a signal")
	}
	return out, err
}

// Worst is the verdict of the worst of checks, by the exit status each
// calls for, the first of those as bad; no-test-files where there are none.
// It is a commit's verdict from its suites'.
func Worst(checks []*SuiteCheck) string {
	verdict := NoTestFiles
	for i, c := range checks {
		if i == 0 || worse(c.Verdict, verdict) {
			verdict = c.Verdict
		}
	}
	return verdict
}

// commitsOf lists the commits rev names, oldest first, with w's git.
func commitsOf(w git.Where, top, rev string, fixups bool) ([]string, error) {
	if !strings.Contains(rev, "..") {
		if fixups {
			return nil, refusal.New("--fixups picks the fixups out of a range, so it needs one; pass one such as `origin/main..HEAD`")
		}
		commit, err := w.Run("-C", top, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
		if err != nil {
			return nil, err
		}
		return []string{commit}, nil
	}
	out, err := w.Run("-C", top, "rev-list", "--reverse", "--no-merges", "--format=%H %s", "--end-of-options", rev)
	if err != nil {
		return nil, err
	}
	commits := []string{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" || strings.HasPrefix(line, "commit ") {
			continue
		}
		hash, subject, _ := strings.Cut(line, " ")
		if fixups && !isFixup(subject) {
			continue
		}
		commits = append(commits, hash)
	}
	return commits, nil
}

func isFixup(subject string) bool {
	for _, prefix := range []string{"fixup! ", "amend! ", "squash! "} {
		if strings.HasPrefix(subject, prefix) {
			return true
		}
	}
	return false
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

func checkCommit(ctx context.Context, top, common, commit string, opts Options) (*Check, error) {
	w := git.In(ctx)
	// Bytes, not Run: Run trims, and a root commit's parents line is empty,
	// so trimming would make its subject the parents.
	info, err := w.Bytes(nil, "-C", top, "log", "-1", "--format=%P%n%s", commit)
	if err != nil {
		return nil, err
	}
	line, subject, _ := strings.Cut(string(info), "\n")
	parents := strings.Fields(line)
	subject = strings.TrimRightFunc(subject, unicode.IsSpace)
	check := &Check{Commit: commit, Subject: subject, Suites: []*SuiteCheck{}}
	switch n := len(parents); {
	case n == 0:
		return nil, refusal.New("%s is a root commit, with no parent to test without it; "+
			"say in the report that its tests cannot be red-checked", short(commit))
	case n > 1:
		return nil, refusal.New("%s is a merge, which has no single change to test; "+
			"run `git red-check` on the commits it brings in instead", short(commit))
	}
	parent := parents[0]

	changed, err := changedFiles(w, top, parent, commit, "", nil)
	if err != nil {
		return nil, err
	}
	selections := make([]*testSelection, len(opts.Suites))
	for i, suite := range opts.Suites {
		if selections[i], err = selectTests(w, top, parent, commit, suite); err != nil {
			return nil, err
		}
	}
	code := codeChanged(changed, selections)
	for i, suite := range opts.Suites {
		tests := selections[i].paths()
		if len(tests) == 0 || suite.usesPackages() && len(selections[i].kept()) == 0 {
			continue
		}
		sc := &SuiteCheck{Suite: suite.Name, TestFiles: tests, Verdict: NoCodeChange}
		if code {
			if err := runSuite(ctx, top, common, parent, commit, suite, selections[i], sc, opts); err != nil {
				return nil, fmt.Errorf("suite %q: %w", suite.Name, err)
			}
		}
		sc.Why = Messages[sc.Verdict]
		check.Suites = append(check.Suites, sc)
	}
	check.Verdict = Worst(check.Suites)
	check.Why = Messages[check.Verdict]
	return check, nil
}

// codeChanged reports whether changed, the files a commit changes, hold a
// change for the suites' tests to test: a file no suite takes as a test
// file, or an inline test file whose production code changed. A file one
// suite takes whole is a test file for every suite.
func codeChanged(changed []string, selections []*testSelection) bool {
	for _, f := range changed {
		whole, inline, code := false, false, false
		for _, s := range selections {
			whole = whole || slices.Contains(s.whole, f)
			if c, ok := s.inlineCode[f]; ok {
				inline, code = true, code || c
			}
		}
		if !whole && (!inline || code) {
			return true
		}
	}
	return false
}

// runSuite runs suite on commit, whose parent is parent, without and with
// the change, and records the runs and the verdict they give in check,
// whose TestFiles are the suite's test files the commit changes, as tests
// selects them.
func runSuite(ctx context.Context, top, common, parent, commit string, suite Suite, tests *testSelection,
	check *SuiteCheck, opts Options) error {
	label := short(commit) + ": " + suite.Name
	suite = suite.withPackages(tests.kept())
	w := git.In(ctx)

	wt, err := addScratch(ctx, common, parent)
	if err != nil {
		return err
	}
	defer wt.remove()

	// The parent with the suite's tests: what they see without the change.
	// Restoring a file the commit deletes deletes it.
	if err := tests.apply(w, wt.path, commit); err != nil {
		return err
	}
	if suite.Build != "" {
		fmt.Fprintf(opts.Log, "git-red-check: %s: building without the change\n", label)
		if check.Build, err = run(ctx, wt.path, suite.Build, opts.Lines); err != nil {
			return err
		}
	}
	fmt.Fprintf(opts.Log, "git-red-check: %s: testing without the change\n", label)
	if check.Without, err = run(ctx, wt.path, suite.Test, opts.Lines); err != nil {
		return err
	}

	if _, err := w.RunLong(nil, "-C", wt.path, "checkout", "--quiet", "--force", "--detach", commit); err != nil {
		return err
	}
	if _, err := w.RunLong(nil, "-C", wt.path, "clean", "-ffdxq"); err != nil {
		return err
	}
	fmt.Fprintf(opts.Log, "git-red-check: %s: testing with the change\n", label)
	if check.With, err = run(ctx, wt.path, suite.Test, opts.Lines); err != nil {
		return err
	}

	switch {
	case check.With.Exit != 0:
		check.Verdict = FailsWithChange
	case check.Without.Exit == 0:
		check.Verdict = PassesWithoutChange
	case check.Build == nil:
		check.Verdict = FailsWithoutChange
	case check.Build.Exit != 0:
		check.Verdict = FailsToBuildWithoutChange
	default:
		check.Verdict = FailsAsAsserted
	}
	return nil
}

// changedFiles lists the paths that differ between from and to, limited to
// pathspecs when there are any and to the changes filter selects when it is
// set (git diff's --diff-filter, such as D for deletions), with w's git.
func changedFiles(w git.Where, top, from, to, filter string, pathspecs []string) ([]string, error) {
	args := []string{"-C", top, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff"}
	if filter != "" {
		args = append(args, "--diff-filter="+filter)
	}
	args = append(args, from, to)
	if pathspecs != nil {
		args = append(append(args, "--"), pathspecs...)
	}
	out, err := w.Bytes(nil, args...)
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// scratch is a throwaway checkout: a repository of its own in a new
// directory under TMPDIR that borrows the checked repository's objects.
type scratch struct{ path string }

// addScratch checks commit out, detached, in a new repository under ctx's
// TMPDIR (else /tmp) whose objects/info/alternates names common's objects,
// with ctx's git. It writes nothing in common, since Claude Code's sandbox
// leaves common's worktrees directory read-only. The new repository takes
// common's object format, but none of its config, such as its filters, and
// none of its refs.
func addScratch(ctx context.Context, common, commit string) (*scratch, error) {
	w := git.In(ctx)
	path, err := os.MkdirTemp(scratchParent(ctx), "red-check-"+short(commit)+"-")
	if err != nil {
		return nil, err
	}
	s := &scratch{path: path}
	if err := s.fill(w, common, commit); err != nil {
		s.remove()
		return nil, err
	}
	return s, nil
}

// scratchParent is the directory addScratch makes its repositories in:
// ctx's TMPDIR, else /tmp, never the process's own TMPDIR.
func scratchParent(ctx context.Context) string {
	return cmp.Or(env.From(ctx).Get("TMPDIR"), "/tmp")
}

func (s *scratch) fill(w git.Where, common, commit string) error {
	format, err := w.Run("-C", common, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	if _, err := w.RunLong(nil, "-C", s.path, "init", "--object-format="+strings.TrimSpace(format), "--quiet"); err != nil {
		return err
	}
	info := filepath.Join(s.path, ".git", "objects", "info")
	if err := os.MkdirAll(info, 0o755); err != nil { //nolint:gosec // git's own mode for it
		return err
	}
	alternates := []byte(filepath.Join(common, "objects") + "\n")
	if err := os.WriteFile(filepath.Join(info, "alternates"), alternates, 0o644); err != nil { //nolint:gosec // git's own mode for it
		return err
	}
	_, err = w.RunLong(nil, "-C", s.path, "checkout", "--quiet", "--force", "--detach", commit)
	return err
}

// remove deletes the checkout, its repository included.
func (s *scratch) remove() { os.RemoveAll(s.path) }

// run runs command with sh in dir, in its own process group so that
// cancelling ctx stops everything it started, and keeps the end of its
// combined output. sh is the one ctx's Env finds, run with its variables.
func run(ctx context.Context, dir, command string, lines int) (*Run, error) {
	var out bytes.Buffer
	cmd := env.Command(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		stopGroup(cmd.Process.Pid, 5*time.Second)
		return nil
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("interrupted: %w", ctx.Err())
	}
	output := tail(redact.Secrets(out.String()), lines)
	if len(output) > OutputCap {
		output = output[len(output)-OutputCap:]
	}
	r := &Run{Output: output}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		r.Exit = exit.ExitCode()
	case err != nil:
		return nil, err
	}
	return r, nil
}

// stopGroup kills the process group pgid until it is empty, or for at most
// bound. One kill is not enough: a process that forks as the kill lands can
// leave a child in the group that the kill missed.
func stopGroup(pgid int, bound time.Duration) {
	deadline := time.Now().Add(bound)
	for syscall.Kill(-pgid, syscall.SIGKILL) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// tail is the last n lines of s.
func tail(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
