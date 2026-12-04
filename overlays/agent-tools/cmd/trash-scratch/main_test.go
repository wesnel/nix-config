package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// TestMain runs the test binary as the fake trash where a test starts it
// through a link named trash.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "trash" {
		os.Exit(fakeTrash(os.Args[1:]))
	}
	gitenv.Isolate()
	os.Exit(m.Run())
}

// fakeTrash stands in for trash, since the real one moves to the
// operator's Trash: it moves each argument into $TRASH_TEST_DEST instead,
// and reads every argument as a file, -- too, as macOS's trash does.
func fakeTrash(args []string) int {
	status := 0
	for _, path := range args {
		if err := os.Rename(path, filepath.Join(os.Getenv("TRASH_TEST_DEST"), filepath.Base(path))); err != nil {
			fmt.Fprintln(os.Stderr, err)
			status = 1
		}
	}
	return status
}

// fixture is a repository with task worktrees, a scratch base, and the
// plans that name the worktrees, which trash-scratch runs against with the
// fake trash.
type fixture struct {
	root, session, dest string
	s                   settings
	// ctx's Env runs in the repository, as session this-session, with the
	// plans' config.
	ctx context.Context
}

func setup(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trash := filepath.Join(root, "bin", "trash")
	f := &fixture{
		root: root,
		// The session's scratch is its own directory under the scratch base,
		// named by its ID; another session's sits beside it.
		session: filepath.Join(root, "scratch", "project", "this-session"),
		dest:    filepath.Join(root, "trashed"),
		s: settings{
			Trash: trash, Git: git, Realpath: gnuRealpath(t),
			// The next three are links to paths that do not exist: one
			// outside the worktree to a path in it, one in an untracked
			// directory to a path outside, and one to alias/../missing, alias
			// a link. The rest, written out since filepath.Join would clean
			// a .. after a link away, reach their paths past links as
			// realpath -m does: a link's .., a chain of 45 links, a path
			// relative to the working directory, and a cycle of links.
			Protected: []string{
				filepath.Join(root, "repo", "protected"),
				filepath.Join(root, "links", "protected"),
				filepath.Join(root, "repo", "link-holder", "protected"),
				filepath.Join(root, "repo", "dot-dot-link"),
				root + "/repo/parent-link/../dot-dot-holder/protected",
				filepath.Join(root, "chain", "45", "protected"),
				"relative-link/../relative-protected",
				filepath.Join(root, "repo", "cycle", "a", "protected"),
			},
			ScratchBase:     filepath.Join(root, "scratch"),
			CaseInsensitive: runtime.GOOS == "darwin",
		},
	}
	for _, dir := range []string{"home", "trashed", "repo", "outside", "bin", "plans", "links", "chain", "scratch/project/other-session"} {
		mkdir(t, filepath.Join(root, dir))
	}
	for _, dir := range []string{"link-holder", "notes/subdir", "dot-dot-parent/subdir", "dot-dot-parent/dot-dot-holder", "chained", "relative-parent/subdir", "cycle"} {
		mkdir(t, filepath.Join(root, "repo", dir))
	}
	links := [][2]string{
		{filepath.Join(root, "repo", "link-target", "missing"), filepath.Join(root, "links", "protected")},
		{filepath.Join(root, "outside", "missing"), filepath.Join(root, "repo", "link-holder", "protected")},
		{filepath.Join("notes", "subdir"), filepath.Join(root, "repo", "alias")},
		// Written out: filepath.Join would clean alias/.. away.
		{"alias/../missing", filepath.Join(root, "repo", "dot-dot-link")},
		// parent-link/.. is dot-dot-parent, which holds the protected link.
		{filepath.Join(root, "repo", "dot-dot-parent", "subdir"), filepath.Join(root, "repo", "parent-link")},
		{filepath.Join(root, "outside", "dot-dot-missing"), filepath.Join(root, "repo", "dot-dot-parent", "dot-dot-holder", "protected")},
		{filepath.Join(root, "repo", "chained"), filepath.Join(root, "chain", "1")},
		{filepath.Join(root, "repo", "relative-parent", "subdir"), filepath.Join(root, "repo", "relative-link")},
		{"b", filepath.Join(root, "repo", "cycle", "a")},
		{"a", filepath.Join(root, "repo", "cycle", "b")},
	}
	// More links than the 40 that some resolvers stop at; GNU realpath
	// follows them all.
	for i := 2; i <= 45; i++ {
		links = append(links, [2]string{fmt.Sprint(i - 1), filepath.Join(root, "chain", fmt.Sprint(i))})
	}
	for _, link := range links {
		if err := os.Symlink(link[0], link[1]); err != nil {
			t.Fatal(err)
		}
	}
	mkdir(t, filepath.Join(f.session, "tasks"))
	if err := os.Symlink(executable, trash); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	runIn(t, repo, "git", "init", "-q")
	write(t, filepath.Join(repo, "tracked-dir", "keep"), "keep")
	runIn(t, repo, "git", "add", "tracked-dir/keep")
	commit(t, repo, "fixture")
	// Task worktrees of the same repository outside the working directory,
	// as Claude Code's are: one this session's plan names, one only another
	// session's plan names, one only another host's plan names, two this
	// session's plan gives owners: another agent, and main, the session's
	// own; and those this session's plan names whose owner or session other
	// plans decide.
	for _, tree := range []string{"task", "other-task", "host-task", "agent-task", "main-task", "cross-task", "masked-task", "unmasked-task", "later-task", "nolog-task", "taken-task"} {
		runIn(t, repo, "git", "worktree", "add", "-q", "--detach", filepath.Join(root, tree))
	}
	// And a worktree with nothing tracked, whose root only the root's own
	// check refuses.
	fresh := filepath.Join(root, "fresh-repo")
	runIn(t, root, "git", "init", "-q", fresh)
	commit(t, fresh, "empty", "--allow-empty")
	runIn(t, fresh, "git", "worktree", "add", "-q", "--detach", filepath.Join(root, "fresh"))

	// This session's plan names the main checkout too, as plans of
	// unplanned work do; its part names the worktree OWNERS gives another
	// agent, as a sub-agent's part does.
	p := func(name string) string { return filepath.Join(root, name) }
	f.plan(t, "20261106000000-this.testhost.org",
		strings.Join([]string{p("missing"), p("repo"), p("task"), p("fresh"), p("agent-task"), p("main-task"), p("cross-task"), p("masked-task"), p("unmasked-task"), p("later-task"), p("taken-task")}, " "),
		"codex:other claude:this-session",
		p("agent-task")+"=agent-1 "+p("main-task")+"=main "+p("masked-task")+"=main "+p("unmasked-task")+"=agent-1 "+p("later-task")+"=main")
	f.plan(t, "20261106000000-this.testhost.P1.org", p("agent-task"), "claude:this-session", "")
	f.plan(t, "20261106000001-other.testhost.org", p("other-task"), "claude:other-session", "")
	f.plan(t, "20261106000002-this.otherhost.org", p("host-task"), "claude:this-session", "")
	// Owners other plans give: the newest plan's owner of a worktree wins,
	// an old-form YYYY-MM-DD name read as YYYYMMDD; a plan without its log
	// names nothing. A newer plan naming a worktree, in OWNERS too, names
	// this session, or the worktree is its other session's.
	f.plan(t, "2026-11-05-cross.testhost.org", "", "claude:other-session", p("cross-task")+"=agent-1")
	f.plan(t, "20261106000003-newer.testhost.org", "", "claude:this-session", p("masked-task")+"=agent-1 "+p("unmasked-task")+"=main")
	f.plan(t, "2026-11-07-later.testhost.org", "", "claude:this-session", p("later-task")+"=agent-1")
	f.plan(t, "20261106000004-nolog.testhost.org", p("nolog-task"), "claude:this-session", "")
	f.plan(t, "20261106000005-taken.testhost.org", p("taken-task"), "claude:other-session", "")
	if err := os.Rename(p("plans/20261106000004-nolog.testhost.log.org"), p("nolog.log.org")); err != nil {
		t.Fatal(err)
	}
	// The config baked in reads these plans as this host's; one it cannot
	// read, baked in instead, fails, as does broken.json, which only
	// AGENT_TOOLS_CONFIG names.
	write(t, p("config/agent-tools/config.json"), fmt.Sprintf(`{"plans":{"dir":%q,"host":"testhost"}}`, p("plans")))
	write(t, p("broken-config/agent-tools/config.json"), "{")
	write(t, p("broken.json"), "{")

	f.ctx = env.With(t.Context(), env.New(repo, append(hostpaths.TestBaked(p("config"), p("state")),
		"HOME="+p("home"),
		"PATH="+os.Getenv("PATH"),
		"TRASH_TEST_DEST="+f.dest,
		"CLAUDE_CODE_SESSION_ID=this-session",
	)...))
	return f
}

// gnuRealpath is the realpath on PATH, which must be GNU coreutils', as the
// build compiles in: macOS's own has no -m.
func gnuRealpath(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("realpath")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), path, "--version").Output()
	if err != nil || !strings.Contains(string(out), "GNU coreutils") {
		t.Fatalf("%s is not GNU coreutils' realpath: %v %s", path, err, out)
	}
	return path
}

// brokenConfig is ctx with a config baked in that agent-plan cannot read.
func (f *fixture) brokenConfig(ctx context.Context) context.Context {
	return with(ctx, hostpaths.TestBaked(filepath.Join(f.root, "broken-config"), filepath.Join(f.root, "state"))...)
}

// plan writes a plan's file and, for a plan's own file, not a part's, its
// log, without which agent-plan does not open the plan.
func (f *fixture) plan(t *testing.T, name, worktrees, sessions, owners string) {
	t.Helper()
	write(t, filepath.Join(f.root, "plans", name), fmt.Sprintf("#+title: A plan\n\n* Plan\n:PROPERTIES:\n:CUSTOM_ID: %s\n:WORKTREES: %s\n:SESSIONS: %s\n:OWNERS: %s\n:END:\n** Goal\n",
		strings.TrimSuffix(name, ".org"), worktrees, sessions, owners))
	if !strings.Contains(name, ".P1.") {
		write(t, filepath.Join(f.root, "plans", strings.TrimSuffix(name, ".org")+".log.org"), "")
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// runIn runs name with args in dir.
func runIn(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

func commit(t *testing.T, dir, message string, args ...string) {
	t.Helper()
	runIn(t, dir, "git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "-m", message}, args...)...)
}

// in is ctx with the working directory dir.
func in(ctx context.Context, dir string) context.Context {
	return env.With(ctx, env.From(ctx).In(dir))
}

// with is ctx with vars set.
func with(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

// call runs trash-scratch with args, returning its exit status and stderr.
func (f *fixture) call(ctx context.Context, args ...string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := Main(ctx, f.s, args, strings.NewReader(""), &stdout, &stderr)
	return code, stderr.String()
}

// refuses checks that trash-scratch refuses args, with message in the
// refusal where it is not "", which shows which check refused it, and
// moves nothing.
func (f *fixture) refuses(t *testing.T, ctx context.Context, message string, args ...string) {
	t.Helper()
	code, stderr := f.call(ctx, args...)
	switch {
	case code == 0:
		t.Errorf("accepted forbidden candidate: %s", strings.Join(args, " "))
	case code != 2:
		t.Errorf("refused %s with exit %d, not 2: %s", strings.Join(args, " "), code, stderr)
	case !strings.HasPrefix(stderr, "trash-scratch: refused: "):
		t.Errorf("refused %s without a refusal: %q", strings.Join(args, " "), stderr)
	case !strings.Contains(stderr, message):
		t.Errorf("refused %s for another reason: %s", strings.Join(args, " "), stderr)
	}
	if entries, err := os.ReadDir(f.dest); err != nil || len(entries) != 0 {
		t.Errorf("refusing %s moved %d paths (%v)", strings.Join(args, " "), len(entries), err)
	}
}

// moves checks that trash-scratch moves path, args[0] resolved, holding
// text, to the Trash.
func (f *fixture) moves(t *testing.T, ctx context.Context, path, text string, arg string) {
	t.Helper()
	if code, stderr := f.call(ctx, arg); code != 0 {
		t.Fatalf("refused %s: exit %d: %s", arg, code, stderr)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("%s is still there", path)
	}
	if got := read(t, filepath.Join(f.dest, filepath.Base(path))); got != text {
		t.Errorf("the Trash holds %q, not %q", got, text)
	}
}

func TestTrashScratch(t *testing.T) {
	t.Parallel()
	f := setup(t)
	ctx, root, repo := f.ctx, f.root, filepath.Join(f.root, "repo")
	p := func(name string) string { return filepath.Join(root, name) }

	write(t, p("outside/file"), "outside")
	write(t, filepath.Join(repo, "untracked"), "scratch")
	for _, link := range [][2]string{{".git", "metadata-alias"}, {p("outside/file"), "escape"}} {
		if err := os.Symlink(link[0], filepath.Join(repo, link[1])); err != nil {
			t.Fatal(err)
		}
	}
	// A worktree nested in the working directory's tracks files its index
	// does not list: neither they, its untracked files, its Git metadata,
	// nor a directory holding one is scratch.
	for _, inner := range []string{"inner", "holder/inner"} {
		dir := filepath.Join(repo, inner)
		mkdir(t, dir)
		runIn(t, dir, "git", "init", "-q")
		write(t, filepath.Join(dir, "kept"), "kept")
		runIn(t, dir, "git", "add", "kept")
		commit(t, dir, "nested")
	}
	write(t, filepath.Join(repo, "inner", "loose"), "loose")
	mkdir(t, filepath.Join(repo, "locked-holder", "locked", "inner"))
	runIn(t, repo, "git", "init", "-q", "locked-holder/locked/inner")
	// What the sandbox keeps from a sandboxed command's writes: Claude
	// Code's settings in the project, and the paths compiled in (here one in
	// the worktree, as the plans directory is in the notes repository).
	write(t, filepath.Join(repo, ".claude", "settings.local.json"), "{}")
	write(t, filepath.Join(repo, "protected", "log.lock"), "lock")
	write(t, filepath.Join(repo, "link-target", "file"), "untracked")
	write(t, p("scratch/project/other-session/file"), "other")
	write(t, p("scratch/.hidden/hidden-session/file"), "hidden")
	write(t, filepath.Join(f.session, "tasks", "output"), "task")
	write(t, filepath.Join(f.session, "temporary"), "temporary")
	write(t, p("task/review"), "review")
	write(t, p("task/overridden"), "overridden")
	write(t, p("other-task/review"), "other")
	write(t, p("host-task/review"), "host")
	write(t, p("fresh/file"), "fresh")
	write(t, filepath.Join(repo, "main-work"), "main")
	write(t, p("agent-task/review"), "agent")
	write(t, p("main-task/owned"), "main-task")
	for _, tree := range []string{"cross-task", "masked-task", "unmasked-task", "later-task", "nolog-task", "taken-task"} {
		write(t, p(tree+"/"+tree), tree)
	}
	write(t, filepath.Join(repo, "broken-config"), "broken")
	write(t, filepath.Join(f.session, "broken-scratch"), "broken")
	write(t, filepath.Join(repo, "lone"), "lone")
	write(t, filepath.Join(repo, "loose-dir", "file"), "loose")

	outside := "is outside the working directory worktree"
	for _, test := range []struct {
		name, message string
		ctx           context.Context
		args          []string
	}{
		{"no path", "name at least one scratch path", ctx, nil},
		// An empty path names no file, never the working directory, though
		// that is scratch.
		{"empty path", "cannot resolve an empty path", in(ctx, filepath.Join(repo, "loose-dir")), []string{""}},
		{"tracked file", "contains a tracked path", ctx, []string{"tracked-dir/keep"}},
		// The caller's alternate index or worktree hides no tracked path.
		{"alternate index", "contains a tracked path", with(ctx, "GIT_INDEX_FILE="+p("empty-index")), []string{"tracked-dir/keep"}},
		{"alternate worktree", "contains a tracked path", with(ctx, "GIT_DIR="+filepath.Join(repo, ".git"), "GIT_WORK_TREE="+root), []string{"tracked-dir/keep"}},
		{"tracked directory", "contains a tracked path", ctx, []string{"tracked-dir"}},
		// The working directory's root holds the protected path too, which
		// refuses it first.
		{"worktree root", "", ctx, []string{"."}},
		{"git directory", "Git metadata is not scratch", ctx, []string{".git"}},
		// On a case-insensitive file system, as macOS's is by default, these
		// name the tracked directory and the Git metadata; elsewhere they do
		// not exist.
		{"tracked directory folded", "", ctx, []string{"TRACKED-DIR"}},
		{"tracked file folded", "", ctx, []string{"TRACKED-DIR/KEEP"}},
		{"git directory folded", "", ctx, []string{".GIT"}},
		{"link to git directory", "Git metadata is not scratch", ctx, []string{"metadata-alias"}},
		{"link out", outside, ctx, []string{"escape"}},
		{"dot dot out", outside, ctx, []string{"../outside/file"}},
		{"any refused", "contains a tracked path", ctx, []string{"untracked", "tracked-dir/keep"}},
		{"nested tracked", "is in a worktree nested in", ctx, []string{"inner/kept"}},
		{"nested untracked", "is in a worktree nested in", ctx, []string{"inner/loose"}},
		{"nested metadata", "Git metadata is not scratch", ctx, []string{"inner/.git/config"}},
		{"nested git directory", "Git metadata is not scratch", ctx, []string{"inner/.git"}},
		{"nested root", "holds a nested worktree", ctx, []string{"inner"}},
		{"holds nested", "holds a nested worktree", ctx, []string{"holder"}},
		{"project settings", "is Claude Code's project configuration", ctx, []string{".claude/settings.local.json"}},
		{"project configuration", "is Claude Code's project configuration", ctx, []string{".claude"}},
		{"protected", "is a path the sandbox protects", ctx, []string{"protected/log.lock"}},
		{"holds protected", "is a path the sandbox protects", ctx, []string{"protected"}},
		// A protected link to a missing path protects both itself and the
		// path it names, resolved as realpath -m does: alias/../missing,
		// alias a link to notes/subdir, names notes/missing.
		{"holds a protected link's missing target", "is a path the sandbox protects", ctx, []string{"link-target"}},
		{"holds a protected link to a missing path", "is a path the sandbox protects", ctx, []string{"link-holder"}},
		{"holds a protected link's target past a link", "is a path the sandbox protects", ctx, []string{"notes"}},
		// The protected paths past links: parent-link/.. is dot-dot-parent,
		// 45 links lead to chained, relative-link/.. is relative-parent from
		// the working directory, and cycle's a and b name each other.
		{"holds a protected link past a link's dot dot", "is a path the sandbox protects", ctx, []string{"dot-dot-parent/dot-dot-holder"}},
		{"holds a protected path past 45 links", "is a path the sandbox protects", ctx, []string{"chained"}},
		{"holds a relative protected path", "is a path the sandbox protects", ctx, []string{"relative-parent"}},
		{"holds a protected path past a cycle", "is a path the sandbox protects", ctx, []string{"cycle"}},
		// Another session's scratch, the scratch base, this session's
		// directory itself and its task output.
		{"other session's file", outside, ctx, []string{p("scratch/project/other-session/file")}},
		{"other session", outside, ctx, []string{p("scratch/project/other-session")}},
		{"scratch base", outside, ctx, []string{p("scratch/project")}},
		{"session", "the session's scratch directory itself is not scratch", ctx, []string{f.session}},
		{"task output", "the session's task output is not scratch", ctx, []string{filepath.Join(f.session, "tasks", "output")}},
		{"tasks", "the session's task output is not scratch", ctx, []string{filepath.Join(f.session, "tasks")}},
		{"no session", outside, with(ctx, "CLAUDE_CODE_SESSION_ID="), []string{filepath.Join(f.session, "temporary")}},
		// A project directory whose name starts with a dot holds no session's
		// scratch.
		{"hidden project", outside, with(ctx, "CLAUDE_CODE_SESSION_ID=hidden-session"), []string{p("scratch/.hidden/hidden-session/file")}},
		// A worktree this session's plan names, with the working directory
		// in another, has the working directory worktree's checks; a
		// worktree only another session's plan, or another host's, names is
		// not this session's.
		{"plan's tracked file", "contains a tracked path", ctx, []string{p("task/tracked-dir/keep")}},
		{"plan's tracked directory", "contains a tracked path", ctx, []string{p("task/tracked-dir")}},
		{"plan's worktree root", "the worktree root is not scratch", ctx, []string{p("task")}},
		{"plan's untracked worktree root", "the worktree root is not scratch", ctx, []string{p("fresh")}},
		{"plan's git file", "Git metadata is not scratch", ctx, []string{p("task/.git")}},
		{"other session's plan", outside, ctx, []string{p("other-task/review")}},
		{"other host's plan", outside, ctx, []string{p("host-task/review")}},
		// Neither a main checkout, where the operator's own work is, nor a
		// worktree OWNERS gives another agent is this session's through its
		// plan.
		{"plan's main checkout", outside, in(ctx, p("task")), []string{filepath.Join(repo, "main-work")}},
		{"another agent's", outside, ctx, []string{p("agent-task/review")}},
		// Whichever plan gives a worktree its owner: the newest plan's owner
		// wins, and a plan without its log names nothing. A newer plan of
		// another session naming a worktree makes it that session's.
		{"older plan's owner", outside, ctx, []string{p("cross-task/cross-task")}},
		{"newer plan's owner", outside, ctx, []string{p("masked-task/masked-task")}},
		{"dated plan's owner", outside, ctx, []string{p("later-task/later-task")}},
		{"plan without log", outside, ctx, []string{p("nolog-task/nolog-task")}},
		{"newer plan's session", outside, ctx, []string{p("taken-task/taken-task")}},
		// With no plan naming the session, only the working directory
		// worktree and the session's scratch directory hold scratch.
		{"no plan", outside, with(ctx, "CLAUDE_CODE_SESSION_ID=lone-session"), []string{p("task/review")}},
		// Where agent-plan fails, no plan's worktree holds scratch.
		{"plans unread", "agent-plan could not list", f.brokenConfig(ctx), []string{p("task/review")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.refuses(t, test.ctx, test.message, test.args...)
		})
	}

	// A directory the check cannot read may hide a nested worktree.
	t.Run("unreadable", func(t *testing.T) {
		locked := filepath.Join(repo, "locked-holder", "locked")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0o755) })
		if _, err := os.ReadDir(locked); err == nil {
			t.Fatal("chmod 000 left a directory readable, as for root, so the unreadable-directory case cannot run")
		}
		f.refuses(t, ctx, "cannot inspect locked-holder for nested worktrees", "locked-holder")
	})

	// Where realpath cannot resolve the protected paths, no path is scratch.
	t.Run("realpath fails", func(t *testing.T) {
		broken := *f
		broken.s.Realpath = p("missing-realpath")
		broken.refuses(t, ctx, "cannot resolve the protected paths", "untracked")
	})

	t.Run("refused stay", func(t *testing.T) {
		for _, path := range []string{filepath.Join(repo, "untracked"), filepath.Join(repo, "tracked-dir", "keep"), p("outside/file"), p("task/tracked-dir/keep")} {
			if _, err := os.Stat(path); err != nil {
				t.Error(err)
			}
		}
	})

	for _, test := range []struct {
		name, path, text string
		ctx              context.Context
		arg              string
	}{
		{"untracked", filepath.Join(repo, "untracked"), "scratch", ctx, "untracked"},
		{"session's scratch", filepath.Join(f.session, "temporary"), "temporary", ctx, filepath.Join(f.session, "temporary")},
		{"plan's worktree", p("task/review"), "review", ctx, p("task/review")},
		// The config baked in is read, never one AGENT_TOOLS_CONFIG names.
		{"config override ignored", p("task/overridden"), "overridden", with(ctx, "AGENT_TOOLS_CONFIG="+p("broken.json")), p("task/overridden")},
		{"plan's untracked worktree", p("fresh/file"), "fresh", ctx, p("fresh/file")},
		{"main's worktree", p("main-task/owned"), "main-task", in(ctx, p("task")), p("main-task/owned")},
		{"newer plan gives main", p("unmasked-task/unmasked-task"), "unmasked-task", ctx, p("unmasked-task/unmasked-task")},
		{"no plan", filepath.Join(repo, "lone"), "lone", with(ctx, "CLAUDE_CODE_SESSION_ID=lone-session"), "lone"},
		// Where agent-plan fails, the working directory worktree and the
		// session's scratch directory still hold scratch.
		{"plans unread", filepath.Join(repo, "broken-config"), "broken", f.brokenConfig(ctx), "broken-config"},
		{"plans unread scratch", filepath.Join(f.session, "broken-scratch"), "broken", f.brokenConfig(ctx), filepath.Join(f.session, "broken-scratch")},
	} {
		t.Run("moves "+test.name, func(t *testing.T) {
			f.moves(t, test.ctx, test.path, test.text, test.arg)
		})
	}

	// A build without its compiled-in settings refuses every call.
	t.Run("unbuilt", func(t *testing.T) {
		write(t, filepath.Join(repo, "unbuilt"), "unbuilt")
		var stdout, stderr bytes.Buffer
		if code := Main(ctx, settings{}, []string{"unbuilt"}, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.HasPrefix(stderr.String(), "trash-scratch: refused: ") {
			t.Errorf("exit %d: %s", code, stderr.String())
		}
	})
}
