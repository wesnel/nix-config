package loop

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// A test lays out the checkout the loop runs in with newCheckout: what git
// says there, written out as literals from a real git's output. Nothing
// here follows a revision. The refs, remotes and config are what git
// reports of them, and what the loop itself changes there (update-ref,
// config) is recorded for the test to read, unless an answer of the test's
// is git's; a command that asks of history (rev-list, merge-base, log,
// cat-file) gets the answer its test gives with reply. In a directory the
// test put outside any repository, git refuses as it does there; in a
// linked worktree a test's answer to `worktree add --detach` made, git
// answers as in the checkout, and in one worktree made as in the checkout
// but for its branch and top level. Any other command, any init but operatorkey's
// view's, and any command in another directory fails the test, naming it.

// baseID is the commit `git commit --allow-empty -m base` made, by T <t@e>.
const baseID = "2fae10e521b12172ec7c35a9332c79e0350ac75c"

// notARepo is git's refusal outside any repository.
const notARepo = "fatal: not a git repository (or any of the parent directories): .git\n"

// checkout is a clone's work tree and what git reports there.
type checkout struct {
	t testing.TB
	// dir is the work tree and gitDir its git directory, with no symlinks
	// in either.
	dir, gitDir string

	mu sync.Mutex
	// branch is the branch checked out, "" for a detached HEAD.
	branch string
	// refs are the object ID of each ref, by its full name.
	refs map[string]string
	// remotes are the URL of each remote, by its name.
	remotes map[string]string
	// config is the repository's config, by key.
	config map[string]string
	// objects are object IDs the repository has that no ref names.
	objects map[string]bool
	// views are directories, with no symlinks, that viewInit or `worktree
	// add --detach` made, which git answers in as it does in the checkout:
	// operatorkey's view shares its objects, and a linked worktree its
	// refs too.
	views map[string]bool
	// worktrees are linked worktrees, directories with no symlinks that
	// worktree made, by the branch checked out in each; git answers in one
	// as in the checkout, but for its branch and its top level, and `git
	// worktree list` names them after the checkout.
	worktrees map[string]string
	// pruned are linked worktrees whose directory is gone, which `git
	// worktree list` still names, marked prunable.
	pruned map[string]bool
	// locked are linked worktrees git lists as locked, which it never
	// marks prunable even once their directory is gone.
	locked map[string]bool
	// listings counts the `git worktree list` commands run.
	listings int
	// elsewhere are directories, with no symlinks, that outside put
	// outside any repository.
	elsewhere []string
	// replies are answers of the test's own, newest first, tried before
	// the usual ones.
	replies []gittest.Reply
	// reads are answers to commands that read stdin, tried first.
	reads []stdinReply
}

// stdinReply is git's answer to a command for what it read on stdin:
// patch-id reads a diff, and cat-file --batch-check object IDs.
type stdinReply struct {
	args          []string
	stdin, stdout string
}

// reading adds answers to commands that read stdin, which git gives only
// for what they read. A command that reads anything else fails the test.
func (c *checkout) reading(reads ...stdinReply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads = append(c.reads, reads...)
}

// newCheckout makes a checkout on branch at baseID, as `git init -b
// BRANCH` and a first commit leave it, in a directory of the test's own.
func newCheckout(t *testing.T, branch string) *checkout {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &checkout{t: t, dir: dir, gitDir: filepath.Join(dir, ".git"), branch: branch,
		refs: map[string]string{"refs/heads/" + branch: baseID}, remotes: map[string]string{},
		config: map[string]string{}, objects: map[string]bool{}, views: map[string]bool{}, worktrees: map[string]string{}, pruned: map[string]bool{}, locked: map[string]bool{}}
}

// worktree adds a linked worktree with branch checked out, as `git
// worktree add DIR BRANCH` does, in a directory of the test's own, and
// returns that directory. Its listing needs a commit for the branch's
// HEAD line, so a branch the test has not made is made at base, which
// is the fake's shortcut, not what git does.
func (c *checkout) worktree(branch string) string {
	c.t.Helper()
	dir := resolved(c.t.TempDir())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.worktrees[dir] = branch
	if _, ok := c.refs["refs/heads/"+branch]; !ok {
		c.refs["refs/heads/"+branch] = baseID
	}
	return dir
}

// prune marks the linked worktree dir as deleted without `git worktree
// remove`, so git lists it as prunable.
func (c *checkout) prune(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruned[dir] = true
}

// unmount locks the linked worktree dir and deletes its directory, as a
// worktree on a volume no longer mounted is: git lists it, locked and not
// prunable.
func (c *checkout) unmount(dir string) {
	c.t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		c.t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.locked[dir] = true
}

// listed is how many `git worktree list` commands have run.
func (c *checkout) listed() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listings
}

// inRepo is the test's context with an Env of its own, this process's as
// TestMain left it with vars set, git aimed at c's work tree (git.At),
// which drops any GIT_DIR and GIT_WORK_TREE among vars from what git sees,
// and every git command answered as git answers it in c.
func inRepo(t *testing.T, c *checkout, vars ...string) context.Context {
	t.Helper()
	return c.fake(git.At(env.With(t.Context(), env.Process().Set(vars...)), c.dir))
}

// fake is ctx with every git command answered as git answers it in c.
func (c *checkout) fake(ctx context.Context) context.Context {
	return git.Fake(ctx, c.answer)
}

// remote adds a remote, as `git remote add NAME URL` does.
func (c *checkout) remote(name, url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remotes[name] = url
}

// ref points ref, a full name, at the object id, as `git update-ref` does.
func (c *checkout) ref(ref, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refs[ref] = id
}

// switchTo checks out branch, as `git switch BRANCH` does, making it at id
// unless id is "".
func (c *checkout) switchTo(branch, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id != "" {
		c.refs["refs/heads/"+branch] = id
	}
	c.branch = branch
}

// at is the object ID of ref, a full name, "" when there is no such ref.
func (c *checkout) at(ref string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refs[ref]
}

// set sets key in the repository's config, as `git config KEY VALUE` does.
func (c *checkout) set(key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.config[key] = value
}

// get is the value of key in the repository's config, "" when it is unset.
func (c *checkout) get(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.config[key]
}

// has adds objects the repository has that no ref names.
func (c *checkout) has(ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		c.objects[id] = true
	}
}

// reply adds answers of the test's own, tried before those given earlier
// and the usual ones.
func (c *checkout) reply(replies ...gittest.Reply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replies = gittest.Over(replies, c.replies)
}

// answer is what git says in c: its -c options dropped, and in the
// directory its -C options lead to.
func (c *checkout) answer(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
	where := dir
	for len(args) >= 2 && (args[0] == "-c" || args[0] == "-C") {
		if args[0] == "-C" {
			where = args[1]
		}
		args = args[2:]
	}
	where = resolved(where)
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Equal(args, viewInit) {
		if info, err := os.Stat(where); err == nil && info.IsDir() {
			c.views[where] = true
			return nil, "", 0
		}
	}
	if !c.holds(where) {
		if !slices.ContainsFunc(c.elsewhere, func(root string) bool { return within(where, root) }) {
			c.t.Errorf("git %q in %s, outside the checkout, its views and the directories the test put outside any repository", args, where)
			return nil, notARepo, 128
		}
		if _, err := os.Stat(where); err != nil {
			return nil, "fatal: cannot change to '" + where + "': No such file or directory\n", 128
		}
		return nil, notARepo, 128
	}
	if slices.Equal(args, []string{"worktree", "list", "--porcelain"}) {
		c.listings++
	}
	for _, r := range c.reads {
		if slices.Equal(args, r.args) && string(stdin) == r.stdin {
			return []byte(r.stdout), "", 0
		}
	}
	// usual records what the command changes, so it runs only when no
	// answer of the test's, a failure perhaps, is git's.
	var stdout []byte
	var stderr string
	var code int
	if slices.ContainsFunc(c.replies, func(r gittest.Reply) bool {
		return len(args) >= len(r.Args) && slices.Equal(args[:len(r.Args)], r.Args)
	}) {
		stdout, stderr, code = gittest.Script(c.t, c.replies...)(dir, environ, stdin, args)
	} else {
		stdout, stderr, code = gittest.Script(c.t, c.usual(where, args)...)(dir, environ, stdin, args)
	}
	// A linked worktree git made answers as the checkout does, until git
	// removes it.
	if code == 0 && len(args) == 5 && slices.Equal(args[:3], []string{"worktree", "add", "--detach"}) {
		c.views[resolved(args[3])] = true
	}
	if code == 0 && len(args) == 4 && slices.Equal(args[:3], []string{"worktree", "remove", "--force"}) {
		delete(c.views, resolved(args[3]))
	}
	return stdout, stderr, code
}

// viewInit is the command operatorkey makes its view of the objects with,
// the only init git answers here.
var viewInit = []string{"init", "-q", "--bare", "--template=", "--object-format=sha1"}

// holds reports whether git finds c's repository in dir, a path with no
// symlinks.
func (c *checkout) holds(dir string) bool {
	_, linked := c.worktrees[dir]
	return within(dir, c.dir) || within(dir, c.gitDir) || c.views[dir] || linked
}

// within reports whether dir is root or beneath it.
func within(dir, root string) bool {
	return dir == root || strings.HasPrefix(dir, root+string(filepath.Separator))
}

// outside puts dir, and what is beneath it, outside any repository, where
// git refuses every command as it does there.
func (c *checkout) outside(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.elsewhere = append(c.elsewhere, resolved(dir))
}

// resolved is path with no symlinks, those of its nearest existing
// directory resolved when it is missing.
func resolved(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(resolved(parent), filepath.Base(path))
	}
	return path
}

// usual are what git says in c, in where, to the commands of refs, remotes,
// config and worktrees the loop runs, args being the command, for those that
// echo a word of it or change c.
func (c *checkout) usual(where string, args []string) []gittest.Reply {
	head, top := c.branch, c.dir
	if branch, ok := c.worktrees[where]; ok {
		head, top = branch, where
	}
	if head == "" {
		head = "HEAD"
	}
	// The worktree list is git's porcelain: the checkout first, then each
	// linked worktree, each entry ending in an empty line.
	var worktrees strings.Builder
	entry := func(dir, branch string) {
		fmt.Fprintf(&worktrees, "worktree %s\nHEAD %s\n", dir, c.refs["refs/heads/"+branch])
		if branch == "" {
			worktrees.WriteString("detached\n")
		} else {
			fmt.Fprintf(&worktrees, "branch refs/heads/%s\n", branch)
		}
		if c.pruned[dir] {
			worktrees.WriteString("prunable gitdir file points to non-existent location\n")
		}
		if c.locked[dir] {
			worktrees.WriteString("locked\n")
		}
		worktrees.WriteString("\n")
	}
	entry(c.dir, c.branch)
	for _, dir := range slices.Sorted(maps.Keys(c.worktrees)) {
		entry(dir, c.worktrees[dir])
	}
	var remotes strings.Builder
	for _, name := range slices.Sorted(maps.Keys(c.remotes)) {
		remotes.WriteString(name + "\t" + c.remotes[name] + " (fetch)\n" + name + "\t" + c.remotes[name] + " (push)\n")
	}
	replies := []gittest.Reply{
		{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: top + "\n"},
		{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: c.gitDir + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: c.gitDir + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"}, Stdout: c.gitDir + "\n" + c.gitDir + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-path", "objects"}, Stdout: filepath.Join(c.gitDir, "objects") + "\n"},
		{Args: []string{"rev-parse", "--show-object-format"}, Stdout: "sha1\n"},
		{Args: []string{"rev-parse", "--abbrev-ref", "HEAD"}, Stdout: head + "\n"},
		{Args: []string{"remote", "-v"}, Stdout: remotes.String()},
		{Args: []string{"worktree", "list", "--porcelain"}, Stdout: worktrees.String()},
	}
	answer := func(stdout, stderr string, code int) []gittest.Reply {
		return append(replies, gittest.Reply{Args: args, Stdout: stdout, Stderr: stderr, Code: code})
	}
	switch {
	case slices.Equal(args, []string{"remote"}):
		return answer(strings.Join(slices.Sorted(maps.Keys(c.remotes)), "\n")+"\n", "", 0)
	case len(args) == 4 && slices.Equal(args[:3], []string{"rev-parse", "--verify", "-q"}):
		if id := c.resolve(strings.TrimSuffix(args[3], "^{commit}")); id != "" {
			return answer(id+"\n", "", 0)
		}
		return answer("", "", 1)
	case len(args) == 3 && args[0] == "cat-file" && args[1] == "-e":
		if c.resolve(strings.TrimSuffix(args[2], "^{commit}")) != "" {
			return answer("", "", 0)
		}
		return answer("", "fatal: Not a valid object name "+args[2]+"\n", 128)
	case len(args) == 3 && args[0] == "config" && (args[1] == "--get" || args[1] == "--get-all"):
		if value, ok := c.config[args[2]]; ok {
			return answer(value+"\n", "", 0)
		}
		return answer("", "", 1)
	case len(args) == 3 && args[0] == "config" && !strings.HasPrefix(args[1], "-"):
		c.config[args[1]] = args[2]
		return answer("", "", 0)
	case len(args) == 3 && args[0] == "update-ref":
		c.refs[args[1]] = args[2]
		return answer("", "", 0)
	case len(args) == 3 && slices.Equal(args[:2], []string{"for-each-ref", "--format=%(refname)"}):
		var listing strings.Builder
		for _, ref := range slices.Sorted(maps.Keys(c.refs)) {
			if strings.HasPrefix(ref, args[2]) {
				listing.WriteString(ref + "\n")
			}
		}
		return answer(listing.String(), "", 0)
	}
	return replies
}

// resolve is the object ID name names in c, as a ref, a branch, a
// remote-tracking branch or an object ID, or "" when it names none.
func (c *checkout) resolve(name string) string {
	for _, ref := range []string{name, "refs/heads/" + name, "refs/remotes/" + name} {
		if id, ok := c.refs[ref]; ok {
			return id
		}
	}
	if c.objects[name] || slices.Contains(slices.Collect(maps.Values(c.refs)), name) {
		return name
	}
	return ""
}

// failures stands in for a test, keeping the failures checkout reports.
type failures struct {
	testing.TB
	said []string
}

func (f *failures) Helper() {}

func (f *failures) Errorf(format string, args ...any) {
	f.said = append(f.said, fmt.Sprintf(format, args...))
}

// The checkout answers as its comment says, so a test that relies on it
// fails when the loop runs a command no test expects.
func TestCheckout(t *testing.T) {
	t.Parallel()
	run := func(c *checkout, dir string, args ...string) int {
		_, _, code := c.answer(dir, nil, nil, args)
		return code
	}

	t.Run("a failing reply of the test's changes nothing", func(t *testing.T) {
		t.Parallel()
		c := newCheckout(t, "feat")
		c.reply(gittest.Reply{Args: []string{"update-ref", "refs/heads/feat"}, Stderr: "fatal: cannot lock ref\n", Code: 128},
			gittest.Reply{Args: []string{"config", "branch.feat.remote"}, Stderr: "error: could not lock config file\n", Code: 255})
		if code := run(c, c.dir, "update-ref", "refs/heads/feat", featID); code != 128 {
			t.Errorf("update-ref exited %d, want the reply's 128", code)
		}
		if code := run(c, c.dir, "config", "branch.feat.remote", "origin"); code != 255 {
			t.Errorf("config exited %d, want the reply's 255", code)
		}
		if got := c.at("refs/heads/feat"); got != baseID {
			t.Errorf("a failed update-ref moved feat to %s", got)
		}
		if got := c.get("branch.feat.remote"); got != "" {
			t.Errorf("a failed config set branch.feat.remote to %q", got)
		}
	})

	t.Run("operatorkey's view answers as the checkout", func(t *testing.T) {
		t.Parallel()
		c := newCheckout(t, "feat")
		f := &failures{TB: t}
		c.t = f
		view := t.TempDir()
		if code := run(c, c.dir, "-C", view, "init", "-q", "--bare", "--template=", "--object-format=sha1"); code != 0 {
			t.Errorf("init exited %d", code)
		}
		if code := run(c, c.dir, "-C", view, "rev-parse", "--verify", "-q", "refs/heads/feat"); code != 0 {
			t.Errorf("rev-parse in the view exited %d", code)
		}
		if len(f.said) != 0 {
			t.Errorf("the view failed the test: %q", f.said)
		}
	})

	t.Run("a linked worktree answers as the checkout until removed", func(t *testing.T) {
		t.Parallel()
		c := newCheckout(t, "feat")
		f := &failures{TB: t}
		c.t = f
		linked := filepath.Join(t.TempDir(), "linked")
		c.reply(gittest.Reply{Args: []string{"worktree", "add", "--detach"}, Stderr: "Preparing worktree (detached HEAD 1f2c3d4)\n"},
			gittest.Reply{Args: []string{"worktree", "remove", "--force"}})
		if code := run(c, c.dir, "worktree", "add", "--detach", linked, "refs/heads/feat"); code != 0 {
			t.Errorf("worktree add exited %d", code)
		}
		if code := run(c, c.dir, "-C", linked, "rev-parse", "--verify", "-q", "refs/heads/feat"); code != 0 || len(f.said) != 0 {
			t.Errorf("rev-parse in the linked worktree exited %d, failing the test with %q", code, f.said)
		}
		if code := run(c, c.dir, "worktree", "remove", "--force", linked); code != 0 {
			t.Errorf("worktree remove exited %d", code)
		}
		if run(c, c.dir, "-C", linked, "rev-parse", "--verify", "-q", "refs/heads/feat"); len(f.said) != 1 {
			t.Errorf("a command in the removed worktree failed the test with %q, not once", f.said)
		}
	})

	t.Run("a directory put outside any repository refuses as git does", func(t *testing.T) {
		t.Parallel()
		c := newCheckout(t, "feat")
		f := &failures{TB: t}
		c.t = f
		dir := t.TempDir()
		c.outside(dir)
		if _, said, code := c.answer(filepath.Join(dir, "agents"), nil, nil, []string{"rev-parse", "--show-toplevel"}); code != 128 || !strings.Contains(said, "cannot change to") {
			t.Errorf("in a missing directory: %d %q", code, said)
		}
		if _, said, code := c.answer(dir, nil, nil, []string{"rev-parse", "--show-toplevel"}); code != 128 || said != notARepo {
			t.Errorf("outside any repository: %d %q", code, said)
		}
		if len(f.said) != 0 {
			t.Errorf("a directory outside any repository failed the test: %q", f.said)
		}
	})

	for _, tc := range []struct {
		name string
		args func(c *checkout, elsewhere string) []string
	}{
		{"another init fails the test", func(_ *checkout, elsewhere string) []string {
			return []string{"-C", elsewhere, "init", "-q"}
		}},
		{"a command outside the checkout fails the test", func(_ *checkout, elsewhere string) []string {
			return []string{"-C", elsewhere, "rev-parse", "--show-toplevel"}
		}},
		{"a command in a missing directory fails the test", func(_ *checkout, elsewhere string) []string {
			return []string{"-C", filepath.Join(elsewhere, "missing"), "rev-parse", "--show-toplevel"}
		}},
		{"an unscripted command fails the test", func(c *checkout, _ string) []string {
			return []string{"-C", c.dir, "status", "--porcelain"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t, "feat")
			f := &failures{TB: t}
			c.t = f
			args := tc.args(c, t.TempDir())
			if code := run(c, c.dir, args...); code == 0 {
				t.Errorf("git %q succeeded", args)
			}
			if len(f.said) != 1 {
				t.Errorf("git %q failed the test %d times, want once: %q", args, len(f.said), f.said)
			}
		})
	}
}
