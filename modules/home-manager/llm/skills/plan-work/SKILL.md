---
name: plan-work
description: Keep a plan file and its event log for a change with agent-plan - where plans live, their format and item IDs, what to log and when, finding a plan again after a compaction, a resume or a hand-off, going on with one in a fresh session, and planning without acting when the operator asks only for a plan. Use before starting any change, when picking one up again, before handing back, and whenever the operator asks for a plan.
---

# Plans

Every change has a plan: `<time>-<slug>.<host>.org`, a
`<time>-<slug>.<host>.<part>.org` per sub-agent's part, and
`<time>-<slug>.<host>.log.org`, side by side in the plans directory. A plan
covers its change through every session that works on it: work from it and
keep it true.

This skill says when to use each `agent-plan` command; `agent-plan -h`
gives every flag, what each command refuses and what its output means.
AGENTS.md's "The agent_ops tools" says which run as an `agent_plan_X` tool,
with prose passed inline as `text` or `context`, and which in the shell.

At plan creation, meaningful progress, a settled decision, and hand-back,
load the `plan-mirrors` skill to update the session's hosted plan view.

## Making one

```sh
agent-plan new --title 'Add the run loop' --slug add-run-loop \
  --repo owner/name --branch main..add-run-loop --template feature
```

It prints the plan's file, the PLAN every other command takes. The
`playbooks` skill says which template to pick.

A plan belongs to a workstream, the line of work it is part of (such as
the agent tooling). `new` takes that of the plan whose branch the new one
continues; otherwise pass `--workstream NAME` from `agent-plan workstream
list`, or make one with `agent-plan workstream new --title T --summary S`.

A sub-agent given part `P1` of a plan makes its own file beside the parent's
and logs to the same log:

```sh
agent-plan new --parent PLAN --part P1 --title 'Add the run loop flag' --branch add-run-loop..run-loop-flag
```

## The plan file

The plan file holds what is intended and decided now; the log holds what
happened. A branch built, reviewed, signed or pushed, a pull request
opened, a report accepted, a hand-back: each is a log event, never plan
text, and `agent-plan brief PLAN` is the hand-off.

Change a plan only through `agent-plan`, and only your own plan or part, in
the same step as what the change describes. Text may span lines but holds no
line Org reads as a heading, a drawer, a planning line or a `#+` keyword
other than a block's. Name in your report a change no command makes, and
any structure drift `agent-plan status` lists; the operator's own sections
stay as they are.

Every item has an ID (`S1`, `P1`, `Q1`, `F1`, `V1`; `P1.S1` in part `P1`'s
file), which is never reused or renumbered. `--part P1` on a command below
writes to that part's file. An item that must wait for others lists them:
`--after S1` when adding it, or `agent-plan after PLAN S2 S1` later. Until
they are settled, a step or part is not ready and a question is not put to
the operator.

- **Properties** of `* Plan` say where the work is. Set `STATUS`
  (`planning`, `reviewing-plan`, `working`, `reviewing`, `handed-back` or
  `halted`), `SKILLS` (the skills the work runs under beyond this one),
  `BRANCHES` and the rest with `agent-plan set PLAN NAME VALUE...`, which
  replaces the whole value. Hooks file new worktrees, branches and pull
  requests; take one filed in the wrong plan out with `agent-plan unfile
  PLAN BRANCHES VALUE --reason 'It belongs to plan X.'`. `agent-plan own`
  says which thread may edit a worktree, as the `coordinate-subagents`
  skill says.
- **Goal**: the goal and what is not this change's job, and nothing of how
  the work went, since a fresh review reads it word for word. Write it
  whole with `agent-plan section PLAN Goal --text TEXT`. It holds text, no
  headings, and three lines, each starting with its label:
  - `Builds on:` what already does the job, or part of it (code, a skill
    section, a tool, an agent, another plan), and how this change extends
    it; or that nothing was found, and where the search looked. Search by
    what the thing does, not only by its name.
  - `Qualities:` each non-functional quality the change moves, with its
    budget and the command that measures it, or that none moves and why,
    as the `budget-the-qualities` skill says.
  - `Likely next changes:` one or two concrete changes expected after
    this one, which the design review checks would each be a local edit.
- **Steps**: each says what observable result marks it done. Load the
  `design` skill before writing them. Add one with `agent-plan step PLAN
  --title 'Add the run loop' --text 'Done when ...'` and change it with
  `agent-plan edit PLAN S1`. A step that cannot go on until a time is
  postponed with `agent-plan postpone PLAN S1 --until '2026-10-20 18:30'`.
- **Distribution**, in a plan split among sub-agents: an entry per part,
  added with `agent-plan part PLAN --title T --repo nix-config --branch
  main..run-loop --worktree DIR --text TEXT`.
- **Questions**: every question for the operator and every decision, as
  "Questions for the operator" says. A question reworded is a new one, the
  old dropped with `agent-plan decide --drop`. A suggestion rejected for a
  reason that will still hold, such as a constraint rather than a lack of
  time, is a decision too, so a later design review finds it instead of
  proposing it again.
- **Follow-ups**: as "Follow-ups" says.
- **Visuals**: the one copy of each change's diagrams, recordings and
  screenshots, which its pull request, review-guide, the demo digest and
  the brag sheet read. `agent-plan visual PLAN --branch B` adds one:
  - `--range BASE..TIP --diagram D1`, run in the change's worktree, copies
    a diagram the review kept as `holds` or `corrected`;
  - `--tape FILE --caption C` keeps a VHS tape's source;
  - `--url URL --caption C` keeps a screenshot's or recording's GitHub
    attachment URL, and `agent-plan visual PLAN V1 --url URL` gives entry
    V1 its recording's.

  A GIF or PNG is never committed: it lives only as the pull request's
  attachment.
- **References**: each URL the operator gave the work. Those in a prompt
  are added for you. When you are done with one, say what it was used for
  and which decisions it fed: `agent-plan reference PLAN URL --note 'The
  pstack principles; fed Q3, Q4.'`
- **Related**: links to other plans of the same work. `agent-plan related
  PLAN` lists candidates; link each, and any other plan you come across,
  that belongs to the work with
  `agent-plan link PLAN OTHER --why 'It splits the sync work out of this one.'`
- **Verification**: how the change is shown to work: each seam the tests
  cross, and what each cannot catch. Write it with `agent-plan section PLAN
  Verification --text TEXT`.

## The log

Only agent-tools' commands and hooks write the log.

- The commit that completes a step settles it: its message closes with a
  `Plan-Step` trailer naming the step, and the commit hook logs the
  step's `done` with the commit's revision.

  ```sh
  git -c commit.gpgsign=false commit -m 'Add the run loop' --trailer 'Plan-Step: S1'
  ```

  Several IDs are separated by spaces or commas; a part's are written
  `P1.S2`. The hook's reply names each `done` it logged, and each ID it
  logged nothing for with the reason; amend the commit to correct its
  trailer.
- A step no commit completes (a search, a measurement, a review) takes
  one call, with evidence you observed:
  `agent-plan log PLAN --item S3 --kind done --evidence 'go test ./... passes'`.
- A step dropped from the work gets an `abandoned` event, whose
  `--summary` gives the reason.
- `--kind observed` records a finding and settles nothing.
- An event about the whole plan names the plan's ID; about a part, the
  part's. `--role` is yours: `single`, `parent` or `subagent`.
- The hooks log each commit and push in the session's plan. A commit in a
  repository none of the plan's `WORKTREES` belongs to goes to a plan
  "Unplanned work in" that repository: give that plan a goal and steps, or
  say in your report which plan the work belongs to. One in a repository
  under `/tmp`, `/private/tmp` or `$TMPDIR` is logged nowhere.
- The review pipeline's events are the `review-change` skill's, and a
  signing hand-back's notification ID is the `signing-pass` skill's: pass
  `agent-plan sign-id` your `--plan PLAN`, since without it the session
  and worktree select the plan.
- A hand-back that leaves the operator a command to run names it:
  `agent-plan log PLAN --item P1 --kind handed-back --command 'git sign-pass
  -C WORKTREE --push' --dir WORKTREE`. The item waits on them until
  progress is logged for it, or until `agent-plan acknowledge PLAN EVENT
  --evidence TEXT` records the result you observed of that command, EVENT
  being the one `agent-plan waiting PLAN --json` gives.

`agent-plan status PLAN` lists what is unsettled, ready, waiting or
drifted, and each commit no step's event names. For each such commit that
completes a step, amend it to close with the step's `Plan-Step` trailer;
if it cannot be amended, log it with `--revision REF` in the worktree:
`done`, or `verified` with its evidence if the step is already VERIFIED.
Otherwise say why none does.

## Finding it again

After a compaction, a /clear, a resume or a hand-off, find the plan before
anything else, then read it, load the skills its `SKILLS` names, and run
`agent-plan status PLAN`:

- Claude Code names it when the session resumes, compacts or is cleared.
- Elsewhere, `agent-plan find` lists the plans that match this session or
  its linked worktree.
- A sub-agent's task names its plan and part.

Read a plan with the file-reading tool; for one section, list the headings
with `grep -n '^\*' PLAN` and read that range of lines. Claude Code refuses
a `sed` with a pattern address, such as `sed -n '/A/,/B/p'`, on a plan.

The brief the hooks add after a compaction or /clear spells out only the
decisions since the last hand-back or sign-pass and names the rest by ID;
the plan file holds the detail. Log each hand-back and sign-pass when it
happens: they are the checkpoints the brief counts from.

Only this host's plans, the files named for it, are yours to change. Work
that moves here from another host's plan gets a plan of this host, linked
to that one under Related.

## Across sessions

A `handed-back` event on the plan's ID says the plan is finished, and is
refused while a step is unsettled: settle each first, done, or abandoned
with its reason. A part's hand-back waits on the part's steps alone. When
you stop with steps still open, log no hand-back and leave the plan
`working`, so the next session finds it.

Told to go on with a plan another session left, join it before anything
else, then load the skills its `SKILLS` names, read it, and go on from
its ready steps:

```sh
agent-plan set PLAN SESSIONS CURRENT... HARNESS:ID
```

CURRENT is every session its `SESSIONS` names now, since `set` replaces
the whole list. A `halted` plan also takes `agent-plan set PLAN STATUS
working`. Claude Code joins the new session itself after a /clear.

A plan whose `* Plan` holds `CARRIED_TO` takes no new work: go on in the
plan that property names.

## Questions for the operator

Every question for the operator lives in the plan's Questions, with your
recommendation, and nowhere else:

```sh
agent-plan ask PLAN --question 'Keep the old flag?' --recommendation 'no, drop it' \
  --context 'Nothing reads it.' --alternative 'keep it' --after Q1 --priority A
```

`--priority A` puts it before the others, `C` after. In a message, give at
most the number of open questions: when a sub-agent reports, say only what
changed and add its new questions with `agent-plan ask`. The `questions`
skill presents them to the operator and records each answer with
`agent-plan decide`:

- In Claude Code, load it when the operator asks for the questions
  (`/questions` or in words).
- In Codex, load it when the operator asks for the questions (`$questions`
  or in words), and as soon as a question becomes askable while
  `request_user_input_async` is offered, which queues it without stopping
  the work.

`agent-plan decide PLAN Q1 --answer 'ANSWER'` settles a question in place;
`--supersedes Q2` marks the earlier decision this one replaces. Retro
proposals (`--kind retro`) are the `retro` skill's.

Ask the operator only about a one-way door (a force-push, deleted data, a
message sent outside, a migration, a stored format, a published interface)
or about product direction; only their answer settles such a question.
The `grill` skill is the exception: once the operator invokes it, every
open choice goes to them. Otherwise decide every other matter yourself,
and record each such reversible decision of your own in one step, already
decided, where the operator can reopen it:

```sh
agent-plan ask PLAN --question 'Keep the old flag?' --recommendation 'no, drop it' \
  --answer 'no, drop it: nothing reads it' --role R
```

List these decisions in the hand-back. A fact that a
command, a file, the docs or a sub-agent's lookup can establish is yours to
find; write what you found into the question it informs. Each question
holds one idea, worded so that "yes" accepts your recommendation, and the
most important comes first.

## Follow-ups

Record work found while doing an item that appears outside this change's
goal, keeping it separate from the change's steps:

```sh
agent-plan followup PLAN --title 'Guard accepts --draft=false' --found-in S1 \
  --context 'The guard reads only whether the flag is present.'
```

It is settled with `agent-plan log`, as a step is.

A test that fails only because the sandbox denies a path or a tool is a
papercut for the `retro` skill, not a follow-up. Read the failing helper
and its comment before filing one: a path it chose on purpose is no
defect.

Before each hand-back, including one without a commit, handle every open
follow-up for a work repository as below. A work repository is one the
operator or repository instructions explicitly identify as work; its
directory, visibility and the machine running the session do not establish
that. In a personal repository, recording the follow-up is enough.

- **Address:** if inspection shows the follow-up belongs to the current
  goal, add the needed step, implement and verify it on the appropriate
  branch, then log the follow-up `done` with that evidence.
  Keep unrelated work outside the branch even when the fix is small.
- **Dismiss:** if it is unnecessary or already resolved, log `abandoned`
  with the evidence.
- **Track:** search Linear for existing tracking. If an issue covers the
  work, log `done` with its URL and explain that tracking, not implementation,
  is complete. Otherwise prepare a ticket proposal with a title, problem,
  impact, acceptance criteria and the team or project when known. Ask for
  approval with `agent-plan ask`, one question per ticket, naming the F item
  in its context and not in `--after`, and log the question's Q ID on the
  follow-up. Present it through the `questions` skill before hand-back.

File a proposed ticket only with the operator's authorization covering
that ticket; an existing authorization for it in the session suffices.
Until they answer, the follow-up stays open and the hand-back names its Q
item. After confirming creation, log `done` on the follow-up with the issue
URL. If filing or duplicate search is unavailable or fails, keep it open and
report what remains. If the operator declines tracking, log `abandoned`
with their decision and reason, without claiming the underlying work was
unnecessary.

On resume, read the follow-up's log and the Q items it names before proposing
or filing again; after an uncertain creation result, check for the issue
before retrying. The hand-back names each follow-up's disposition and any
approval or filing still pending.

## Other hosts

The plans directory sits in the operator's notes repository, which the
operator alone commits, pushes and pulls: another host's plans are as old
here as that clone's last pull.

## Spikes

When running code is the quickest way to answer a design question, write
the question with `agent-plan ask` first, then answer it with throwaway code
on a local branch `spike/<slug>`, never pushed and never merged. Its answer
says what the spike showed and names the branch.
The real change is then written fresh under the plan.

## Claude Code's plan mode

A plan approved in plan mode is written into the session's plan's Goal
and Steps before the first edit, and its questions and decisions through
`agent-plan ask`.

## Plan and halt

If the operator asks you to plan, write the plan and stop: no edits outside the
plan's files, and no commits. Log `planned` for the plan's ID, run
`agent-plan set PLAN STATUS halted`, and report the plan's path with its
open questions. The session that builds it joins it as "Across sessions"
says.
