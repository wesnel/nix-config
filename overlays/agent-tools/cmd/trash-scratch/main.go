// Command trash-scratch moves a Claude Code session's scratch paths to the
// Trash, from a sandboxed session, which cannot run trash itself:
//
//	trash-scratch PATH...
//
// Claude Code's sandbox excludes it, so it runs outside the sandbox when it
// is a command line of its own; what it refuses is all that keeps such a
// command from the operator's files. A path is scratch when it is untracked
// in the working directory's worktree, or in a linked worktree this
// session's plans name and give no other agent, or inside this session's
// scratch directory. It checks every path before the first move, and then
// runs the trash command with them all, resolved. A refusal prints
// "trash-scratch: refused: WHY" on stderr and exits 2; otherwise the exit
// status is the trash command's.
//
// Its trash command, git, GNU realpath and the paths the sandbox protects
// are compiled in (built.go, which overlays/agent-tools/default.nix
// writes), never read from flags or the environment, which a caller could
// change. A build without its programs refuses every call.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/plans"
)

// The compiled-in settings, which built.go sets.
var (
	trashCommand    string
	gitProgram      string
	realpathProgram string
	protectedPaths  []string
)

func main() {
	s := settings{
		Trash:       trashCommand,
		Git:         gitProgram,
		Realpath:    realpathProgram,
		Protected:   protectedPaths,
		RunGit:      execGit,
		ScratchBase: fmt.Sprintf("/tmp/claude-%d", os.Getuid()),
		TempName:    fmt.Sprintf("claude-%d", os.Getuid()),
		// On macOS's file system, as it is by default, two spellings that
		// differ in case name one file.
		CaseInsensitive: runtime.GOOS == "darwin",
	}
	if runtime.GOOS == "darwin" {
		s.ScratchBase = "/private" + s.ScratchBase
	}
	ctx := env.With(context.Background(), env.Process())
	os.Exit(Main(ctx, s, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// settings are what main compiles in, and a test sets.
type settings struct {
	// Trash is the program that moves the paths to the Trash, Git the git
	// that inspects their worktrees, and Realpath the GNU realpath that
	// resolves the protected paths.
	Trash, Git, Realpath string
	// RunGit runs the program Git with args, in e's directory and with its
	// environment, and returns its standard output: execGit in main, where
	// it runs that program, and a test's answer in a test, which runs no
	// git.
	RunGit func(program string, e env.Env, args ...string) ([]byte, error)
	// Protected are the paths the sandbox keeps from a sandboxed command's
	// writes, absolute or relative to the working directory: no path in
	// one, nor one holding it, is scratch.
	Protected []string
	// ScratchBase is the temp root Claude Code uses without a TMPDIR. A
	// temp root holds each session's scratchpad, s/NUMBER/scratchpad, and
	// a directory per project for each session, named by its ID, which an
	// older Claude Code's scratch was.
	ScratchBase string
	// TempName is the temp root's name in the TMPDIR Claude Code started
	// with, claude-UID: an unsandboxed command has that TMPDIR, a sandboxed
	// one the temp root itself.
	TempName string
	// CaseInsensitive compares paths folded to lower case.
	CaseInsensitive bool
}

// refused is a path, or a call, that trash-scratch will not move.
type refused string

func (r refused) Error() string { return string(r) }

func refusef(format string, args ...any) error { return refused(fmt.Sprintf(format, args...)) }

// sessionID is a CLAUDE_CODE_SESSION_ID that names a scratch directory.
var sessionID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Main checks every one of args, the paths to move, and then runs s.Trash
// with them, returning the exit status: 2 for a refusal, or else the trash
// command's.
func Main(ctx context.Context, s settings, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if s.Trash == "" || s.Git == "" || s.Realpath == "" {
		fmt.Fprintln(stderr, "trash-scratch: refused: built without its trash command, git or realpath")
		return 2
	}
	r, err := newRun(ctx, s)
	var paths []string
	if err == nil {
		paths, err = r.check(args)
	}
	if err != nil {
		fmt.Fprintf(stderr, "trash-scratch: refused: %v\n", err)
		return 2
	}
	// macOS's trash reads -- as a file name, and every path is absolute,
	// so none starts with -.
	//nolint:gosec // the compiled-in trash command, with the paths checked above.
	cmd := exec.CommandContext(ctx, s.Trash, paths...)
	cmd.Dir, cmd.Env = r.env.Dir(), r.env.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exit.ExitCode()
	default:
		fmt.Fprintf(stderr, "trash-scratch: %s: %v\n", s.Trash, err)
		return 1
	}
}

// run is one call's view of where scratch may be.
type run struct {
	settings
	// env is the caller's environment for git and the trash command: no
	// caller's GIT_ variable, such as an alternate index, repository or
	// configuration, and neither the user's nor the system's configuration.
	env env.Env
	// repo is the working directory's worktree, or "".
	repo string
	// sessions are this session's scratch directories, each with its root
	// resolved and the rest as named, which may hold a link: sessionDir
	// says why.
	sessions []string
	// taskOutputs are where Claude Code writes the session's task output,
	// which is not scratch: tasks in each PROJECT/ID directory of sessions.
	taskOutputs []string
	// planTrees are the linked worktrees this session's plans name and give
	// no other agent.
	planTrees []string
	// plansFailure says why the plans named none, where they could not be
	// read.
	plansFailure string
	// protected are where the protected paths lie, resolved.
	protected []string
}

func newRun(ctx context.Context, s settings) (*run, error) {
	caller := env.From(ctx)
	var gitVars []string
	for _, kv := range caller.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			gitVars = append(gitVars, name)
		}
	}
	r := &run{settings: s, env: caller.Without(gitVars...).Set(gitenv.NoConfig...)}
	dir, err := filepath.EvalSymlinks(r.env.Dir())
	if err != nil {
		return nil, refusef("cannot resolve the working directory: %v", err)
	}
	r.env = r.env.In(dir)
	if top, err := r.git(dir, "rev-parse", "--show-toplevel"); err == nil {
		if r.repo, err = filepath.EvalSymlinks(top); err != nil {
			return nil, refusef("cannot resolve the working directory's worktree %s: %v", top, err)
		}
	}
	r.readSession(caller)
	return r, nil
}

// readSession finds this session's own scratch directories, named from its
// ID under each temp root, the scratch base and the one in the caller's
// TMPDIR; another session's beside them, and the temp root itself, which
// every session shares, are not this one's to remove. And the linked
// worktrees its plans name, such as its task worktrees while the working
// directory is the main checkout: those this host's plans and parts naming
// the session name, but those OWNERS gives another agent. SessionWorktrees
// reads the plan files without pulling the notes repository, so a delete
// waits on no network. Where it fails, no plan's worktree holds scratch.
func (r *run) readSession(caller env.Env) {
	id := caller.Get("CLAUDE_CODE_SESSION_ID")
	if !sessionID.MatchString(id) {
		return
	}
	roots := []string{r.ScratchBase}
	if tmp := caller.Get("TMPDIR"); filepath.IsAbs(tmp) {
		roots = append(roots, filepath.Join(tmp, r.TempName))
	}
	for _, root := range roots {
		if dir, ok := sessionDir(root, filepath.Join("s", scratchpadNumber(id), "scratchpad")); ok {
			r.sessions = append(r.sessions, dir)
		}
	}
	candidates, _ := filepath.Glob(filepath.Join(r.ScratchBase, "*", id))
	for _, candidate := range candidates {
		// A project named with a leading dot holds no session's scratch:
		// Claude Code names each from its absolute path, / spelt -.
		project := filepath.Base(filepath.Dir(candidate))
		if strings.HasPrefix(project, ".") {
			continue
		}
		if dir, ok := sessionDir(r.ScratchBase, filepath.Join(project, id)); ok {
			r.sessions = append(r.sessions, dir)
			r.taskOutputs = append(r.taskOutputs, filepath.Join(dir, "tasks"))
		}
	}
	session := "claude:" + id
	c, err := plans.Load(caller)
	var trees []string
	if err == nil {
		trees, err = c.SessionWorktrees(session)
	}
	if err != nil {
		r.plansFailure = fmt.Sprintf("; agent-plan could not list this session's plan worktrees (%v), which `agent-plan worktrees --session %s` explains", err, session)
		return
	}
	for _, tree := range trees {
		tree, err := filepath.EvalSymlinks(tree)
		if err == nil && r.linkedWorktree(tree) {
			r.planTrees = append(r.planTrees, tree)
		}
	}
}

// sessionDir is the directory rel names in root, with root resolved, where
// it is one. rel stays as named: checkOne compares paths with every link
// resolved, and none lies under a link, so a scratch directory reached
// through one, which a sandboxed command could make in a temp root it
// writes, holds nothing checkOne accepts.
func sessionDir(root, rel string) (string, bool) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	dir := filepath.Join(resolvedRoot, rel)
	info, err := os.Stat(dir)
	return dir, err == nil && info.IsDir()
}

// scratchpadNumber is the name of the directory holding a session's
// scratchpad: the first 8 bytes of the SHA-256 of its ID, big-endian,
// modulo 10^12, in 12 digits. Claude Code does not document it; this is how
// 2.1.358 named each of 17 sessions' scratchpads on Linux. Named otherwise,
// a scratchpad is refused, never another one accepted.
func scratchpadNumber(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%012d", binary.BigEndian.Uint64(sum[:8])%1_000_000_000_000)
}

// git runs git in dir, without a filesystem monitor or untracked cache, and
// returns its output less the final newline.
func (r *run) git(dir string, args ...string) (string, error) {
	out, err := r.RunGit(r.Git, r.env, append([]string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args...)...)
	return strings.TrimSuffix(string(out), "\n"), err
}

// execGit runs program, the compiled-in git, with args, in e's directory
// and with its environment, and returns its standard output.
func execGit(program string, e env.Env, args ...string) ([]byte, error) {
	//nolint:gosec // the compiled-in git, reading the directory given.
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env = e.Dir(), e.Environ()
	return cmd.Output()
}

// linkedWorktree reports whether dir is in a linked worktree, not a main
// checkout, where the operator's own work is.
func (r *run) linkedWorktree(dir string) bool {
	out, err := r.git(dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return false
	}
	gitDir, common, _ := strings.Cut(out, "\n")
	return gitDir != common
}

// fold is path as it is compared: folded to lower case on a
// case-insensitive file system, where two spellings name one file, and
// resolving a path keeps the spelling it was given.
func (r *run) fold(path string) string {
	if r.CaseInsensitive {
		return strings.ToLower(path)
	}
	return path
}

// within reports whether path is dir or under it.
func (r *run) within(path, dir string) bool {
	path, dir = r.fold(path), r.fold(dir)
	return path == dir || strings.HasPrefix(path, dir+"/")
}

// resolve is arg, relative to the working directory, with every symbolic
// link resolved, where it exists.
func (r *run) resolve(arg string) (string, error) {
	path := arg
	if !filepath.IsAbs(path) {
		// Joined without cleaning, so that a .. follows the link before it.
		path = r.env.Dir() + "/" + path
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(arg, "/") {
		//nolint:gosec // the caller's path, inspected only.
		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			return "", fmt.Errorf("%s is not a directory", arg)
		}
	}
	return resolved, nil
}

// protects reports whether path, resolved, is what the sandbox keeps from a
// sandboxed command's writes, is in it or holds it.
func (r *run) protects(path string) bool {
	for _, location := range r.protected {
		if r.within(path, location) || r.within(location, path) {
			return true
		}
	}
	return false
}

// resolveProtected sets r.protected to where each protected path lies, as
// the compiled-in GNU realpath -m resolves it from the working directory,
// as trash-scratch.sh did: what it names, and, where its last component
// may be a link, that link itself, in its directory resolved. A protected
// link to a missing path protects both.
func (r *run) resolveProtected() error {
	if len(r.Protected) == 0 {
		return nil
	}
	// Each argument's output, followed by the suffix that completes its
	// location: "" for the path, /BASE for its directory.
	var args, suffixes []string
	for _, protected := range r.Protected {
		args, suffixes = append(args, protected), append(suffixes, "")
		i := strings.LastIndex(protected, "/")
		base := protected[i+1:]
		if base == "" || base == "." || base == ".." {
			continue
		}
		// Split as written: cleaning would drop a .. before the link that
		// it follows.
		dir := "."
		switch {
		case i == 0:
			dir = "/"
		case i > 0:
			dir = protected[:i]
		}
		args, suffixes = append(args, dir), append(suffixes, "/"+base)
	}
	//nolint:gosec // the compiled-in realpath, with the compiled-in protected paths.
	cmd := exec.Command(r.Realpath, append([]string{"-m", "-z", "--"}, args...)...)
	cmd.Dir, cmd.Env = r.env.Dir(), r.env.Environ()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	resolved := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if err != nil || len(resolved) != len(args) {
		return refusef("cannot resolve the protected paths with %s: %v %s", r.Realpath, err, strings.TrimSpace(stderr.String()))
	}
	for i, location := range resolved {
		if suffixes[i] != "" {
			location = strings.TrimSuffix(location, "/") + suffixes[i]
		}
		r.protected = append(r.protected, location)
	}
	return nil
}

// check returns each of args resolved, or refuses the first that is not
// scratch.
func (r *run) check(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, refused("name at least one scratch path")
	}
	if err := r.resolveProtected(); err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(args))
	for _, arg := range args {
		path, err := r.checkOne(arg)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func (r *run) checkOne(arg string) (string, error) {
	// Resolved, it would be the working directory.
	if arg == "" {
		return "", refused("cannot resolve an empty path")
	}
	path, err := r.resolve(arg)
	if err != nil {
		return "", refusef("cannot resolve %s", arg)
	}
	if r.protects(path) {
		return "", refusef("%s is a path the sandbox protects", arg)
	}
	// The worktree holding the path: the innermost of the working
	// directory's and those this session's plans name, since task
	// worktrees sit inside the main checkout.
	tree := ""
	for _, candidate := range append([]string{r.repo}, r.planTrees...) {
		if candidate != "" && r.within(path, candidate) && len(candidate) > len(tree) {
			tree = candidate
		}
	}
	if tree != "" {
		return path, r.checkInWorktree(arg, path, tree)
	}
	for _, tasks := range r.taskOutputs {
		if r.within(path, tasks) {
			return "", refused("the session's task output is not scratch")
		}
	}
	for _, session := range r.sessions {
		if !r.within(path, session) {
			continue
		}
		if r.fold(path) == r.fold(session) {
			return "", refused("the session's scratch directory itself is not scratch")
		}
		return path, nil
	}
	return "", refusef("%s is outside the working directory worktree, the linked worktrees this session's plans name and give no other agent, and this session's scratch directory%s", arg, r.plansFailure)
}

// checkInWorktree refuses path, arg resolved, in tree unless it is
// untracked and in no worktree nested in tree.
func (r *run) checkInWorktree(arg, path, tree string) error {
	if r.fold(path) == r.fold(tree) {
		return refused("the worktree root is not scratch")
	}
	relative := path[len(tree)+1:]
	if strings.Contains("/"+r.fold(relative)+"/", "/.git/") {
		return refused("Git metadata is not scratch")
	}
	if r.within(relative, ".claude") {
		return refusef("%s is Claude Code's project configuration, which the sandbox protects", arg)
	}
	magic := "literal"
	if r.CaseInsensitive {
		magic = "literal,icase"
	}
	tracked, err := r.git(tree, "ls-files", "--", ":("+magic+")"+relative)
	if err != nil {
		return refused("cannot inspect tracked paths")
	}
	if tracked != "" {
		return refusef("%s contains a tracked path", arg)
	}
	// The worktree's index lists none of the files a worktree nested in it
	// tracks, so no path in or holding a nested worktree is scratch, its
	// untracked files included.
	inner, err := r.git(filepath.Dir(path), "rev-parse", "--show-toplevel")
	if err != nil {
		return refused("cannot inspect the worktree holding the path")
	}
	if resolved, err := filepath.EvalSymlinks(inner); err != nil || r.fold(resolved) != r.fold(tree) {
		return refusef("%s is in a worktree nested in %s", arg, tree)
	}
	//nolint:gosec // the caller's path, inspected only.
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		nested, err := holdsGit(path)
		if err != nil {
			return refusef("cannot inspect %s for nested worktrees", arg)
		}
		if nested {
			return refusef("%s holds a nested worktree", arg)
		}
	}
	return nil
}

// errFound stops holdsGit's walk at the first .git.
var errFound = errors.New("found")

// holdsGit reports whether anything under dir, not following symbolic
// links, is named .git in any case: a nested worktree's metadata, or a
// linked one's file.
func holdsGit(dir string) (bool, error) {
	//nolint:gosec // the caller's directory, read only.
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != dir && strings.EqualFold(d.Name(), ".git") {
			return errFound
		}
		return nil
	})
	if errors.Is(err, errFound) {
		return true, nil
	}
	return false, err
}
