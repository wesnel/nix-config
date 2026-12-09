package review

import (
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// What git 2.56.0 gives the commits and trees these tests' answers name,
// made as setUp's are (world_test.go). featureID is the branch feature off
// grownID, adding feature.txt as "f\n" in "Add a feature"; movedID is main
// moved on from grownID, adding main.txt as "m\n" in "Move main on".
// grownTree is grownID's tree. workTree is the tree of setUpFake's work
// tree, grownID's code.txt and the untracked notes.md, and synthID that
// tree committed by synthesize on grownID. startTree is startID's tree,
// otherTree that of a code.txt "other\n", and otherID that tree committed
// by synthesize on startID.
const (
	featureID = "7d24efbdc239f61ffeed3ed196e143c62658c6fb"
	movedID   = "e80a89ca244f756b6e023c808688b84062a69d36"
	grownTree = "22fecf1e033e9b4fb9f501e45c5ac7dee36ce812"
	workTree  = "a1f959a2dd68e8dfa6581a6962253f8e5a46c09c"
	synthID   = "84d9cbe5e564fcf8bf520b4a518bead76b959841"
	startTree = "d107cacd7e80b41625cba41f1744c3c6da8fd351"
	otherTree = "fbef64306b05507a20f4588dcd883c92fe59b5fe"
	otherID   = "bab686f2bbd4160b4d4895fe0c80f723c66b0111"
)

// localConfig is what `git config --list --show-scope -z` says in
// setUp's repository; filterConfig is it with a clean filter set there.
const (
	localConfig = "local\x00core.bare\nfalse\x00local\x00remote.origin.url\nhttps://github.com/o/r.git\x00" +
		"local\x00remote.origin.fetch\n+refs/heads/*:refs/remotes/origin/*\x00"
	filterConfig = localConfig + "local\x00filter.x.clean\ncat\x00"
)

// reply is what git says to one command.
type reply struct {
	out, err string
	code     int
}

// ran is one command git was asked, after its -C and -c options: in what
// directory, with what environment, and what the index its GIT_INDEX_FILE
// names held then, or "" where it names none.
type ran struct {
	dir, line string
	env       []string
	index     string
}

// world is git in a fixture's repository as setUpFake answers it, with
// lines answered first: each keyed by a command after its -C and -c
// options. It keeps each command it was asked there.
type world struct {
	t         *testing.T
	repo, top string
	lines     map[string]reply
	base      func(string, []string, []byte, []string) ([]byte, string, int)

	mu  sync.Mutex
	ran []ran
}

// newWorld is f's world with lines, and f's git that world.
func newWorld(t *testing.T, f *fixture, lines map[string]reply) *world {
	t.Helper()
	top, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, repo: f.repo, top: top, lines: lines, base: f.answer(t)}
	f.git = w.answer
	return w
}

// aim is the directory a command runs in, and its arguments after its -C
// and -c options.
func aim(dir string, args []string) (string, []string) {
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
	return dir, args
}

// holds is whether dir is in w's repository.
func (w *world) holds(dir string) bool {
	for _, root := range []string{w.repo, w.top} {
		if dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (w *world) answer(dir string, e []string, stdin []byte, args []string) ([]byte, string, int) {
	at, rest := aim(dir, args)
	r := ran{dir: at, line: strings.Join(rest, " "), env: e}
	if index := lastValue(e, "GIT_INDEX_FILE"); index != "" {
		data, _ := os.ReadFile(index)
		r.index = string(data)
	}
	if !w.holds(at) {
		return w.base(dir, e, stdin, args)
	}
	w.mu.Lock()
	w.ran = append(w.ran, r)
	w.mu.Unlock()
	if rep, ok := w.lines[r.line]; ok {
		return []byte(rep.out), rep.err, rep.code
	}
	return w.base(dir, e, stdin, args)
}

// commands are the commands w was asked that begin with prefix, sorted.
func (w *world) commands(prefix string) []ran {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []ran
	for _, r := range w.ran {
		if strings.HasPrefix(r.line, prefix) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b ran) int { return strings.Compare(a.line, b.line) })
	return out
}

// asked are the command lines of rs.
func asked(rs []ran) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.line)
	}
	return out
}

// across answers git in each of worlds' repositories as that world does,
// and elsewhere as outside any repository.
func across(worlds ...*world) func(string, []string, []byte, []string) ([]byte, string, int) {
	return func(dir string, e []string, stdin []byte, args []string) ([]byte, string, int) {
		at, _ := aim(dir, args)
		for _, w := range worlds {
			if w.holds(at) {
				return w.answer(dir, e, stdin, args)
			}
		}
		return outsideRepository(dir, e, stdin, args)
	}
}

// lastValue is the value of the last of e's entries setting name, which
// is the one a process gets, or "".
func lastValue(e []string, name string) string {
	for _, kv := range slices.Backward(e) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// with is lines with more's added over them.
func with(lines map[string]reply, more map[string]reply) map[string]reply {
	out := maps.Clone(lines)
	maps.Copy(out, more)
	return out
}

// branchLines are git's answers in setUp's repository after branchRepo:
// feature off grownID with one commit, and main and origin/main moved on
// to movedID.
func branchLines() map[string]reply {
	return with(map[string]reply{
		"check-ref-format refs/heads/feature":                                     {},
		"rev-parse --verify --quiet --end-of-options refs/heads/feature^{commit}": {out: featureID + "\n"},
		"rev-parse --verify -q refs/remotes/origin/main^{commit}":                 {out: movedID + "\n"},
		"rev-parse --verify -q refs/heads/main^{commit}":                          {out: movedID + "\n"},
		"merge-base refs/remotes/origin/main refs/heads/feature":                  {out: grownID + "\n"},
		"merge-base --is-ancestor refs/heads/feature " + grownID:                  {code: 1},
		"rev-parse --verify --end-of-options refs/heads/feature^{commit}":         {out: featureID + "\n"},
		"log --reverse --format=%H %s " + grownID + ".." + featureID:              {out: featureID + " Add a feature\n"},
		"merge-base refs/remotes/origin/main " + featureID:                        {out: grownID + "\n"},
		"rev-list --reverse --no-merges " + grownID + ".." + featureID:            {out: featureID + "\n"},
		"log -1 --format=%s " + featureID:                                         {out: "Add a feature\n"},
	}, adds(featureID, "feature.txt", "6a69f92020f5df77af6e8813ff1232493383b708", "f\n"))
}

// adds are git's answers to the diffs of commit, which adds the file name
// with the line text, as the blob id.
func adds(commit, name, blob, text string) map[string]reply {
	return map[string]reply{
		"diff-tree -r -z --raw --no-commit-id --no-renames --root " + commit: {
			out: ":000000 100644 " + strings.Repeat("0", 40) + " " + blob + " A\x00" + name + "\x00"},
		"diff-tree -r -p -U0 --no-commit-id --no-ext-diff --no-textconv --no-color --no-renames --root " + commit: {
			out: "diff --git a/" + name + " b/" + name + "\nnew file mode 100644\nindex 0000000.." + blob[:7] +
				"\n--- /dev/null\n+++ b/" + name + "\n@@ -0,0 +1 @@\n+" + text},
	}
}

// worktreeIndex is what a fixture's work tree's index holds: no index git
// could read, as these tests' git reads none.
const worktreeIndex = "the work tree's index\n"

// synthLines are git's answers to synthesize in setUpFake's work tree,
// whose index is at index: its work is workTree, committed as synthID.
func synthLines(index string) map[string]reply {
	return with(map[string]reply{
		"rev-parse --path-format=absolute --git-path index": {out: index + "\n"},
		"ls-files -v -z":                               {out: "H code.txt\x00"},
		"ls-files -- :/red-check.json":                 {},
		"add --all -- :/ :(top,exclude)red-check.json": {},
		"write-tree":                                   {out: workTree + "\n"},
		"rev-parse " + grownID + "^{tree}":             {out: grownTree + "\n"},
		"commit-tree --no-gpg-sign -p " + grownID + " -m Uncommitted work " + workTree: {out: synthID + "\n"},
		"rev-parse --verify --end-of-options " + synthID + "^{commit}":                 {out: synthID + "\n"},
		"log --reverse --format=%H %s " + grownID + ".." + synthID:                     {out: synthID + " Uncommitted work\n"},
		"merge-base refs/heads/main " + synthID:                                        {out: grownID + "\n"},
		"rev-list --reverse --no-merges " + grownID + ".." + synthID:                   {out: synthID + "\n"},
		"log -1 --format=%s " + synthID:                                                {out: "Uncommitted work\n"},
	}, adds(synthID, "notes.md", "06727b3483557e946a449cb9f22b175cccfa3f10", "the author's reasoning\n"))
}

// uncommitted is f's world with uncommitted work, as synthLines answers
// it, and more, with its index written.
func uncommitted(t *testing.T, f *fixture, more map[string]reply) *world {
	t.Helper()
	index := filepath.Join(f.repo, ".git", "index")
	if err := os.WriteFile(index, []byte(worktreeIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	top, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	return newWorld(t, f, with(synthLines(filepath.Join(top, ".git", "index")), more))
}

// resolved parses and resolves given in f's Env and git, without
// fetching.
func resolved(t *testing.T, f *fixture, given string) (*span, error) {
	t.Helper()
	ctx := f.ctx(t)
	s, err := parseSource(ctx, given)
	if err != nil {
		return nil, err
	}
	return resolveSource(ctx, s, false, io.Discard)
}

// mustResolve is resolved, ending t on an error.
func mustResolve(t *testing.T, f *fixture, given string) *span {
	t.Helper()
	r, err := resolved(t, f, given)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// wantRefusal fails t unless err is a refusal that says what to do
// instead and mentions each of says.
func wantRefusal(t *testing.T, err error, says ...string) {
	t.Helper()
	if r := (refusal.Refusal{}); !errors.As(err, &r) || !refusal.SaysInstead(err.Error()) {
		t.Fatalf("got %v, want a refusal saying what to do instead", err)
	}
	for _, s := range says {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("the refusal does not mention %q: %v", s, err)
		}
	}
}

// hold disables each of providers in f, so that a review run stops before
// any reviewer, saying which it could not run.
func hold(t *testing.T, f *fixture, providers ...string) {
	t.Helper()
	for _, p := range providers {
		if code, out := f.runAvailability(t, "--disable", p); code != 0 {
			t.Fatalf("disable %s: exit %d, %s", p, code, out)
		}
	}
}

func TestBranchSource(t *testing.T) {
	t.Parallel()

	// A bare branch is reviewed from its merge base with origin's default
	// branch, origin/main where origin/HEAD is not set.
	t.Run("merge base", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, true)
		newWorld(t, f, branchLines())
		hold(t, f, "codex")
		code, out, stderr := f.runDelegate(t, "--reviewer", "codex", "--plan", f.plan, "feature")
		if code != 4 || out.Range != grownID+".."+featureID || out.Source != "feature" || out.Tip != featureID {
			t.Fatalf("exit %d, %+v, want range %s..%s\n%s", code, out, grownID, featureID, stderr)
		}
	})

	// origin/HEAD, where set, names the default branch.
	t.Run("origin HEAD", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, with(branchLines(), map[string]reply{
			"rev-parse --verify -q refs/remotes/origin/HEAD^{commit}": {out: startID + "\n"},
			"merge-base refs/remotes/origin/HEAD refs/heads/feature":  {out: startID + "\n"},
			"merge-base --is-ancestor refs/heads/feature " + startID:  {code: 1},
			"log --reverse --format=%H %s " + startID + ".." + featureID: {
				out: grownID + " Grow the code\n" + featureID + " Add a feature\n"},
		}))
		r := mustResolve(t, f, "feature")
		if r.base != startID || r.tip != featureID {
			t.Errorf("resolved %s..%s, want %s..%s", r.base, r.tip, startID, featureID)
		}
	})

	// origin/master names it where neither origin/HEAD nor origin/main
	// is there.
	t.Run("origin master", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, with(branchLines(), map[string]reply{
			"rev-parse --verify -q refs/remotes/origin/main^{commit}":   {code: 1},
			"rev-parse --verify -q refs/remotes/origin/master^{commit}": {out: startID + "\n"},
			"merge-base refs/remotes/origin/master refs/heads/feature":  {out: startID + "\n"},
			"merge-base --is-ancestor refs/heads/feature " + startID:    {code: 1},
			"log --reverse --format=%H %s " + startID + ".." + featureID: {
				out: grownID + " Grow the code\n" + featureID + " Add a feature\n"},
		}))
		r := mustResolve(t, f, "feature")
		if r.base != startID || r.tip != featureID {
			t.Errorf("resolved %s..%s, want %s..%s", r.base, r.tip, startID, featureID)
		}
	})

	// Without origin, the local main is the default branch, as for routes.
	t.Run("local main", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, with(branchLines(), map[string]reply{
			"rev-parse --verify -q refs/remotes/origin/main^{commit}": {code: 1},
			"merge-base refs/heads/main refs/heads/feature":           {out: grownID + "\n"},
		}))
		r := mustResolve(t, f, "feature")
		if r.base != grownID || r.tip != featureID {
			t.Errorf("resolved %s..%s, want %s..%s", r.base, r.tip, grownID, featureID)
		}
	})

	// A branch with nothing new is refused by the name it was given.
	t.Run("nothing new", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, with(branchLines(), map[string]reply{
			"check-ref-format refs/heads/same":                                     {},
			"rev-parse --verify --quiet --end-of-options refs/heads/same^{commit}": {out: movedID + "\n"},
			"merge-base refs/remotes/origin/main refs/heads/same":                  {out: movedID + "\n"},
			"merge-base --is-ancestor refs/heads/same " + movedID:                  {},
		}))
		_, err := resolved(t, f, "same")
		wantRefusal(t, err, "same has no commits that", "agent-review BASE..same")
	})

	// The pull-request forms come first: a branch named 123 does not
	// stop 123 naming origin's pull request.
	t.Run("number", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, map[string]reply{
			"check-ref-format refs/heads/123":                                     {},
			"rev-parse --verify --quiet --end-of-options refs/heads/123^{commit}": {out: grownID + "\n"},
		})
		s := must(parseSource(f.ctx(t), "123"))
		if s.number != 123 || s.slug() != "o/r" {
			t.Errorf("parsed %+v, want o/r#123", s)
		}
	})

	t.Run("no default branch", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, with(branchLines(), map[string]reply{
			"rev-parse --verify -q refs/remotes/origin/main^{commit}": {code: 1},
			"rev-parse --verify -q refs/heads/main^{commit}":          {code: 1},
		}))
		_, err := resolved(t, f, "feature")
		wantRefusal(t, err, "origin/HEAD", "BASE..TIP")
	})

	t.Run("unknown", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		newWorld(t, f, map[string]reply{
			"check-ref-format refs/heads/no-such-branch":                                       {},
			"rev-parse --verify --quiet --end-of-options refs/heads/no-such-branch^{commit}":   {code: 1},
			"check-ref-format refs/remotes/no-such-branch":                                     {},
			"rev-parse --verify --quiet --end-of-options refs/remotes/no-such-branch^{commit}": {code: 1},
		})
		_, err := parseSource(f.ctx(t), "no-such-branch")
		wantRefusal(t, err, "BASE..TIP", "OWNER/NAME#N", "BRANCH", ".")
	})

	// A BRANCH is a branch's name, not a revision of one, though git
	// would resolve it.
	t.Run("revision", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		lines := map[string]reply{}
		for given, id := range map[string]string{"feature~1": grownID, "feature^": grownID, "feature@{0}": featureID} {
			for _, ref := range []string{"refs/heads/" + given, "refs/remotes/" + given} {
				lines["check-ref-format "+ref] = reply{code: 1}
			}
			lines["rev-parse --verify --quiet --end-of-options refs/heads/"+given+"^{commit}"] = reply{out: id + "\n"}
		}
		newWorld(t, f, lines)
		for _, given := range []string{"feature~1", "feature^", "feature@{0}"} {
			_, err := parseSource(f.ctx(t), given)
			wantRefusal(t, err, "BASE..TIP", "BRANCH")
		}
	})
}

func TestUncommittedSource(t *testing.T) {
	t.Parallel()

	// A worktree's tracked changes and untracked files are reviewed as
	// HEAD..SYNTH, SYNTH a commit of HEAD's no ref names: staged into a
	// copy of the worktree's index under the Env's TMPDIR, which is
	// removed after, and committed with fixed author, committer and dates,
	// whatever the environment says, so the same work gives the same
	// commit.
	t.Run("synthetic commit", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		f.env = f.env.Set("GIT_AUTHOR_NAME=Other", "GIT_AUTHOR_DATE=2001-01-01T00:00:00Z",
			"GIT_COMMITTER_DATE=2001-01-01T00:00:00Z")
		w := uncommitted(t, f, nil)
		r := mustResolve(t, f, ".")
		if r.base != grownID || r.tip != synthID {
			t.Fatalf("resolved %s..%s, want %s..%s", r.base, r.tip, grownID, synthID)
		}
		tmp := f.env.Get("TMPDIR")
		for _, c := range []string{"ls-files", "add", "write-tree"} {
			for _, got := range w.commands(c) {
				if index := lastValue(got.env, "GIT_INDEX_FILE"); !strings.HasPrefix(index, tmp+string(filepath.Separator)) ||
					got.index != worktreeIndex {
					t.Errorf("git %s staged in %s, holding %q; want a copy of the work tree's index under %s",
						got.line, index, got.index, tmp)
				}
			}
		}
		if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
			t.Errorf("left under TMPDIR: %v, %v", left, err)
		}
		if adds := asked(w.commands("add ")); !slices.Equal(adds, []string{"add --all -- :/ :(top,exclude)red-check.json"}) {
			t.Errorf("staged by %q", adds)
		}
		commits := w.commands("commit-tree ")
		if len(commits) != 1 {
			t.Fatalf("commit-tree ran %d times", len(commits))
		}
		for _, kv := range synthIdentity {
			name, value, _ := strings.Cut(kv, "=")
			if got := lastValue(commits[0].env, name); got != value {
				t.Errorf("commit-tree ran with %s=%s, want %s", name, got, value)
			}
		}
		// Only git commands that write no ref, and leave the worktree's
		// index alone, ran.
		for _, got := range w.commands("") {
			verb, _, _ := strings.Cut(got.line, " ")
			if !slices.Contains([]string{"rev-parse", "remote", "config", "ls-files", "add", "write-tree", "commit-tree", "log"},
				verb) {
				t.Errorf("git %s ran", got.line)
			}
		}
		if data := string(must(os.ReadFile(filepath.Join(f.repo, ".git", "index")))); data != worktreeIndex {
			t.Errorf("the work tree's index is %q", data)
		}
	})

	// The red-check evidence a review asks for, written untracked at the
	// worktree's top, is not part of the work it was made from; tracked,
	// it is.
	t.Run("red-check evidence", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name, tracked, add string
		}{
			{"untracked", "", "add --all -- :/ :(top,exclude)red-check.json"},
			{"tracked", "red-check.json\n", "add --all -- :/"},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				f := setUpFake(t, false)
				w := uncommitted(t, f, map[string]reply{
					"ls-files -- :/red-check.json": {out: c.tracked},
					"add --all -- :/":              {},
				})
				mustResolve(t, f, ".")
				if adds := asked(w.commands("add ")); !slices.Equal(adds, []string{c.add}) {
					t.Errorf("staged by %q, want %q", adds, c.add)
				}
			})
		}
	})

	// A review of the same uncommitted work is kept in the same record.
	t.Run("record", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, true)
		uncommitted(t, f, nil)
		hold(t, f, "codex")
		code, out, stderr := f.runDelegate(t, "--reviewer", "codex", "--plan", f.plan, ".")
		if code != 4 || out.Range != grownID+".."+synthID || out.Record == "" {
			t.Fatalf("exit %d, %+v\n%s", code, out, stderr)
		}
		code, next, stderr := f.runDelegate(t, "--reviewer", "codex", "--plan", f.plan, ".")
		if code != 4 || next.Range != out.Range || next.Record != out.Record {
			t.Errorf("exit %d, the second review is %s in %s, want %s in %s\n%s", code, next.Range, next.Record,
				out.Range, out.Record, stderr)
		}
	})

	// SOURCE may name another worktree by its path, whose HEAD and work
	// are reviewed.
	t.Run("path", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		caller := newWorld(t, f, nil)
		other := setUpFake(t, false)
		os.WriteFile(filepath.Join(other.repo, "code.txt"), []byte("other\n"), 0o644)
		os.Remove(filepath.Join(other.repo, "notes.md"))
		there := uncommitted(t, other, map[string]reply{
			"rev-parse --verify --end-of-options HEAD^{commit}": {out: startID + "\n"},
			"write-tree":                       {out: otherTree + "\n"},
			"rev-parse " + startID + "^{tree}": {out: startTree + "\n"},
			"commit-tree --no-gpg-sign -p " + startID + " -m Uncommitted work " + otherTree: {out: otherID + "\n"},
			"rev-parse --verify --end-of-options " + otherID + "^{commit}":                  {out: otherID + "\n"},
			"log --reverse --format=%H %s " + startID + ".." + otherID:                      {out: otherID + " Uncommitted work\n"},
		})
		f.git = across(caller, there)
		r := mustResolve(t, f, other.repo)
		if r.base != startID || r.tip != otherID {
			t.Errorf("resolved %s..%s, want the other worktree's %s..%s", r.base, r.tip, startID, otherID)
		}
		if got := caller.commands("add "); len(got) != 0 {
			t.Errorf("staged in the caller's worktree: %q", asked(got))
		}
	})

	// A file the index marks to be left alone is still work to review
	// where the worktree holds it; a skip-worktree file it lacks, as a
	// sparse checkout leaves, keeps its bit, so it is not staged as
	// deleted. The bits are cleared in the copy of the index alone.
	t.Run("marked files", func(t *testing.T) {
		t.Parallel()
		const assumed, skipped = "update-index --no-assume-unchanged -- code.txt", "update-index --no-skip-worktree -- code.txt"
		for _, c := range []struct {
			name, listed string
			absent       bool
			want         []string
		}{
			{"assume unchanged", "h code.txt\x00", false, []string{assumed}},
			{"skip worktree", "S code.txt\x00", false, []string{skipped}},
			{"both", "s code.txt\x00", false, []string{assumed, skipped}},
			{"skip worktree, absent", "S code.txt\x00", true, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				f := setUpFake(t, false)
				w := uncommitted(t, f, map[string]reply{"ls-files -v -z": {out: c.listed}, assumed: {}, skipped: {}})
				if c.absent {
					os.Remove(filepath.Join(f.repo, "code.txt"))
				}
				mustResolve(t, f, ".")
				got := w.commands("update-index ")
				if !slices.Equal(asked(got), c.want) {
					t.Errorf("cleared by %q, want %q", asked(got), c.want)
				}
				for _, u := range got {
					if index := lastValue(u.env, "GIT_INDEX_FILE"); index == "" || u.index != worktreeIndex {
						t.Errorf("git %s ran on %q, not the copy of the index", u.line, index)
					}
				}
			})
		}
	})

	// Synthesizing runs git add, which runs a clean filter, so the
	// repository it works in has its config checked first, by every
	// command that takes uncommitted work, whichever repository that is.
	t.Run("program config", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name  string
			other bool
			args  func(f *fixture, dir string) []string
		}{
			{"show", false, func(*fixture, string) []string { return []string{"show", "."} }},
			{"settle", false, func(*fixture, string) []string { return []string{"settle", ".", "F1", "fix"} }},
			{"review of another repository", true, func(f *fixture, dir string) []string {
				return []string{"--print-prompt", "--plan", f.plan, dir}
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				f := setUpFake(t, false)
				filtered := map[string]reply{"config --list --show-scope -z": {out: filterConfig}}
				w, dir := uncommitted(t, f, filtered), f.repo
				if c.other {
					other := setUpFake(t, false)
					there := uncommitted(t, other, filtered)
					f.git, w, dir = across(newWorld(t, f, nil), there), there, other.repo
				}
				code, _, stderr := f.delegateCmd(t, c.args(f, dir)...)
				if code == 0 || !strings.Contains(stderr, "filter.x.clean") {
					t.Errorf("exit %d, want a refusal naming filter.x.clean:\n%s", code, stderr)
				}
				if got := w.commands("add "); len(got) != 0 {
					t.Errorf("staged, running the clean filter: %q", asked(got))
				}
			})
		}
	})

	// A path SOURCE has the repository it names checked, not the caller's.
	// Codex is held, so the review stops where its reviewer would start.
	t.Run("caller's program config", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, true)
		caller := newWorld(t, f, map[string]reply{"config --list --show-scope -z": {out: filterConfig}})
		other := setUpFake(t, false)
		f.git = across(caller, uncommitted(t, other, nil))
		hold(t, f, "codex")
		code, out, stderr := f.runDelegate(t, "--reviewer", "codex", "--plan", f.plan, other.repo)
		if code != 4 || out.Range != grownID+".."+synthID {
			t.Errorf("exit %d, %+v; want the review of %s to reach its reviewer\n%s", code, out, other.repo, stderr)
		}
	})

	// The index copy goes under the TMPDIR of the call's Env.
	t.Run("temporary directory", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		uncommitted(t, f, nil)
		missing := filepath.Join(t.TempDir(), "missing")
		f.env = f.env.Set("TMPDIR=" + missing)
		_, err := resolved(t, f, ".")
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("got %v, want an error from making a directory under %s", err, missing)
		}
	})

	// An index that cannot be read stops the review, rather than letting
	// it stage into an empty one.
	t.Run("unreadable index", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		w := uncommitted(t, f, nil)
		index := filepath.Join(w.top, ".git", "index")
		if err := os.Chmod(index, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(index, 0o644) })
		if _, err := resolved(t, f, "."); err == nil || !strings.Contains(err.Error(), index) {
			t.Errorf("got %v, want the error reading %s", err, index)
		}
	})

	// Work that is HEAD's tree is nothing to review, and no commit is made
	// of it.
	t.Run("nothing uncommitted", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		w := uncommitted(t, f, map[string]reply{"write-tree": {out: grownTree + "\n"}})
		_, err := resolved(t, f, ".")
		wantRefusal(t, err, "uncommitted")
		if got := w.commands("commit-tree "); len(got) != 0 {
			t.Errorf("committed: %q", asked(got))
		}
	})
}
