package checkedfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	if path := os.Getenv(limitedWrite); path != "" {
		os.Exit(writeLimited(path))
	}
	os.Exit(m.Run())
}

// limitedWrite names, in the environment of the test binary run as a
// child, the path writeLimited writes, swapTo the directory a link put in
// place of that path's directory leads to, and readOnly, if set, that the
// directory is made read-only.
const (
	limitedWrite = "CHECKEDFILE_TEST_LIMITED_WRITE"
	swapTo       = "CHECKEDFILE_TEST_SWAP_TO"
	readOnly     = "CHECKEDFILE_TEST_READ_ONLY"
)

// writeLimited is TestWrite's child process for a write that fails
// partway: under a file size limit, it writes more than the limit to path
// and prints Write's error. The limit is the process's, so it runs alone.
// Once Write has made the file, with swapTo set, path's directory moves
// aside and a link to swapTo takes its place, as a sandboxed process
// racing Write could do; with readOnly set, the directory becomes
// read-only, so the file cannot be removed.
func writeLimited(path string) int {
	if to := os.Getenv(swapTo); to != "" {
		afterCreate = func() {
			os.Rename(filepath.Dir(path), filepath.Dir(path)+".moved")
			os.Symlink(to, filepath.Dir(path))
		}
	}
	if os.Getenv(readOnly) != "" {
		afterCreate = func() { os.Chmod(filepath.Dir(path), 0o500) }
	}
	signal.Ignore(syscall.SIGXFSZ)
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		fmt.Println(err)
		return 2
	}
	limit.Cur = 4096
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		fmt.Println(err)
		return 2
	}
	ctx := env.With(context.Background(), env.Process())
	if _, err := Write(ctx, path, make([]byte, 64<<10), []string{filepath.Dir(path)}); err != nil {
		fmt.Println(err)
		return 0
	}
	return 1
}

func TestRead(t *testing.T) {
	t.Parallel()
	// file writes a file under a directory of the test's own and returns
	// that directory, symlinks resolved, and the file's path.
	file := func(t *testing.T) (string, string) {
		t.Helper()
		dir, _ := filepath.EvalSymlinks(t.TempDir())
		path := filepath.Join(dir, "text.md")
		if err := os.WriteFile(path, []byte("Which way?\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir, path
	}
	// configured is a context whose Env names config as agent-tools'
	// config, where the guard reads its credential paths.
	configured := func(t *testing.T, config string) context.Context {
		return env.With(t.Context(), env.Process().Set("AGENT_TOOLS_CONFIG="+config))
	}

	t.Run("in a root", func(t *testing.T) {
		t.Parallel()
		dir, path := file(t)
		data, err := Read(t.Context(), path, []string{dir})
		if err != nil || string(data) != "Which way?\n" {
			t.Errorf("Read: %q, %v", data, err)
		}
	})

	// A relative path is relative to the directory of the context's Env, which
	// is the process's only where the Env is the process's.
	t.Run("a relative path in the Env's directory", func(t *testing.T) {
		t.Parallel()
		dir, _ := file(t)
		ctx := env.With(t.Context(), env.Process().In(dir))
		data, err := Read(ctx, "text.md", []string{dir})
		if err != nil || string(data) != "Which way?\n" {
			t.Errorf("Read of text.md in %s: %q, %v", dir, data, err)
		}
	})

	// A credential path may be a glob, as the guard's are, which matches by
	// pattern rather than by prefix.
	t.Run("a credential under a glob", func(t *testing.T) {
		t.Parallel()
		dir, path := file(t)
		secrets := filepath.Join(dir, "secrets.d")
		os.Mkdir(secrets, 0o700)
		token := filepath.Join(secrets, "token")
		os.WriteFile(token, []byte("hunter2\n"), 0o600)
		config := filepath.Join(t.TempDir(), "config.json")
		os.WriteFile(config, []byte(`{"guard": {"credentialPaths": ["`+filepath.Join(dir, "*", "token")+`"]}}`), 0o600)
		ctx := configured(t, config)
		if _, err := Read(ctx, token, []string{dir}); !errors.Is(err, ErrCredential) {
			t.Errorf("Read: %v, want ErrCredential", err)
		}
		if _, err := Read(ctx, path, []string{dir}); err != nil {
			t.Errorf("Read of the file beside it: %v", err)
		}
	})

	// The guard counts a .env file as a secret by its name, wherever it is.
	t.Run("a .env file", func(t *testing.T) {
		t.Parallel()
		dir, path := file(t)
		ctx := configured(t, filepath.Join(t.TempDir(), "none.json"))
		for _, name := range []string{".env", ".env.production"} {
			env := filepath.Join(dir, name)
			os.WriteFile(env, []byte("TOKEN=hunter2\n"), 0o600)
			if _, err := Read(ctx, env, []string{dir}); !errors.Is(err, ErrCredential) {
				t.Errorf("Read %s: %v, want ErrCredential", name, err)
			}
		}
		if _, err := Read(ctx, path, []string{dir}); err != nil {
			t.Errorf("Read of the file beside them: %v", err)
		}
	})

	t.Run("outside every root", func(t *testing.T) {
		t.Parallel()
		_, path := file(t)
		other, _ := filepath.EvalSymlinks(t.TempDir())
		if _, err := Read(t.Context(), path, []string{other}); !errors.Is(err, ErrOutside) {
			t.Errorf("Read: %v, want ErrOutside", err)
		}
	})

	// An empty root would match every path, as "/" does, so a root that is
	// not absolute takes nothing, and leaves the other roots to the rest.
	for _, root := range []string{"", "relative/dir"} {
		t.Run("a root that is not absolute: "+root, func(t *testing.T) {
			t.Parallel()
			dir, path := file(t)
			_, outside := file(t)
			if _, err := Read(t.Context(), outside, []string{dir, root}); !errors.Is(err, ErrOutside) {
				t.Errorf("Read outside %s: %v, want ErrOutside", dir, err)
			}
			if _, err := Read(t.Context(), path, []string{dir, root}); err != nil {
				t.Errorf("Read in %s: %v", dir, err)
			}
		})
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()
	// dir is a directory of the test's own, symlinks resolved.
	dir := func(t *testing.T) string {
		t.Helper()
		d, _ := filepath.EvalSymlinks(t.TempDir())
		return d
	}
	// holds fails the test unless path holds want, "" for no file.
	holds := func(t *testing.T, path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if want == "" && !errors.Is(err, os.ErrNotExist) || want != "" && string(data) != want {
			t.Errorf("%s holds %q (%v), want %q", path, data, err, want)
		}
	}
	ctx := func(t *testing.T) context.Context {
		return env.With(t.Context(), env.Process().Set("AGENT_TOOLS_CONFIG="+filepath.Join(t.TempDir(), "none.json")))
	}

	// The file made only its owner reads.
	t.Run("in a root", func(t *testing.T) {
		t.Parallel()
		d := dir(t)
		path := filepath.Join(d, "prompt.md")
		got, err := Write(ctx(t), path, []byte("Review this.\n"), []string{d})
		if err != nil || got != path {
			t.Fatalf("Write: %q, %v", got, err)
		}
		holds(t, path, "Review this.\n")
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("mode %v, want 0600", info.Mode().Perm())
		}
	})

	t.Run("a relative path in the Env's directory", func(t *testing.T) {
		t.Parallel()
		d := dir(t)
		c := env.With(ctx(t), env.From(ctx(t)).In(d))
		got, err := Write(c, "prompt.md", []byte("Review this.\n"), []string{d})
		if want := filepath.Join(d, "prompt.md"); err != nil || got != want {
			t.Fatalf("Write: %q, %v, want %s", got, err, want)
		}
		holds(t, got, "Review this.\n")
	})

	// A write that fails partway, as on a full disk, leaves no file, so a
	// retry at the same path makes it. A file size limit, in a process of
	// its own, fails the write.
	t.Run("a write that fails partway", func(t *testing.T) {
		t.Parallel()
		d := dir(t)
		path := filepath.Join(d, "prompt.md")
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
		child.Env = append(os.Environ(), limitedWrite+"="+path,
			"AGENT_TOOLS_CONFIG="+filepath.Join(t.TempDir(), "none.json"))
		if out, err := child.CombinedOutput(); err != nil || !strings.Contains(string(out), "file too large") {
			t.Fatalf("the limited write: %v, %s", err, out)
		}
		holds(t, path, "")
		if _, err := Write(ctx(t), path, []byte("Review this.\n"), []string{d}); err != nil {
			t.Errorf("the retry: %v", err)
		}
		holds(t, path, "Review this.\n")
	})

	// The file the failed write leaves is removed from the directory it
	// was made in, even if a link now stands at that directory's path: a
	// removal by path would follow it and remove a file outside the roots.
	t.Run("a write that fails partway, its directory swapped for a link", func(t *testing.T) {
		t.Parallel()
		d, outside := dir(t), dir(t)
		os.Mkdir(filepath.Join(d, "sub"), 0o700)
		os.WriteFile(filepath.Join(outside, "prompt.md"), []byte("kept\n"), 0o600)
		path := filepath.Join(d, "sub", "prompt.md")
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
		child.Env = append(os.Environ(), limitedWrite+"="+path, swapTo+"="+outside,
			"AGENT_TOOLS_CONFIG="+filepath.Join(t.TempDir(), "none.json"))
		if out, err := child.CombinedOutput(); err != nil || !strings.Contains(string(out), "file too large") {
			t.Fatalf("the limited write: %v, %s", err, out)
		}
		holds(t, filepath.Join(outside, "prompt.md"), "kept\n")
		holds(t, filepath.Join(d, "sub.moved", "prompt.md"), "")
	})

	// A file the failed write cannot remove is named in Write's error, so
	// the caller knows a retry at that path will be refused.
	t.Run("a write that fails partway, its file not removable", func(t *testing.T) {
		t.Parallel()
		d := dir(t)
		sub := filepath.Join(d, "sub")
		os.Mkdir(sub, 0o700)
		t.Cleanup(func() { os.Chmod(sub, 0o700) })
		path := filepath.Join(sub, "prompt.md")
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
		child.Env = append(os.Environ(), limitedWrite+"="+path, readOnly+"=1",
			"AGENT_TOOLS_CONFIG="+filepath.Join(t.TempDir(), "none.json"))
		out, err := child.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "file too large") ||
			!strings.Contains(string(out), "remove "+path+": permission denied") {
			t.Fatalf("the limited write: %v, %s", err, out)
		}
	})

	// What Write refuses it leaves as it was: no file made, none changed.
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		root, other := dir(t), dir(t)
		os.WriteFile(filepath.Join(other, "target"), []byte("kept\n"), 0o600)
		os.Symlink(filepath.Join(other, "target"), filepath.Join(root, "link"))
		os.Symlink(other, filepath.Join(root, "away"))
		os.WriteFile(filepath.Join(root, "linked"), []byte("kept\n"), 0o600)
		os.Link(filepath.Join(root, "linked"), filepath.Join(other, "linked"))
		os.Mkdir(filepath.Join(root, "sub"), 0o700)
		syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600)
		// Another session's file, or another user's that all may write,
		// keeps what it holds and its mode.
		os.WriteFile(filepath.Join(root, "existing"), []byte("kept\n"), 0o600)
		os.Chmod(filepath.Join(root, "existing"), 0o666)
		for _, c := range []struct {
			name, path, kept string
			want             error
		}{
			{"outside every root", filepath.Join(other, "new.md"), "", ErrOutside},
			{"through a linked directory", filepath.Join(root, "away", "new.md"), "", ErrOutside},
			{"a link", filepath.Join(root, "link"), "kept\n", nil},
			{"a file with other hard links", filepath.Join(root, "linked"), "kept\n", os.ErrExist},
			{"a file there already", filepath.Join(root, "existing"), "kept\n", os.ErrExist},
			{"a .env file", filepath.Join(root, ".env"), "", ErrCredential},
			{"a newline in its name", filepath.Join(root, "a\nb.md"), "", ErrControl},
			{"a control character in its name", filepath.Join(root, "a\x1bb.md"), "", ErrControl},
			{"a directory", filepath.Join(root, "sub"), "", nil},
			{"a FIFO", filepath.Join(root, "fifo"), "", nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, err := Write(ctx(t), c.path, []byte("written\n"), []string{root})
				if err == nil || c.want != nil && !errors.Is(err, c.want) {
					t.Errorf("Write: %v, want %v", err, c.want)
				}
				switch c.name {
				case "a link":
					holds(t, filepath.Join(other, "target"), c.kept)
				case "through a linked directory":
					holds(t, filepath.Join(other, "new.md"), "")
				case "a directory", "a FIFO":
				case "a file there already":
					holds(t, c.path, c.kept)
					if info, _ := os.Stat(c.path); info.Mode().Perm() != 0o666 {
						t.Errorf("mode %v, want 0666", info.Mode().Perm())
					}
				default:
					holds(t, c.path, c.kept)
				}
			})
		}
	})
}
