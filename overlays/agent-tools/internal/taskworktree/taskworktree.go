// Package taskworktree creates a task worktree, a linked worktree of the
// repository at ROOT/<repo>/<branch>, <repo> being the main checkout's
// directory name, for an agent whose sandbox cannot write the repository's
// .git/worktrees. The branch and base come from the agent, so each is
// checked as git reads it before git acts on it, and git runs as
// internal/git runs it: no hooks, no fsmonitor, and no repository config
// that names a program. The checkout leaves LFS files as pointers.
package taskworktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Result is the worktree Create made.
type Result struct {
	Branch string `json:"branch"`
	// Base is the full name of the ref the branch was made from.
	Base string `json:"base"`
	// Commit is the commit Base named, which the worktree has checked out.
	Commit   string `json:"commit"`
	Worktree string `json:"worktree"`
	// Recovered is true where the branch was already there, at Commit,
	// with no worktree, as a `git worktree add -b` the sandbox stopped
	// halfway leaves it.
	Recovered bool `json:"recovered"`

	// main is the repository's main checkout, as git lists it.
	main string
}

// NextSteps are what a Claude Code coordinator does with the worktree, for
// stderr: stdout holds the JSON scripts parse. Claude Code's sandbox lets a
// session write a linked worktree's git data only once it has entered the
// worktree, and a sub-agent cannot enter it itself.
func (r Result) NextSteps() string {
	return fmt.Sprintf("Next, in Claude Code:\n"+
		"1. `cd` to the repository's main checkout, %s, as a command of its own; there run EnterWorktree with `path` %s, then ExitWorktree "+
		"with `action` `keep`, before spawning a sub-agent there: that lets this session's sandbox write the "+
		"worktree's git data.\n"+
		"2. Record the worktree in the plan with `agent-plan set PLAN WORKTREES CURRENT... %s` (add `--part ID` "+
		"for a part's file), CURRENT being the worktrees its WORKTREES names now: set replaces the whole list.\n",
		r.main, r.Worktree, shellQuote(r.Worktree))
}

// shellQuote is s as one word to the shell, which git's branch names, and
// so worktree paths, can need: git takes `$` in one.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Sessions are the Claude Code sessions running on this host, which Create
// names when the branch it is asked for is checked out where one works.
type Sessions struct {
	// Dir holds the record Claude Code keeps of each session it runs, as
	// <PID>.json; "" names none.
	Dir string
	// Alive reports whether process pid runs. A record outlives a session
	// that crashed, so one whose process does not run is left out.
	Alive func(pid int) bool
}

// ClaudeSessions are the sessions Claude Code records under $HOME in e,
// checked for life with signal 0.
func ClaudeSessions(e env.Env) Sessions {
	s := Sessions{Alive: running}
	if home := e.Get("HOME"); home != "" {
		s.Dir = filepath.Join(home, ".claude", "sessions")
	}
	return s
}

// running reports whether process pid exists. EPERM says it does, though
// it is not this user's to signal.
func running(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// session is one live Claude Code session.
type session struct {
	pid  int
	id   string
	name string
}

// in is each live session whose working directory is worktree or inside
// it, by process ID. Claude Code's record format is its own and
// undocumented, so a record that does not parse is skipped, as is a
// missing Dir.
func (s Sessions) in(worktree string) []session {
	if s.Dir == "" || s.Alive == nil {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	worktree = resolved(worktree)
	var found []session
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var r struct {
			PID       int    `json:"pid"`
			SessionID string `json:"sessionId"`
			Cwd       string `json:"cwd"`
			Name      string `json:"name"`
		}
		if json.Unmarshal(data, &r) != nil || r.PID <= 0 || !filepath.IsAbs(r.Cwd) {
			continue
		}
		if within(resolved(r.Cwd), worktree) && s.Alive(r.PID) {
			found = append(found, session{pid: r.PID, id: r.SessionID, name: r.Name})
		}
	}
	slices.SortFunc(found, func(a, b session) int { return a.pid - b.pid })
	return found
}

// checkedOut is the refusal of branch b, checked out in the worktree at
// path, which names each live session in sessions working there.
func checkedOut(b branch, path string, sessions []session) error {
	if len(sessions) == 0 {
		return refusal.New("branch %s is already checked out in %s. Work there, entering it "+
			"with EnterWorktree's `path`, or name another branch", b, path)
	}
	var named []string
	for _, s := range sessions {
		if s.name != "" {
			named = append(named, fmt.Sprintf("Claude Code session `%s` (process %d)", s.name, s.pid))
		} else {
			named = append(named, fmt.Sprintf("an unnamed Claude Code session (process %d, session ID %s), "+
				"which `ListAgents` lists by its name", s.pid, s.id))
		}
	}
	return refusal.New("branch %s is already checked out in %s, where %s works. Where that is a top-level session that "+
		"made your plan's pull requests' commits (`agent-plan commits`) or that you started with `agent-spawn`, hand the work to it "+
		"with `SendMessage`, its `to` the name `ListAgents` gives it, rather than open a second session in the "+
		"same worktree; otherwise name another branch", b, path, strings.Join(named, " and "))
}

// repo is a directory in the repository git acts on, and where git runs.
// Every command names dir with -C, so the environment's GIT_DIR and the
// like do not apply.
type repo struct {
	g   git.Where
	dir string
}

func (r repo) run(args ...string) (string, error) {
	return r.g.Run(append([]string{"-C", r.dir}, args...)...)
}

// checkout runs a `git worktree add`. git-lfs, which the operator's global
// config may run as a filter, leaves LFS pointers as they are rather than
// download objects outside the sandbox, from a remote or an lfs.url the
// checked-out tree's .lfsconfig names.
func (r repo) checkout(args ...string) (string, error) {
	return r.g.RunLong([]string{"GIT_LFS_SKIP_SMUDGE=1"}, append([]string{"-C", r.dir, "worktree", "add"}, args...)...)
}

// branch is a name git takes for a branch as given: no option, no `@{-N}`
// shorthand, and no `..` or leading `/` that would lead its worktree's
// path out of the repository's directory under the root.
type branch string

// base is a ref and the commit it names.
type base struct {
	ref, commit string
}

// worktree is one entry of `git worktree list`.
type worktree struct {
	path, branch string
	bare         bool
}

// Root is where task worktrees go: "worktrees" in agent-tools' config at
// config (repos.Path), which the home-manager module writes from
// wgn.home.llm.sandbox.worktrees.
func Root(config string) (string, error) {
	var file struct {
		Worktrees string `json:"worktrees"`
	}
	data, err := os.ReadFile(config)
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil || !filepath.IsAbs(file.Worktrees) {
		return "", fmt.Errorf("agent-tools' config %s names no absolute worktrees directory (%v); hand the "+
			"operator this message, since a home-manager switch writes it", config, err)
	}
	return filepath.Clean(file.Worktrees), nil
}

// Create makes branch from base and its worktree under root, in the
// repository containing dir, or recovers branch where it already points
// at base with no worktree, with git run where ctx says (git.In). root is
// absolute. Refusing a branch checked out in another worktree, it names
// the sessions working there.
func Create(ctx context.Context, dir, root string, sessions Sessions, branchName, baseName string) (Result, error) {
	r := repo{g: git.In(ctx), dir: dir}
	if err := r.g.CheckConfig(dir); err != nil {
		return Result{}, err
	}
	b, err := r.parseBranch(branchName)
	if err != nil {
		return Result{}, err
	}
	from, err := r.resolveBase(baseName)
	if err != nil {
		return Result{}, err
	}
	trees, err := r.worktrees()
	if err != nil {
		return Result{}, err
	}
	main := trees[0]
	if main.bare {
		return Result{}, refusal.New("the repository at %s is bare, so it has no main checkout to name its "+
			"task worktrees by; run `git task-worktree` from a repository with a working tree", main.path)
	}
	// A branch checked out elsewhere is refused before its path is looked
	// at: its worktree is most often the path this command would make.
	at, err := r.run("rev-parse", "--verify", "--quiet", "refs/heads/"+string(b))
	exists := err == nil
	if exists {
		for _, w := range trees {
			if w.branch == "refs/heads/"+string(b) {
				return Result{}, checkedOut(b, w.path, sessions.in(w.path))
			}
		}
	}
	target := filepath.Join(root, filepath.Base(main.path), filepath.FromSlash(string(b)))
	if within(resolved(target), resolved(main.path)) {
		return Result{}, refusal.New("the worktree %s would be in the repository's main checkout, %s, which "+
			"stays as the operator left it; hand the operator this message, since the main checkout is "+
			"where task worktrees go", target, main.path)
	}
	if link := linkUnder(root, target); link != "" {
		return Result{}, refusal.New("%s is a symbolic link, so the worktree %s, which this command makes "+
			"outside the sandbox, could land outside %s; hand the operator this message, to remove the link",
			link, target, root)
	}
	if _, err := os.Lstat(target); err == nil {
		return Result{}, refusal.New("%s already exists. If it is the worktree of %s, enter it with "+
			"EnterWorktree's `path`; otherwise name another branch", target, b)
	}
	result := Result{Branch: string(b), Base: from.ref, Commit: from.commit, Worktree: target, main: main.path}
	if exists {
		if at != from.commit {
			return Result{}, refusal.New("branch %s already exists, at %s, not at %s (%s). Name another "+
				"branch, or pass the branch as its own base, `git task-worktree %s %s`, to make a worktree "+
				"for it as it is", b, at, from.ref, from.commit, b, b)
		}
		if _, err := r.checkout(target, string(b)); err != nil {
			return Result{}, err
		}
		result.Recovered = true
		return result, nil
	}
	if _, err := r.checkout("--no-track", "-b", string(b), target, from.commit); err != nil {
		return Result{}, err
	}
	return result, nil
}

// parseBranch is name as a branch, where git takes it as one unchanged.
func (r repo) parseBranch(name string) (branch, error) {
	out, err := r.run("check-ref-format", "--branch", name)
	if err != nil || out != name || strings.HasPrefix(name, "-") {
		return "", refusal.New("%q is not a branch name git takes as given. Name the branch as "+
			"`git check-ref-format --branch NAME` prints it back unchanged, such as `topic/short-name`", name)
	}
	return branch(name), nil
}

// resolveBase is the ref name names, as git resolves it, and its commit.
// A commit ID or an expression such as `main~1` names no ref.
func (r repo) resolveBase(name string) (base, error) {
	ref, err := r.run("rev-parse", "--verify", "--quiet", "--symbolic-full-name", "--end-of-options", name)
	if err == nil && strings.HasPrefix(ref, "refs/") {
		if commit, err := r.run("rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}"); err == nil {
			return base{ref: ref, commit: commit}, nil
		}
	}
	return base{}, refusal.New("BASE %q is not a ref of this repository that names a commit. Name a branch, "+
		"remote-tracking branch or tag, such as `origin/main`", name)
}

// worktrees are the repository's worktrees, the main one first.
func (r repo) worktrees() ([]worktree, error) {
	out, err := r.run("worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var trees []worktree
	for _, field := range strings.Split(out, "\x00") {
		switch key, value, _ := strings.Cut(field, " "); key {
		case "worktree":
			trees = append(trees, worktree{path: value})
		case "branch":
			if len(trees) > 0 {
				trees[len(trees)-1].branch = value
			}
		case "bare":
			if len(trees) > 0 {
				trees[len(trees)-1].bare = true
			}
		}
	}
	if len(trees) == 0 {
		return nil, errors.New("git worktree list named no worktree")
	}
	return trees, nil
}

// resolved is path with the symbolic links in its longest existing prefix
// resolved, so it compares with a path git prints.
func resolved(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// linkUnder is the first existing symbolic link on the way from root down
// to path, root itself left out, or "". A sandboxed agent can write under
// root, so a link there would aim a write made outside the sandbox. A link
// made between this check and git's write still gets through.
func linkUnder(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	at := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if err != nil {
			return ""
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return at
		}
	}
	return ""
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}
