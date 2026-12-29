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

## Approvals

Service MCP reads and searches, such as Linear's `RetrieveEntities` and
`SearchEntities`, are preapproved by their explicit operation lists; new
tools and writes retain their controls. A shell plan write, `agent-plan
own` included, requires explicit escalation. `agent_review_availability`
asks before each call.

Where enabled, use `git_stage` with the owned task worktree and explicit
literal paths. Omit `authorization`: the trusted hook supplies the one-use
grant. This scoped staging tool is preapproved; it does not authorize other
Git writes. Where staging is disabled, use `git add` with its normal approval.

## Referring to people

Refer to a person as they/them, by username or role, unless their profile
on that platform lists pronouns or a name (ignore an obvious joke); never
infer either from a username, email or commit author. Mention people with
the platform's syntax (`@login` on GitHub), checked against its docs.
