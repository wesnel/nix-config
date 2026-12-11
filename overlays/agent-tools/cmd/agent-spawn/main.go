// Command agent-spawn starts a claude or codex session, with a prompt, in a
// terminal buffer of the operator's running Emacs (internal/agentspawn).
// Claude Code's sandbox excludes it, so it reaches the Emacs server when
// it is a command line of its own; Codex reaches the same code through
// agent-ops' agent_spawn tool.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wesnel/agent-tools/internal/agentspawn"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/repos"
)

const usage = `usage: agent-spawn --harness claude|codex --dir DIR --prompt-file FILE
       agent-spawn -h

Starts HARNESS in a new terminal buffer of the operator's Emacs, in DIR,
with the text of FILE as its first prompt, and shows the buffer without
moving the operator's focus. The session is interactive and the
operator's to watch and answer; its result does not come back to the
caller.

DIR is an absolute directory in the caller's repository: its own work
tree or a linked worktree of it. FILE is a regular file in the caller's
work tree or the scratch area ($TMPDIR, /tmp), not a credential. A session
agent-spawn started may start one more, and no deeper (AGENT_SPAWN_DEPTH).
The Emacs socket and the programs come from agent-tools' config, which a
home-manager switch writes on a host that enables agent-spawn.

Writes JSON on stdout: buffer, harness, dir and depth, and for claude the
session (harness, id and name) it was started with. Exit status: 0
started, 2 refused or a usage error, 1 otherwise.
`

func main() {
	os.Exit(run(env.With(context.Background(), env.Process()), os.Args[1:], os.Stdout, os.Stderr))
}

// run is agent-spawn with args, run as ctx's Env (env.From) describes: its
// directory is the caller's.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("agent-spawn", flag.ContinueOnError)
	harness := flags.String("harness", "", "claude or codex")
	dir := flags.String("dir", "", "the directory the session starts in")
	promptFile := flags.String("prompt-file", "", "the file holding the first prompt")
	if code, ok := cli.Parse(flags, args, usage, stdout, stderr); !ok {
		return code
	}
	if flags.NArg() != 0 || *harness == "" || *dir == "" || *promptFile == "" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var result agentspawn.Result
	cfg, err := agentspawn.Load(repos.Path(env.From(ctx)))
	var prompt string
	if err == nil {
		prompt, err = agentspawn.ReadPrompt(ctx, *promptFile)
	}
	if err == nil {
		result, err = agentspawn.Run(ctx, cfg, agentspawn.Request{
			Harness: agentspawn.Harness(*harness), Dir: *dir, Prompt: prompt})
	}
	return cli.Report("agent-spawn", result, err, 0, stdout, stderr)
}
