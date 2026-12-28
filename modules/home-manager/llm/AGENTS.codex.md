## The shell

Commands run in the shell the harness starts, which need not be the
operator's login shell, fish. An unquoted variable holding `x y` is one
argument in fish and zsh and two in bash. Write argument lists out
literally, or run `bash -c '...'` for bash's behaviour.

## Protections

Hooks, guards, sandboxes, permission prompts and refusals are boundaries
the operator set; never route around one. A refusal says what to do
instead; when one blocks the task, hand the operator the command and say
that whatever it would have shown is unverified. Tests that bind a Unix
socket or create a directory in /tmp fail inside the sandbox with
operation not permitted; have the operator run them outside it, and read
EPERM as the sandbox and any other errno as the code.

## The agent_ops tools

No command reaches the gh login or the reviewers' logins, so
`agent-pr`'s GitHub commands and `agent-review` run as the tools of the
`agent_ops` MCP server instead, one named for each: `agent-pr X` is
`agent_pr_X` and `agent-review X` is `agent_review_X`, dashes as
underscores (`agent-review` itself is `agent_review`, `agent-pr reply
--from` is `agent_pr_reply`). Each flag is the argument of its name,
`worktree` is the worktree's absolute path, and a file is a path in it.
Read GitHub PR descriptions and discussion with `github_pr_view`, complete
diffs with `github_pr_diff`, and repository text at a commit with
`github_file`; these take a repository name without a local checkout.
Catalogued GitHub reads, including `agent_pr_ci` and `agent_pr_logs`, are
preapproved. CI and log reads accept explicit PR numbers regardless of author
or open/closed state. The worktree selects the repository. Service MCP reads
and searches, such as Linear's `RetrieveEntities` and `SearchEntities`, are preapproved
by their explicit operation lists; new tools and writes retain their controls.
Routine `agent-plan` operations
use that server's preapproved `agent_plan_X` tools, dashes as underscores;
`workstream new` and `workstream list` are `agent_plan_workstream_new` and
`agent_plan_workstream_list`. Pass prose inline as `text` or `context`.
The `worktree` field is where the command runs; `target_worktree` (or
`target_worktrees` for `new`) names the worktree the operation records.
Plan reads without a named MCP tool remain shell commands. Ownership changes (`agent-plan own`)
remain shell commands because they control the edit guard. Shell plan
writes require explicit escalation. Reads, plan tools, reviews, a pull
request's status and wait, task-worktree creation, and enabled agent spawning
and scoped staging run without asking; other server tools ask before each call
except those preapproved in a review-loop session; a declined one is a refusal.

Where enabled, use `git_stage` with the owned task worktree and explicit
literal paths. Omit `authorization`: the trusted hook supplies the one-use
grant. This scoped staging tool is preapproved; it does not authorize other
Git writes. Where staging is disabled, use `git add` with its normal approval.

## Referring to people

Refer to a person as they/them, by username or role, unless their profile
on that platform lists pronouns or a name (ignore an obvious joke); never
infer either from a username, email or commit author. Mention people with
the platform's syntax (`@login` on GitHub), checked against its docs.
