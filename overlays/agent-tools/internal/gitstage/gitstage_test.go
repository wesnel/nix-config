package gitstage

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1" //nolint:gosec // Git's object names and index checksum.
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// realTempDir is a temporary directory without symlinks on its path;
// $TMPDIR may be one, such as /tmp on macOS.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func write(t *testing.T, path string, content []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// object is a Git object: its name and its loose file's bytes.
func object(kind string, body []byte) (string, []byte) {
	return objectOf(fmt.Appendf(nil, "%s %d\x00%s", kind, len(body), body))
}

// objectOf is the object whose uncompressed content, header included, is
// content.
func objectOf(content []byte) (string, []byte) {
	sum := sha1.Sum(content) //nolint:gosec // Git's object name.
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(content)
	_ = w.Close()
	return hex.EncodeToString(sum[:]), z.Bytes()
}

func blobID(content string) string {
	oid, _ := object("blob", []byte(content))
	return oid
}

// putObject writes a loose object under the objects directory dir.
func putObject(t *testing.T, dir, oid string, data []byte) {
	t.Helper()
	write(t, filepath.Join(dir, oid[:2], oid[2:]), data, 0o444)
}

// putBlob writes content as a loose blob under dir and returns its name.
func putBlob(t *testing.T, dir, content string) string {
	t.Helper()
	oid, data := object("blob", []byte(content))
	putObject(t, dir, oid, data)
	return oid
}

// ent is an index entry as the format gives it, its stat fields zero.
type ent struct {
	mode  uint32
	oid   string
	name  string
	stage int
	flags uint16
}

func file(name, content string) ent { return ent{mode: 0o100644, oid: blobID(content), name: name} }

// indexBytes is an index of the given version holding ents in order, as
// gitformat-index.txt lays it out.
func indexBytes(t *testing.T, version uint32, ents ...ent) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("DIRC")
	_ = binary.Write(&b, binary.BigEndian, version)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(ents))) //nolint:gosec // a test's few entries.
	for _, e := range ents {
		start := b.Len()
		b.Write(make([]byte, 24))
		_ = binary.Write(&b, binary.BigEndian, e.mode)
		b.Write(make([]byte, 12))
		oid, err := hex.DecodeString(e.oid)
		if err != nil || len(oid) != sha1.Size {
			t.Fatalf("object name %q", e.oid)
		}
		b.Write(oid)
		flags := e.flags | uint16(e.stage)<<12 | uint16(min(len(e.name), nameMask)) //nolint:gosec // bounded.
		_ = binary.Write(&b, binary.BigEndian, flags)
		b.WriteString(e.name)
		b.Write(make([]byte, 8-(b.Len()-start)%8))
	}
	sum := sha1.Sum(b.Bytes()) //nolint:gosec // Git's checksum.
	b.Write(sum[:])
	return b.Bytes()
}

// gitIndex is a version 2 index of ents with the TREE extension git add
// leaves: the root's cache-tree entry, its path empty, invalidated (-1
// entries) and with no subtrees, so no tree's object name follows.
func gitIndex(t *testing.T, ents ...ent) []byte {
	t.Helper()
	return withExtension(t, indexBytes(t, 2, ents...), "TREE", []byte("\x00-1 0\n"))
}

// withExtension is index with the extension sig, holding payload, after its
// entries, framed by its signature and big-endian size inside the checksum.
func withExtension(t *testing.T, index []byte, sig string, payload []byte) []byte {
	t.Helper()
	if len(sig) != 4 {
		t.Fatalf("extension signature %q", sig)
	}
	body := bytes.Clone(index[:len(index)-sha1.Size])
	body = append(body, sig...)
	body = binary.BigEndian.AppendUint32(body, uint32(len(payload))) //nolint:gosec // a test's short payload.
	body = append(body, payload...)
	sum := sha1.Sum(body) //nolint:gosec // Git's checksum.
	return append(body, sum[:]...)
}

// repo is a repository laid out as git worktree add leaves it: a main
// checkout, main, whose .git directory is common, and a linked worktree,
// task, whose Git directory is gitDir, its index holding index.
type repo struct {
	main, task, common, gitDir string
}

func newRepo(t *testing.T, index ...ent) repo {
	t.Helper()
	root := realTempDir(t)
	r := repo{main: filepath.Join(root, "main"), task: filepath.Join(root, "task")}
	r.common = filepath.Join(r.main, ".git")
	r.gitDir = filepath.Join(r.common, "worktrees", "task")
	for _, dir := range []string{filepath.Join(r.common, "objects"), r.gitDir, r.task} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(r.task, ".git"), []byte("gitdir: "+r.gitDir+"\n"), 0o644)
	write(t, filepath.Join(r.gitDir, "commondir"), []byte("../..\n"), 0o644)
	write(t, filepath.Join(r.gitDir, "gitdir"), []byte(filepath.Join(r.task, ".git")+"\n"), 0o644)
	if index == nil {
		index = []ent{file("code.txt", "a\n"), file("other.txt", "o\n")}
	}
	write(t, filepath.Join(r.gitDir, "index"), gitIndex(t, index...), 0o644)
	return r
}

func (r repo) layout() Layout { return Layout{Worktree: r.task, GitDir: r.gitDir, CommonDir: r.common} }

func TestResolve(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, worktree, want string) {
		t.Helper()
		if l, err := Resolve(worktree); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Resolve(%s) = %+v, %v; want an error saying %q", worktree, l, err, want)
		}
	}
	t.Run("a linked worktree resolves to its own and the common Git directory", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		l, err := Resolve(r.task)
		if err != nil {
			t.Fatal(err)
		}
		if l != r.layout() {
			t.Fatalf("layout %+v, want %+v", l, r.layout())
		}
	})
	t.Run("a relative path is refused", func(t *testing.T) {
		t.Parallel()
		refused(t, "task", "absolute")
	})
	t.Run("the main checkout is refused", func(t *testing.T) {
		t.Parallel()
		refused(t, newRepo(t).main, "linked worktree")
	})
	t.Run("a .git file naming another worktree's Git directory is refused", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		other := filepath.Join(r.common, "worktrees", "other")
		write(t, filepath.Join(other, "commondir"), []byte("../..\n"), 0o644)
		write(t, filepath.Join(other, "gitdir"), []byte(filepath.Join(filepath.Dir(r.task), "other", ".git")+"\n"), 0o644)
		write(t, filepath.Join(r.task, ".git"), []byte("gitdir: "+other+"\n"), 0o644)
		refused(t, r.task, "registered")
	})
	t.Run("a Git directory outside the common directory's worktrees is refused", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		elsewhere := filepath.Join(realTempDir(t), "gitdir")
		write(t, filepath.Join(elsewhere, "commondir"), []byte(r.common+"\n"), 0o644)
		write(t, filepath.Join(elsewhere, "gitdir"), []byte(filepath.Join(r.task, ".git")+"\n"), 0o644)
		write(t, filepath.Join(r.task, ".git"), []byte("gitdir: "+elsewhere+"\n"), 0o644)
		refused(t, r.task, "registered")
	})
	t.Run("a symlinked Git directory is refused", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		moved := filepath.Join(realTempDir(t), "moved")
		if err := os.Rename(r.gitDir, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, r.gitDir); err != nil {
			t.Fatal(err)
		}
		refused(t, r.task, "symlink")
	})
	t.Run("a worktree path through a symlink is refused", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		alias := filepath.Join(realTempDir(t), "alias")
		if err := os.Symlink(r.task, alias); err != nil {
			t.Fatal(err)
		}
		refused(t, alias, "symlink")
	})
	t.Run("a symlinked object directory is refused", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		objects := filepath.Join(r.common, "objects")
		moved := filepath.Join(realTempDir(t), "objects")
		if err := os.Rename(objects, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, objects); err != nil {
			t.Fatal(err)
		}
		refused(t, r.task, "object directory")
	})
}

// staging is a worktree's index locked and snapshotted into private, as
// the server does before the confined child runs.
type staging struct {
	repo
	lock    *Lock
	private string
}

func stage(t *testing.T, r repo) staging {
	t.Helper()
	lock, err := r.layout().Lock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	private := realTempDir(t)
	if err := lock.Snapshot(private); err != nil {
		t.Fatal(err)
	}
	return staging{repo: r, lock: lock, private: private}
}

// child leaves what a confined git add would: its index, and every blob it
// staged, under private.
func (s staging) child(t *testing.T, index []ent, blobs ...string) {
	t.Helper()
	write(t, filepath.Join(s.private, "index"), gitIndex(t, index...), 0o600)
	for _, b := range blobs {
		putBlob(t, filepath.Join(s.private, "objects"), b)
	}
}

// refused checks Install refuses paths with an error saying want, and
// leaves the index and the shared objects as they were.
func (s staging) refused(t *testing.T, paths []string, want string) {
	t.Helper()
	index := read(t, filepath.Join(s.gitDir, "index"))
	objects := listObjects(t, s.common)
	if err := s.lock.Install(s.private, paths); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Install(%q) = %v, want an error saying %q", paths, err, want)
	}
	if !bytes.Equal(read(t, filepath.Join(s.gitDir, "index")), index) {
		t.Error("the index changed after a refusal")
	}
	if got := listObjects(t, s.common); !slices.Equal(got, objects) {
		t.Errorf("shared objects %q after a refusal, want %q", got, objects)
	}
}

// installed checks Install of paths succeeds and leaves the index holding
// want, the blob of each requested path in the shared store as the child
// wrote it, and no lock.
func (s staging) installed(t *testing.T, paths []string, want ...ent) {
	t.Helper()
	if err := s.lock.Install(s.private, paths); err != nil {
		t.Fatal(err)
	}
	if got, w := read(t, filepath.Join(s.gitDir, "index")), indexBytes(t, 2, want...); !bytes.Equal(got, w) {
		t.Errorf("index\n%x\nwant\n%x", got, w)
	}
	for _, e := range want {
		if !slices.Contains(paths, e.name) {
			continue
		}
		theirs := read(t, filepath.Join(s.private, "objects", e.oid[:2], e.oid[2:]))
		if got, err := os.ReadFile(filepath.Join(s.common, "objects", e.oid[:2], e.oid[2:])); err != nil || !bytes.Equal(got, theirs) {
			t.Errorf("%s's blob %s is not in the shared store as the child wrote it: %v", e.name, e.oid, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.gitDir, "index.lock")); !os.IsNotExist(err) {
		t.Errorf("the lock remains after install: %v", err)
	}
}

// listObjects is the loose objects in the shared store, temporary files
// included.
func listObjects(t *testing.T, common string) []string {
	t.Helper()
	var out []string
	root := filepath.Join(common, "objects")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			out = append(out, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInstall(t *testing.T) {
	t.Parallel()
	t.Run("stages requested paths and keeps unrelated staged entries", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t, file("code.txt", "a\n"), file("other.txt", "staged before\n")))
		s.child(t, []ent{file("code.txt", "brokered\n"), file("new.txt", "created\n"), file("other.txt", "staged before\n")},
			"brokered\n", "created\n", "staged before\n")
		s.installed(t, []string{"code.txt", "new.txt"},
			file("code.txt", "brokered\n"), file("new.txt", "created\n"), file("other.txt", "staged before\n"))
	})
	t.Run("stages a deletion", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		s.child(t, []ent{file("other.txt", "o\n")})
		s.installed(t, []string{"code.txt"}, file("other.txt", "o\n"))
	})
	t.Run("ignores the child's changes to paths not requested", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		s.child(t, []ent{file("code.txt", "requested\n"), file("other.txt", "not requested\n")}, "requested\n", "not requested\n")
		s.installed(t, []string{"code.txt"}, file("code.txt", "requested\n"), file("other.txt", "o\n"))
		if _, err := os.Lstat(filepath.Join(s.common, "objects", blobID("not requested\n")[:2])); !os.IsNotExist(err) {
			t.Errorf("an unrequested path's blob was promoted: %v", err)
		}
	})
	t.Run("stages a mode change", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		exe := file("code.txt", "a\n")
		exe.mode = 0o100755
		s.child(t, []ent{exe, file("other.txt", "o\n")}, "a\n")
		s.installed(t, []string{"code.txt"}, exe, file("other.txt", "o\n"))
	})
	t.Run("refuses a private object whose content does not match its name", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		s.child(t, []ent{file("code.txt", "honest\n"), file("other.txt", "o\n")})
		oid := blobID("honest\n")
		_, forged := objectOf([]byte("blob 7\x00forged\n"))
		putObject(t, filepath.Join(s.private, "objects"), oid, forged)
		s.refused(t, []string{"code.txt"}, "object")
	})
	t.Run("refuses a blob whose header Git would not read", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		// Hashes to its name, but Git reads sizes as plain digits.
		oid, data := objectOf([]byte("blob +7\x00forged\n"))
		putObject(t, filepath.Join(s.private, "objects"), oid, data)
		s.child(t, []ent{{mode: 0o100644, oid: oid, name: "code.txt"}, file("other.txt", "o\n")})
		s.refused(t, []string{"code.txt"}, "not the blob")
	})
	t.Run("refuses an entry naming an object of the shared store that is not a blob", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		code, _ := hex.DecodeString(blobID("a\n"))
		tree, data := object("tree", append([]byte("100644 code.txt\x00"), code...))
		putObject(t, filepath.Join(r.common, "objects"), tree, data)
		s := stage(t, r)
		s.child(t, []ent{{mode: 0o100644, oid: tree, name: "code.txt"}, file("other.txt", "o\n")})
		s.refused(t, []string{"code.txt"}, "no regular object")
	})
	t.Run("refuses a file entry reusing a gitlink's commit", func(t *testing.T) {
		t.Parallel()
		const commit = "f155f14facf3a5e29b0c9a0d3c210625db68e2f6"
		s := stage(t, newRepo(t, file("code.txt", "a\n"), ent{mode: 0o160000, oid: commit, name: "sub"}))
		s.child(t, []ent{file("code.txt", "a\n"), {mode: 0o100644, oid: commit, name: "sub"}})
		s.refused(t, []string{"sub"}, "no regular object")
	})
	t.Run("refuses a requested path the child left in a conflicted stage", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		ours := file("code.txt", "changed\n")
		ours.stage = 2
		s.child(t, []ent{ours, file("other.txt", "o\n")}, "changed\n")
		s.refused(t, []string{"code.txt"}, "stage")
	})
	t.Run("refuses a requested entry marked assume-unchanged", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		hidden := file("code.txt", "changed\n")
		hidden.flags = assumeValidFlag
		s.child(t, []ent{hidden, file("other.txt", "o\n")}, "changed\n")
		s.refused(t, []string{"code.txt"}, "flags")
	})
	t.Run("refuses a requested path the child gave a symlink's mode", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		link := file("code.txt", "/etc/passwd")
		link.mode = 0o120000
		s.child(t, []ent{link, file("other.txt", "o\n")}, "/etc/passwd")
		s.refused(t, []string{"code.txt"}, "mode")
	})
	t.Run("refuses a file whose directory another kept entry holds", func(t *testing.T) {
		t.Parallel()
		// a-b sorts between a and a/b, so a and a/b are not neighbours.
		s := stage(t, newRepo(t, file("a-b", "beside\n"), file("a/b", "inside\n")))
		s.child(t, []ent{file("a", "now a file\n"), file("a-b", "beside\n")}, "now a file\n")
		s.refused(t, []string{"a"}, "directory")
	})
	t.Run("refuses a path that is not literal", func(t *testing.T) {
		t.Parallel()
		for p, want := range map[string]string{
			"": "literal", ".": "literal", "/abs": "literal", "a/../b": "literal", "..": "literal", "../x": "literal",
			".git/config": "Git metadata", "sub/.GIT/hooks/x": "Git metadata",
		} {
			s := stage(t, newRepo(t))
			s.child(t, []ent{file("code.txt", "a\n"), file("other.txt", "o\n")})
			s.refused(t, []string{p}, want)
		}
	})
	t.Run("refuses an index whose meaning it cannot keep", func(t *testing.T) {
		t.Parallel()
		for name, data := range map[string][]byte{
			"version 4":   indexBytes(t, 4, file("code.txt", "a\n")),
			"split index": withExtension(t, indexBytes(t, 2, file("code.txt", "a\n")), "link", nil),
			"sparse":      withExtension(t, indexBytes(t, 2, file("code.txt", "a\n")), "sdir", nil),
			"damaged":     append(indexBytes(t, 2, file("code.txt", "a\n"))[:40], make([]byte, 20)...),
		} {
			r := newRepo(t)
			write(t, filepath.Join(r.gitDir, "index"), data, 0o644)
			lock, err := r.layout().Lock()
			if err != nil {
				t.Fatal(err)
			}
			err = lock.Snapshot(realTempDir(t))
			lock.Release()
			if err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Errorf("%s: Snapshot = %v, want the index refused", name, err)
			}
		}
	})
}

func TestLock(t *testing.T) {
	t.Parallel()
	t.Run("another process's lock refuses and stays", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		held := filepath.Join(r.gitDir, "index.lock")
		write(t, held, []byte("theirs"), 0o644)
		if _, err := r.layout().Lock(); err == nil || !strings.Contains(err.Error(), "held by another") {
			t.Fatalf("second lock: %v", err)
		}
		if data := read(t, held); string(data) != "theirs" {
			t.Fatalf("their lock changed: %q", data)
		}
	})
	t.Run("release removes its own lock", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		lock, err := r.layout().Lock()
		if err != nil {
			t.Fatal(err)
		}
		lock.Release()
		if _, err := os.Lstat(filepath.Join(r.gitDir, "index.lock")); !os.IsNotExist(err) {
			t.Fatalf("the lock remains after release: %v", err)
		}
	})
	t.Run("release removes only its own lock", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		lock, err := r.layout().Lock()
		if err != nil {
			t.Fatal(err)
		}
		held := filepath.Join(r.gitDir, "index.lock")
		if err := os.Remove(held); err != nil {
			t.Fatal(err)
		}
		write(t, held, []byte("theirs"), 0o644)
		lock.Release()
		if data := read(t, held); string(data) != "theirs" {
			t.Fatalf("release removed another lock: %q", data)
		}
	})
	t.Run("install refuses once another process took the lock's place", func(t *testing.T) {
		t.Parallel()
		s := stage(t, newRepo(t))
		s.child(t, []ent{file("code.txt", "b\n"), file("other.txt", "o\n")}, "b\n")
		held := filepath.Join(s.gitDir, "index.lock")
		if err := os.Remove(held); err != nil {
			t.Fatal(err)
		}
		write(t, held, []byte("theirs"), 0o644)
		if err := s.lock.Install(s.private, []string{"code.txt"}); err == nil || !strings.Contains(err.Error(), "replaced") {
			t.Fatalf("Install over another lock: %v", err)
		}
		if data := read(t, held); string(data) != "theirs" {
			t.Fatalf("their lock changed: %q", data)
		}
	})
}
