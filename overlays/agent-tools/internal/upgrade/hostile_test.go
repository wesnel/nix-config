package upgrade

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
)

// A local clone whose config names a program is never run in, and the
// pin is not gathered from it.
func TestCloneConfigRefused(t *testing.T) {
	t.Parallel()
	w := setWorld(t)
	old, next := w.clone(t, "acme", "lib")
	dir := filepath.Join(w.o.Clones, "acme", "lib")
	p := Pin{Key: "x", Kind: "action", Owner: "acme", Repo: "lib", Old: old, New: next, OldRef: old, NewRef: next}
	got := Gather(w.ctx(t), []Pin{p}, w.o)
	if !strings.Contains(sources(got[0]), "local clone") {
		t.Fatalf("not gathered from a clone that names no program: %+v", got)
	}

	w.clones[dir].config = "local\x00gpg.program\n/evil.sh\x00local\x00log.showsignature\ntrue\x00"
	w.o.Cache = t.TempDir()
	got = Gather(w.ctx(t), []Pin{p}, w.o)
	if strings.Contains(sources(got[0]), "local clone") {
		t.Errorf("gathered from a clone that names a program: %+v", got)
	}
	// With GitHub giving nothing either, the refusal is the reason.
	w.compareBody = "not json"
	w.o.Cache = t.TempDir()
	if got = Gather(w.ctx(t), []Pin{p}, w.o); got[0].Read() || !strings.Contains(got[0].Why, "gpg.program") {
		t.Errorf("gathered %+v", got)
	}
}

// A changelog path reached through a symbolic link in a source tree, the
// path's own or a directory's on the way, is never read.
func TestNotesSymlinks(t *testing.T) {
	t.Parallel()
	w := setWorld(t)
	outside := t.TempDir()
	writeFiles(t, outside, "manual/release-notes/rl.md=SECRET outside the tree\n", "passwd=root:x:0:0\n")
	w.tree(t, "nixos", "nixpkgs", "aaaaaaa", "sha256-o=")
	w.tree(t, "nixos", "nixpkgs", "bbbbbbb", "sha256-n=", "doc/release-notes/rl.md=# notes\n- real\n")
	next := filepath.Join(w.store, "nixos_nixpkgs_bbbbbbb")
	os.MkdirAll(filepath.Join(next, "nixos", "doc"), 0o755)
	os.Symlink(filepath.Join(outside, "manual"), filepath.Join(next, "nixos", "doc", "manual"))
	os.Symlink(filepath.Join(outside, "passwd"), filepath.Join(next, "CHANGELOG"))
	p := flakePin("nixos", "nixpkgs", "aaaaaaa", "bbbbbbb")
	p.OldTime, p.NewTime = time.Time{}, time.Time{}
	// What git would print of each path, the linked ones included, so
	// reading one shows in what is gathered.
	w.diffs["doc/release-notes"] = "diff --git a/{Z}/rl.md b/{Z}/rl.md\nnew file mode 100644\nindex 0000000..737319f\n" +
		"--- /dev/null\n+++ b/{Z}/rl.md\n@@ -0,0 +1,2 @@\n+# notes\n+- real\n"
	w.diffs["manual/release-notes"] = "diff --git a/{Z}/rl.md b/{Z}/rl.md\nnew file mode 100644\nindex 0000000..ade736b\n" +
		"--- /dev/null\n+++ b/{Z}/rl.md\n@@ -0,0 +1 @@\n+SECRET outside the tree\n"
	w.diffs["CHANGELOG"] = "diff --git a/{Z} b/{Z}\nnew file mode 100644\nindex 0000000..ad6ff45\n" +
		"--- /dev/null\n+++ b/{Z}\n@@ -0,0 +1 @@\n+root:x:0:0\n"
	got := Gather(w.ctx(t), []Pin{p}, w.o)
	all := ""
	for _, t := range got[0].Texts {
		all += t.Body
	}
	if strings.Contains(all, "SECRET") || strings.Contains(all, "root:x") || !strings.Contains(all, "+- real") {
		t.Errorf("gathered:\n%s", all)
	}
}

// A diff longer than the text a pin takes is cut while it is read.
func TestNotesDiffCapped(t *testing.T) {
	t.Parallel()
	old, next := t.TempDir(), t.TempDir()
	writeFiles(t, old, "CHANGELOG=a\n")
	writeFiles(t, next, "CHANGELOG="+strings.Repeat("a long line of the changelog\n", 10000))
	diffs := map[string]string{"CHANGELOG": "diff --git a/{A} b/{Z}\nindex 7898192..b99690a 100644\n--- a/{A}\n+++ b/{Z}\n" +
		"@@ -1 +1,10000 @@\n-a\n" + strings.Repeat("+a long line of the changelog\n", 10000)}
	ctx := git.Fake(t.Context(), func(dir string, env []string, stdin []byte, args []string) ([]byte, string, int) {
		return diffAnswer(t, diffs, args)
	})
	out, err := notesDiff(ctx, old, next, nil, 1000)
	if err != nil || len(out) > 1001 || len(out) < 900 {
		t.Errorf("%d bytes, %v", len(out), err)
	}
}

// A cache directory another user could have written is neither read nor
// written.
func TestCacheModes(t *testing.T) {
	t.Parallel()
	w := setWorld(t)
	p := Pin{Key: "x", Kind: "action", Owner: "o", Repo: "r", Old: "aaaaaaa", New: "bbbbbbb", OldRef: "aaaaaaa", NewRef: "bbbbbbb"}
	Gather(w.ctx(t), []Pin{p}, w.o)
	if info, err := os.Stat(w.o.Cache); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("cache %v %v", info, err)
	}
	fetched := func() int {
		requests, _ := w.calls(t)
		return len(requests)
	}
	if Gather(w.ctx(t), []Pin{p}, w.o); fetched() != 1 {
		t.Fatalf("not kept: %d requests", fetched())
	}
	os.Chmod(w.o.Cache, 0o777)
	if Gather(w.ctx(t), []Pin{p}, w.o); fetched() != 2 {
		t.Errorf("read from a cache others may write: %d requests", fetched())
	}
	// A link in place of the directory is refused too.
	os.Chmod(w.o.Cache, 0o700)
	link := filepath.Join(t.TempDir(), "cache")
	os.Symlink(w.o.Cache, link)
	linked := w.o
	linked.Cache = link
	if Gather(w.ctx(t), []Pin{p}, linked); fetched() != 3 {
		t.Errorf("read through a link: %d requests", fetched())
	}
}

// A pin whose ref is the same on both sides, only its hash moved, has no
// upstream changes to read, and is never counted as read.
func TestHashOnly(t *testing.T) {
	t.Parallel()
	w := setWorld(t)
	p := Pin{Key: "x.nix#acme/t", Kind: "nix", Owner: "acme", Repo: "t", Old: "sha256-V1=", New: "sha256-V2=",
		OldRef: "v1.0", NewRef: "v1.0"}
	got := Gather(w.ctx(t), []Pin{p}, w.o)
	if got[0].Read() || !strings.Contains(got[0].Why, "only its hash or its directory moved") {
		t.Errorf("gathered %+v", got)
	}
	if requests, programs := w.calls(t); len(requests) != 0 || programs != "" {
		t.Errorf("requests %v, programs %q", requests, programs)
	}
}

// Private module patterns ignore case.
func TestPrivateCase(t *testing.T) {
	t.Parallel()
	patterns := strings.Join(DefaultPrivateModules, ",")
	for _, m := range []string{"github.com/NGROK/secret", "GitHub.com/ngrok/x/sub", "go.ngrok.com/lib", "github.com/Ngrok-Private/y"} {
		if !matchPrefixPatterns(patterns, m) {
			t.Errorf("%s is not private", m)
		}
	}
	if matchPrefixPatterns(patterns, "github.com/ngrokx/y") {
		t.Error("github.com/ngrokx/y is private")
	}
}
