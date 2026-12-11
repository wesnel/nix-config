package plans

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// These tests start no git process, so that they stay fast. The git of a
// context testCtx gives is answered in this process: in each directory a
// test names with answerIn, by the replies the test wrote for it there,
// git 2.56.0's output as literals; anywhere else as git answers outside
// any repository. A command in a named directory with no reply fails the
// test, naming it.

// The commits `git commit --allow-empty` makes by T <t@e> at
// 2026-12-10T12:00:00Z: base as a branch's first commit, with subject
// "base", and tip with subject "tip" on base.
const (
	baseID = "027711ea992ab85e333f7782729421615198d9ba"
	tipID  = "ed8d4be25f0c8eed76b07b9af51341a1b3c55077"
)

// What git says outside any repository.
const notARepo = "fatal: not a git repository (or any of the parent directories): .git\n"

// answers are the replies a test wrote, by the directory they are given in.
type answers struct {
	mu    sync.Mutex
	byDir map[string]git.Answer
}

type answersKey struct{}

// testCtx is t.Context() with git answered by the replies the test gives
// answerIn, outside any repository until it gives some.
func testCtx(t *testing.T) context.Context {
	a := &answers{byDir: map[string]git.Answer{}}
	return git.Fake(context.WithValue(t.Context(), answersKey{}, a), a.answer)
}

// answerIn has git answer each command run in dir under ctx with the first
// of replies whose Args begin its own.
func answerIn(ctx context.Context, t *testing.T, dir string, replies ...gittest.Reply) {
	t.Helper()
	a, ok := ctx.Value(answersKey{}).(*answers)
	if !ok {
		t.Fatal("the context has no answers: make it with testCtx")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byDir[dir] = gittest.Script(t, replies...)
}

// repoDir is a new directory of the test's own, with no symlinks in its
// path, holding a .git directory, as for code that looks there.
func repoDir(t *testing.T) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(top, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return top
}

// answer reads the directory and the command out of the -C and -c options
// a command begins with, as git does.
func (a *answers) answer(dir string, e []string, stdin []byte, args []string) ([]byte, string, int) {
	for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c") {
		if args[0] == "-C" {
			if filepath.IsAbs(args[1]) {
				dir = args[1]
			} else {
				dir = filepath.Join(dir, args[1])
			}
		}
		args = args[2:]
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, "fatal: cannot change to '" + dir + "': No such file or directory\n", 128
	}
	a.mu.Lock()
	answer, ok := a.byDir[dir]
	a.mu.Unlock()
	if !ok {
		return nil, notARepo, 128
	}
	return answer(dir, e, stdin, args)
}

// newPlanIn is newPlan made with ctx's git, for a test that gives it
// replies.
func newPlanIn(ctx context.Context, t *testing.T, c Config, slug string) Plan {
	t.Helper()
	made, err := c.New(ctx, NewOptions{Title: "Add the loop", Slug: slug, Repos: []string{"o/r"},
		Branches: []string{"main..loop"}, Worktrees: []string{"/w/loop"}, Sessions: []string{"claude:abc"},
		Harness: "claude"}, day)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Open(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
