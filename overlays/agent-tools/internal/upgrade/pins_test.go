package upgrade

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// repo is a repository's history, one line of commits, as the commands
// Pins and routes.Scan run answer it. Its outputs take git 2.56.0's
// form; patches holds, by commit, what it cannot work out: the hunks of
// the commit's `diff-tree -p -U0` of its one modified file, as captured
// from git.
type repo struct {
	t       *testing.T
	dir     string
	commits []snapshot
	patches map[string]string
}

// snapshot is a commit: its ID and its whole tree, by path.
type snapshot struct {
	id    string
	files map[string]string
}

func newRepo(t *testing.T) *repo {
	return &repo{t: t, dir: "/repo", patches: map[string]string{}}
}

// commit commits files, each "path=content", or "path=" to remove it.
func (r *repo) commit(message string, files ...string) string {
	tree := map[string]string{}
	if n := len(r.commits); n > 0 {
		maps.Copy(tree, r.commits[n-1].files)
	}
	for _, f := range files {
		path, content, _ := strings.Cut(f, "=")
		if content == "" {
			delete(tree, path)
		} else {
			tree[path] = content
		}
	}
	sum := sha1.Sum(fmt.Appendf(nil, "%d %s", len(r.commits), message))
	id := hex.EncodeToString(sum[:])
	r.commits = append(r.commits, snapshot{id, tree})
	return id
}

// ctx answers git from r.
func (r *repo) ctx() context.Context { return git.Fake(r.t.Context(), r.answer) }

// at is the index of rev, a commit's ID with any number of ^ after it.
func (r *repo) at(rev string) int {
	id := strings.TrimRight(rev, "^")
	i := slices.IndexFunc(r.commits, func(s snapshot) bool { return s.id == id })
	if i < 0 {
		r.t.Errorf("no commit %s", rev)
		return 0
	}
	return i - (len(rev) - len(id))
}

// tree is rev's tree, or none before the first commit.
func (r *repo) tree(rev string) map[string]string {
	if i := r.at(rev); i >= 0 {
		return r.commits[i].files
	}
	return map[string]string{}
}

// gitBlobID is the ID git gives a file of content.
func gitBlobID(content string) string {
	sum := sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(content), content))
	return hex.EncodeToString(sum[:])
}

// changed are the paths whose content differs between two trees, in
// git's order.
func changed(old, next map[string]string) []string {
	var paths []string
	for p, o := range old {
		if n, ok := next[p]; !ok || n != o {
			paths = append(paths, p)
		}
	}
	for p := range next {
		if _, ok := old[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths
}

func (r *repo) answer(dir string, env []string, stdin []byte, args []string) ([]byte, string, int) {
	if len(args) < 3 || args[0] != "-C" || args[1] != r.dir {
		r.t.Errorf("git %q outside %s", args, r.dir)
		return nil, "", 128
	}
	a := args[2:]
	switch {
	case len(a) == 6 && slices.Equal(a[:4], []string{"diff", "--name-only", "-z", "--no-renames"}):
		var out strings.Builder
		for _, p := range changed(r.tree(a[4]), r.tree(a[5])) {
			out.WriteString(p + "\x00")
		}
		return []byte(out.String()), "", 0
	case len(a) == 3 && a[0] == "cat-file" && a[1] == "blob":
		rev, path, _ := strings.Cut(a[2], ":")
		content, ok := r.tree(rev)[path]
		if !ok {
			return nil, fmt.Sprintf("fatal: path '%s' does not exist in '%s'\n", path, rev), 128
		}
		return []byte(content), "", 0
	case len(a) == 4 && slices.Equal(a[:3], []string{"rev-parse", "--verify", "-q"}):
		rev, path, _ := strings.Cut(a[3], ":")
		content, ok := r.tree(rev)[path]
		if !ok {
			return nil, "", 1
		}
		return []byte(gitBlobID(content) + "\n"), "", 0
	case len(a) == 4 && slices.Equal(a[:3], []string{"rev-list", "--reverse", "--no-merges"}):
		base, tip, _ := strings.Cut(a[3], "..")
		var out strings.Builder
		for _, s := range r.commits[r.at(base)+1 : r.at(tip)+1] {
			out.WriteString(s.id + "\n")
		}
		return []byte(out.String()), "", 0
	case slices.Equal(a, []string{"diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", a[len(a)-1]}):
		c := a[len(a)-1]
		old, next := r.tree(c+"^"), r.tree(c)
		var out strings.Builder
		for _, p := range changed(old, next) {
			o, inOld := old[p]
			n, inNext := next[p]
			mode, oldID, newID, status := ":100644 100644 ", gitBlobID(o), gitBlobID(n), "M"
			switch {
			case !inOld:
				mode, oldID, status = ":000000 100644 ", strings.Repeat("0", 40), "A"
			case !inNext:
				mode, newID, status = ":100644 000000 ", strings.Repeat("0", 40), "D"
			}
			out.WriteString(mode + oldID + " " + newID + " " + status + "\x00" + p + "\x00")
		}
		return []byte(out.String()), "", 0
	case slices.Equal(a, []string{"diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv",
		"--no-color", "--no-renames", "--root", a[len(a)-1]}):
		c := a[len(a)-1]
		old, next := r.tree(c+"^"), r.tree(c)
		paths := changed(old, next)
		hunks, ok := r.patches[c]
		if !ok || len(paths) != 1 || old[paths[0]] == "" || next[paths[0]] == "" {
			r.t.Errorf("no patch for %s, which changes %q", c, paths)
			return nil, "", 128
		}
		p := paths[0]
		return fmt.Appendf(nil, "diff --git a/%s b/%s\nindex %s..%s 100644\n--- a/%s\n+++ b/%s\n%s",
			p, p, gitBlobID(old[p])[:7], gitBlobID(next[p])[:7], p, p, hunks), "", 0
	}
	r.t.Errorf("unanswered git %q", args)
	return nil, "", 128
}

const lockBefore = `{
  "nodes": {
    "nixpkgs": {"locked": {"type": "github", "owner": "nixos", "repo": "nixpkgs", "rev": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      "narHash": "sha256-old=", "lastModified": 1700000000}},
    "same": {"locked": {"type": "github", "owner": "o", "repo": "same", "rev": "cccccccccccccccccccccccccccccccccccccccc"}},
    "gone": {"locked": {"type": "github", "owner": "o", "repo": "gone", "rev": "dddddddddddddddddddddddddddddddddddddddd"}},
    "private": {"locked": {"type": "git", "url": "ssh://git@example.com/x", "rev": "1111111111111111111111111111111111111111"}},
    "moved": {"locked": {"type": "github", "owner": "a", "repo": "one", "rev": "2222222222222222222222222222222222222222"}},
    "root": {"inputs": {"nixpkgs": "nixpkgs"}}
  },
  "root": "root",
  "version": 7
}
`

const lockAfter = `{
  "nodes": {
    "nixpkgs": {"locked": {"type": "github", "owner": "nixos", "repo": "nixpkgs", "rev": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
      "narHash": "sha256-new=", "lastModified": 1700086400}},
    "same": {"locked": {"type": "github", "owner": "o", "repo": "same", "rev": "cccccccccccccccccccccccccccccccccccccccc"}},
    "added": {"locked": {"type": "github", "owner": "o", "repo": "added", "rev": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}},
    "private": {"locked": {"type": "git", "url": "ssh://git@example.com/x", "rev": "3333333333333333333333333333333333333333"}},
    "moved": {"locked": {"type": "github", "owner": "b", "repo": "two", "rev": "4444444444444444444444444444444444444444"}},
    "root": {"inputs": {"nixpkgs": "nixpkgs"}}
  },
  "root": "root",
  "version": 7
}
`

const nixBefore = `{ fetchFromGitHub, buildGoModule }:
buildGoModule rec {
  pname = "tool";
  version = "1.2.0";
  src = fetchFromGitHub {
    owner = "acme";
    repo = "tool";
    rev = "v${version}";
    hash = "sha256-oldtool=";
  };
  vendorHash = "sha256-oldvendor=";
}
`

const nixAfter = `{ fetchFromGitHub, buildGoModule }:
buildGoModule rec {
  pname = "tool";
  version = "1.3.0";
  src = fetchFromGitHub {
    owner = "acme";
    repo = "tool";
    rev = "v${version}";
    hash = "sha256-newtool=";
  };
  vendorHash = "sha256-newvendor=";
}
`

// Pins reads each kind of pin file: a flake.lock by node, a go.mod's
// requirements and go line, a Nix fetcher's hunk, a workflow's actions,
// and other lock files as one pin each.
func TestPins(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	base := repo.commit("Start", "flake.lock="+lockBefore,
		"go.mod=module x\n\ngo 1.25\n\nrequire (\n\tgithub.com/a/b v1.0.0\n\tgolang.org/x/mod v0.20.0 // indirect\n\texample.com/same v1.0.0\n)\n\nrequire github.com/c/d v0.0.0-20240101000000-abcdefabcdef\n",
		"go.sum=x\n", "pkgs/tool.nix="+nixBefore, "web/package-lock.json={}\n",
		".github/workflows/ci.yml=jobs:\n  x:\n    steps:\n      - uses: actions/checkout@v3\n      - uses: actions/setup-go@0aaccfd150d50ccaeb58ebd88d36e91967a5f35b # v5.0.1\n      - uses: ./local\n",
		"README.md=hi\n")
	tip := repo.commit("Bump", "flake.lock="+lockAfter,
		"go.mod=module x\n\ngo 1.26\n\nrequire (\n\tgithub.com/a/b v1.1.0\n\tgolang.org/x/mod v0.21.0 // indirect\n\texample.com/same v1.0.0\n)\n\nrequire github.com/c/d v0.0.0-20240202000000-123456123456\n",
		"go.sum=y\n", "pkgs/tool.nix="+nixAfter, "web/package-lock.json={\"a\": 1}\n",
		".github/workflows/ci.yml=jobs:\n  x:\n    steps:\n      - uses: actions/checkout@v4\n      - uses: actions/setup-go@41dfa10bad2bb2ae585af6ee5bb4d7d973ad74ed # v5.1.0\n      - uses: ./local\n",
		"README.md=hello\n")
	pins, err := Pins(repo.ctx(), repo.dir, base, tip)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Pin{}
	var keys []string
	for _, p := range pins {
		byKey[p.Key] = p
		keys = append(keys, p.Key)
	}
	want := []string{".github/workflows/ci.yml#x actions/checkout", ".github/workflows/ci.yml#x actions/setup-go",
		"flake.lock#added", "flake.lock#gone", "flake.lock#moved", "flake.lock#nixpkgs", "flake.lock#private",
		"go.mod#go", "go.mod#github.com/a/b", "go.mod#golang.org/x/mod", "go.mod#github.com/c/d",
		"pkgs/tool.nix#acme/tool", "web/package-lock.json"}
	if strings.Join(keys, " ") != strings.Join(want, " ") {
		t.Fatalf("pins\n%v\nwant\n%v", keys, want)
	}
	check := func(key string, ok func(Pin) bool) {
		t.Helper()
		if p := byKey[key]; !ok(p) {
			t.Errorf("%s: %+v", key, p)
		}
	}
	check("flake.lock#nixpkgs", func(p Pin) bool {
		return p.Moved() && p.Owner == "nixos" && p.Repo == "nixpkgs" && p.OldRef == strings.Repeat("a", 40) &&
			p.NewRef == strings.Repeat("b", 40) && p.OldHash == "sha256-old=" && p.NewHash == "sha256-new=" &&
			p.OldTime.Unix() == 1700000000 && p.NewTime.Unix() == 1700086400 && p.Line > 1
	})
	check("flake.lock#added", func(p Pin) bool { return !p.Moved() && p.Old == "" && p.New != "" })
	check("flake.lock#gone", func(p Pin) bool { return !p.Moved() && p.New == "" })
	check("flake.lock#private", func(p Pin) bool { return p.Moved() && p.Owner == "" && p.Type == "git" })
	// Another repository on each side has no history between them.
	check("flake.lock#moved", func(p Pin) bool { return p.Moved() && p.Owner == "" })
	check("go.mod#go", func(p Pin) bool { return p.Kind == "go" && p.Old == "1.25" && p.New == "1.26" })
	check("go.mod#github.com/a/b", func(p Pin) bool {
		return p.Kind == "go-module" && p.Owner == "a" && p.Repo == "b" && p.OldTag == "v1.0.0" && p.NewRef == "v1.1.0"
	})
	check("go.mod#golang.org/x/mod", func(p Pin) bool { return p.Owner == "golang" && p.Repo == "mod" && p.Old == "v0.20.0" })
	check("go.mod#github.com/c/d", func(p Pin) bool {
		return p.OldRef == "abcdefabcdef" && p.NewRef == "123456123456" && p.OldTag == "" && p.NewTag == ""
	})
	check("pkgs/tool.nix#acme/tool", func(p Pin) bool {
		return p.Kind == "nix" && p.Old == "1.2.0" && p.New == "1.3.0" && p.OldRef == "v1.2.0" && p.NewRef == "v1.3.0" &&
			p.OldTag == "v1.2.0" && p.OldHash == "sha256-oldtool=" && p.NewHash == "sha256-newtool=" && p.Line == 4
	})
	check(".github/workflows/ci.yml#x actions/setup-go", func(p Pin) bool {
		return p.Owner == "actions" && p.Repo == "setup-go" && p.OldTag == "v5.0.1" && p.NewTag == "v5.1.0" &&
			p.NewRef == "41dfa10bad2bb2ae585af6ee5bb4d7d973ad74ed" && p.Line == 5
	})
	check(".github/workflows/ci.yml#x actions/checkout", func(p Pin) bool { return p.OldTag == "v3" && p.NewTag == "v4" })
	check("web/package-lock.json", func(p Pin) bool { return p.Kind == "lockfile" && p.Moved() && p.Line == 1 })

	// The key's ID changes with the versions.
	a, b := byKey["go.mod#github.com/a/b"], byKey["go.mod#github.com/a/b"]
	b.New = "v1.2.0"
	if a.ID() == b.ID() || a.ID() != byKey["go.mod#github.com/a/b"].ID() || len(a.ID()) != 12 {
		t.Errorf("IDs %s %s", a.ID(), b.ID())
	}
}

// A Nix file's hunk that changes only a hash, beside no fetchFromGitHub,
// is a pin by its package name, without a repository.
func TestNixHashOnly(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	base := repo.commit("Start", "x.nix={ fetchurl }:\n{\n  pname = \"thing\";\n  src = fetchurl {\n    url = \"https://e.example/x.tar.gz\";\n    sha256 = \"aaa\";\n  };\n}\n")
	tip := repo.commit("Bump", "x.nix={ fetchurl }:\n{\n  pname = \"thing\";\n  src = fetchurl {\n    url = \"https://e.example/y.tar.gz\";\n    sha256 = \"bbb\";\n  };\n}\n")
	pins, err := Pins(repo.ctx(), repo.dir, base, tip)
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 1 || pins[0].Key != "x.nix#thing" || pins[0].Old != "aaa" || pins[0].New != "bbb" || pins[0].Owner != "" {
		t.Errorf("pins %+v", pins)
	}
}

// A drop and an add of the same dependency under another name are one
// moved pin: a flake node renamed with the same source, a Go module's
// next major version. A replace directive, a flake input's URL with no
// lock moved beside it, and a revision whose NAR hash moved are pins too.
func TestPinsPaired(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	lock := func(name, rev, nar, odd string) string {
		return `{"nodes": {"` + name + `": {"locked": {"type": "github", "owner": "nixos", "repo": "nixpkgs", "rev": "` + rev +
			`", "narHash": "sha256-x="}}, "same": {"locked": {"type": "github", "owner": "o", "repo": "same", "rev": "` +
			strings.Repeat("c", 40) + `", "narHash": "` + nar + `"}}, "` + odd + `": {"locked": {"type": "github", "owner": "o", ` +
			`"repo": "odd", "rev": "` + rev + `"}}, "root": {"inputs": {}}}, "root": "root", "version": 7}`
	}
	sub := "sub/flake.nix={\n  inputs = {\n    hm.url = \"github:nix-community/home-manager/release-24.05\";\n" +
		"    other = {\n      url = \"github:o/other\";\n    };\n  };\n}\n"
	base := repo.commit("Start", "flake.lock="+lock("nixpkgs_2", strings.Repeat("a", 40), "sha256-same1=", "odd"),
		"go.mod=module x\n\nrequire github.com/a/b v1.9.0\n\nreplace github.com/q/r => github.com/q/r v1.0.0\n\nreplace (\n\tgithub.com/l/m => ../m\n)\n",
		sub, "one/flake.nix={ inputs.x.url = \"github:o/x/v1\"; inputs.y.url = \"github:o/y\"; }\n")
	repo.commit("Bump one line", "one/flake.nix={ inputs.x.url = \"github:o/x/v2\"; inputs.y.url = \"github:o/y\"; }\n")
	tip := repo.commit("Bump", "flake.lock="+lock("nixpkgs_3", strings.Repeat("b", 40), "sha256-same2=", "odd\\n``` ## Output"),
		"go.mod=module x\n\nrequire github.com/a/b/v2 v2.0.0\n\nreplace github.com/q/r => github.com/q/r v1.5.0\n\nreplace (\n\tgithub.com/l/m => ../m2\n)\n",
		strings.Replace(strings.Replace(sub, "release-24.05", "release-25.05", 1), "github:o/other", "github:o/other/v2", 1))
	pins, err := Pins(repo.ctx(), repo.dir, base, tip)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Pin{}
	for _, p := range pins {
		byKey[p.Key] = p
		if strings.ContainsAny(p.Key, "`\n") {
			t.Errorf("a key holds what the prompt would read as markup: %q", p.Key)
		}
	}
	check := func(key string, ok func(Pin) bool) {
		t.Helper()
		if p, found := byKey[key]; !found || !ok(p) {
			t.Errorf("%s: %+v in %v", key, p, pins)
		}
	}
	check("flake.lock#nixpkgs_2 to nixpkgs_3", func(p Pin) bool {
		return p.Moved() && p.Owner == "nixos" && p.OldRef == strings.Repeat("a", 40) && p.NewRef == strings.Repeat("b", 40)
	})
	check("flake.lock#same", func(p Pin) bool { return p.Old == "sha256-same1=" && p.New == "sha256-same2=" && p.HashOnly() })
	// A node's name is the change's own text: what the prompt would read
	// as markup is taken out of it.
	check("flake.lock#odd to odd________Output", func(p Pin) bool { return p.Moved() })
	check("go.mod#github.com/a/b/v2", func(p Pin) bool {
		return p.Moved() && p.Module == "github.com/a/b/v2" && p.OldModule == "github.com/a/b" && p.Old == "v1.9.0" &&
			p.New == "v2.0.0" && p.Owner == "a" && p.Repo == "b"
	})
	check("go.mod#replace github.com/q/r", func(p Pin) bool {
		return p.Moved() && p.Kind == "go-module" && p.Module == "github.com/q/r" && p.Old == "v1.0.0" && p.New == "v1.5.0"
	})
	check("go.mod#replace github.com/l/m", func(p Pin) bool { return p.Kind == "go-replace" && p.Old == "../m" && p.New == "../m2" })
	// A flake.nix whose flake.lock moves no pin beside it is a Nix file:
	// its changed `url = …` lines are unread pins of the file.
	check("sub/flake.nix#unread", func(p Pin) bool {
		return p.Moved() && p.Kind == "nix-unread" && p.Note == "(lines 3 at BASE, 5 at BASE, 3 at TIP, 5 at TIP)"
	})
	check("one/flake.nix#unread", func(p Pin) bool { return p.Moved() && p.Kind == "nix-unread" })
	for _, key := range []string{"flake.lock#nixpkgs_2", "flake.lock#nixpkgs_3", "go.mod#github.com/a/b"} {
		if _, found := byKey[key]; found {
			t.Errorf("%s is a pin of its own beside its pair", key)
		}
	}
}
