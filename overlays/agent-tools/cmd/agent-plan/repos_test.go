package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// These tests start no git process, so that they stay fast. A test's git
// is answered in this process, in the context setup or faked returns: in
// each directory the test names with answerIn, by the replies the test
// wrote for it there, git 2.56.0's output as literals; anywhere else as git
// answers outside any repository. A command in a named directory with no
// reply fails the test, naming it.

// The commits `git commit --allow-empty` makes by T <t@e> at
// 2026-12-10T12:00:00Z: base and loop as a branch's first commit, with
// subjects "base" and "Add the loop", and tip with subject "tip" on base.
const (
	baseID = "027711ea992ab85e333f7782729421615198d9ba"
	tipID  = "ed8d4be25f0c8eed76b07b9af51341a1b3c55077"
	loopID = "330b2eb3fdf2125a03b57c3de230a473faf83858"
)

// What git says outside any repository.
const notARepo = "fatal: not a git repository (or any of the parent directories): .git\n"

// answers are the replies a test wrote, by the directory they are given in.
type answers struct {
	mu    sync.Mutex
	byDir map[string]git.Answer
}

type answersKey struct{}

// faked is ctx with git answered by the replies the test gives answerIn,
// outside any repository until it gives some.
func faked(t *testing.T, ctx context.Context) context.Context {
	a := &answers{byDir: map[string]git.Answer{}}
	return git.Fake(context.WithValue(ctx, answersKey{}, a), a.answer)
}

// outsideRepos answers every git command as git does outside any
// repository, for agent-plan run as a child process, which a test runs
// only there.
func outsideRepos(string, []string, []byte, []string) ([]byte, string, int) {
	return nil, notARepo, 128
}

// answerIn has git answer each command run in dir under ctx with the first
// of replies whose Args begin its own.
func answerIn(ctx context.Context, t *testing.T, dir string, replies ...gittest.Reply) {
	t.Helper()
	a, ok := ctx.Value(answersKey{}).(*answers)
	if !ok {
		t.Fatal("the context has no answers: make it with setup or faked")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byDir[dir] = gittest.Script(t, replies...)
}

// newCheckout is a repository's main checkout on branch, in a directory of
// the test's own with a .git directory on disk, where git answers with
// replies, then as checkoutReplies says.
func newCheckout(ctx context.Context, t *testing.T, branch string, replies ...gittest.Reply) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// agent-plan writes in the git directory, as Pull's check that it may
	// does.
	if err := os.Mkdir(filepath.Join(top, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(top, ".git")
	answerIn(ctx, t, top, append(replies, checkoutReplies(top, gitDir, gitDir, branch)...)...)
	return top
}

// checkoutReplies are what git says in top, a work tree on branch whose
// git directory is gitDir and the repository's common, of where it is.
func checkoutReplies(top, gitDir, common, branch string) []gittest.Reply {
	return []gittest.Reply{
		{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: top + "\n"},
		{Args: []string{"branch", "--show-current"}, Stdout: branch + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"}, Stdout: gitDir + "\n" + common + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: common + "\n"},
	}
}

// originReply is git's reply to `git remote get-url origin` where origin
// is url, or where there is no origin for "".
func originReply(url string) gittest.Reply {
	if url == "" {
		return gittest.Reply{Args: []string{"remote", "get-url", "origin"}, Stderr: "error: No such remote 'origin'\n", Code: 2}
	}
	return gittest.Reply{Args: []string{"remote", "get-url", "origin"}, Stdout: url + "\n"}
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
	a.mu.Lock()
	answer, ok := a.byDir[dir]
	a.mu.Unlock()
	if !ok {
		return nil, notARepo, 128
	}
	return answer(dir, e, stdin, args)
}
