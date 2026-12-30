---
name: retro
description: Capture papercuts as they occur and propose improvements to the agents' tools, instructions and workflows. Use when friction appears, including a broken hand-off command, a help lookup for a nix-config tool or an unproductive review round; at the review-change hand-back for findings settled fix and session papercuts; and when the operator asks for a retro.
---

# Retro

A retro changes what the next session works with, never this session's
code. It only proposes: every change it finds is a question for the
operator, and you make none of them, however small, to a guard rule, hook,
skill, AGENTS.md or memory.

Papercuts are observed annoyances or opportunities to improve the workflow,
even when the task succeeds. File each as it occurs, as Report below says,
from the incident's own evidence; the wider reading is for a full retro.

## Full retro

A full retro runs when logging `handed-back` brings its reminder, once per
hand-back, and when the operator asks for a retro; minting a sign-pass ID
asks only to record papercuts. A new read-only sub-agent does the reading (Claude Code's
`Explore` agent; Codex's `explorer` role, started with `fork_turns:
"none"`), so the transcript stays out of your context and the reader
brings no account of its own to it.

1. Start it with PLAN, the session's transcript path and the memory
   directories below, this skill's path, and the instruction: read the
   sources below, searching the transcript (for refusals, errors, retries
   and the operator's messages) and reading only the lines around each hit,
   never the whole file; classify each slip or papercut as "Each slip or
   papercut" says; return each as a proposed question with its
   recommendation and its context, most costly first; file nothing.
2. File each proposal it returns as Report says.

Done when every proposal it returned has an ID, its own or an earlier one's.

### What it reads

- The plan: PLAN's file, each part's file (`.P1.org`, `.P2.org` and so
  on) and the log, the `.log.org` file beside them, read as files, for
  `blocked` and `abandoned` events, steps done more than once, stale steps,
  commits no step records, and findings settled `fix`.
- The session's transcript, where the harness keeps one (Claude Code's
  `~/.claude/projects/<project>/<session>.jsonl`, Codex's
  `~/.codex/sessions/<date>/rollout-*.jsonl`).
- The harnesses' memory files: Claude Code's
  `~/.claude/projects/<project>/memory/` (`MEMORY.md` and the files it
  indexes) and, where its `memories` feature is on, Codex's
  `~/.codex/memories/` (`MEMORY.md`, `memory_summary.md`). A lasting
  lesson there belongs in the config at the place it constrains (a skill,
  AGENTS.md, a check): propose that move for each, and deleting the memory
  once the move lands.
- What every session loads (AGENTS.md, skill descriptions), for sentences
  the agents already follow untold and rules a guard already enforces:
  propose deleting each whole sentence, with the evidence, a session that
  behaved so without it or the rule that enforces it.

## Each slip or papercut

A slip is anything that went wrong or cost a turn: a finding settled `fix`,
a refusal, a correction from the operator, a broken rule, a lookup that took
many calls. A papercut can be smaller: one avoidable lookup, an awkward
hand-off, or a step whose cost did not buy useful evidence.

For example:

- A handed-off `!` one-liner fails: `agent-plan remind` files it in Codex;
  capture one in Claude Code, or one it missed, yourself, with the
  command, the harness that ran it and the
  failure. Propose the change at the source of the bad command, so the
  next hand-off works.
- You need `--help` for a tool maintained in nix-config: propose the change
  to the command, its diagnostics or the skill that would remove the lookup.
- A review round yields no useful results: propose running it under narrower
  conditions, combining it or removing it, with what work it repeated. No
  findings alone does not establish waste.

First look for an existing mechanism that should have prevented the issue:
one that is broken, too narrow or not wired in is the finding. Prefer
repairing or simplifying it before adding a rule. Then classify the issue:

- **Mechanical**, decidable without judgement (a command's shape, a path, a
  missing flag, a trailer): propose a check. A `agent-ops guard` rule with
  deny and allow examples, a hook, `git red-check` settings, a linter rule
  or a CI job.
- **Judgement**, decidable only by reading the change: propose a check for
  the reviewer (`reviewer.md`) or the design review, worded as something
  either can find in a diff.
- **Missing fact**, one the agent could not look up: propose where it
  belongs, next to what it constrains.
- **Workflow friction**, avoidable effort or a step that adds no value:
  propose a clearer tool or hand-off, or simplify, narrow or remove the
  step. Say what useful outcome the revised workflow must preserve.

A rule, hook, setting or fact for one project goes in that project, not
in the configuration every project loads, unless it is unavoidable there.
Propose it for that project, and its change as a line for the operator to
run, as AGENTS.md's "Commands the operator runs" says.

A new rule lands with its existing violations fixed, or with a check that
keeps them from coming back: propose one or the other with it.

A repository that runs no check where one was needed, such as no tests or
lint in CI, is itself a finding.

## Report

First look for an existing proposal in the plan's questions and
`agent-plan open --kind retro`, which lists those answerable now across every
host's plans, and refer to its ID where one covers the issue.

Write each new proposal into the plan with `agent-plan ask --kind retro`; a
proposal asked without it is marked with `agent-plan edit PLAN QID --kind
retro`. Put the exact change (file and wording, command behaviour, or rule
with examples) in the recommendation. In the context record the attempted
task, observed friction and its evidence (log event, transcript line or
finding), its class, and what the change would prevent or save. When the
cause is uncertain, recommend the investigation needed to choose a fix.

## /retro

When the operator types /retro, run a full retro, then present the plan's
open proposals: load the `questions` skill and follow it with `retro` as
its one KIND.
