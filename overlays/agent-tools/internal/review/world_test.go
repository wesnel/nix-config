package review

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
)

// The tests that call setUpFake start no git process: their fixture's git
// is answered in this process, as git 2.56.0 answers in the repository
// setUp makes, its output written out as literals. Nothing here follows a
// revision or reads the work tree: a command the repository's answers were
// not written for fails the test.

// The commits of setUp's repository, made by T <t@e> at
// 2026-12-10T12:00:00Z: Start, adding code.txt as "a\n", and Grow the
// code, on it, making code.txt "a\nb\nc\n".
const (
	startID = "f155f14facf3a5e29b0c9a0d3c210625db68e2f6"
	grownID = "28dc96734df3fc876542adbc17fcfb1d7d502a2e"
)

// What git says outside any repository, and of a revision that names no
// commit.
const (
	notARepo   = "fatal: not a git repository (or any of the parent directories): .git\n"
	noRevision = "fatal: Needed a single revision\n"
)

// outsideRepository answers every command as git does outside any
// repository.
func outsideRepository(string, []string, []byte, []string) ([]byte, string, int) {
	return nil, notARepo, 128
}

// setUpFake is setUp with its repository's git answered in this process:
// its work tree holds the tip's code.txt and the uncommitted notes, and
// its git directories are a directory of the test's own, outside the work
// tree, holding nothing but what the test writes there.
func setUpFake(t *testing.T, withCodex bool) *fixture {
	t.Helper()
	f := newFixture(t, withCodex)
	f.base, f.tip = startID, grownID
	f.common = filepath.Join(t.TempDir(), "r.git")
	for name, data := range map[string]string{"code.txt": "a\nb\nc\n", "notes.md": "the author's reasoning\n"} {
		if err := os.WriteFile(filepath.Join(f.repo, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Tests keep their inputs under .git, as an operator does.
	for _, dir := range []string{filepath.Join(f.repo, ".git"), f.common} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.git = f.answer(t)
	return f
}

// answer answers git in f's repository as git does in setUp's, and
// elsewhere as outside any repository.
func (f *fixture) answer(t *testing.T) git.Answer {
	top, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	in := func(dir string) bool {
		for _, root := range []string{f.repo, top} {
			if dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	commits := map[string]string{"HEAD": f.tip, f.tip: f.tip, f.base: f.base}
	subjects := map[string]string{f.tip: "Grow the code", f.base: "Start"}
	return func(dir string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		// A command's -C picks the directory, and its -c settings change
		// nothing these answers say.
		for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c") {
			switch {
			case args[0] == "-c":
			case filepath.IsAbs(args[1]):
				dir = args[1]
			default:
				dir = filepath.Join(dir, args[1])
			}
			args = args[2:]
		}
		if _, err := os.Stat(dir); err != nil {
			return nil, "fatal: cannot change to '" + dir + "': No such file or directory\n", 128
		}
		if !in(dir) {
			return nil, notARepo, 128
		}
		out := func(s string) ([]byte, string, int) { return []byte(s), "", 0 }
		changed := "code.txt"
		switch line := strings.Join(args, " "); line {
		case "rev-parse --show-toplevel":
			return out(top + "\n")
		case "rev-parse --absolute-git-dir", "rev-parse --path-format=absolute --git-common-dir":
			return out(f.common + "\n")
		case "remote -v":
			return out("origin\thttps://github.com/o/r.git (fetch)\norigin\thttps://github.com/o/r.git (push)\n")
		case "config --list --show-scope -z":
			return out("local\x00core.bare\nfalse\x00local\x00remote.origin.url\nhttps://github.com/o/r.git\x00" +
				"local\x00remote.origin.fetch\n+refs/heads/*:refs/remotes/origin/*\x00")
		case "branch --show-current", "symbolic-ref --quiet --short HEAD",
			"for-each-ref --points-at " + f.tip + " --format=%(refname:short) refs/heads":
			return out("main\n")
		case "rev-parse --verify -q refs/heads/main^{commit}", "merge-base refs/heads/main " + f.tip:
			return out(f.tip + "\n")
		case "rev-parse --verify -q refs/remotes/origin/HEAD^{commit}", "rev-parse --verify -q refs/remotes/origin/main^{commit}",
			"rev-parse --verify -q refs/remotes/origin/master^{commit}", "rev-parse --verify -q refs/heads/master^{commit}",
			"symbolic-ref --quiet refs/heads/main":
			return nil, "", 1
		case "for-each-ref --format=%(refname) refs/heads":
			return out("refs/heads/main\n")
		case "for-each-ref --format=%(refname) refs/heads --no-merged=refs/heads/main",
			"rev-list --reverse --no-merges " + f.tip + ".." + f.tip,
			"log --reverse --format=%H %s " + f.tip + ".." + f.tip:
			return out("")
		case "log --reverse --format=%H %s " + f.base + ".." + f.tip:
			return out(f.tip + " Grow the code\n")
		case "ls-tree -r -z --name-only " + f.base, "ls-tree -r -z --name-only " + f.tip:
			return out(changed + "\x00")
		case "cat-file blob " + f.base + ":" + changed:
			return out("a\n")
		case "cat-file blob " + f.tip + ":" + changed:
			return out("a\nb\nc\n")
		}
		if args[0] == "diff" && slices.Contains(args, "--name-only") && len(args) >= 3 {
			// What changed between the two commits: code.txt from base to
			// tip, nothing between a commit and itself.
			from, to := args[len(args)-2], args[len(args)-1]
			names := changed + "\n"
			if slices.Contains(args, "-z") {
				names = changed + "\x00"
			}
			switch {
			case from == to && commits[from] != "":
				return out("")
			case from == f.base && to == f.tip:
				return out(names)
			}
		}
		if rev, ok := strings.CutPrefix(strings.Join(args, " "), "rev-parse --verify --end-of-options "); ok {
			if id, ok := commits[strings.TrimSuffix(rev, "^{commit}")]; ok && strings.HasSuffix(rev, "^{commit}") {
				return out(id + "\n")
			}
			return nil, noRevision, 128
		}
		if rev, ok := strings.CutPrefix(strings.Join(args, " "), "log -1 --format=%s "); ok {
			if s, ok := subjects[rev]; ok {
				return out(s + "\n")
			}
		}
		t.Errorf("git %q in %s: setUpFake's repository has no answer for it", args, dir)
		return nil, "fatal: no answer for this command\n", 128
	}
}
