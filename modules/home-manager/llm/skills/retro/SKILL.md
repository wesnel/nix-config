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
even when the task succeeds. Capture them proactively as they occur, while
the evidence is at hand, using Report below. Recording one does not wait
for a failed task, a review finding or the hand-back. Use the incident's
evidence for immediate capture; the wider reading is for a full retro.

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
2. For each proposal it returns, look for one already open in the plan's
   questions and `agent-plan open --kind retro`. Refer to that ID where one
   covers it; file the rest with `agent-plan ask PLAN --kind retro`, as
   Report says.

Done when every proposal it returned has an ID, its own or an earlier one's.

### What it reads

- The plan: PLAN's file, each part's file (`.P1.org`, `.P2.org` and so
  on) and the log, the `.log.org` file beside them, read as files (`agent-plan status` syncs the notes repository), for `blocked`
  and `abandoned` events, steps done more than once, stale steps, commits no
  step records, and findings settled `fix`.
- The session's transcript, where the harness keeps one (Claude Code's
  `~/.claude/projects/<project>/<session>.jsonl`, Codex's
  `~/.codex/sessions/<date>/rollout-*.jsonl`): refusals, retries and
  the operator's corrections, help lookups and work that added no value.
- The harnesses' memory files: Claude Code's
  `~/.claude/projects/<project>/memory/` (`MEMORY.md` and the files it
  indexes) and, where its `memories` feature is on, Codex's
  `~/.codex/memories/` (`MEMORY.md`, `memory_summary.md`). A lasting
  lesson there belongs in the config at the place it constrains (a skill,
  AGENTS.md, a check): propose that move for each, and deleting the memory
  once the move lands.

## Each slip or papercut

A slip is anything that went wrong or cost a turn: a finding settled `fix`,
a refusal, a correction from the operator, a broken rule, a lookup that took
many calls. A papercut can be smaller: one avoidable lookup, an awkward
hand-off, or a step whose cost did not buy useful evidence.

For example:

- A handed-off `!` one-liner fails: `agent-plan remind` files it in Codex,
  and in Claude Code asks you to judge it when it wrote to stderr; capture
  one it missed yourself, with the command, the harness that ran it and the
  failure. Propose the change at the source of the bad command, so the
  next hand-off works.
- You need `--help` for a tool maintained in nix-config: consider whether
  the current use case should be more obvious in the command interface,
  diagnostics or the skill that sends agents to it. Record what was hard
  to discover and the improvement that would remove that friction; a help
  lookup is evidence to examine, not by itself a defect.
- A review round yields no useful results: examine what it was meant to
  establish, what evidence it added, and what work it repeated. Consider
  narrower conditions for running it, combining it with another review,
  or removing it. A clean review can provide useful assurance; no findings
  alone does not establish waste. Propose changes to future review
  conditions while following the current task's requirements.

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

## No-ops

Read what every session loads (AGENTS.md, skill descriptions) for sentences
the agents already follow untold, and rules a guard already enforces.
Propose deleting each whole sentence, with the evidence: a session that
behaved so without it, or the rule that enforces it.

## Report

Check the plan's questions and `agent-plan open --kind retro` for an
existing proposal first; refer to its ID instead of filing the same issue
again at hand-back or on a repeated occurrence.

Write each new proposal into the plan with `agent-plan ask --kind retro`
as it occurs; a proposal asked without it is marked with `agent-plan edit
PLAN QID --kind retro`, which `agent-plan audit` names. In a full retro,
start with the most costly issue. Put the exact change (file and wording,
command behaviour, or rule with examples) in the recommendation. In the context record the attempted task, observed
friction and its evidence (log event, transcript line or finding), its
class, and what the change would prevent or save. Keep observed facts
separate from a suspected cause; when the cause is uncertain, recommend
the investigation needed to choose a fix rather than inventing one.

The status line counts the proposals the operator can answer now apart
from the plan's questions, as "N papercuts · /retro". At hand-back,
include the proposals already recorded and any newly discovered papercuts.
`agent-plan open --kind retro` lists those answerable now across every
host's plans; one waiting on an `AFTER` item is in neither.

## /retro

When the operator types /retro, run a full retro, then present the plan's
open proposals: follow
the `questions` skill with `retro` as its one KIND. In Claude Code, where
that skill only the operator can load, read
`~/.claude/skills/questions/SKILL.md` and follow it.
