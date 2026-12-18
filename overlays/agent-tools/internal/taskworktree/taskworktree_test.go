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
	"topic/one": true, "topic": true, "x/y": true, "topic/$draft": true, "topic/it's": true,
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
	// linked maps each linked worktree git lists after the main checkout
	// to the branch it has checked out.
	linked map[string]string
	// sessions is where Create looks for the Claude Code sessions working
	// in a worktree.
	sessions Sessions

	mu    sync.Mutex
	added []worktreeAdd
}

// worktreeAdd is a `git worktree add`: its arguments and environment.
type worktreeAdd struct {
	args, env []string
}

// newFixture makes the repository's main checkout at main, under a fresh
// directory; root is that directory's worktrees, where the task worktrees
// go.
func newFixture(t *testing.T, main string) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{main: filepath.Join(dir, main), root: filepath.Join(dir, "worktrees"), refs: map[string]string{
		"refs/heads/main":          secondID,
		"refs/remotes/origin/main": firstID,
	}}
	if err := os.MkdirAll(f.main, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// answer is git in f's repository, as git 2.56.0 answers there.
func (f *fixture) answer(t *testing.T) git.Answer {
	return func(_ string, env []string, _ []byte, args []string) ([]byte, string, int) {
		if len(args) < 2 || args[0] != "-C" || args[1] != f.main {
			t.Errorf("git %q runs outside the main checkout %s", args, f.main)
			return nil, "fatal: unexpected\n", 128
		}
		args = args[2:]
		line := func(s string) ([]byte, string, int) { return []byte(s + "\n"), "", 0 }
		switch {
		case slices.Equal(args, []string{"config", "--list", "--show-scope", "-z"}):
			return []byte(localConfig), "", 0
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
			top, err := filepath.EvalSymlinks(f.main)
			if err != nil {
				t.Error(err)
			}
			out := "worktree " + top + "\x00HEAD " + secondID + "\x00branch refs/heads/main\x00\x00"
			for path, branch := range f.linked {
				out += "worktree " + path + "\x00HEAD " + firstID + "\x00branch refs/heads/" + branch + "\x00\x00"
			}
			return []byte(out), "", 0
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

// create runs Create from the main checkout.
func (f *fixture) create(t *testing.T, branch, base string) (Result, error) {
	return Create(git.Fake(t.Context(), f.answer(t)), f.main, f.root, f.sessions, branch, base)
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

func TestRoot(t *testing.T) {
	config := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("is the config's worktrees", func(t *testing.T) {
		path := config(t, `{"worktrees": "/h/.claude/worktrees"}`)
		if got, err := Root(path); err != nil || got != "/h/.claude/worktrees" {
			t.Errorf("got %q, %v, want /h/.claude/worktrees", got, err)
		}
	})

	t.Run("refuses a config without an absolute worktrees", func(t *testing.T) {
		for _, content := range []string{`{}`, `{"worktrees": "~/.claude/worktrees"}`, `not json`} {
			got, err := Root(config(t, content))
			if err == nil {
				t.Errorf("config %s: got %q, want an error", content, got)
			} else if !refusal.SaysInstead(err.Error()) {
				t.Errorf("config %s: %q does not say what to do instead", content, err)
			}
		}
	})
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
		want := filepath.Join(f.root, "repo", "topic", "one")
		if got.Worktree != want || got.Branch != "topic/one" || got.Base != "refs/remotes/origin/main" || got.Commit != firstID || got.Recovered {
			t.Errorf("got %+v, want worktree %s on topic/one from refs/remotes/origin/main at %s", got, want, firstID)
		}
		// --no-track: the signing pass refuses a branch that tracks the
		// default branch.
		f.wantAdded(t, "--no-track", "-b", "topic/one", want, firstID)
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
			{"topic/$draft", "topic/$draft"},
			{"topic/it's", `topic/it'\''s`},
		} {
			f := newFixture(t, "src/repo")
			got, err := f.create(t, c.branch, "origin/main")
			if err != nil {
				t.Fatal(err)
			}
			want := "`agent-plan set PLAN WORKTREES CURRENT... '" + filepath.Join(f.root, "repo", c.quoted) + "'`"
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

	t.Run("refuses a worktree in the main checkout", func(t *testing.T) {
		t.Parallel()
		// The main checkout is where the task worktrees go, so the
		// worktree would be inside it.
		f := newFixture(t, "worktrees/repo")
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "main checkout", f.main)
		f.wantNoWorktree(t)
	})

	t.Run("refuses a worktree in the main checkout reached through a link", func(t *testing.T) {
		t.Parallel()
		// root/repo is a link to the main checkout, so the worktree's path
		// names the main checkout only once the link is resolved.
		f := newFixture(t, "src/repo")
		if err := os.MkdirAll(f.root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f.main, filepath.Join(f.root, "repo")); err != nil {
			t.Fatal(err)
		}
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "main checkout")
		f.wantNoWorktree(t)
	})

	t.Run("refuses a worktree whose path leads out of the root through a link", func(t *testing.T) {
		t.Parallel()
		// A sandboxed agent can write root, so a link there could send the
		// worktree, made outside the sandbox, anywhere.
		f := newFixture(t, "src/repo")
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(f.root, "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(f.root, "repo", "x")); err != nil {
			t.Fatal(err)
		}
		_, err := f.create(t, "x/y", "origin/main")
		wantRefusal(t, err, "link")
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
		add := f.wantAdded(t, "--no-track", "-b", "topic", filepath.Join(f.root, "repo", "topic"), secondID)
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
		want := filepath.Join(f.root, "repo", "topic")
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
		linked := f.checkedOut(t, filepath.Join(f.root, "repo", "topic"), "topic", 106)
		f.session(t, 106, `{"pid":106,"sessionId":"eeee","cwd":"`+linked+`","name":"builder-two"}`)
		_, err := f.create(t, "topic", "origin/main")
		wantRefusal(t, err, "already checked out in "+linked, "`builder-two`", "SendMessage")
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
