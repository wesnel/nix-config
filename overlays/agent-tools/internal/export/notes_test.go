package export

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// synced is the commit HEAD and origin/main are at in notesGit.
const synced = "9f615759dfc4d999b52f4ad2853c6b238aacbf68"

// outside is t's context with git answered as outside any repository,
// where plans asks only for the top level, as git 2.56.0 answered.
func outside(t *testing.T) context.Context {
	return git.Fake(t.Context(), func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		if !slices.Equal(args[len(args)-2:], []string{"rev-parse", "--show-toplevel"}) {
			t.Errorf("git %q: not answered", args)
		}
		return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
	})
}

// notesGit is ctx with the git of fixture's notes repository answered as
// a sync leaves it: HEAD and origin/main at synced, holding box's plan
// files, mac's and three digests; mac's plan last committed at
// theirsCommitted; a fetch done; a change staged; and box's loop plan
// changed since, so its blob in the worktree is not origin's. A plan's
// worktree, which the export reads none of, is missing. The replies are
// git 2.56.0's to the same fixture.
func notesGit(t *testing.T, ctx context.Context, notes string) context.Context {
	t.Helper()
	write(t, filepath.Join(notes, ".git", "FETCH_HEAD"), synced+"\t\tbranch 'main' of origin\n")
	const ws = "agents/workstream-agent-tooling-ghp-sentinelaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.box.org"
	// Each blob is the same in origin/main and the worktree but the loop
	// plan's.
	const blobs = "3d10c289aea2e8bda9fd85cbe75e37aeb1194996\n9b6382eb66d379d81c09afc3299c6d22b1bcd04b\n" +
		"8d597aacfc09694e3fc4be02277e2ec571d7b37a\ndde3c322aaa7645ba4403881651859d3f5945529\n" +
		"540ec2f37aa52ae95d328009fc15a31601c19d09\ne5dc87b10a9765927c2cbfd7e3d151e1c1e257a6\n" +
		"560d4eb9fa4894daff48c5292fafdbbcb898b3d4\n2528f75643f94b63b61d0360aac3601427870864\n" +
		"92980e4d163207f6375c043e65f1923deeab3d4e\n"
	inNotes := gittest.Script(t,
		gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: notes + "\n"},
		gittest.Reply{Args: []string{"config", "--local", "commit.gpgsign", "false"}},
		gittest.Reply{Args: []string{"rev-parse", "--git-path", "FETCH_HEAD"}, Stdout: ".git/FETCH_HEAD\n"},
		gittest.Reply{Args: []string{"rev-parse", "-q", "--verify", "HEAD"}, Stdout: synced + "\n"},
		gittest.Reply{Args: []string{"rev-parse", "-q", "--verify", "HEAD^{commit}"}, Stdout: synced + "\n"},
		gittest.Reply{Args: []string{"rev-parse", "-q", "--verify", "refs/remotes/origin/main"}, Stdout: synced + "\n"},
		gittest.Reply{Args: []string{"symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"}, Stdout: "origin/main\n"},
		gittest.Reply{Args: []string{"diff", "--cached", "--quiet", synced}, Code: 1},
		gittest.Reply{Args: []string{"log", "-1", "--format=%cI", "HEAD"}, Stdout: theirsCommitted + "\n"},
		gittest.Reply{Args: []string{"log", "-1", "--format=%cI", "refs/remotes/origin/main"},
			Stdout: day.Format(time.RFC3339) + "\n"},
		gittest.Reply{Args: []string{"ls-tree", "--name-only", "refs/remotes/origin/main", "--", "agents/"},
			Stdout: "agents/20261014130500-halted.box.log.org\nagents/20261014130500-halted.box.org\n" +
				"agents/20261014130500-loop.box.P1.org\nagents/20261014130500-loop.box.log.org\n" +
				"agents/20261014130500-loop.box.org\nagents/20261014130500-theirs.mac.log.org\n" +
				"agents/20261014130500-theirs.mac.org\n" + ws + "\n"},
		gittest.Reply{Args: []string{"ls-tree", "-r", "--name-only", "refs/remotes/origin/main", "--", "digests", "brag"},
			Stdout: "digests/2026/10-12-demo.org\ndigests/2026/10-13-demo.org\ndigests/2026/10-15-demo.org\n"},
		gittest.Reply{Args: []string{"ls-tree", "-z", "refs/remotes/origin/main", "--"},
			Stdout: "100644 blob 3d10c289aea2e8bda9fd85cbe75e37aeb1194996\tagents/20261014130500-halted.box.log.org\x00" +
				"100644 blob 9b6382eb66d379d81c09afc3299c6d22b1bcd04b\tagents/20261014130500-halted.box.org\x00" +
				"100644 blob 8d597aacfc09694e3fc4be02277e2ec571d7b37a\tagents/20261014130500-loop.box.P1.org\x00" +
				"100644 blob dde3c322aaa7645ba4403881651859d3f5945529\tagents/20261014130500-loop.box.log.org\x00" +
				"100644 blob 0f3a0a28ff872fe325803b720da5ff30bc75415e\tagents/20261014130500-loop.box.org\x00" +
				"100644 blob e5dc87b10a9765927c2cbfd7e3d151e1c1e257a6\t" + ws + "\x00" +
				"100644 blob 560d4eb9fa4894daff48c5292fafdbbcb898b3d4\tdigests/2026/10-12-demo.org\x00" +
				"100644 blob 2528f75643f94b63b61d0360aac3601427870864\tdigests/2026/10-13-demo.org\x00" +
				"100644 blob 92980e4d163207f6375c043e65f1923deeab3d4e\tdigests/2026/10-15-demo.org\x00"},
		// TestSentinel's plan without a log, never synced, comes first.
		gittest.Reply{Args: []string{"hash-object", "--", "agents/20261014130500-broken.box.org"},
			Stdout: "77ff6acb96ae10bcaa8afc4db29ec83c8251ffe1\n" + blobs},
		gittest.Reply{Args: []string{"hash-object", "--"}, Stdout: blobs},
	)
	elsewhere := gittest.Script(t, gittest.Reply{Args: []string{"-C", "/w/SENTINEL-worktree"},
		Stderr: "fatal: cannot change to '/w/SENTINEL-worktree': No such file or directory\n", Code: 128})
	return git.Fake(ctx, func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
		if len(args) < 2 || args[0] != "-C" || args[1] != notes {
			return elsewhere(dir, environ, stdin, args)
		}
		args = args[2:]
		for len(args) >= 2 && args[0] == "-c" {
			args = args[2:]
		}
		return inNotes(dir, environ, stdin, args)
	})
}
