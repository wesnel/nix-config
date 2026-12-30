---
name: plan-mirrors
description: Publish a session’s hosted plan view when its plan is created, meaningful progress is recorded, a decision is settled, or work is handed back; reconcile an uncertain publication before updating again.
---

# Plan mirrors

Run `plan-dash snapshot` as a bare command in a shell call of its own, with
the session’s worktree as the tool’s working directory. Pass paths as
arguments; use no wrapper, environment override, pipe, redirection or
chained command. Claude’s narrow exclusion runs it outside its sandbox. In
Codex set `sandbox_permissions: "require_escalated"`; the installed command
rule approves this prefix while mirror state stays outside writable roots.
An absent rule or an explicit refusal remains a boundary to report.

## Session view

1. Run `plan-dash snapshot [PLAN]` in the session’s worktree. Use PLAN
   when selection is ambiguous. Keep its `file`, `hash`, `publishedHash`,
   `title`, `plan`, `session`, `backend`, `page`, `block`,
   `blockHash`, `createKey` and `pending`.
2. If publication is pending or its result is unknown, report that it
   needs operator reconciliation. Preserve its destination and pending
   operation; do not retry or create a replacement. Otherwise, skip
   publication when a bound page’s `publishedHash` equals `hash`.
3. Publish through the backend’s native tool, using the exact arguments
   below. The generated contents are published unchanged.
4. After a native call, run `plan-dash snapshot [PLAN]` again. The
   post-tool hook records the native receipt; only the returned binding
   supplies the destination for the next call. Page creation must return
   the page binding; visualization or Artifact publication must also
   confirm `publishedHash == hash`. If that confirmation is absent,
   report the mirror as pending.
5. Verify the hosted view and link it in the hand-back. URLs under
   References are navigation, never publication authority.

### Pages

For an unbound session, call
`mcp__codex_apps__chatgpt_space__create_page` with exactly
`{title: title, idempotency_key: createKey}` from the snapshot.
This creates the private session page: omit parent, space, initial blocks
and all other arguments. Read the next snapshot for the bound `page`
before adding its visualization.

Call `mcp__codex_apps__chatgpt_space__create_page_visualization` with
`{page_id: page, title: title, html: contents}`, where `contents` is the
exact bytes read from `file`. For an existing `block`, also supply
`replace_block: {block_id: block, expected_hash: blockHash}`.
Omit `after_block_id`; `base_sequence` is optional. Use only the
snapshot’s page, block and hash, including when replacing a view.

### Artifact

Call Artifact with `{file_path: file}`.
When the snapshot has a bound `page`, also supply
`url: page`; omit it for initial session creation. The guard also admits
`action: "publish"`, `capabilities: {}` and an `icon` of 1 to 40
lowercase ASCII letters (`plan`, not `to-do`), and refuses every other
argument, `title`, `description` and `label` included: the page shows
only the prepared file. The native post-tool hook binds the page only
from a receipt whose `url` is a claude.ai artifact URL and whose
`path` is `file`.
An unfamiliar receipt stays pending even if the tool appeared to succeed.

The generated file is publication input. A local file or a separate static
output does not complete a hosted mirror update. When native tools are
unavailable, report the mirror as pending and keep working on the plan.

## Global page

The page of all open plan items has one writer, `plan-dash refresh`, which
the Mac’s launchd watcher runs with no session involved. Publish only
session views, and leave the global page to it.

Its destination is the operator’s to change: they create a Space page,
check who can see it, since the embedded HTML follows that page’s sharing
settings, set `wgn.home.llm.agentPlans.spacePage` to its ID and activate.
