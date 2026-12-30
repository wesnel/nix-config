package main

import (
	"context"
	"io"

	"github.com/wesnel/agent-tools/internal/agentspawn"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/repos"
)

// agent_spawn is agent-spawn for a session whose sandbox reaches no Emacs
// server: the same Run, with the prompt as an argument rather than a file.
// The call's worktree is the caller's directory, which the guard holds to
// the directory the session runs in, and its depth is the one the harness
// started this server with (AGENT_SPAWN_DEPTH, which the codex module's
// env_vars and the claude module's env pass on).
func init() {
	mcpTools = append(mcpTools, mcpTool{
		name: "agent_spawn",
		desc: "agent-spawn: start claude or codex, with prompt as its first message, in a new terminal buffer of the operator's " +
			"Emacs, in dir, a directory of the worktree's repository. The session is the operator's to watch; its result does not come back. A claude session's id and name are returned.",
		params: []mcpParam{
			{name: "harness", kind: text, required: true, enum: []string{string(agentspawn.Claude), string(agentspawn.Codex)},
				desc: "the agent the session runs"},
			{name: "dir", kind: text, required: true,
				desc: "absolute directory the session starts in: the worktree or another worktree of its repository"},
			{name: "prompt", kind: literal, required: true, desc: "the session's first prompt"},
		},
		argv: func(a mcpArgs) []string { return []string{a.str("harness"), a.str("dir"), a.str("prompt")} },
		run:  spawnTool,
	})
}

func spawnTool(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	var result agentspawn.Result
	cfg, err := agentspawn.Load(repos.Path(env.From(ctx)))
	if err == nil {
		result, err = agentspawn.Run(ctx, cfg, agentspawn.Request{
			Harness: agentspawn.Harness(argv[0]), Dir: argv[1], Prompt: argv[2]})
	}
	return cli.Report("agent-spawn", result, err, 0, stdout, stderr)
}
