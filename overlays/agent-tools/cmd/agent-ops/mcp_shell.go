package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/taskworktree"
)

// stopWait is how long a cancelled call's program has to stop once told
// to, before it is killed.
const stopWait = 5 * time.Second

// trashScratchEnv names the trash-scratch executable, an absolute path, in
// the environment a harness registers the server with. Only a harness
// whose sessions trash-scratch can identify names one: it tells a
// session's scratch paths by its Claude Code session.
const trashScratchEnv = "AGENT_OPS_TRASH_SCRATCH"

// The tools for what a sandboxed session cannot do in its own shell and no
// other command of the server covers: making a task worktree, which writes
// the repository's .git/worktrees, and moving scratch paths to the Trash.
// The guard holds each call's worktree to the directory its session runs
// in.
func init() {
	mcpTools = append(mcpTools, mcpTool{
		name: "git_task_worktree",
		desc: "git task-worktree: create branch from base, without an upstream, and its worktree at MAIN/.claude/worktrees/BRANCH, " +
			"each / of BRANCH written +, MAIN being the main checkout of the worktree's repository. For an existing branch with no worktree, pass it as its own base. " +
			"Returns branch, base (the full ref), commit, worktree and recovered, then a Claude Code coordinator's next steps.",
		params: []mcpParam{
			{name: "branch", kind: text, required: true, desc: "the branch to create"},
			{name: "base", kind: text, required: true, desc: "the ref it starts from, such as origin/main or a parent branch; a commit ID is refused"},
		},
		argv: func(a mcpArgs) []string { return []string{a.str("branch"), a.str("base")} },
		run:  taskWorktreeTool,
	}, mcpTool{
		name: "trash_scratch",
		desc: "trash-scratch: move the session's scratch paths to the Trash. A path is scratch when it is untracked in the worktree, " +
			"or in a linked worktree the session's plans name and give no other agent, or inside the session's scratch directory; " +
			"every path is checked before the first is moved, and one that is not scratch refuses them all.",
		params:   []mcpParam{{name: "paths", kind: texts, required: true, desc: "the paths to trash, absolute or relative to the worktree"}},
		needsEnv: trashScratchEnv,
		argv:     func(a mcpArgs) []string { return a.strs("paths") },
		run:      trashScratchTool,
	})
}

// taskWorktreeTool is git task-worktree run in process: the same Create,
// from the call's worktree, and the same report.
func taskWorktreeTool(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	e := env.From(ctx)
	result, err := taskworktree.Create(ctx, e.Dir(), taskworktree.ClaudeSessions(e), argv[0], argv[1])
	code := cli.Report("git-task-worktree", result, err, 0, stdout, stderr)
	if code == 0 {
		fmt.Fprint(stderr, result.NextSteps())
	}
	return code
}

// trashScratchTool runs the registered trash-scratch on argv, the paths,
// in the call's worktree and as its session; trash-scratch decides what is
// scratch.
func trashScratchTool(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	program := env.From(ctx).Get(trashScratchEnv)
	if !filepath.IsAbs(program) {
		return cli.Report("trash-scratch", nil, fmt.Errorf("%s must be an absolute path, not %q", trashScratchEnv, program), 0, stdout, stderr)
	}
	return runChild(ctx, "trash-scratch", program, argv, stdout, stderr)
}

// runChild runs program on argv in the call's directory and environment
// and returns its exit status; name labels a failure to run it at all.
// When ctx ends it tells the program to stop with SIGTERM, and kills it
// only if it is still running after stopWait: agent-plan removes the
// lock it holds on git's index when told to stop, and a kill would
// leave that lock to block every later write to the index.
func runChild(ctx context.Context, name, program string, argv []string, stdout, stderr io.Writer) int {
	cmd := exec.CommandContext(ctx, program, argv...)
	e := env.From(ctx)
	cmd.Env, cmd.Dir = e.Environ(), e.Dir()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopWait
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		fmt.Fprintln(stderr, name+":", err)
		return 1
	}
	return 0
}
