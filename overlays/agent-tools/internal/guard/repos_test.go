package guard

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// A test lays out repositories with newRepo and repo.add: on disk, the
// files under .git the guard reads itself; and, for withRepos to answer,
// what git says in each worktree, written out as literals from a real
// git's output. Nothing here follows a revision or changes when a command
// runs: a test that runs a git command the guard then reads the effect of
// says so with worktree.commit or worktree.switchTo, and a case that needs
// another answer adds it as a reply.

// commitID is the commit every worktree has checked out.
const commitID = "2cca898cdcd0e01ea57d63ae6a1f0e628b219d06"

// notARepo is git's refusal outside any repository.
const notARepo = "fatal: not a git repository (or any of the parent directories): .git\n"

// repo is a repository: its common directory and its worktrees, the main
// checkout first.
type repo struct {
	t         *testing.T
	common    string
	worktrees []*worktree
	// remoteHeads is what `git for-each-ref --format=%(symref)
	// refs/remotes/*/HEAD` prints: the default branch of each remote.
	remoteHeads string
	// remotes are the URL of each remote, by its name.
	remotes map[string]string
	// subjects are the subject of each commit, by its object ID.
	subjects map[string]string
	// stepTrailers are the values of the Plan-Step trailers closing each
	// commit's message, one a line, by the commit's object ID.
	stepTrailers map[string]string
}

// worktree is a checkout of a repo, as git reports it.
type worktree struct {
	repo        *repo
	top, gitDir string
	// branch is the branch checked out, "" for a detached HEAD, and
	// previous the one checked out before it, which @{-1} names.
	branch, previous string
	// head is the object ID of the commit checked out.
	head string
	// reflog is HEAD's reflog, newest first, each entry as `git log -g
	// --format=%H%x1f%ct%x1f%gs%x1f%s` prints it.
	reflog []string
	// replies are answers of this test's, tried before the usual ones.
	replies []gittest.Reply
}

// newRepo makes a repository whose main checkout is top, on branch, as
// `git init -b BRANCH` and a first commit leave it. Git names it by top's
// path with no symlinks.
func newRepo(t *testing.T, top, branch string) *repo {
	t.Helper()
	top = madeReal(t, top)
	return newRepoIn(t, top, filepath.Join(top, ".git"), branch)
}

// separate makes a repository as `git init -b BRANCH
// --separate-git-dir=GITDIR TOP` and a first commit leave it: its git
// directory at gitDir, which a .git file in top names.
func separate(t *testing.T, top, gitDir, branch string) *repo {
	t.Helper()
	top, gitDir = madeReal(t, top), madeReal(t, gitDir)
	write(t, filepath.Join(top, ".git"), "gitdir: "+gitDir+"\n")
	return newRepoIn(t, top, gitDir, branch)
}

// newRepoIn makes a repository whose main checkout is top and whose git
// directory is common.
func newRepoIn(t *testing.T, top, common, branch string) *repo {
	t.Helper()
	for _, d := range []string{"objects", "refs/heads", "refs/tags", "info"} {
		mkdir(t, filepath.Join(common, d))
	}
	write(t, filepath.Join(common, "HEAD"), "ref: refs/heads/"+branch+"\n")
	write(t, filepath.Join(common, "config"), "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n\tlogallrefupdates = true\n")
	write(t, filepath.Join(common, "refs/heads", branch), commitID+"\n")
	r := &repo{t: t, common: common, subjects: map[string]string{commitID: "base"}}
	w := &worktree{repo: r, top: top, gitDir: common, branch: branch, head: commitID}
	w.logHead("commit (initial): base")
	r.worktrees = []*worktree{w}
	return r
}

// bare makes the files of a bare repository at dir, as `git init --bare
// DIR` leaves them, such as a submodule's git directory under modules.
func bare(t *testing.T, dir string) {
	t.Helper()
	for _, d := range []string{"objects/info", "objects/pack", "refs/heads", "refs/tags", "info"} {
		mkdir(t, filepath.Join(dir, d))
	}
	write(t, filepath.Join(dir, "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(dir, "config"), "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = true\n")
}

// main is r's main checkout.
func (r *repo) main() *worktree { return r.worktrees[0] }

// add makes a linked worktree of r at top on a new branch, as `git
// worktree add -b BRANCH TOP` does, or detached for branch "": its .git
// file, and its directory under the common directory's worktrees, named
// for top's base name and numbered where that is taken.
func (r *repo) add(top, branch string) *worktree {
	r.t.Helper()
	top = madeReal(r.t, top)
	name := filepath.Base(top)
	for i := 1; exists(filepath.Join(r.common, "worktrees", name)); i++ {
		name = fmt.Sprint(filepath.Base(top), i)
	}
	admin := filepath.Join(r.common, "worktrees", name)
	mkdir(r.t, admin)
	write(r.t, filepath.Join(top, ".git"), "gitdir: "+admin+"\n")
	write(r.t, filepath.Join(admin, "commondir"), "../..\n")
	write(r.t, filepath.Join(admin, "gitdir"), filepath.Join(top, ".git")+"\n")
	w := &worktree{repo: r, top: top, gitDir: admin, head: r.main().head}
	w.logHead("reset: moving to HEAD")
	r.worktrees = append(r.worktrees, w)
	if branch == "" {
		w.detach()
		return w
	}
	write(r.t, filepath.Join(r.common, "refs/heads", branch), w.head+"\n")
	w.rename(branch)
	return w
}

// detach leaves w on a detached HEAD, as `git checkout --detach` does.
func (w *worktree) detach() {
	w.repo.t.Helper()
	write(w.repo.t, filepath.Join(w.gitDir, "HEAD"), w.head+"\n")
	w.branch = ""
}

// commit makes a commit with subject on the branch w has checked out, as
// `git commit` does: the branch moves to it, and HEAD's reflog gains it,
// made now. It returns the summary line git commit prints for a commit
// that changes no file.
func (w *worktree) commit(subject string) string {
	r := w.repo
	r.t.Helper()
	sum := sha1.Sum(fmt.Append(nil, len(r.subjects), subject))
	id := hex.EncodeToString(sum[:])
	r.subjects[id] = subject
	w.head = id
	w.logHead("commit: " + subject)
	write(r.t, filepath.Join(r.common, "refs/heads", w.branch), id+"\n")
	return fmt.Sprintf("[%s %s] %s\n", w.branch, id[:7], subject)
}

// commitNaming is commit for a message that closes with a Plan-Step
// trailer for each of values.
func (w *worktree) commitNaming(subject string, values ...string) string {
	w.repo.t.Helper()
	summary := w.commit(subject)
	if w.repo.stepTrailers == nil {
		w.repo.stepTrailers = map[string]string{}
	}
	w.repo.stepTrailers[w.head] = lines(values...)
	return summary
}

// switchTo checks out branch in w, as `git switch BRANCH` does, or `git
// switch -c BRANCH` where create, making it at what w has checked out.
func (w *worktree) switchTo(branch string, create bool) {
	w.repo.t.Helper()
	if create {
		w.repo.branch(branch, w.head)
	}
	w.logHead("checkout: moving from " + w.branch + " to " + branch)
	w.previous = w.branch
	w.rename(branch)
}

// branch makes branch at the commit id, as `git branch BRANCH ID` does.
func (r *repo) branch(branch, id string) {
	r.t.Helper()
	write(r.t, filepath.Join(r.common, "refs/heads", branch), id+"\n")
}

// logHead adds the entry action to HEAD's reflog for what w has checked
// out, made now.
func (w *worktree) logHead(action string) {
	entry := strings.Join([]string{w.head, fmt.Sprint(time.Now().Unix()), action, w.repo.subjects[w.head]}, "\x1f")
	w.reflog = slices.Insert(w.reflog, 0, entry)
}

// rebase leaves w stopped on a conflict partway through a rebase of what
// it has checked out, by backend "merge" or "apply": HEAD detached, and
// head-name in the backend's state directory naming the branch, or
// "detached HEAD" when none was checked out.
func (w *worktree) rebase(backend string) {
	w.repo.t.Helper()
	headName := "detached HEAD"
	if w.branch != "" {
		headName = "refs/heads/" + w.branch
	}
	state := filepath.Join(w.gitDir, "rebase-"+backend)
	mkdir(w.repo.t, state)
	write(w.repo.t, filepath.Join(state, "head-name"), headName+"\n")
	w.detach()
}

// rename moves w to branch, as `git branch -m BRANCH` there does.
func (w *worktree) rename(branch string) {
	w.repo.t.Helper()
	write(w.repo.t, filepath.Join(w.gitDir, "HEAD"), "ref: refs/heads/"+branch+"\n")
	w.branch = branch
}

// withRepos is ctx with every git command answered as git answers it in
// repos, and outside them as git does where no repository is; replies, of
// the test's own, are tried first against each command's args after its
// -c and -C options.
func withRepos(t *testing.T, ctx context.Context, repos []*repo, replies ...gittest.Reply) context.Context {
	return git.Fake(ctx, reposAnswer(t, repos, replies...))
}

// reposAnswer is the answer withRepos gives git.
func reposAnswer(t *testing.T, repos []*repo, replies ...gittest.Reply) git.Answer {
	return func(dir string, env []string, stdin []byte, args []string) ([]byte, string, int) {
		where := dir
		for len(args) >= 2 && (args[0] == "-c" || args[0] == "-C") {
			// Each -C is a chdir from the last, through any symlink.
			if args[0] == "-C" {
				if filepath.IsAbs(args[1]) || where == "" {
					where = args[1]
				} else {
					if real, err := filepath.EvalSymlinks(where); err == nil {
						where = real
					}
					where = filepath.Join(where, args[1])
				}
			}
			args = args[2:]
		}
		for _, r := range replies {
			if len(args) >= len(r.Args) && slices.Equal(args[:len(r.Args)], r.Args) {
				return []byte(r.Stdout), r.Stderr, r.Code
			}
		}
		if where == "" {
			t.Errorf("git %q has no directory and no reply", args)
			return nil, "fatal: unscripted", 128
		}
		if _, err := os.Stat(where); err != nil {
			return nil, fmt.Sprintf("fatal: cannot change to '%s': No such file or directory\n", where), 128
		}
		if real, err := filepath.EvalSymlinks(where); err == nil {
			where = real
		}
		w, inGitDir := worktreeAt(repos, where)
		if w == nil {
			return gittest.Script(t, outsideReplies(args)...)(dir, env, stdin, args)
		}
		return gittest.Script(t, gittest.Over(w.replies, w.usualReplies(inGitDir, args))...)(dir, env, stdin, args)
	}
}

// worktreeAt is the worktree of repos that git finds in dir, and whether
// dir is in its git directory rather than its work tree: the one whose
// directory holding dir is deepest.
func worktreeAt(repos []*repo, dir string) (found *worktree, inGitDir bool) {
	deepest := ""
	for _, r := range repos {
		for _, w := range r.worktrees {
			for _, root := range []string{w.top, w.gitDir} {
				if (dir == root || strings.HasPrefix(dir, root+"/")) && len(root) > len(deepest) {
					deepest, found, inGitDir = root, w, root == w.gitDir
				}
			}
		}
	}
	return found, inGitDir
}

// usualReplies are what git says to the guard's commands in w: in its git
// directory, if inGitDir, else in its work tree. args is the command, for
// the replies that echo a word of it.
func (w *worktree) usualReplies(inGitDir bool, args []string) []gittest.Reply {
	reply := func(stdout string, args ...string) gittest.Reply {
		return gittest.Reply{Args: args, Stdout: stdout}
	}
	var listing strings.Builder
	for _, o := range w.repo.worktrees {
		fmt.Fprintf(&listing, "worktree %s\x00HEAD %s\x00", o.top, o.head)
		if o.branch == "" {
			listing.WriteString("detached\x00\x00")
		} else {
			fmt.Fprintf(&listing, "branch refs/heads/%s\x00\x00", o.branch)
		}
	}
	replies := []gittest.Reply{
		reply(w.gitDir+"\n"+w.repo.common+"\n", "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"),
		reply(w.repo.common+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
		reply(w.gitDir+"\n", "rev-parse", "--absolute-git-dir"),
		reply(w.head[:7]+"\n", "rev-parse", "--short", "HEAD"),
		reply(w.branch+"\n", "branch", "--show-current"),
		reply(listing.String(), "worktree", "list", "--porcelain", "-z"),
		reply(w.repo.remoteHeads, "for-each-ref", "--format=%(symref)", "refs/remotes/*/HEAD"),
		reply("", "diff"),
		{Args: []string{"config", "--bool"}, Code: 1},
		{Args: []string{"config", "--get-all"}, Code: 1},
		{Args: []string{"config", "--get-regexp"}, Code: 1},
		{Args: []string{"config", "-f"}, Code: 1},
	}
	// Before `remote`, which shadows `remote get-url`.
	replies = append(replies, w.historyReplies(args)...)
	replies = append(replies, w.repo.remoteReplies(args)...)
	if inGitDir {
		workTree := "fatal: this operation must be run in a work tree\n"
		return append(replies,
			gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stderr: workTree, Code: 128},
			gittest.Reply{Args: []string{"status"}, Stderr: workTree, Code: 128})
	}
	return append(replies, reply(w.top+"\n", "rev-parse", "--show-toplevel"), reply("", "status", "--porcelain"))
}

// remoteReplies are what git says of r's remotes: `git remote` lists their
// names, sorted, and `git ls-remote --get-url [NAME]` prints the URL of
// NAME, or of origin without one.
func (r *repo) remoteReplies(args []string) []gittest.Reply {
	names := slices.Sorted(maps.Keys(r.remotes))
	replies := []gittest.Reply{{Args: []string{"remote"}, Stdout: lines(names...)}}
	for _, n := range names {
		replies = append(replies, gittest.Reply{Args: []string{"ls-remote", "--get-url", n}, Stdout: r.remotes[n] + "\n"})
	}
	if url, ok := r.remotes["origin"]; ok && len(args) == 2 {
		replies = append(replies, gittest.Reply{Args: []string{"ls-remote", "--get-url"}, Stdout: url + "\n"})
	}
	return append(replies, getURLReply(args))
}

// historyReplies are what git says in w of its commits, branches and
// HEAD's reflog, to the commands args that ask of one.
func (w *worktree) historyReplies(args []string) []gittest.Reply {
	r := w.repo
	answer := func(stdout, stderr string, code int) []gittest.Reply {
		return []gittest.Reply{{Args: args, Stdout: stdout, Stderr: stderr, Code: code}}
	}
	// commit is the object ID an abbreviation names, or "".
	commit := func(name string) string {
		name = strings.TrimSuffix(name, "^{commit}")
		for id := range r.subjects {
			if len(name) >= 7 && strings.HasPrefix(id, name) {
				return id
			}
		}
		return ""
	}
	switch {
	case len(args) == 3 && args[0] == "cat-file" && args[1] == "-e":
		if commit(args[2]) == "" {
			return answer("", "fatal: Not a valid object name "+args[2]+"\n", 128)
		}
		return answer("", "", 0)
	case len(args) == 4 && slices.Equal(args[:3], []string{"rev-parse", "--verify", "--end-of-options"}):
		if id := commit(args[3]); id != "" {
			return answer(id+"\n", "", 0)
		}
		return answer("", "fatal: Needed a single revision\n", 128)
	case len(args) == 4 && slices.Equal(args[:3], []string{"show", "-s", "--format=%s"}):
		return answer(r.subjects[commit(args[3])]+"\n", "", 0)
	// As git 2.56 prints them: each trailer's value on a line, then the
	// line that ends the format, alone for a commit with no such trailer.
	case len(args) == 4 && slices.Equal(args[:3], []string{"show", "-s", "--format=%(trailers:key=Plan-Step,valueonly,unfold)"}):
		return answer(r.stepTrailers[commit(args[3])]+"\n", "", 0)
	case len(args) == 4 && slices.Equal(args[:3], []string{"rev-parse", "--verify", "-q"}):
		if data, err := os.ReadFile(filepath.Join(r.common, args[3])); err == nil {
			return answer(string(data), "", 0)
		}
		return answer("", "", 1)
	case slices.Equal(args, []string{"rev-parse", "--abbrev-ref", "@{-1}"}):
		if w.previous == "" {
			return answer("@{-1}\n", "fatal: ambiguous argument '@{-1}': unknown revision or path not in the working tree.\n"+
				"Use '--' to separate paths from revisions, like this:\n'git <command> [<revision>...] -- [<file>...]'\n", 128)
		}
		return answer(w.previous+"\n", "", 0)
	case len(args) == 6 && args[0] == "log" && args[1] == "-g" && args[2] == "-n" &&
		slices.Equal(args[4:], []string{"--format=%H%x1f%ct%x1f%gs%x1f%s", "HEAD"}):
		n, err := strconv.Atoi(args[3])
		if err != nil {
			return nil
		}
		return answer(lines(w.reflog[:min(n, len(w.reflog))]...), "", 0)
	case slices.Equal(args, []string{"remote", "get-url", "origin"}):
		if url, ok := r.remotes["origin"]; ok {
			return answer(url+"\n", "", 0)
		}
		return answer("", "error: No such remote 'origin'\n", 2)
	}
	return nil
}

// lines is words, each ended by a newline, as git lists names.
func lines(words ...string) string {
	var b strings.Builder
	for _, w := range words {
		b.WriteString(w + "\n")
	}
	return b.String()
}

// getURLReply is git's answer to `git ls-remote --get-url [NAME]` where no
// remote is configured: NAME itself, or a refusal without one.
func getURLReply(args []string) gittest.Reply {
	if len(args) == 3 && args[0] == "ls-remote" && args[1] == "--get-url" {
		return gittest.Reply{Args: args, Stdout: args[2] + "\n"}
	}
	return gittest.Reply{Args: []string{"ls-remote", "--get-url"}, Stderr: "fatal: No remote configured to list refs from.\n", Code: 128}
}

// outsideReplies are what git says to the guard's commands in a directory
// no repository holds, with git's global and system configuration empty.
func outsideReplies(args []string) []gittest.Reply {
	return []gittest.Reply{
		{Args: []string{"config", "--file"}, Stderr: "fatal: unable to read config file: No such file or directory\n", Code: 128},
		{Args: []string{"config"}, Code: 1},
		getURLReply(args),
		{Args: []string{"diff"}, Stderr: "error: unknown option `cached'\n", Code: 129},
		{Args: []string{}, Stderr: notARepo, Code: 128},
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// madeReal makes the directory dir and returns its path with no symlinks,
// as git prints it.
func madeReal(t *testing.T, dir string) string {
	t.Helper()
	mkdir(t, dir)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
