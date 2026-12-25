package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// TestMain runs the test binary as the fake trash, the stand-in realpath,
// or the probe, where a test starts it through a link of that name.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "trash":
		os.Exit(fakeTrash(os.Args[1:]))
	case "realpath":
		os.Exit(fakeRealpath(os.Args[1:]))
	case "probe":
		os.Exit(probe(os.Args[1:]))
	}
	gitenv.Isolate()
	os.Exit(m.Run())
}

// probe stands in for the program execGit runs, which is git outside a
// test: it prints on stdout where it ran, its PROBE_VAR, whether it has an
// HTTP_PROXY, and its arguments, and a line on stderr.
func probe(args []string) int {
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		return 1
	}
	_, proxy := os.LookupEnv("HTTP_PROXY")
	fmt.Printf("dir=%s\nPROBE_VAR=%s\nHTTP_PROXY set=%t\nargs=%q\n", wd, os.Getenv("PROBE_VAR"), proxy, args)
	fmt.Fprintln(os.Stderr, "probe: a line on stderr")
	return 0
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

// fakeRealpath stands in for GNU realpath -m -z, whose resolution of links
// is coreutils' own: it prints each path as the JSON object in the file
// $REALPATH_TEST_TABLE maps it, a relative one joined to the directory it
// runs in without cleaning, and fails for any other path or options.
func fakeRealpath(args []string) int {
	var table map[string]string
	data, err := os.ReadFile(os.Getenv("REALPATH_TEST_TABLE"))
	if err == nil {
		err = json.Unmarshal(data, &table)
	}
	wd, wdErr := os.Getwd()
	if err = errors.Join(err, wdErr); err != nil {
		fmt.Fprintln(os.Stderr, "realpath:", err)
		return 1
	}
	if len(args) < 3 || !slices.Equal(args[:3], []string{"-m", "-z", "--"}) {
		fmt.Fprintf(os.Stderr, "realpath: %q is not -m -z -- PATH...\n", args)
		return 1
	}
	var out strings.Builder
	for _, arg := range args[3:] {
		key := arg
		if !filepath.IsAbs(arg) {
			key = wd + "/" + arg
		}
		resolved, ok := table[key]
		if !ok {
			fmt.Fprintf(os.Stderr, "realpath: %s: not in the test's table\n", key)
			return 1
		}
		out.WriteString(resolved + "\x00")
	}
	os.Stdout.WriteString(out.String())
	return 0
}

// pinnedGit is the git a build compiles in, which a test never runs.
const pinnedGit = "/nix/store/4k2qf8n1v0zs6c7hbx9mjd3wylp5ar0i-git-2.56.0/bin/git"

// worktree is one that the world's git knows: its root, its git directory
// and common directory as rev-parse --path-format=absolute prints them,
// and the paths its index lists.
type worktree struct {
	root, gitDir, common string
	tracked              []string
}

// world is a repository's files, with task worktrees, a scratch base and
// the plans that name the worktrees, which trash-scratch checks paths
// against, answering its git from trees.
type world struct {
	root, session string
	trees         []worktree
	// ctx's Env runs in the repository, as session this-session, with the
	// plans' config.
	ctx context.Context
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{root: root, session: filepath.Join(root, "scratch", "project", "this-session")}
	p, repo := w.p, w.p("repo")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{
		{executable, p("bin/trash")},
		{executable, p("bin/realpath")},
	} {
		symlink(t, link[0], link[1])
	}

	// The repository, a worktree nested in it, a directory holding one, and
	// one in a directory a test locks.
	w.trees = append(w.trees,
		worktree{root: repo, gitDir: p("repo/.git"), common: p("repo/.git"), tracked: []string{"tracked-dir/keep"}},
		worktree{root: p("repo/inner"), gitDir: p("repo/inner/.git"), common: p("repo/inner/.git"), tracked: []string{"kept"}},
		worktree{root: p("repo/holder/inner"), gitDir: p("repo/holder/inner/.git"), common: p("repo/holder/inner/.git"), tracked: []string{"kept"}},
		worktree{root: p("repo/locked-holder/locked/inner"), gitDir: p("repo/locked-holder/locked/inner/.git"), common: p("repo/locked-holder/locked/inner/.git")},
	)
	for _, dir := range []string{"repo/.git/worktrees", "repo/holder/inner/.git", "repo/locked-holder/locked/inner/.git", "repo/link-holder", "repo/dot-dot-parent/subdir", "repo/relative-parent/subdir", "links", "fresh-repo/.git/worktrees", "trashed", "home"} {
		mkdir(t, p(dir))
	}
	for path, text := range map[string]string{
		"repo/tracked-dir/keep":                       "keep",
		"repo/untracked":                              "scratch",
		"repo/inner/.git/config":                      "[core]\n",
		"repo/inner/kept":                             "kept",
		"repo/inner/loose":                            "loose",
		"repo/holder/inner/kept":                      "kept",
		"repo/.claude/settings.local.json":            "{}",
		"repo/protected/log.lock":                     "lock",
		"repo/link-target/file":                       "untracked",
		"repo/loose-dir/file":                         "loose",
		"repo/lone":                                   "lone",
		"repo/main-work":                              "main",
		"repo/broken-config":                          "broken",
		"outside/file":                                "outside",
		"scratch/project/other-session/file":          "other",
		"scratch/.hidden/hidden-session/file":         "hidden",
		"scratch/project/this-session/temporary":      "temporary",
		"scratch/project/this-session/tasks/output":   "task",
		"scratch/project/this-session/broken-scratch": "broken",
		// Scratchpads, under the temp root in TMPDIR and under the scratch
		// base, as Claude Code lays them out: s/ and a number from the
		// session's ID, and the temp root's loose files, which no session
		// owns.
		"tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes":     "notes",
		"tmp/claude-1000/s/" + observedNumber + "/scratchpad/tasks/out": "scratch",
		"tmp/claude-1000/s/" + otherObservedNumber + "/scratchpad/file": "other",
		"tmp/claude-1000/s/" + paddedNumber + "/scratchpad/notes":       "padded",
		"tmp/claude-1000/gocache/file":                                  "shared",
		"scratch/s/" + observedNumber + "/scratchpad/notes":             "notes",
		"elsewhere/scratchpad/file":                                     "elsewhere",
		"config/agent-tools/config.json":                                fmt.Sprintf(`{"plans":{"dir":%q,"host":"testhost"}}`, p("plans")),
		"broken-config/agent-tools/config.json":                         "{",
		"broken.json":                                                   "{",
	} {
		write(t, p(path), text)
	}
	for _, link := range [][2]string{
		{".git", p("repo/metadata-alias")},
		{p("outside/file"), p("repo/escape")},
		// Links the protected paths are reached through or name.
		{p("repo/link-target/missing"), p("links/protected")},
		{p("outside/missing"), p("repo/link-holder/protected")},
		{p("repo/dot-dot-parent/subdir"), p("repo/parent-link")},
		{p("outside/dot-dot-missing"), p("repo/dot-dot-parent/dot-dot-holder/protected")},
		{p("repo/relative-parent/subdir"), p("repo/relative-link")},
		// Scratch directories reached through a link, which the sandbox can
		// make in a temp root it writes: a scratchpad, the number holding
		// one, and an old-layout session directory.
		{p("elsewhere/scratchpad"), p("linked-pad/claude-1000/s/" + observedNumber + "/scratchpad")},
		{p("elsewhere"), p("linked-number/claude-1000/s/" + observedNumber)},
		{p("elsewhere"), p("scratch/project/linked-session")},
		// The temp root by an absolute link, which a relative path through
		// it resolves to.
		{p("tmp"), p("tmp-link")},
	} {
		symlink(t, link[0], link[1])
	}

	// Task worktrees of the repository outside the working directory, as
	// Claude Code's are: one this session's plan names, one only another
	// session's plan names, one only another host's plan names, and two
	// this session's plan gives owners: another agent, and main, the
	// session's own. And a worktree of another repository with nothing
	// tracked, whose root only the root's own check refuses.
	for _, tree := range []string{"task", "other-task", "host-task", "agent-task", "main-task"} {
		w.linked(t, tree, "repo", "tracked-dir/keep")
	}
	w.linked(t, "fresh", "fresh-repo")
	// A task worktree inside the main checkout, where git task-worktree
	// makes them, which this session's plan names.
	nested := "repo/.claude/worktrees/nested"
	w.linked(t, nested, "repo", "tracked-dir/keep")
	for path, text := range map[string]string{
		nested + "/review": "nested",
		"task/review":      "review", "task/overridden": "overridden", "fresh/file": "fresh",
		"other-task/review": "other", "host-task/review": "host", "agent-task/review": "agent",
		"main-task/owned": "main-task",
	} {
		write(t, p(path), text)
	}

	// This session's plan names the main checkout too, as plans of
	// unplanned work do, and a worktree that is gone.
	w.plan(t, "20261106000000-this.testhost.org",
		strings.Join([]string{p("missing"), repo, p("task"), p("fresh"), p("agent-task"), p("main-task"), p(nested)}, " "),
		"codex:other claude:this-session",
		p("agent-task")+"=agent-1 "+p("main-task")+"=main")
	w.plan(t, "20261106000001-other.testhost.org", p("other-task"), "claude:other-session", "")
	w.plan(t, "20261106000002-this.otherhost.org", p("host-task"), "claude:this-session", "")

	// What GNU realpath -m prints for each protected path and the
	// directory of each, the relative one run in each working directory a
	// test gives: past the link in the repository, and elsewhere, where
	// relative-link is missing, the directory itself.
	resolved := map[string]string{
		p("repo/protected"):             p("repo/protected"),
		repo:                            repo,
		p("links/protected"):            p("repo/link-target/missing"),
		p("links"):                      p("links"),
		p("repo/link-holder/protected"): p("outside/missing"),
		p("repo/link-holder"):           p("repo/link-holder"),
		root + "/repo/parent-link/../dot-dot-holder/protected": p("outside/dot-dot-missing"),
		root + "/repo/parent-link/../dot-dot-holder":           p("repo/dot-dot-parent/dot-dot-holder"),
		repo + "/relative-link/../relative-protected":          p("repo/relative-parent/relative-protected"),
		repo + "/relative-link/..":                             p("repo/relative-parent"),
	}
	for _, dir := range []string{p("repo/loose-dir"), p("outside"), p("task")} {
		resolved[dir+"/relative-link/../relative-protected"] = dir + "/relative-protected"
		resolved[dir+"/relative-link/.."] = dir
	}
	table, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	write(t, p("realpath.json"), string(table))

	w.ctx = env.With(t.Context(), env.New(repo, append(hostpaths.TestBaked(p("config"), p("state")),
		"HOME="+p("home"),
		"PATH="+os.Getenv("PATH"),
		"TRASH_TEST_DEST="+p("trashed"),
		"REALPATH_TEST_TABLE="+p("realpath.json"),
		"CLAUDE_CODE_SESSION_ID=this-session",
		"TMPDIR="+p("tmp"),
	)...))
	return w
}

// A session ID and the number of the s/ directory holding its scratchpad,
// as Claude Code 2.1.358 made them on Linux, another session's, and one
// whose number Claude Code padded with a zero to 12 digits.
const (
	observedSession     = "3b725200-9057-40ec-a503-6fdafd969c44"
	observedNumber      = "372474374234"
	otherObservedNumber = "278082147846" // 06d1c5fc-2731-4cd3-a38e-de2f96b64a07
	paddedSession       = "4dbd1476-8296-4b8c-915f-74eebe2a30bf"
	paddedNumber        = "078230122383"
)

func (w *world) p(name string) string { return filepath.Join(w.root, name) }

// linked adds a linked worktree named name of the repository in dir, whose
// index lists tracked, with its .git file.
func (w *world) linked(t *testing.T, name, dir string, tracked ...string) {
	t.Helper()
	gitDir := w.p(dir + "/.git/worktrees/" + name)
	write(t, w.p(name+"/.git"), "gitdir: "+gitDir+"\n")
	for _, path := range tracked {
		write(t, w.p(name+"/"+path), "keep")
	}
	w.trees = append(w.trees, worktree{root: w.p(name), gitDir: gitDir, common: w.p(dir + "/.git"), tracked: tracked})
}

// settings are a build's, with the fake trash, the stand-in realpath and
// git answered for t, and the protected paths: three past links, one
// relative to the working directory, written out since filepath.Join
// would clean a .. after a link away.
func (w *world) settings(t *testing.T) settings {
	return settings{
		Trash: w.p("bin/trash"), Git: pinnedGit, Realpath: w.p("bin/realpath"),
		RunGit: func(program string, e env.Env, args ...string) ([]byte, error) {
			if program != pinnedGit {
				t.Errorf("trash-scratch runs %s, not the compiled-in git", program)
			}
			return git.Command(git.Fake(env.With(t.Context(), e), w.answer(t)), args...).Output()
		},
		Protected: []string{
			w.p("repo/protected"),
			w.p("links/protected"),
			w.p("repo/link-holder/protected"),
			w.root + "/repo/parent-link/../dot-dot-holder/protected",
			"relative-link/../relative-protected",
		},
		ScratchBase:     w.p("scratch"),
		TempName:        "claude-1000",
		CaseInsensitive: runtime.GOOS == "darwin",
	}
}

// holding is the worktree git finds dir in: the innermost holding it.
func (w *world) holding(dir string) (worktree, bool) {
	var found worktree
	for _, tree := range w.trees {
		if (dir == tree.root || strings.HasPrefix(dir, tree.root+"/")) && len(tree.root) > len(found.root) {
			found = tree
		}
	}
	return found, found.root != ""
}

// answer answers the git commands trash-scratch runs, as git 2.56.0 does in
// w's worktrees. It fails t for any other command, and for one run with a
// caller's GIT_ variable, which git would honour, or without
// gitenv.NoConfig.
func (w *world) answer(t *testing.T) git.Answer {
	return func(_ string, environ []string, _ []byte, args []string) ([]byte, string, int) {
		command := strings.Join(args, " ")
		for _, kv := range environ {
			if strings.HasPrefix(kv, "GIT_") && !slices.Contains(gitenv.NoConfig, kv) {
				t.Errorf("git %s runs with the caller's %s", command, kv)
			}
		}
		for _, kv := range gitenv.NoConfig {
			if !slices.Contains(environ, kv) {
				t.Errorf("git %s runs without %s", command, kv)
			}
		}
		if len(args) < 6 || args[0] != "-C" || !slices.Equal(args[2:6], []string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}) {
			t.Errorf("git %s: not run in a directory without a filesystem monitor or untracked cache", command)
			return nil, "", 129
		}
		dir, rest := args[1], args[6:]
		tree, found := w.holding(dir)
		notRepository := "fatal: not a git repository (or any of the parent directories): .git\n"
		switch {
		case slices.Equal(rest, []string{"rev-parse", "--show-toplevel"}):
			if !found {
				return nil, notRepository, 128
			}
			return []byte(tree.root + "\n"), "", 0
		case slices.Equal(rest, []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"}):
			if !found {
				return nil, notRepository, 128
			}
			return []byte(tree.gitDir + "\n" + tree.common + "\n"), "", 0
		case len(rest) == 3 && rest[0] == "ls-files" && rest[1] == "--" && found && dir == tree.root:
			return tree.lsFiles(t, rest[2]), "", 0
		}
		t.Errorf("git %s: a command this test does not answer", command)
		return nil, "", 129
	}
}

// lsFiles is what git ls-files prints for a literal pathspec: each tracked
// path that is it or under it, compared folded with icase.
func (tree worktree) lsFiles(t *testing.T, pathspec string) []byte {
	var path string
	var icase bool
	switch {
	case strings.HasPrefix(pathspec, ":(literal)"):
		path = strings.TrimPrefix(pathspec, ":(literal)")
	case strings.HasPrefix(pathspec, ":(literal,icase)"):
		path, icase = strings.TrimPrefix(pathspec, ":(literal,icase)"), true
	default:
		t.Errorf("git ls-files -- %s: not a literal pathspec", pathspec)
		return nil
	}
	fold := func(s string) string {
		if icase {
			return strings.ToLower(s)
		}
		return s
	}
	var out bytes.Buffer
	for _, tracked := range tree.tracked {
		if fold(tracked) == fold(path) || strings.HasPrefix(fold(tracked), fold(path)+"/") {
			out.WriteString(tracked + "\n")
		}
	}
	return out.Bytes()
}

// plan writes a plan's file and its log, without which agent-plan does not
// open the plan.
func (w *world) plan(t *testing.T, name, worktrees, sessions, owners string) {
	t.Helper()
	write(t, w.p("plans/"+name), fmt.Sprintf("#+title: A plan\n\n* Plan\n:PROPERTIES:\n:CUSTOM_ID: %s\n:WORKTREES: %s\n:SESSIONS: %s\n:OWNERS: %s\n:END:\n** Goal\n",
		strings.TrimSuffix(name, ".org"), worktrees, sessions, owners))
	write(t, w.p("plans/"+strings.TrimSuffix(name, ".org")+".log.org"), "")
}

// check is what trash-scratch decides for args, called with ctx.
func (w *world) check(t *testing.T, ctx context.Context, s settings, args ...string) ([]string, error) {
	t.Helper()
	r, err := newRun(ctx, s)
	if err != nil {
		return nil, err
	}
	return r.check(args)
}

// refuses checks that trash-scratch refuses args, with message in the
// refusal where it is not "", which shows which check refused it.
func (w *world) refuses(t *testing.T, ctx context.Context, s settings, message string, args ...string) {
	t.Helper()
	paths, err := w.check(t, ctx, s, args...)
	var refusal refused
	switch {
	case err == nil:
		t.Errorf("accepted %q as %q", args, paths)
	case !errors.As(err, &refusal):
		t.Errorf("failed on %q without a refusal: %v", args, err)
	case !strings.Contains(err.Error(), message):
		t.Errorf("refused %q for another reason: %v", args, err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	mkdir(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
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

// in is ctx with the working directory dir.
func in(ctx context.Context, dir string) context.Context {
	return env.With(ctx, env.From(ctx).In(dir))
}

// with is ctx with vars set.
func with(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

func TestExecGit(t *testing.T) {
	t.Parallel()
	t.Run("runs the program in the env's directory with its variables alone and returns its stdout", func(t *testing.T) {
		t.Parallel()
		// gitenv.Isolate set HTTP_PROXY in this process, so the probe has
		// one only if execGit passed this process's variables on.
		if _, ok := os.LookupEnv("HTTP_PROXY"); !ok {
			t.Fatal("this process has no HTTP_PROXY to keep from the probe")
		}
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		program, dir := filepath.Join(root, "bin", "probe"), filepath.Join(root, "work")
		symlink(t, executable, program)
		mkdir(t, dir)
		out, err := execGit(program, env.New(dir, "PROBE_VAR=from the env"), "rev-parse", "--git-dir")
		if err != nil {
			t.Fatal(err)
		}
		want := "dir=" + dir + "\nPROBE_VAR=from the env\nHTTP_PROXY set=false\nargs=[\"rev-parse\" \"--git-dir\"]\n"
		if string(out) != want {
			t.Errorf("execGit's output\n%s\nwant\n%s", out, want)
		}
	})
}

func TestTrashScratch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx, p, repo := w.ctx, w.p, w.p("repo")
	brokenConfig := with(ctx, hostpaths.TestBaked(p("broken-config"), p("state"))...)
	// The session whose scratchpad the world holds, as Claude Code named it.
	observed := with(ctx, "CLAUDE_CODE_SESSION_ID="+observedSession)
	// The world's temp root as a relative TMPDIR: from the test binary's
	// working directory, where a relative path resolves, through an absolute
	// link, which makes the path resolved absolute, so that only its being
	// relative refuses it. The working directory is resolved, as a relative
	// path is: os.Getwd gives PWD, which may run through a link, and a path
	// relative to that names another directory, refused for not existing.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if cwd, err = filepath.EvalSymlinks(cwd); err != nil {
		t.Fatal(err)
	}
	relativeTmp, err := filepath.Rel(cwd, p("tmp-link"))
	if err != nil {
		t.Fatal(err)
	}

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
		{"missing", "cannot resolve missing", ctx, []string{"missing"}},
		{"not a directory", "cannot resolve untracked/", ctx, []string{"untracked/"}},
		{"tracked file", "contains a tracked path", ctx, []string{"tracked-dir/keep"}},
		// The caller's alternate index or worktree reaches no git: the answer
		// fails the test where one does.
		{"alternate index", "contains a tracked path", with(ctx, "GIT_INDEX_FILE="+p("empty-index")), []string{"tracked-dir/keep"}},
		{"alternate worktree", "contains a tracked path", with(ctx, "GIT_DIR="+filepath.Join(repo, ".git"), "GIT_WORK_TREE="+w.root), []string{"tracked-dir/keep"}},
		{"tracked directory", "contains a tracked path", ctx, []string{"tracked-dir"}},
		// The working directory's root holds the protected paths too, which
		// refuse it first.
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
		// A protected link protects both itself, in its directory resolved,
		// and the path it names.
		{"holds a protected link's missing target", "is a path the sandbox protects", ctx, []string{"link-target"}},
		{"holds a protected link to a missing path", "is a path the sandbox protects", ctx, []string{"link-holder"}},
		// A protected path is given to realpath as written: parent-link/.. is
		// dot-dot-parent only past the link, and relative-link/.. is
		// relative-parent from the working directory.
		{"holds a protected link past a link's dot dot", "is a path the sandbox protects", ctx, []string{"dot-dot-parent/dot-dot-holder"}},
		{"holds a relative protected path", "is a path the sandbox protects", ctx, []string{"relative-parent"}},
		// Another session's scratch, the scratch base, this session's
		// directory itself and its task output.
		{"other session's file", outside, ctx, []string{p("scratch/project/other-session/file")}},
		{"other session", outside, ctx, []string{p("scratch/project/other-session")}},
		{"scratch base", outside, ctx, []string{p("scratch/project")}},
		{"session", "the session's scratch directory itself is not scratch", ctx, []string{w.session}},
		{"task output", "the session's task output is not scratch", ctx, []string{filepath.Join(w.session, "tasks", "output")}},
		{"tasks", "the session's task output is not scratch", ctx, []string{filepath.Join(w.session, "tasks")}},
		{"no session", outside, with(ctx, "CLAUDE_CODE_SESSION_ID="), []string{filepath.Join(w.session, "temporary")}},
		{"session ID not a name", outside, with(ctx, "CLAUDE_CODE_SESSION_ID=../project/this-session"), []string{filepath.Join(w.session, "temporary")}},
		// A project directory whose name starts with a dot holds no session's
		// scratch.
		{"hidden project", outside, with(ctx, "CLAUDE_CODE_SESSION_ID=hidden-session"), []string{p("scratch/.hidden/hidden-session/file")}},
		// Beside this session's scratchpad: another session's, the directory
		// holding it, the temp root and its loose files, which every session
		// shares.
		{"other session's scratchpad", outside, observed, []string{p("tmp/claude-1000/s/" + otherObservedNumber + "/scratchpad/file")}},
		{"scratchpad", "the session's scratch directory itself is not scratch", observed, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad")}},
		{"scratchpad's number", outside, observed, []string{p("tmp/claude-1000/s/" + observedNumber)}},
		{"temp root", outside, observed, []string{p("tmp/claude-1000")}},
		{"temp root's loose file", outside, observed, []string{p("tmp/claude-1000/gocache/file")}},
		// TMPDIR names the temp root only as an absolute path.
		{"relative TMPDIR", outside, with(observed, "TMPDIR="+relativeTmp), []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes")}},
		// A scratch directory reached through a link is not the session's,
		// wherever the link points.
		{"linked scratchpad", outside, with(observed, "TMPDIR="+p("linked-pad")), []string{p("elsewhere/scratchpad/file")}},
		{"linked scratchpad's number", outside, with(observed, "TMPDIR="+p("linked-number")), []string{p("elsewhere/scratchpad/file")}},
		{"linked session", outside, with(ctx, "CLAUDE_CODE_SESSION_ID=linked-session"), []string{p("elsewhere/scratchpad/file")}},
		// Outside every worktree, only the session's scratch is.
		{"working directory outside a worktree", outside, in(ctx, p("outside")), []string{filepath.Join(repo, "untracked")}},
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
		// With no plan naming the session, only the working directory
		// worktree and the session's scratch directory hold scratch.
		{"no plan", outside, with(ctx, "CLAUDE_CODE_SESSION_ID=lone-session"), []string{p("task/review")}},
		// Where agent-plan fails, no plan's worktree holds scratch.
		{"plans unread", "agent-plan could not list", brokenConfig, []string{p("task/review")}},
	} {
		t.Run("refuses "+test.name, func(t *testing.T) {
			w.refuses(t, test.ctx, w.settings(t), test.message, test.args...)
		})
	}

	// A directory the check cannot read may hide a nested worktree.
	t.Run("refuses unreadable", func(t *testing.T) {
		locked := filepath.Join(repo, "locked-holder", "locked")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0o755) })
		if _, err := os.ReadDir(locked); err == nil {
			t.Fatal("chmod 000 left a directory readable, as for root, so the unreadable-directory case cannot run")
		}
		w.refuses(t, ctx, w.settings(t), "cannot inspect locked-holder for nested worktrees", "locked-holder")
	})

	// Where realpath cannot resolve the protected paths, no path is scratch.
	t.Run("refuses where realpath fails", func(t *testing.T) {
		broken := w.settings(t)
		broken.Realpath = p("missing-realpath")
		w.refuses(t, ctx, broken, "cannot resolve the protected paths", "untracked")
	})

	for _, test := range []struct {
		name string
		ctx  context.Context
		args []string
		want []string
	}{
		{"untracked", ctx, []string{"untracked"}, []string{filepath.Join(repo, "untracked")}},
		{"session's scratch", ctx, []string{filepath.Join(w.session, "temporary")}, []string{filepath.Join(w.session, "temporary")}},
		{"several", ctx, []string{"loose-dir/file", filepath.Join(w.session, "temporary")}, []string{filepath.Join(repo, "loose-dir", "file"), filepath.Join(w.session, "temporary")}},
		{"directory", ctx, []string{"loose-dir/"}, []string{filepath.Join(repo, "loose-dir")}},
		{"plan's worktree", ctx, []string{p("task/review")}, []string{p("task/review")}},
		// From the main checkout, a path in a task worktree inside it is
		// that worktree's.
		{"plan's worktree in the main checkout", ctx, []string{p("repo/.claude/worktrees/nested/review")}, []string{p("repo/.claude/worktrees/nested/review")}},
		// The config baked in is read, never one AGENT_TOOLS_CONFIG names.
		{"config override ignored", with(ctx, "AGENT_TOOLS_CONFIG="+p("broken.json")), []string{p("task/overridden")}, []string{p("task/overridden")}},
		{"plan's untracked worktree", ctx, []string{p("fresh/file")}, []string{p("fresh/file")}},
		{"main's worktree", in(ctx, p("task")), []string{p("main-task/owned")}, []string{p("main-task/owned")}},
		{"no plan", with(ctx, "CLAUDE_CODE_SESSION_ID=lone-session"), []string{"lone"}, []string{filepath.Join(repo, "lone")}},
		// Where agent-plan fails, the working directory worktree and the
		// session's scratch directory still hold scratch.
		{"plans unread", brokenConfig, []string{"broken-config"}, []string{filepath.Join(repo, "broken-config")}},
		{"plans unread scratch", brokenConfig, []string{filepath.Join(w.session, "broken-scratch")}, []string{filepath.Join(w.session, "broken-scratch")}},
		// The session's scratchpad under the temp root in TMPDIR, where
		// Claude Code started with one, and under the scratch base, where it
		// did not. A sub-agent has its session's ID, and so its scratchpad,
		// from whichever worktree it works in.
		{"scratchpad in TMPDIR", observed, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes")}, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes")}},
		{"scratchpad in the scratch base", with(observed, "TMPDIR="), []string{p("scratch/s/" + observedNumber + "/scratchpad/notes")}, []string{p("scratch/s/" + observedNumber + "/scratchpad/notes")}},
		// A TMPDIR reached through a link, as macOS's is, names the
		// scratchpad under the temp root it resolves to.
		{"scratchpad in a linked TMPDIR", with(observed, "TMPDIR="+p("tmp-link")), []string{p("tmp-link/claude-1000/s/" + observedNumber + "/scratchpad/notes")}, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes")}},
		{"both scratchpads", observed, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes"), p("scratch/s/" + observedNumber + "/scratchpad/notes")}, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes"), p("scratch/s/" + observedNumber + "/scratchpad/notes")}},
		// Claude Code writes task output to a session's directory,
		// PROJECT/ID/tasks, never to its scratchpad, where tasks is a name
		// like any other.
		{"scratchpad's tasks", observed, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/tasks/out")}, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/tasks/out")}},
		{"padded scratchpad number", with(ctx, "CLAUDE_CODE_SESSION_ID="+paddedSession), []string{p("tmp/claude-1000/s/" + paddedNumber + "/scratchpad/notes")}, []string{p("tmp/claude-1000/s/" + paddedNumber + "/scratchpad/notes")}},
		{"sub-agent's scratchpad", in(observed, p("task")), []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes")}, []string{p("tmp/claude-1000/s/" + observedNumber + "/scratchpad/notes")}},
	} {
		t.Run("accepts "+test.name, func(t *testing.T) {
			got, err := w.check(t, test.ctx, w.settings(t), test.args...)
			if err != nil || !slices.Equal(got, test.want) {
				t.Errorf("check(%q) = %q, %v; want %q", test.args, got, err, test.want)
			}
		})
	}

	// Main runs the trash command with the paths resolved, from the
	// working directory, and exits with its status.
	t.Run("moves", func(t *testing.T) {
		write(t, filepath.Join(repo, "moved"), "moved")
		dest := t.TempDir()
		var stdout, stderr bytes.Buffer
		if code := Main(with(ctx, "TRASH_TEST_DEST="+dest), w.settings(t), []string{"moved"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		if _, err := os.Lstat(filepath.Join(repo, "moved")); err == nil {
			t.Error("moved is still in the repository")
		}
		if got := read(t, filepath.Join(dest, "moved")); got != "moved" {
			t.Errorf("the Trash holds %q, not %q", got, "moved")
		}
	})
	t.Run("trash's status", func(t *testing.T) {
		write(t, filepath.Join(repo, "kept-by-trash"), "kept")
		var stdout, stderr bytes.Buffer
		code := Main(with(ctx, "TRASH_TEST_DEST="+p("no-such-directory")), w.settings(t), []string{"kept-by-trash"}, strings.NewReader(""), &stdout, &stderr)
		if code != 1 || strings.Contains(stderr.String(), "refused") {
			t.Errorf("exit %d, not the fake trash's 1: %s", code, stderr.String())
		}
	})
	t.Run("refusal moves nothing", func(t *testing.T) {
		dest := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := Main(with(ctx, "TRASH_TEST_DEST="+dest), w.settings(t), []string{"untracked", "tracked-dir/keep"}, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || !strings.HasPrefix(stderr.String(), "trash-scratch: refused: ") || !strings.Contains(stderr.String(), "tracked-dir/keep contains a tracked path") {
			t.Errorf("exit %d, not a refusal of the tracked file: %s", code, stderr.String())
		}
		if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
			t.Errorf("the refusal moved %d paths (%v)", len(entries), err)
		}
		if got := read(t, filepath.Join(repo, "untracked")); got != "scratch" {
			t.Errorf("untracked holds %q after the refusal", got)
		}
	})
	// A build without its compiled-in settings refuses every call.
	t.Run("unbuilt", func(t *testing.T) {
		s := w.settings(t)
		for _, unbuilt := range []settings{{}, {Trash: s.Trash, Realpath: s.Realpath, RunGit: s.RunGit}} {
			var stdout, stderr bytes.Buffer
			if code := Main(ctx, unbuilt, []string{"untracked"}, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.HasPrefix(stderr.String(), "trash-scratch: refused: built without") {
				t.Errorf("exit %d: %s", code, stderr.String())
			}
		}
	})
}
