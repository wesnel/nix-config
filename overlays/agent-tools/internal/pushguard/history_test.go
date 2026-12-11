package pushguard

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// history is a repository a test pushes from: its commits by subject, and
// what git 2.56.0 answered the guard there (recorded_test.go), with the
// repository at /repo, every commit made at 2026-12-10T12:00:00Z, and the
// commands that read standard input answered only for the input recorded in
// stdin.
//
// TestCheck's checkout is a private fork, origin
// git@github.com:org/private.git, of upstream https://github.com/org/public,
// with a mirror git@git.sr.ht:~me/mirror: upstream/main is "public base",
// origin/main "private work" on it, and "new public fix" is a branch from
// "public base". The other tests' checkout has user.email
// operator@example.com, SSH signing with a key its allowed-signers file
// names, and origin fetching from git@github.com:org/repo.git and pushing to
// it and to git@git.sr.ht:~me/repo, whose origin/main is "published
// unsigned"; each case adds the commits it names and sets the config it
// says.
type history struct {
	commits map[string]string
	replies []gittest.Reply
	stdin   map[string]string
}

// answered is git answering as it did in t's repository, and that
// repository's commits by subject.
func answered(t *testing.T) (context.Context, map[string]string) {
	t.Helper()
	h, ok := recorded[t.Name()]
	if !ok {
		t.Fatalf("no history recorded for %s", t.Name())
	}
	return git.Fake(t.Context(), h.answer(t)), h.commits
}

// answer gives each command the reply recorded for exactly its args, as
// gittest.Script's prefix match would give `git remote`'s to `git remote
// get-url`.
func (h history) answer(t *testing.T) git.Answer {
	return func(_ string, _ []string, stdin []byte, args []string) ([]byte, string, int) {
		if want, ok := h.stdin[strings.Join(args, " ")]; ok && string(stdin) != want {
			t.Errorf("git %q read %q, not the recorded %q", args, stdin, want)
			return nil, "fatal: unrecorded input", 128
		}
		for _, r := range h.replies {
			if slices.Equal(args, r.Args) {
				return []byte(r.Stdout), r.Stderr, r.Code
			}
		}
		t.Errorf("git %q has no recorded reply", args)
		return nil, "fatal: unrecorded", 128
	}
}
