package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitstage"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/review"
)

// gitStageCodexEnv names the Codex executable, an absolute path, whose
// sandbox confines git_stage's Git child.
const gitStageCodexEnv = "PR_LOOP_CODEX"

// gitStageDenialsEnv names an immutable policy file supplied by the server
// configuration, never by tool arguments or inherited client variables.
const gitStageDenialsEnv = "PR_LOOP_CODEX_DENIALS"

func gitStageDenials(path string) ([]string, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("git_stage requires an absolute %s policy file", gitStageDenialsEnv)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading staging denial policy: %w", err)
	}
	var policy map[string]string
	if err := json.Unmarshal(data, &policy); err != nil || len(policy) == 0 {
		return nil, fmt.Errorf("git_stage requires a nonempty deny-only filesystem policy")
	}
	for path, access := range policy {
		if access != "deny" || !(filepath.IsAbs(path) || strings.HasPrefix(path, "~/")) {
			return nil, fmt.Errorf("git_stage requires absolute or home-relative paths with deny access only")
		}
	}
	return slices.Sorted(maps.Keys(policy)), nil
}

func init() {
	mcpTools = append(mcpTools, mcpTool{
		name: "git_stage",
		desc: "Stage literal paths in an authorized task worktree.",
		params: []mcpParam{
			{name: "paths", kind: texts, required: true, desc: "literal worktree-relative paths to stage"},
			{name: "authorization", kind: literal, desc: "one-use hook authorization"},
		},
		// callTool sets worktree, resolved, after the grant and the
		// ownership recheck.
		argv: func(a mcpArgs) []string { return append([]string{a.str("worktree")}, a.strs("paths")...) },
		run: func(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
			return gitStage(ctx, argv[0], argv[1:], stdout, stderr)
		},
	})
}

// gitStageProfile names the Codex permissions profile gitStageSandbox
// defines.
const gitStageProfile = "git-stage"

// gitStageSandbox is the arguments to codex, through --, that run a command
// in the sandbox of git_stage's child, with private as its workspace and
// working directory. The command may write only private. It may read what
// macOS needs (":minimal"), the Nix store, codex, self, the worktree, its
// Git directory, and the parts of the common directory Git reads to stage,
// never the shared objects; it may not reach the network. The temporary
// directories, e's TempDir among them, which :minimal would let it read and
// write, are denied; a grant inside one, private's included, holds as the
// more specific rule. denials preserves the server's immutable effective
// Codex deny policy, including credential files inside the otherwise
// readable worktree; a home-relative denial ("~/...") is named under e's
// HOME, which must then be absolute. codex and self must be real paths:
// Codex executes itself in its sandbox by the path it was started by.
func gitStageSandbox(layout gitstage.Layout, private, codex, self string, e env.Env, denials ...string) ([]string, error) {
	fs := review.NewFilesystemTable("write")
	reads := []string{"/nix/store", codex, self, layout.Worktree, layout.GitDir}
	for _, p := range []string{"HEAD", "config", "refs", "packed-refs", "info"} {
		reads = append(reads, filepath.Join(layout.CommonDir, p))
	}
	for _, p := range reads {
		if err := fs.Add(p, "read"); err != nil {
			return nil, err
		}
	}
	// The shared objects are denied, not only left out, so that no read
	// above, wherever the repository sits, can reach them.
	for _, p := range []string{"/tmp", "/private/tmp", "/private/var/folders", filepath.Clean(e.TempDir()),
		filepath.Join(layout.CommonDir, "objects")} {
		if err := fs.Add(p, "deny"); err != nil {
			return nil, err
		}
	}
	for _, path := range denials {
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			home := e.Get("HOME")
			if !filepath.IsAbs(home) {
				return nil, fmt.Errorf("git_stage's sandbox needs an absolute HOME to deny %s", path)
			}
			path = filepath.Join(home, rest)
		}
		if err := fs.Add(path, "deny"); err != nil {
			return nil, err
		}
	}
	return []string{"sandbox",
		"-c", `default_permissions="` + gitStageProfile + `"`,
		"-c", "permissions." + gitStageProfile + ".filesystem=" + fs.String(),
		"-P", gitStageProfile, "-C", private, "--"}, nil
}

// gitStageTimeout bounds the confined child.
const gitStageTimeout = 2 * time.Minute

// gitStage stages paths in a linked worktree: under the worktree's
// index.lock, a Git child confined by gitStageSandbox stages them in a
// private index and object directory, and gitstage installs the result,
// taking only those paths' entries and verified blobs from it. The child
// runs only after gitStageProbe, in the same sandbox, shows the sandbox
// holds. Its Codex, and the variables the sandbox and child get, come from
// ctx's Env, which holds the call's own.
func gitStage(ctx context.Context, worktree string, paths []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := guard.CheckGitStagePaths(ctx, worktree, paths); err != nil {
		return fail(err)
	}
	e := env.From(ctx)
	codex := e.Get(gitStageCodexEnv)
	if !filepath.IsAbs(codex) {
		return fail(fmt.Errorf("git_stage is off on this machine (wgn.home.codex.gitStage), so %s names no Codex to confine its Git child; stage with git add, which asks the operator", gitStageCodexEnv))
	}
	codex, err := filepath.EvalSymlinks(codex)
	if err != nil {
		return fail(err)
	}
	denials, err := gitStageDenials(e.Get(gitStageDenialsEnv))
	if err != nil {
		return fail(err)
	}
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return fail(err)
	}
	layout, err := gitstage.Resolve(worktree)
	if err != nil {
		return fail(err)
	}
	lock, err := layout.Lock()
	if err != nil {
		return fail(err)
	}
	defer lock.Release()
	scratch, err := os.MkdirTemp("", "git-stage-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(scratch)
	private, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		return fail(err)
	}
	if err := lock.Snapshot(private); err != nil {
		return fail(err)
	}
	sandbox, err := gitStageSandbox(layout, private, codex, self, e, denials...)
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(ctx, gitStageTimeout)
	defer cancel()
	vars := append(e.Environ(), "PATH="+review.RealDirs(e.Get("PATH")))
	// The child runs only where the sandbox holds: the probe, in the same
	// sandbox, must write its workspace and be refused the repository.
	probeArgs := slices.Concat(sandbox, []string{self, "git-stage-probe", private, layout.Worktree, layout.GitDir,
		layout.CommonDir, filepath.Join(layout.CommonDir, "objects"), filepath.Join(layout.CommonDir, "refs")})
	//nolint:gosec // the launcher is an absolute path from the server's own configuration, which sandboxed commands cannot set; its arguments are fixed.
	probe := exec.CommandContext(ctx, codex, probeArgs...)
	probe.Dir, probe.Env = private, vars
	var probeErr bytes.Buffer
	probe.Stderr = &probeErr
	if out, err := probe.Output(); err != nil || string(out) != "confined\n" {
		return fail(fmt.Errorf("Codex's sandbox does not hold for git_stage's Git child, so it does not run (%v): %s",
			err, strings.TrimSpace(probeErr.String())))
	}
	argv := slices.Concat(sandbox, []string{self, "git-stage-child", layout.Worktree,
		filepath.Join(private, "index"), filepath.Join(private, "objects")}, paths)
	//nolint:gosec // the launcher is an absolute path from the server's own configuration, which sandboxed commands cannot set; its arguments are fixed but the literal paths, which follow -- and the child checks.
	cmd := exec.CommandContext(ctx, codex, argv...)
	cmd.Dir, cmd.Env = private, vars
	var childErr bytes.Buffer
	cmd.Stderr = &childErr
	if err := cmd.Run(); err != nil {
		return fail(fmt.Errorf("the confined Git child failed (%v): %s", err, strings.TrimSpace(childErr.String())))
	}
	if err := lock.Install(private, paths); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "staged %s\n", strings.Join(paths, " "))
	return 0
}
