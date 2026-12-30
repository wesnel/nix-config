package taskworktree

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Detached is the worktree at Path of name in the main checkout of the
// repository containing dir, on no branch, with commit checked out and
// nothing else in it. It is for a tool that owns name: one already there is
// deleted and made again, so whatever an earlier use left in it is lost.
// Checking out over it would not do: an agent can write its .git file and
// its index, which can keep git from putting a file back.
func Detached(ctx context.Context, dir, name, commit string) (string, error) {
	r := repo{g: git.In(ctx), dir: dir}
	if err := r.g.CheckConfig(dir); err != nil {
		return "", err
	}
	trees, err := r.worktrees()
	if err != nil {
		return "", err
	}
	main, err := mainCheckout(trees)
	if err != nil {
		return "", err
	}
	target, err := r.place(main, name)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); err == nil {
		if err := owned(trees, main, target); err != nil {
			return "", err
		}
		if err := os.RemoveAll(target); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	// An agent can write refs/replace too, which gives other contents for
	// what commit holds. --force makes again a worktree git still lists
	// after its directory was deleted; twice, also one git keeps locked
	// because its making was killed.
	_, err = r.g.RunLong([]string{"GIT_LFS_SKIP_SMUDGE=1", "GIT_NO_REPLACE_OBJECTS=1"},
		"-C", dir, "worktree", "add", "--detach", "--force", "--force", target, commit)
	return target, err
}

// owned refuses target where it is no worktree among trees, or holds a
// branch.
func owned(trees []worktree, main worktree, target string) error {
	for _, w := range trees {
		if w.path != target {
			continue
		}
		if w.branch != "" {
			return refusal.New("%s has %s checked out, and making it again would lose the work there. Move that "+
				"work to another worktree, then remove this one with `git worktree remove`", target, w.branch)
		}
		return nil
	}
	return refusal.New("%s is there and is not a worktree of %s. Look at what it holds, then run `mv` to put it elsewhere",
		target, main.path)
}
