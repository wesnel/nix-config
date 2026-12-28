package taskworktree

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
)

func TestDetached(t *testing.T) {
	t.Parallel()
	detached := func(t *testing.T, f *fixture) (string, error) {
		t.Helper()
		return Detached(git.Fake(t.Context(), f.answer(t)), f.main, "watch", secondID)
	}

	t.Run("makes the worktree at the commit, on no branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		f.unignored = true
		got, err := detached(t, f)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(f.root, "watch")
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		// git still lists a worktree whose directory was deleted, which
		// takes one --force, and keeps one locked whose making was
		// killed, which takes two.
		add := f.wantAdded(t, "--detach", "--force", "--force", want, secondID)
		if !slices.Contains(add.env, "GIT_LFS_SKIP_SMUDGE=1") {
			t.Error("the checkout may download LFS objects")
		}
		if have, err := os.ReadFile(f.exclude()); err != nil || string(have) != "**/.claude/worktrees/\n" {
			t.Errorf("info/exclude holds %q (%v), so the worktree shows in the main checkout's status", have, err)
		}
	})

	t.Run("makes the one already there again, with nothing left of it", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		linked := f.checkedOut(t, filepath.Join(f.root, "watch"), "")
		if err := os.WriteFile(filepath.Join(linked, "CLAUDE.md"), []byte("planted"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := detached(t, f)
		if err != nil || got != linked {
			t.Fatalf("got %s, %v, want %s", got, err, linked)
		}
		if _, err := os.Lstat(linked); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("git makes it over what was there (%v)", err)
		}
		add := f.wantAdded(t, "--detach", "--force", "--force", linked, secondID)
		// refs/replace, which a session can write, gives other contents
		// for a file of the commit.
		if !slices.Contains(add.env, "GIT_NO_REPLACE_OBJECTS=1") {
			t.Error("a replaced object would be checked out")
		}
	})

	t.Run("refuses a directory there that is no worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		theirs := filepath.Join(f.root, "watch")
		if err := os.MkdirAll(theirs, 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := detached(t, f)
		wantRefusal(t, err, theirs)
		f.wantNoWorktree(t)
	})

	t.Run("refuses a worktree with a branch checked out", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		theirs := f.checkedOut(t, filepath.Join(f.root, "watch"), "topic")
		_, err := detached(t, f)
		wantRefusal(t, err, theirs, "topic")
		if _, err := os.Stat(theirs); err != nil {
			t.Errorf("deleted someone's work: %v", err)
		}
		f.wantNoWorktree(t)
	})

	t.Run("makes nothing where the repository's config runs a program", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		f.mainConfig = "local\x00filter.x.smudge\n/run\x00"
		there := f.checkedOut(t, filepath.Join(f.root, "watch"), "")
		if _, err := detached(t, f); err == nil {
			t.Error("made it, want a refusal")
		}
		if _, err := os.Stat(there); err != nil {
			t.Errorf("deleted the one there: %v", err)
		}
		f.wantNoWorktree(t)
	})

	t.Run("refuses a link on the way", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "src/repo")
		if err := os.MkdirAll(filepath.Dir(f.root), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), f.root); err != nil {
			t.Fatal(err)
		}
		_, err := detached(t, f)
		wantRefusal(t, err, f.root, "symbolic link")
		f.wantNoWorktree(t)
	})
}
