package taskworktree

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// The fixture's commits, as git 2.56.0 makes them: empty commits "First"
// and "Second" by T <t@e> at 2026-12-10T12:00:00Z.
const (
	firstID  = "4720fbbbf96e074ced04a6161ea07e42e5515691"
	secondID = "189e4880bc5415306cfa778571e0b9bb3a2a2a77"
)

// localConfig is git 2.56.0's `config --list --show-scope -z` in a new
// repository on macOS, its global and system config left out.
const localConfig = "local\x00core.repositoryformatversion\n0\x00local\x00core.filemode\ntrue\x00" +
	"local\x00core.bare\nfalse\x00local\x00core.logallrefupdates\ntrue\x00" +
	"local\x00core.ignorecase\ntrue\x00local\x00core.precomposeunicode\ntrue\x00"

// branchNames is git's `check-ref-format --branch` of each name the tests
// give: the name back where git takes it, and its error otherwise.
var branchNames = map[string]bool{
	"main": true, "topic/one": true, "topic": true, "x/y": true, "topic/$draft": true, "topic/it's": true,
	"-f": false, "a..b": false, "@{-1}": false, "../out": false, "": false,
}

// fixture is a repository whose origin/main is one commit behind its main,
// checked out in the main checkout, so a worktree made from origin/main
// shows it was made from BASE and not from HEAD. git answers in-process
// from refs: it makes no worktree, and records each `worktree add` it was
// asked for in added.
type fixture struct {
	main, root string
	refs       map[string]string
	// unignored makes git say the main checkout does not ignore the
	// worktrees directory; ignoreFails makes check-ignore fail as git does
	// on an error, exiting 128.
	unignored, ignoreFails bool
	// from, where set, is the directory create runs Create in, in place
	// of the main checkout.
	from string
	// linked maps each linked worktree git lists after the main checkout
	// to the branch it has checked out, "" for none.
	linked map[string]string
	// mainConfig is added to the config git reads in the main checkout.
	mainConfig string
	// sessions is where Create looks for the Claude Code sessions working
	// in a worktree.
	sessions Sessions

	mu           sync.Mutex
	added        []worktreeAdd
	ignoreChecks int
}

// worktreeAdd is a `git worktree add`: its arguments and environment.
type worktreeAdd struct {
	args, env []string
}

// newFixture makes the repository's main checkout at main, under a fresh
// directory; root is its .claude/worktrees, where the task worktrees go,
// with the links in its path resolved, as git names the main checkout.
func newFixture(t *testing.T, main string) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{main: filepath.Join(dir, main), refs: map[string]string{
		"refs/heads/main":          secondID,
		"refs/remotes/origin/main": firstID,
	}}
	// A checkout has its .git; the fixture's is empty, since git answers
	// in-process.
	if err := os.MkdirAll(filepath.Join(f.main, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	top, err := filepath.EvalSymlinks(f.main)
	if err != nil {
		t.Fatal(err)
	}
	f.root = filepath.Join(top, ".claude", "worktrees")
	return f
}

// answer is git in f's repository, as git 2.56.0 answers there.
func (f *fixture) answer(t *testing.T) git.Answer {
	return func(_ string, env []string, _ []byte, args []string) ([]byte, string, int) {
		// Create runs git in the directory it is given, and asks whether
		// the main checkout ignores the worktree in the main checkout as
		// git lists it, its links resolved.
		top := filepath.Dir(filepath.Dir(f.root))
		if len(args) < 2 || args[0] != "-C" || (args[1] != f.main && args[1] != top && (f.from == "" || args[1] != f.from)) {
			t.Errorf("git %q runs outside the main checkout %s", args, f.main)
			return nil, "fatal: unexpected\n", 128
		}
		// git takes -C with its links resolved: the main checkout by any
		// path to it is top.
		dir, err := filepath.EvalSymlinks(args[1])
		if err != nil {
			dir = args[1]
		}
		args = args[2:]
		line := func(s string) ([]byte, string, int) { return []byte(s + "\n"), "", 0 }
		switch {
		case slices.Equal(args, []string{"config", "--list", "--show-scope", "-z"}):
			return []byte(localConfig + f.mainConfig), "", 0
		case len(args) == 3 && args[0] == "check-ref-format" && args[1] == "--branch":
			ok, known := branchNames[args[2]]
			if !known {
				break
			}
			if !ok {
				return nil, "fatal: '" + args[2] + "' is not a valid branch name\n", 128
			}
			return line(args[2])
		case len(args) == 6 && strings.Join(args[:5], " ") == "rev-parse --verify --quiet --symbolic-full-name --end-of-options":
			switch name := args[5]; {
			case name == "main" || name == "origin/main":
				return line(map[string]string{"main": "refs/heads/main", "origin/main": "refs/remotes/origin/main"}[name])
			case name == firstID:
				// A commit ID names no ref: git prints an empty line.
				return line("")
			default:
				return nil, "", 1
			}
		case len(args) == 5 && strings.Join(args[:4], " ") == "rev-parse --verify --quiet --end-of-options":
			if id, ok := f.refs[strings.TrimSuffix(args[4], "^{commit}")]; ok {
				return line(id)
			}
			return nil, "", 1
		case len(args) == 4 && strings.Join(args[:3], " ") == "rev-parse --verify --quiet":
			if id, ok := f.refs[args[3]]; ok {
				return line(id)
			}
			return nil, "", 1
		case slices.Equal(args, []string{"worktree", "list", "--porcelain", "-z"}):
			// git prints the main checkout's path with its links resolved.
			out := "worktree " + top + "\x00HEAD " + secondID + "\x00branch refs/heads/main\x00\x00"
			for path, branch := range f.linked {
				at := "branch refs/heads/" + branch
				if branch == "" {
					at = "detached"
				}
				out += "worktree " + path + "\x00HEAD " + firstID + "\x00" + at + "\x00\x00"
			}
			return []byte(out), "", 0
		case len(args) == 4 && strings.Join(args[:3], " ") == "check-ignore -q --":
			// git 2.56.0, with `**/.claude/worktrees/` in
			// .git/info/exclude, exits 0 for a path under that directory
			// that does not exist yet, and 1 where nothing ignores it. Only
			// the main checkout's path names that directory: from a linked
			// worktree the same relative path is another one, which nothing
			// ignores.
			f.mu.Lock()
			f.ignoreChecks++
			f.mu.Unlock()
			switch {
			case f.ignoreFails:
				return nil, "fatal: unable to read index\n", 128
			case dir == top && !f.unignored && strings.HasPrefix(args[3], ".claude/worktrees/"):
				return nil, "", 0
			}
			return nil, "", 1
		case slices.Equal(args, []string{"rev-parse", "--path-format=absolute", "--git-path", "info/exclude"}) && dir == top:
			return line(filepath.Join(top, ".git", "info", "exclude"))
		case len(args) > 2 && args[0] == "worktree" && args[1] == "add":
			f.mu.Lock()
			f.added = append(f.added, worktreeAdd{args: args[2:], env: env})
			f.mu.Unlock()
			return nil, "", 0
		}
		t.Errorf("git %q has no answer", args)
		return nil, "fatal: unscripted\n", 128
	}
}

// create runs Create from f.from, else from the main checkout.
func (f *fixture) create(t *testing.T, branch, base string) (Result, error) {
	dir := f.main
	if f.from != "" {
		dir = f.from
	}
	return Create(git.Fake(t.Context(), f.answer(t)), dir, f.sessions, branch, base)
}

// exclude is the main checkout's .git/info/exclude, where git reads it.
func (f *fixture) exclude() string {
	return filepath.Join(filepath.Dir(filepath.Dir(f.root)), ".git", "info", "exclude")
}

// checkedOut gives f a linked worktree at path, or under a fresh directory
// where path is "", with branch checked out there, and sessions in a
// directory of their own where only the processes in alive run. It
// returns the worktree's path with its links resolved, as git prints it.
func (f *fixture) checkedOut(t *testing.T, path, branch string, alive ...int) string {
	t.Helper()
	if path == "" {
		path = filepath.Join(t.TempDir(), "linked")
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	f.linked = map[string]string{path: branch}
	f.refs["refs/heads/"+branch] = firstID
	f.sessions = Sessions{Dir: t.TempDir(), Alive: func(pid int) bool { return slices.Contains(alive, pid) }}
	return path
}

// session writes a Claude Code session record, as Claude Code 2.x writes
// it to ~/.claude/sessions/<PID>.json, for the process pid.
func (f *fixture) session(t *testing.T, pid int, record string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.sessions.Dir, strconv.Itoa(pid)+".json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
}

// wantNoWorktree fails if git was asked to add a worktree, and so a
// branch: Create makes a branch only with its worktree.
func (f *fixture) wantNoWorktree(t *testing.T) {
	t.Helper()
	if len(f.added) != 0 {
		t.Errorf("refused, but asked git to add worktrees %q", f.added)
	}
}

// wantAdded fails unless git was asked for one worktree, with args.
func (f *fixture) wantAdded(t *testing.T, args ...string) worktreeAdd {
	t.Helper()
	if len(f.added) != 1 || !slices.Equal(f.added[0].args, args) {
		t.Fatalf("asked git to add worktrees %q, want one with %q", f.added, args)
	}
	return f.added[0]
}

// wantRefusal fails unless err is a refusal whose message holds each of
// want and goes on to say what to do instead.
func wantRefusal(t *testing.T, err error, want ...string) {
	t.Helper()
	var r refusal.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want a refusal", err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refusal %q does not name %q", err, w)
		}
	}
	if !refusal.SaysInstead(err.Error()) {
		t.Errorf("refusal %q does not say what to do instead", err)
	}
}

func TestClaudeSessions(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := ClaudeSessions(env.New(home, "HOME="+home))
	if want := filepath.Join(home, ".claude", "sessions"); s.Dir != want {
		t.Errorf("sessions dir %q, want %q, where Claude Code keeps its records", s.Dir, want)
	}
	if !s.Alive(os.Getpid()) {
		t.Errorf("this test's process %d is not alive", os.Getpid())
	}
	// A process that has exited and been reaped no longer exists. The
	// child is this test binary, running no test, given an environment
	// and directory of its own rather than the runner's PATH.
	exe, err := os.Executable() // os.Args[0] may be relative to the runner's directory
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^$")
	cmd.Env = []string{"HOME=" + home}
	cmd.Dir = home
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if s.Alive(cmd.Process.Pid) {
		t.Errorf("exited process %d is alive", cmd.Process.Pid)
	}
}

func TestCreate(t *testing.T) {
	t.Parallel()
	t.Run("makes the branch from BASE and its worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		got, err := f.create(t, "topic/one", "origin/main")
		if err != nil {
			t.Fatal(err)
		}
		// One level under root, whatever the branch: from inside another
		// worktree, Claude Code's EnterWorktree enters only such a
		// directory without asking.
		want := filepath.Join(f.root, "topic+one")
		if got.Worktree != want || got.Branch != "topic/one" || got.Base != "refs/remotes/origin/main" || got.Commit != firstID || got.Recovered {
			t.Errorf("got %+v, want worktree %s on topic/one from refs/remotes/origin/main at %s", got, want, firstID)
		}
		// --no-track: the signing pass refuses a branch that tracks the
		// default branch.
		f.wantAdded(t, "--no-track", "-b", "topic/one", want, firstID)
		// The Goal's budget: one check-ignore per worktree, and no write to
		// info/exclude where git already ignores the directory.
		if f.ignoreChecks != 1 {
			t.Errorf("ran check-ignore %d times, want once", f.ignoreChecks)
		}
		if _, err := os.Lstat(f.exclude()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("wrote %s where git already ignores the worktrees directory: %v", f.exclude(), err)
		}
	})

	t.Run("reads the ignore rules of the main checkout when run from a linked worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		f.from = f.checkedOut(t, "", "other")
		if _, err := f.create(t, "topic", "origin/main"); err != nil {
			t.Fatal(err)
		}
		f.wantAdded(t, "--no-track", "-b", "topic", filepath.Join(f.root, "topic"), firstID)
		if _, err := os.Lstat(f.exclude()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("wrote %s where the main checkout already ignores the worktrees directory: %v", f.exclude(), err)
		}
	})

	t.Run("refuses a main checkout git lists without its .git", func(t *testing.T) {
		t.Parallel()
		// For a submodule, git lists the superproject's .git/modules/NAME
		// as the main checkout, which has no .git of its own: a worktree
		// there would land inside the superproject's git data.
		f := newFixture(t, "src/repo")
		if err := os.Remove(filepath.Join(f.main, ".git")); err != nil {
			t.Fatal(err)
		}
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "submodule")
		f.wantNoWorktree(t)
	})

	t.Run("says what a coordinator does next", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		got, err := f.create(t, "topic/one", "origin/main")
		if err != nil {
			t.Fatal(err)
		}
		top, err := filepath.EvalSymlinks(f.main)
		if err != nil {
			t.Fatal(err)
		}
		steps := got.NextSteps()
		// EnterWorktree from the main checkout, then ExitWorktree keep, is
		// what lets a sandboxed Claude Code session write the worktree's
		// git data; set replaces WORKTREES, so the command keeps the list.
		for _, want := range []string{
			"`cd` to the repository's main checkout, " + top + ", as a command of its own", "EnterWorktree", "`path` " + got.Worktree,
			"ExitWorktree", "`action` `keep`", "before spawning a sub-agent",
			"`agent-plan set PLAN WORKTREES CURRENT... '" + got.Worktree + "'`", "replaces",
		} {
			if !strings.Contains(steps, want) {
				t.Errorf("next steps %q do not name %q", steps, want)
			}
		}
	})

	t.Run("quotes the worktree in the command it prints", func(t *testing.T) {
		t.Parallel()
		// git takes $ and ' in a branch name: the shell the command is
		// pasted into would expand the one and end the quote at the other.
		for _, c := range []struct{ branch, quoted string }{
			{"topic/$draft", "topic+$draft"},
			{"topic/it's", `topic+it'\''s`},
		} {
			f := newFixture(t, "src/repo")
			got, err := f.create(t, c.branch, "origin/main")
			if err != nil {
				t.Fatal(err)
			}
			want := "`agent-plan set PLAN WORKTREES CURRENT... '" + filepath.Join(f.root, c.quoted) + "'`"
			if !strings.Contains(got.NextSteps(), want) {
				t.Errorf("next steps %q do not name %q", got.NextSteps(), want)
			}
		}
	})

	t.Run("writes the JSON it wrote before", func(t *testing.T) {
		t.Parallel()
		// Scripts parse the JSON on stdout, so the next steps, which go
		// to stderr, add no key to it.
		f := newFixture(t, "src/repo")
		got, err := f.create(t, "topic/one", "origin/main")
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]any
		if err := json.Unmarshal(data, &keys); err != nil {
			t.Fatal(err)
		}
		if names := slices.Sorted(maps.Keys(keys)); !slices.Equal(names, []string{"base", "branch", "commit", "recovered", "worktree"}) {
			t.Errorf("JSON %s has keys %q, want base, branch, commit, recovered and worktree", data, names)
		}
	})

	t.Run("adds the worktrees directory to info/exclude where the main checkout does not ignore it", func(t *testing.T) {
		t.Parallel()
		// Without the line, the main checkout's status would list every
		// task worktree. The line goes after what the file holds, which
		// may or may not end in a newline, and the file may not exist yet.
		// Where the line ends the file and git still does not ignore the
		// directory, a rule of a file git reads after info/exclude, such as
		// .gitignore, overrides it, and it is not added again; where a `!`
		// rule follows it in info/exclude, adding it again ends the file
		// with it, which overrides that rule.
		for _, c := range []struct{ name, before, after string }{
			{"no file", "", "**/.claude/worktrees/\n"},
			{"unterminated", "# git ls-files --others\n*.swp", "# git ls-files --others\n*.swp\n**/.claude/worktrees/\n"},
			{"terminated", "*.swp\n", "*.swp\n**/.claude/worktrees/\n"},
			{"already last", "*.swp\n**/.claude/worktrees/\n\n", "*.swp\n**/.claude/worktrees/\n\n"},
			{"a negation follows it", "**/.claude/worktrees/\n!/.claude/worktrees/\n", "**/.claude/worktrees/\n!/.claude/worktrees/\n**/.claude/worktrees/\n"},
			{"commented out", "# **/.claude/worktrees/\n", "# **/.claude/worktrees/\n**/.claude/worktrees/\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t, "src/repo")
				f.unignored = true
				if c.before != "" {
					if err := os.MkdirAll(filepath.Dir(f.exclude()), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(f.exclude(), []byte(c.before), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.create(t, "topic", "origin/main"); err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(f.exclude())
				if err != nil || string(got) != c.after {
					t.Errorf("info/exclude holds %q (%v), want %q", got, err, c.after)
				}
				f.wantAdded(t, "--no-track", "-b", "topic", filepath.Join(f.root, "topic"), firstID)
			})
		}
	})

	t.Run("fails where git cannot say whether it ignores the worktrees directory", func(t *testing.T) {
		t.Parallel()
		// An error is no answer: it neither refuses nor reads as ignored.
		f := newFixture(t, "src/repo")
		f.ignoreFails = true
		_, err := f.create(t, "topic", "origin/main")
		var r refusal.Refusal
		if err == nil || errors.As(err, &r) {
			t.Fatalf("got %v, want git's error", err)
		}
		if _, err := os.Lstat(f.exclude()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("wrote %s on git's error: %v", f.exclude(), err)
		}
		f.wantNoWorktree(t)
	})

	t.Run("refuses a worktrees directory reached through a link", func(t *testing.T) {
		t.Parallel()
		// A sandboxed agent working in the main checkout can write its
		// .claude, so a link there could send the worktree anywhere.
		f := newFixture(t, "src/repo")
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(f.main, ".claude")); err != nil {
			t.Fatal(err)
		}
		top, err := filepath.EvalSymlinks(f.main)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.create(t, "topic", "origin/main")
		// git names the main checkout with its links resolved.
		wantRefusal(t, err, "link", filepath.Join(top, ".claude"))
		f.wantNoWorktree(t)
	})

	t.Run("refuses a worktree whose path leads out of the root through a link", func(t *testing.T) {
		t.Parallel()
		// A sandboxed agent can write root, so a link there could send the
		// worktree, made outside the sandbox, anywhere.
		f := newFixture(t, "src/repo")
		outside := t.TempDir()
		if err := os.MkdirAll(f.root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(f.root, "x+y")); err != nil {
			t.Fatal(err)
		}
		_, err := f.create(t, "x/y", "origin/main")
		wantRefusal(t, err, "link")
		f.wantNoWorktree(t)
	})

	t.Run("refuses a branch whose directory another branch's worktree has", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		taken := f.checkedOut(t, filepath.Join(f.root, "topic+one"), "topic+one")
		_, err := f.create(t, "topic/one", "origin/main")
		wantRefusal(t, err, taken+" already exists", "name another branch")
		f.wantNoWorktree(t)
	})

	t.Run("checks out with git-lfs told to leave pointers alone", func(t *testing.T) {
		t.Parallel()
		// git-lfs, run as a filter by the operator's global config, reads
		// GIT_LFS_SKIP_SMUDGE; without it, it would download outside the
		// sandbox.
		f := newFixture(t, "src/repo")
		if _, err := f.create(t, "topic", "main"); err != nil {
			t.Fatal(err)
		}
		add := f.wantAdded(t, "--no-track", "-b", "topic", filepath.Join(f.root, "topic"), secondID)
		if !slices.Contains(add.env, "GIT_LFS_SKIP_SMUDGE=1") {
			t.Errorf("worktree add ran without GIT_LFS_SKIP_SMUDGE=1: %q", add.env)
		}
	})

	t.Run("recovers a branch an earlier attempt left without a worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		// What a sandboxed `git worktree add -b` leaves: the branch, and
		// no worktree.
		f.refs["refs/heads/topic"] = firstID
		got, err := f.create(t, "topic", "origin/main")
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(f.root, "topic")
		if got.Worktree != want || !got.Recovered || got.Commit != firstID {
			t.Errorf("got %+v, want worktree %s recovered at %s", got, want, firstID)
		}
		f.wantAdded(t, want, "topic")
	})

	t.Run("refuses a branch that exists elsewhere than BASE", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		f.refs["refs/heads/topic"] = secondID
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "topic", "already exists")
		f.wantNoWorktree(t)
	})

	t.Run("refuses a branch checked out in another worktree", func(t *testing.T) {
		t.Parallel()
		// No session works there, so the refusal says to enter it.
		f := newFixture(t, "src/repo")
		linked := f.checkedOut(t, "", "topic")
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "already checked out in "+linked, "EnterWorktree")
		if strings.Contains(err.Error(), "SendMessage") {
			t.Errorf("refusal %q names a session where none works", err)
		}
		f.wantNoWorktree(t)
	})

	t.Run("names the live session working in the worktree that has the branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		linked := f.checkedOut(t, "", "topic", 101, 103)
		// 101 works in the worktree, 102 did and has exited, and 103 works
		// in a directory whose name only begins with the worktree's.
		f.session(t, 101, `{"pid":101,"sessionId":"aaaa","cwd":"`+filepath.Join(linked, "sub")+`","name":"builder-one","status":"busy"}`)
		f.session(t, 102, `{"pid":102,"sessionId":"bbbb","cwd":"`+linked+`","name":"exited-one"}`)
		f.session(t, 103, `{"pid":103,"sessionId":"cccc","cwd":"`+linked+`-other","name":"elsewhere"}`)
		f.session(t, 104, `not json`)
		_, err := f.create(t, "topic", "origin/main")
		// AGENTS.md lets a session message only the sessions that made its
		// plan's commits or that it started.
		// The handoff holds only under AGENTS.md's rule for messaging
		// another session: top-level, and either it made the plan's pull
		// requests' commits or this session started it.
		wantRefusal(t, err, linked, "`builder-one`", "SendMessage", "second session", "top-level session",
			"your plan's pull requests' commits (`agent-plan commits`)", "`agent-spawn`")
		for _, other := range []string{"exited-one", "elsewhere"} {
			if strings.Contains(err.Error(), other) {
				t.Errorf("refusal %q names session %s, which does not work in %s", err, other, linked)
			}
		}
		f.wantNoWorktree(t)
	})

	t.Run("names a live session without a name by its process", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		linked := f.checkedOut(t, "", "topic", 105)
		f.session(t, 105, `{"pid":105,"sessionId":"dddd","cwd":"`+linked+`"}`)
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "process 105", "ListAgents", "SendMessage")
		f.wantNoWorktree(t)
	})

	t.Run("names the live session in the branch's own task worktree", func(t *testing.T) {
		t.Parallel()
		// The branch's worktree is where this command would put it, as
		// when the command made it, so that path exists too.
		f := newFixture(t, "src/repo")
		linked := f.checkedOut(t, filepath.Join(f.root, "topic"), "topic", 106)
		f.session(t, 106, `{"pid":106,"sessionId":"eeee","cwd":"`+linked+`","name":"builder-two"}`)
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "already checked out in "+linked, "`builder-two`", "SendMessage")
		f.wantNoWorktree(t)
	})

	t.Run("names the session in the main checkout, not those in its task worktrees", func(t *testing.T) {
		t.Parallel()
		// The task worktrees sit inside the main checkout, but a session
		// working in one does not work in the main checkout.
		f := newFixture(t, "src/repo")
		f.checkedOut(t, "", "other", 107, 108)
		top := filepath.Dir(filepath.Dir(f.root))
		f.session(t, 107, `{"pid":107,"sessionId":"ffff","cwd":"`+top+`","name":"in-main"}`)
		f.session(t, 108, `{"pid":108,"sessionId":"gggg","cwd":"`+filepath.Join(f.root, "other")+`","name":"in-task"}`)
		_, err := f.create(t, "main", "origin/main")
		wantRefusal(t, err, "already checked out in "+top, "`in-main`")
		if strings.Contains(err.Error(), "in-task") {
			t.Errorf("refusal %q names a session working in a task worktree, not the main checkout", err)
		}
		f.wantNoWorktree(t)
	})

	t.Run("refuses a BASE that is no ref", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		for _, base := range []string{firstID, "origin/main~1", "nonesuch", "--orphan"} {
			_, err := f.create(t, "topic", base)
			wantRefusal(t, err, "not a ref")
		}
		f.wantNoWorktree(t)
	})

	t.Run("refuses a BRANCH git takes for no branch name", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		for _, branch := range []string{"-f", "a..b", "@{-1}", "../out", ""} {
			_, err := f.create(t, branch, "origin/main")
			wantRefusal(t, err, "branch name")
		}
		f.wantNoWorktree(t)
	})
}
