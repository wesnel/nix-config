---
name: agent-spawn
description: Start another Claude Code or Codex session, with a prompt you write, in a terminal buffer of the operator's Emacs. Use when work should go to a fresh interactive session the operator watches, such as the prompt agent-plan carry prints, rather than to a sub-agent whose result comes back to you.
---

# Starting a session in the operator's Emacs

`agent-spawn` opens a new terminal buffer in the operator's running Emacs,
starts `claude` or `codex` in it with your prompt as the first message, and
shows the buffer beside what the operator is doing without taking focus. The
new session is interactive and the operator's: it asks them its questions,
and its result does not come back to you. A sub-agent is the tool when you
need the result yourself.

## The session's directory

The directory must be in your own repository: your working tree or a linked
worktree of it, by absolute path. Give independent work a worktree of its
own first, with `git task-worktree BRANCH BASE`, and start the session
there; a session that continues your branch can start in your worktree.

## The prompt

Write the prompt as the whole of what the new session knows: the goal, the
plan to pick up, the branch and worktree, and what is not its job. For work
carried with `agent-plan carry`, the prompt is the `prompt` line carry
prints, word for word.

## Claude Code

Write the prompt to a file of its own under `$TMPDIR`, then run, alone on
its command line:

```sh
agent-spawn --harness claude --dir /abs/worktree --prompt-file /abs/tmp/prompt.md
```

`--harness codex` starts Codex instead. The file must be a regular file in
your working tree or the scratch area (`$TMPDIR`, `/tmp`).

## Codex

Call agent_ops' `agent_spawn` tool with `worktree` set to the directory this
session runs in, `harness` (`claude` or `codex`), `dir` the directory the
new session starts in, and `prompt` the prompt's text.

## What it prints, and its refusals

It prints JSON naming the `buffer`, `harness`, `dir` and `depth`; tell the
operator the buffer's name. For Claude it adds `session`, the `id` and
`name` the child runs under; message it as AGENTS.md says. A Codex
child's ID is the `codex:` entry its `agent-plan new` or `pickup` adds to
that plan's SESSIONS; have your prompt name which it runs. It refuses, before Emacs is reached, a directory
outside your repository, an empty prompt, and a session already at spawn
depth 2: a session it started may start one more. On a refusal, or when no
Emacs server answers, give the operator the prompt in your report instead.
