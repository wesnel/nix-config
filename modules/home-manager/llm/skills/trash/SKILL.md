---
name: trash
description: Delete files and directories with trash, never rm. In a sandboxed Claude Code session, plain trash fails; call the `agent_ops` server's `trash_scratch` tool.
---

# Use `trash` instead of `rm`

Delete every file and directory, build output and temporary files included,
with `trash FILE...`, which moves them to the system Trash, where the
operator can recover them. It takes directories as they are, asks nothing
and has no `-r` or `-f`.

In a sandboxed Claude Code session, call the `agent_ops` server's
`trash_scratch` tool, with `worktree` the directory the session runs in and
`paths` the paths to trash. It takes only this session's scratch: untracked
paths in its worktrees, and paths in its scratch directory. Its refusal says
which path it will not take and why. Check first that each path is scratch
you made.
