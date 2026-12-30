// Command git-task-worktree creates a task worktree for an agent whose
// sandbox cannot write the repository's .git/worktrees. Installed on PATH,
// it runs as `git task-worktree`. A sandboxed call fails at that write: an
// agent runs the same code outside its sandbox through agent-ops'
// git_task_worktree tool.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/taskworktree"
)

const usage = `usage: git task-worktree BRANCH BASE
       git task-worktree -h

Creates BRANCH from BASE, without an upstream, and its worktree at
MAIN/.claude/worktrees/BRANCH, MAIN being the repository's main checkout,
where Claude Code's EnterWorktree enters with no approval prompt. Run it
from any worktree of the repository. BASE is a ref, such as origin/main
or a parent branch; a commit ID is refused.

Where BRANCH already exists at BASE's commit with no worktree, as a
sandboxed ` + "`git worktree add -b`" + ` leaves it, it makes the worktree for
that branch. So for an existing branch, pass it as its own BASE:
git task-worktree topic topic.

Where MAIN's git does not ignore .claude/worktrees, it appends
**/.claude/worktrees/ to the repository's info/exclude. It refuses a
repository whose listed main checkout has no .git (a submodule, a
separate git directory), a worktree path that exists, one reached
through a symbolic link under MAIN, and a BRANCH checked out elsewhere
or at another commit. Refusing a BRANCH checked out in another
worktree, it names each live Claude Code session working there, from the
records in ~/.claude/sessions, and says to hand the work to one that
made the plan's pull requests' commits or was started with agent-spawn,
and otherwise to name another branch. Git runs without the repository's hooks or
fsmonitor, and not at all where the repository's own config names a
program. LFS files stay pointers (GIT_LFS_SKIP_SMUDGE=1).

Writes JSON on stdout: branch, base (the full ref), commit, worktree and
recovered, and on stderr the next steps of a Claude Code coordinator: enter
the worktree with EnterWorktree's path from the main checkout and leave it
keeping it, then record it in the plan with agent-plan set. A session already
in another task worktree cannot enter it, so start a fresh one there with
agent-spawn. Exit status: 0 made, 2 refused or a usage error, 1 otherwise.
`

func main() {
	args := os.Args[1:]
	if len(args) == 1 && cli.IsHelp(args[0]) {
		fmt.Fprint(os.Stdout, usage)
		os.Exit(0)
	}
	if len(args) != 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var result taskworktree.Result
	e := env.Process()
	ctx := env.With(context.Background(), e)
	dir, err := os.Getwd()
	if err == nil {
		result, err = taskworktree.Create(ctx, dir, taskworktree.ClaudeSessions(e), args[0], args[1])
	}
	os.Exit(report(result, err, os.Stdout, os.Stderr))
}

// report writes result's JSON, or err, and once a worktree is made the
// coordinator's next steps on stderr, leaving stdout to the JSON scripts
// parse; it returns the exit status.
func report(result taskworktree.Result, err error, stdout, stderr io.Writer) int {
	code := cli.Report("git-task-worktree", result, err, 0, stdout, stderr)
	if code == 0 {
		fmt.Fprint(stderr, result.NextSteps())
	}
	return code
}
