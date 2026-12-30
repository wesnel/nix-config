---
name: review-change
description: Select reviews by the change's risks, verify fixes within one review allowance, and triage review feedback. Use before starting a change, before handing one back, and when review feedback needs an outcome or reply.
---

# Reviewing a change

Every session that commits a change runs this pipeline, unless the operator
opted out of it for the task. A coordinator runs the same pipeline, and the
`coordinate-subagents` skill adds only what several branches need.

## The pipeline

1. **Plan.** Before coding, write the plan as the `plan-work` skill says.
   Record every review outcome against the plan item ID it concerns, as
   "Recording it in the log" below says.
2. **Select reviews.** Use Review selection below; log the selected reviews
   and the concrete question each must answer. Run a design review before
   coding when that selection calls for one.
3. **The work**, committed as the `signing-pass` skill says.
4. **Fresh review loop**, once the work is complete, for the reviews
   selected above. Settle each round's
   findings together, then verify the fixes as Fresh review loop says.
5. **Design review of the result** when the implementation materially
   changes the reviewed design or introduces a design risk not reviewed
   before coding.
6. **Publish and hand back.** Apply the `plan-work` skill's "Follow-ups"
   section to open follow-ups. Follow the `signing-pass` skill's "Handing
   over" and complete each agent-owned next step before ending the session.
   Report a refusal with its reason and the remaining step. The report
   includes what the work's own instructions ask for, and
   - the steps abandoned, each with its reason;
   - each finding, its outcome and its plan item ID, round by round;
   - findings still standing, with the reviewer's evidence;
   - the design reviews' open questions for the operator and the decisions you
     made yourself, as one list, each of your decisions graded by confidence
     and the low ones first: high for a mechanical choice with a precedent
     here, medium for one with no one-to-one precedent, low for a leap, a
     workaround or changed behaviour;
   - for work from a ticket, each acceptance criterion in the Goal with
     whether the change meets it, and what the change does beyond the ticket;
   - the `retro` skill's proposals for findings settled `fix` and session
     papercuts, referring to those already recorded as they occurred;
   - the `brag` skill's items for brag-worthy work in the change, referring
     to those already recorded as they occurred.

## Review selection

Judge the current change's behaviour and affected callers, not its file
count. Ordinary prose and mechanical formatting need their checks alone;
agent instructions, permissions and configuration count by the behaviour
they control. Other changes get one fresh general reviewer. An additional
general opinion needs a specific unresolved question or the operator's
request.

Select focused reviews for concrete questions the general review and
checks do not already answer:

- `security`: a changed trust boundary, authorization, secret handling,
  execution of untrusted input, or exposure through permissions or a sandbox.
- `compat`: changed persisted data or an interface another version, host
  or program consumes, including rollback across versions.
- `upgrade`: changed dependency versions and their effects on this code.
  Add security only for a distinct security question.
- `perf`: work added to a path run often or waited on, cost that grows
  with an input, or a quality the Goal's `Qualities:` line budgets.
- Design review: a new architecture, ownership or state model, a
  significant interface decision, or interactions across parts whose
  structure needs judgement.

The scan and general reviewer return candidates, not dispatch decisions.
For each candidate, record the affected behaviour and either the question
for a specialist, the evidence already answering it, or why it does not
apply. The scan includes commits back to the default branch: a signal from
an unchanged parent or a reverted edit needs assessment against the current
change. File-writing calls in test fixtures, a lock-file path, or editing
agent prose alone do not establish an uncovered security risk. If the
impact cannot be bounded, select the relevant review and state the uncertainty.

Put a selected specialist's question and affected paths in `--items`.
Generate a walkthrough with `--reviewer guide`
only when the operator requests one, on the tip they will read.

## The goal statement

The reviewer's only view of intent: the plan's Goal, or a part's, as the
`plan-work` skill's Goal says. For work from a ticket, the Goal states the
ticket's acceptance criteria in the plan's own words, so every reviewer
checks the change against them. `agent-review` reads it with `--plan PLAN
[--part P1]`. When the caller names a plan and
part for the review, use their Goal as it stands.

Measure every proposed change against the goal, not against its size: a
large change the goal needs is in scope, and a one-line improvement it does
not need is not. Be skeptical of anything a reviewer or bot suggests that
the goal did not ask for, including refactors, hardening, extra tests and
fixes to code the change did not touch, and settle those `defer` with a
short reason.

## Recording it in the log

Each stage is an event in the plan's log (`agent-plan log`), against the
item it concerns: the plan's ID, a part's, or a step's.

- Design review of the plan: `plan-reviewed`; each decision it brings is
  a question written with `agent-plan ask` and settled with
  `agent-plan decide`.
- Review selection: `planned`, with selected reviews, questions and the
  reasons for leaving candidates out.
- Before each fresh review round: `started` on the same plan review item,
  with a summary beginning `review round N/3`, followed by the selected
  reviewers and exact range. After it: `reviewed` with the same summary
  prefix and the findings count. The allowance counts those `started`
  entries, including any interrupted round.
- Each finding settled: `finding-settled` against the item it concerns, with
  `--review <round>.<id> --outcome <outcome>`, the outcome as Triage below.
  `agent-pr reply --from` logs it for each bot thread it answers.
- Design review of the result: `reviewed` with `--role design-reviewer`.
- Hand-back: `handed-back`, with `STATUS` set to `handed-back`.
- When the operator opts the task out, `PIPELINE` becomes `opted-out:<reason>`.

## Fresh review loop

Use one stable plan item for the change's review allowance. Read its log
before dispatching: at most three logical rounds, including fix
verification, across changed tips, rebases, resumes and provider fallbacks.
Moving the work to another item carries its used allowance with it. Each
round includes its general and selected specialist reviews; agent-review's
per-reviewer record rounds are not this counter. Log the round before its
first dispatch so an interrupted run cannot silently restart it. Resume
only unfinished reviews in that round, with at most one provider fallback
for each; report a review still unavailable. At the limit, hand back open
findings and missing coverage; more rounds require the operator's decision.

The first round covers the whole change, `BASE..TIP`, with BASE where it
starts, such as `origin/main` or the parent branch in a stack. agent-review
also takes a bare BRANCH, or a worktree's directory for its uncommitted
work, and prints the range it resolved as `range`: name that range in
`settle`, `show` and every later command, since a branch or directory
names other commits once a fix lands.

1. Write the items the change answers (threads, CI checks), with how each
   was settled, to a file in the worktree, if any. Every file you pass
   agent-review is a path in the worktree you give it as `worktree`.
2. Where the clone's settings have test suites or named checks, run
   `git -C WORKTREE red-check BASE..TIP > FILE`, FILE being
   `red-check.json` in that worktree. A completed failure is evidence to
   read; an interruption or execution error needs another run, since
   agent-review refuses incomplete results and never runs checks itself.
   Keep FILE through focused reviews and fallback prompts for this range,
   then trash it.
3. Run
   `agent-review --plan PLAN [--part P1] [--items ITEMS] [--red-check FILE] BASE..TIP`.
   It runs one general review, reports focused review candidates (`routes`),
   and keeps findings in the range's review record. It exits 0 with
   no open findings, 3 with open findings, 4 when a reviewer could not run
   here, and 5 when the record fails its structure check. On 4, run each
   review in `notRun` as Harness choice says; on 4 or 5, say so in the
   hand-back, with agent-review's reason.
4. Select focused reviews as Review selection says, and run each as
   "Focused reviews" says.
5. Settle every finding as Triage says, and in its record too:
   `agent-review settle BASE..TIP FINDING
   OUTCOME [--target X] [--reason-file F]`, by the record ID its output
   gives (`finding`, such as F3). `dropped` lists what pointed at no line
   at TIP or did not fit the schema; read it, but it needs no outcome.
   `agent-review show BASE..TIP` prints the whole record.
6. After fixes, run the relevant checks and verify the delta from the last
   reviewed tip to the new tip. Pass the relevant findings,
   their dispositions and the earlier coverage as `--items`; a new range
   starts its own record. Select only reviewers whose earlier conclusions
   the fix could invalidate, considering affected callers, shared contracts
   and dependencies as well as edited files. Use the whole change
   again when its impact cannot be bounded, within the same allowance.
   A changed SHA alone does not invalidate completed review coverage.
7. Stop when in-scope findings are settled, fixes are verified and selected
   coverage is complete, or the allowance is spent. A rebuttal or deferral
   alone needs no new review. Reopen a settled finding only with new
   evidence. Report unresolved findings and unavailable checks explicitly;
   they are not a clean result.

## Focused reviews

Run a selected focused review with
`agent-review --reviewer ROUTE --plan PLAN --items ITEMS [--red-check FILE] BASE..TIP`,
passing the same evidence file as the general review.

- `security` reviews what the change lets someone do.
- `compat` reviews what outlives the commit, and checks the pull request
  description's `## Rollout and reverting` section against the code: pass
  the description, written as the `pull-requests` skill says, as
  `--description FILE`.
- `upgrade` reviews what the version bumps change here, against the
  upstream changes agent-review gathers before the reviewer starts. An
  `UP-` finding names a pin whose upstream changes nobody read; read them
  or say in the reply why the pin is safe.
- `perf` reviews what the change makes cost more, and whether each
  budget's command runs the changed path; it measures nothing, so its
  findings say what a run would show.

## Someone else's pull request

Read [`OTHERS-PULL-REQUEST.md`](OTHERS-PULL-REQUEST.md), beside this file,
before reviewing one. Triage there only proposes: nothing is fixed, pushed,
published or resolved.

## Harness choice

- `agent-review` picks the general reviewer from the model family other
  than the author's, and falls back to a fresh reviewer of the same family
  where the other cannot run; disclose that fallback in the hand-back.
  `agent-review ask` picks the same way. The focused reviews and the
  walkthrough run as Claude Code's reviewer agents, headless. Each runs
  confined, with none of the operator's configuration.
- A provider the operator says is exhausted or must not be called: run
  `agent-review availability --disable claude` (or `codex`) before
  reviewing. A failed call records its own hold, which
  `agent-review availability` shows. One that names no reset lasts until the
  operator reports recovery and you run
  `agent-review availability --clear claude` (or `codex`).
- Each review in `notRun` (exit 4): run `agent-review --print-prompt
  --reviewer TYPE --out /tmp/NAME.md` with the same plan, range and
  files, including `--red-check FILE` for configured checks; it prints
  only the file's path. Tell the sub-agent stderr names, with none of
  your own reasoning, to read that file and do what it says: in Claude
  Code a new one of the reviewer agent type it names; in Codex, whose
  roles cannot hold a reviewer to reading, a default `spawn_agent` whose
  task says it only reads. For `agent-review ask`, add `--print-prompt`
  to the same command. A diagram's file holds a drawing task and a
  critique task, each for a sub-agent of its own. Name each such review,
  and the harness it ran in, in the hand-back.

## Design review

Run when Review selection or the pipeline's result check calls for it.
For a template's unused design stage, log `abandoned` with the selection
reason. Start a new sub-agent that only reads (Claude Code's
`design-reviewer` agent; elsewhere one told to only read), and give it
the plan, the goal statements and, for the result, every branch with its
range. It reviews the work as a whole, where the fresh review loop reviews
each branch:

- structure: what goes where, what is shared, which branches stack;
- duplication of, or contradiction with, what already exists, documentation
  and tooling included, searched for by what it does rather than by name,
  and saying where it looked;
- the same file edited on parallel branches;
- for routing configuration, trace every configured provider and two
  generations of delegation; identify which context owns inherited defaults;
- a new or changed check: where the repository documents how to check a
  change, its entry names each path and pin that can break it;
- a program or function whose result is a decision: an error has a result
  of its own, never one of the decision's, and every caller fails on it;
- a changed mutation guard: tests compare the resources it authorizes with
  what the real command or filesystem changes, through alternate spellings
  and each input form; its suggested recovery command is permitted;
- what the plan leaves undecided, against this bar: someone could build it
  without asking a question;
- designing for change, by each principle and check the `design` skill
  lists (tell the sub-agent to load the `design` skill and its
  principles), and each of the goal's likely next changes a local edit;
- as judgement calls, never as rules: data clumps, primitive obsession, a
  middle man, the same switch in several places, feature envy, and one
  module changed for unrelated reasons.

It may read earlier plans in the same area to see what kept changing there.

While the plan leaves an interface undecided, load the
`design-it-several-times` skill before choosing one.

Where you and the design review disagree, or the designs leave no clear
choice, get a second opinion from another model family before it is
decided: write the question and its options to a file, and run
`agent-review ask --question FILE PATH...`, naming each file in the
repository the answer rests on (put what it needs from the plan into the
question file, under the working directory). The selected reviewer reads
those files and nothing else. On exit 4, ask a new sub-agent that only
reads, as Harness choice says. The answer goes
beside your recommendation; it informs your own decision, or the operator's
on a one-way door, and settles nothing.

Settle what the goal statement already decides by Triage. Take the rest
through the `plan-work` skill's "Questions for the operator"; those that
change the plan are settled before the work starts.

## Diagrams

A diagram shows the code a change touches, drawn by one model family and
critiqued by the other. Draw them whenever a change crosses two or more
packages or modules, or adds a state set or a cross-process protocol, and
wherever the operator or the design review asks.

Run it once the first round's general review has run, as a command of
its own over the same range and evidence, since naming a reviewer replaces
the general one:
`agent-review --reviewer diagram --plan PLAN [--part P1] [--red-check FILE] BASE..TIP`.
Diagrams whose every element holds are kept in the review record, which
`agent-review show` renders. One reaches a pull request only through its
description's `## Visuals`, as the `pull-requests` skill says.

## Triage

The one definition of review outcomes, for bot threads, people's threads
and reviewers' findings alike. Check each item against the code before
judging it. When a finding returns after its fix, load the
`attack-the-premise` skill before fixing it again.

- **fix**: real and inside the goal statement. A fixup of the commit that
  owns the code. Answer with what changed, and resolve once the fix is
  pushed. A fix that adds text to a doc or comment changes what the reader
  does; if the nearby text already makes the point, the fix is a rebut.
  Before restating a rule in a doc or comment, name one case the code
  accepts and one it refuses, each from a test, and check the new wording
  against both.
- **propose**: what would be fix, on someone else's pull request. Nothing
  is changed or published: the finding's `body` is the proposed comment,
  which can be added to the operator's pending review.
- **rebut**: the reviewer is wrong. Show it from the code or a test, not by
  assertion. Answer with the evidence, and resolve.
- **duplicate-of `<item>`**: the same problem raised elsewhere, fixed once.
  Answer pointing at that item, and resolve once its fix is pushed.
- **belongs-in `<branch>`**, in a stack: code another branch introduced,
  fixed there. Answer naming where, and resolve once that fix is pushed.
- **defer**: real, but outside the goal statement. Answer with why, and that
  it awaits the operator; the thread stays open.
- **needs-operator**: a product or design call, another team's code, or
  anything the goal statement does not settle. Answer that it awaits
  the operator's decision; the thread stays open, and the item goes in the
  hand-back with its options.

Each finding settled `defer` or `belongs-in` is also written into the
plan with `agent-plan followup PLAN --title '...' --found-in <item>`, the
plan item it was found against, so the work stays in view after the
thread.

A bot whose `resolvesOwnThreads` is set resolves its own threads when it
reviews again; leave resolving those to it, and answer them all the same.
A reviewer's finding has no thread: its outcome goes against its plan item
ID and in the hand-back.

## Answering

Read [`ANSWERING.md`](ANSWERING.md), beside this file, before committing a
fix for a finding, a thread or a CI failure, and before replying in a
thread: it has the trailers a fixup carries, which replies a session may
post, which it drafts for the operator, and how to wait for the next
review.
