---
name: plan-work
description: Keep a plan file and its event log for a change with agent-plan - where plans live, their format and item IDs, what to log and when, finding a plan again after a compaction, a resume or a hand-off, carrying what a session leaves open to the next plan and picking that up in a fresh session, and planning without acting when the operator asks only for a plan. Use before starting any change, when picking one up again, before handing back, and whenever the operator asks for a plan.
---

# Plans

Every change has a plan: files made by `agent-plan new` side by side in the
plans directory, `<time>-<slug>.<host>.org`, a
`<time>-<slug>.<host>.<part>.org` per sub-agent's part, and
`<time>-<slug>.<host>.log.org`, `<time>` being when it was made, as
`YYYYMMDDHHMMSS`; plans named `YYYY-MM-DD-<slug>` are read alike. A plan
covers one session's work: you work from it and keep it true, and what
you leave open goes on in the next plan, as "Carrying and picking up"
says.

At plan creation, meaningful progress, a settled decision, and hand-back,
load the `plan-mirrors` skill to update the session’s hosted plan view.

## Making one

```sh
agent-plan new --title 'Add the run loop' --slug add-run-loop \
  --repo owner/name --branch main..add-run-loop
```

It prints the plan's file (`plan`, the PLAN every other command takes), its
ID and its log. The worktree and, in Claude Code, the session are recorded
from where it runs; pass `--worktree` and `--session HARNESS:ID` otherwise.
`--template NAME` starts the plan with the entries of each `**` section
of template `NAME`: the `playbooks` skill says which to pick. A file
`templates/NAME.org` the operator keeps in the plans' repository
overrides the built-in template of that name.

A plan belongs to a workstream, the line of work it is part of (such as
the agent tooling), named in its `WORKSTREAM` property. `new` takes the
workstream of the plan whose branch the new one continues;
`--workstream NAME` names it, from `agent-plan workstream list`. A line of
work no workstream covers gets one with `agent-plan workstream new
--title T --summary S`, the summary saying what the work covers; its file
is the operator's to edit afterwards.

A sub-agent given part `P1` of a plan makes its own file beside the parent's
and logs to the same log:

```sh
agent-plan new --parent PLAN --part P1 --title 'Add the run loop flag' --branch add-run-loop..run-loop-flag
```

## The plan file

The plan file holds what is intended and decided now; the log holds what
happened. A branch built, reviewed, signed or pushed, a pull request
opened, a report accepted, a hand-back: each is a log event, never plan
text. Never write a dated section, a status or progress entry or a
hand-off section into a plan; `agent-plan brief PLAN` is the hand-off. A
plan file holds `* Plan` with the sections below; `agent-plan status`
lists any other heading, an entry
without its ID and a question without a question's keyword as structure
drift. Report any drift in your hand-back, and never ask to delete or
rewrite the operator's sections to silence it, nor log their history
afresh: the log records events as they happen.

Change a plan file only through `agent-plan`, never with a file-editing
tool or the shell: the guard refuses those writes, Claude Code's sandbox
denies the shell's writes to the plans directory, and every `agent-plan`
command refuses a change that would add structure drift and writes
nothing. Each section below names its command. Text (`--text`) may span
lines but holds no line Org reads as a heading, a drawer, a planning line
or a `#+` keyword other than a block's. The guard refuses an
`agent-plan` line whose arguments hold code, such as a backtick, or Org's
`=code=` markup after a space or line break, since Claude Code would run it
in the sandbox, where it
fails; the refusal names what it found. Write such text to a file under
`$TMPDIR` and pass `--text-file FILE` in place of `--text`, or of
`--context` on `ask` and `followup`; in a value with no file form, such
as `--summary` or `--question`, write code as Org's `~verbatim~`. A change
no command makes goes in your report for the operator.

- Before `#+title`, a plan's own file holds a property drawer with its
  `ID`, a UUID: the file is an org-roam node, which Related links name. A
  part's file has none. Every item ID below, the plan's own included, is
  a `CUSTOM_ID`; plans with item IDs in `ID` are read alike.
- `* Plan`, whose properties say where the work is: `CUSTOM_ID` (the
  plan's ID), `HOST`,
  `REPOSITORIES`, `BRANCHES` (`base..branch`), `WORKTREES`, `SESSIONS`
  (`harness:id`), `HARNESS`, `STATUS` (`planning`, `reviewing-plan`,
  `working`, `reviewing`, `handed-back` or `halted`), `PULL_REQUESTS`,
  `PIPELINE` (`full` or `opted-out:<reason>`), `SKILLS` (the skills the
  work runs under beyond this one, such as `coordinate-subagents` or
  `review-loop`), `WORKSTREAM` (an `id:` link to the plan's workstream,
  in the plan's file alone), once `agent-plan own` sets one,
  `OWNERS` (`worktree=agent`), and on a plan `agent-plan carry` made or
  carried from, `CARRIED_FROM` or `CARRIED_TO`, the other plan's name.
  For `own --agent`, use the literal `main` for the session's main
  thread, or the ID returned by the harness when spawning a sub-agent; in
  Codex, where spawning returns only a task name, the ID the
  `coordinate-subagents` skill says how to learn.
  This selects the thread allowed to edit the worktree; `--harness`
  identifies the tool running the session, and `--session` associates a
  conversation with the plan. Hand ownership back to `main` only after
  the delegated agent has stopped.
  Lists are separated by spaces.
  `agent-plan set PLAN NAME VALUE... [--part P1]` sets each of them but
  `CUSTOM_ID`, `HOST`, `PIPELINE` and `OWNERS`, as `agent-plan set PLAN STATUS
  working` or `agent-plan set PLAN SKILLS coordinate-subagents`.
  `WORKTREES`, `BRANCHES`, `PULL_REQUESTS` and `OWNERS` follow the log, as
  step keywords do: `agent-plan set PLAN BRANCHES main..loop [--part P1]`
  logs the whole new value; `agent-plan status` lists a value the log does
  not give, and a References entry it does not hold, as property drift.
  `agent-plan set PLAN WORKSTREAM NAME` assigns or reassigns an existing
  plan to a workstream by slug, name or file from `workstream list`;
  omit NAME to clear it. It applies to the whole plan, without `--part`.
  Its first WORKSTREAM property event starts tracking that value; older
  assignments remain readable without one. Repeating an assignment to
  the same workstream preserves its label and adds no further event.
  If a hook or an agent filed a worktree, branch or pull request in the
  wrong plan, take that one value out with `agent-plan unfile PLAN
  BRANCHES VALUE --reason 'It belongs to plan X.' [--part P1]`, which logs
  the new value with the reason.
- `** Goal`: the goal and what is not this change's job, and nothing of how
  the work went. It is the fresh review's goal statement, word for word:
  `agent-plan goal PLAN [--part P1]` prints it. It holds text, no
  headings, and these three lines, each starting a line with its label;
  `agent-plan section` refuses a plan's or a part's Goal without any one:
  - `Builds on:` what already does the job, or part of it (code, a skill
    section, a tool, an agent, another plan), and how this change extends
    it; or that nothing was found, and where the search looked. Search by
    what the thing does, not only by its name.
  - `Qualities:` each non-functional quality the change moves, with its
    budget and the command that measures it, or that none moves and why,
    as the `budget-the-qualities` skill says.
  - `Likely next changes:` one or two concrete changes expected after
    this one, not speculation, which the design review of the plan checks
    would each be a local edit.

  Write it whole with
  `agent-plan section PLAN Goal --text TEXT [--part P1]`. Load the
  `design` skill before writing the steps: its principles and checks are
  what the design review checks them against.
- `** Steps`: `*** TODO <step>` headings with `:CUSTOM_ID: S1`, `S2`…; a part's
  are `P1.S1`, `P1.S2`… Each says what observable result marks it done,
  which its `verified` evidence then shows. Add one with
  `agent-plan step PLAN --title 'Add the run loop' --text 'Done when ...'
  [--after S1]... [--part P1]`, which gives it the next ID; change its title
  or text with `agent-plan edit PLAN S1 [--title T] [--text TEXT]`. A step
  that waits on another item, including one that must run after an
  earlier step, lists it in `:AFTER:`: `--after` when adding it, or
  `agent-plan after PLAN S2 S1` (`--clear` for none) later. A heading with
  `:ORDERED: t` the operator wrote orders the steps under it too.
  `agent-plan status` lists the steps ready
  now. A step or part that cannot go on until a time is postponed with
  `agent-plan postpone PLAN S1 --until '2026-10-20 18:30'`, which keeps it
  out of the ready lists and the agenda until then; `--clear` undoes it.
- `** Distribution`, in a plan split among sub-agents: a `*** TODO <part>`
  heading per part with `:CUSTOM_ID: P1`…, its repository, branch, base and
  worktree, and what it does. Add one with `agent-plan part PLAN --title T
  --repo nix-config --branch main..run-loop --worktree DIR --text TEXT
  [--after P1]...`, which gives it the next ID and starts its text with
  where it works, and change it with `agent-plan edit` and `after` as a
  step.
- `** Questions`: every question for the operator and every decision, each with
  `:CUSTOM_ID: Q1`, `Q2`… (`P1.Q1` in a part's file), written by `agent-plan ask`
  as "Questions for the operator" says. An open one is `ASK`; a
  settled one stays where it is, `DECIDED` with its `:ANSWER:`, or
  `DROPPED`, or `SUPERSEDED` by the decision whose `:SUPERSEDES:` names
  it. A decision is always such a question, settled in place and never
  renumbered, moved or given an ID of another kind; a question reworded is
  a new question, the old one dropped with `agent-plan decide --drop`.
  `agent-plan decisions PLAN --all` lists the decisions. A suggestion
  rejected for a reason that will still hold, such as a constraint rather
  than a lack of time, is a decision too, with that reason, so a later
  design review finds it instead of proposing it again.
- `** Follow-ups`: work found while doing an item but outside this
  change's job, each with `:CUSTOM_ID: F1`, `F2`… and the `:FOUND_IN:` item, as
  "Follow-ups" says.
- `** Visuals`, in a plan's own file once it has one: the one copy of each
  change's diagrams, recordings and screenshots, which its pull request,
  review-guide, the demo digest and the brag sheet read. Each entry has
  `:CUSTOM_ID: V1`, `V2`…, its caption as its title and the `:BRANCH:` it
  shows; its pull request is the one `PULL_REQUESTS` holds for that
  branch. `agent-plan visual` writes them, adding the section with the
  first, and running it again with the same visual changes nothing:
  - `agent-plan visual PLAN --branch B --range BASE..TIP --diagram D1
    [--caption C]`, run in the change's worktree, copies a diagram the
    review kept as `holds` or `corrected`, with its range and Mermaid;
  - `--branch B --tape FILE --caption C` keeps a VHS tape's source;
  - `--branch B --url URL --caption C` keeps a screenshot's or
    recording's GitHub attachment URL alone, and `agent-plan visual PLAN
    V1 --url URL` gives entry V1 its recording's.

  A GIF or PNG is never committed: it lives only as the pull request's
  attachment.
- `** References`: each URL the operator gave the work, one entry each with
  `:URL:`, and a note of what it was used for and which decisions (Q IDs)
  it fed. In Claude Code and Codex every URL in their prompts is added
  with no note; add one they give otherwise with
  `agent-plan reference PLAN URL`. When you
  are done with a reference, write its note:
  `agent-plan reference PLAN URL --note 'The pstack principles; fed Q3, Q4.'`
- `** Related`: an org-roam link to each related plan, one line each with
  why it is related, so the operator's org-roam graph shows how the work
  connects. Hard evidence links itself as agent-plan records it: a branch
  or pull request both plans name, an item one takes over (the other plan's
  name and the item's ID on one line of text), a commit both log.
  `agent-plan related PLAN` lists those and the softer candidates; link a
  candidate, or any plan you come across, that belongs to the same work:
  `agent-plan link PLAN OTHER --why 'It splits the sync work out of this one.'`
  One direction is enough; org-roam shows the backlink. A plan in the old
  form has no file-level `ID` and cannot be linked to. `agent-plan status`
  lists a link that names no file in the plans' repository.
- `** Verification`: how the change is shown to work: each seam the tests
  cross, and what each cannot catch. It holds text, no headings: write it
  with `agent-plan section PLAN Verification --text TEXT [--part P1]`.

The `#+TODO:` lines `agent-plan new` writes define the keywords; Emacs and
`agent-plan` both read them. The ID patterns
(`S`, `P`, `Q`, `F`, with an optional `P<n>.` prefix) are what Emacs's
plan views select entries by.

A question or a part that cannot start before others are settled lists
their IDs in `:AFTER:`, separated by spaces (through `agent-plan ask
--after`, `step --after` or `part --after`, and `agent-plan after` once
written): a question is settled once its keyword is a
done one, a part or step once `done`, `verified`, `abandoned` or
`carried` is logged for it. Until then the question is not put to the
operator and the part is not ready.

An ID is never reused or renumbered, along every plan the work was carried
through, except while another host's claim waits, as "Carrying and picking
up" says: a carried item keeps its ID, and a new one continues past the
highest of them. A step dropped from the work keeps its ID and gets an
`abandoned` event, whose `--summary` gives the reason. Change only your own plan file, in the
same step as what it describes: a new step (through `agent-plan step`), a
decision (`agent-plan ask` or `decide`), a moved base (`agent-plan set`).

## The log

The log is append-only, and only agent-tools' commands and hooks write
it, each its own events: `agent-plan log` those you log, `step` and
`new --template` a step's `planned`, the hooks `committed` and `pushed`,
and `agent-pr push` and `open` their own `pushed`. The guard denies any
other write. Once agent-plan has appended to a log, a log changed
another way refuses every further append, though it is still read,
until the operator reseals it (`agent-plan reseal`).

```sh
agent-plan log PLAN --item S1 --kind started
agent-plan log PLAN --item S1 --kind done --revision HEAD --evidence 'go test ./... passes'
agent-plan log PLAN --item S1 --kind verified --evidence 'red-check: fails-as-asserted'
```

- Log `started`, `done` and `verified` for every step, each as it
  happens: `started` before the step's work, `done` with its evidence
  once it is done, never in a batch after the commit. `verified` names
  evidence you observed, never one you expect.
- Use `observed` with a summary or evidence to record a finding without
  moving execution state, clearing a pending command or checkpoint, or
  refreshing a stale step. It leaves heading keywords unchanged.
- `log` writes a step's or part's heading keyword from its log
  (`STARTED`, `DONE`, `VERIFIED`, `ABANDONED`, `CARRIED`, with `CLOSED`
  as Org writes it); never change those keywords by hand. When it cannot, the
  event is still logged, its output says why, and `agent-plan status`
  lists the item under keyword drift.
- A hook after each shell call logs `committed` for every commit and
  `pushed` for every push, and adds new worktrees, branches and pull
  requests to the plan's properties, in the plan of the session, else of
  the linked worktree it ran in, never of the repository's main checkout;
  `agent-plan log` refuses both. The session's plan takes a commit only
  where its `WORKTREES` name a worktree of the commit's repository (the
  same git common dir). A commit in a repository under `/tmp`,
  `/private/tmp` or `$TMPDIR` is logged nowhere. Any other commit goes to
  a plan "Unplanned work in" its repository, made where there is none,
  which names the worktree, and the session too when the session had no
  plan; give it a goal and steps, or say in your report which plan the
  work belongs to. Which step a commit completes stays yours to log.
- For a step completed by a commit, run `log --revision REF` in its
  worktree. It resolves the full commit ID, the commit's identity in any
  repository, and derives the subject; `--kind done` and `verified` take
  it. Its `REPOSITORY` is a label: origin's GitHub owner/name, else
  `local/` and the base name of the repository's main checkout, the same
  from each of its worktrees, each character an owner/name does not take
  replaced by `-`. Matching a commit by its revision ignores the label;
  `status` compares it when a linked plan's done event names a fixup's
  target, where two different labels do not match and an empty one
  matches any. A supplied `--commit` must match that subject. The commit
  hook records the same exact identity for the plan or part.
  `--commit SUBJECT` alone is a subject-only record, useful for existing
  logs but not exact navigation.
- `git sign-pass` records private rewrite aliases before clearing its
  pending state, including fixups that become one commit. If it cannot
  record them, it warns on stderr and the pass still succeeds; the
  associations then name the unsigned commits. Other rebases
  have no automatic alias capture. No plan metadata enters commit messages.
- `agent-plan commits [PLAN] [--repo OWNER/NAME] [--revision FULL-OID]
  [--item ID]` prints exact associations as JSON: owning file and item,
  repository label, original revision, resolved revision and subject,
  and the session whose hook logged the commit, with its harness where
  the plan's or its part's SESSIONS give one, and a Claude session's `name`, its
  SendMessage address, while it runs on this host. Without PLAN it searches every readable host's plans; `--item` requires
  PLAN. Associations and rewrite aliases match by object ID, whatever
  label they carry, so `--revision` ignores `--repo`; without
  `--revision`, `--repo` leaves out only associations labelled with
  another repository. Aliases are read from all logs even when PLAN is
  given. An old or intermediate revision matches its resolved commit,
  possibly several associations. Subject-only records are unresolved;
  conflicting or cyclic aliases are refused. Only this host's located plan
  receives rewrite events; mirrored logs stay read-only.
- `agent-plan resolve-commit --revision FULL-OID [--repo OWNER/NAME]`
  resolves an old raw commit link through the same aliases even without
  an association. Its JSON holds the `--repo` given, original revision and
  resolved revision; an unknown revision stays unchanged.
- An event about the whole plan names the plan's ID; about a part, the
  part's.
- `--role` is yours: `single`, `parent` or `subagent`.
- Which model and effort to start a sub-agent with is the
  `coordinate-subagents` skill's "Model and effort".
- A hand-back that leaves the operator a command to run names it:
  `agent-plan log PLAN --item P1 --kind handed-back --command 'git sign-pass
  -C WORKTREE --push' --dir WORKTREE`. The item waits on them, shown in
  `agent-plan waiting PLAN`, until progress is logged for it or
  `agent-plan acknowledge PLAN EVENT --evidence TEXT` records the observed
  result of that exact handoff. Take EVENT from `waiting --json`.
  Acknowledgement derives the item, executes no command and leaves its
  execution state unchanged. A retry returns the existing acknowledgement;
  it never settles a newer command. A sandbox cannot name a hand-back.
- `agent-plan audit --json` reads every host's local plans without syncing
  or writing. Its diagnostics separate supported legacy form, invalid
  historical reference summaries, real drift and unreadable plans. Of
  this host's plans it also warns on a working or planning plan once
  every branch has its own pull request or hand-back and all are merged
  (`finished-open`), and on a question with no kind whose title starts
  "Retro:" or "Add a review check", the retro skill's titles, in a plan
  not carried on (`unmarked-retro`), each with the command that settles
  it; a retro proposal titled otherwise is not caught. A plan with
  a branch it cannot judge (no clone, no branch, a git failure) is
  `merge-undetermined`, which names why and carries no command. Exit 0
  means the scan completed, including findings; an enumeration failure
  exits nonzero. Inspect drift with `agent-plan status PLAN`; a current
  property assignment belongs through `set`. Report historical findings
  without rewriting their events.
- The review pipeline's events are the `review-change` skill's.
- When you know the plan for a signing hand-back, mint its notification ID
  with `agent-plan sign-id --plan PLAN --branch BRANCH`. `--plan` chooses
  the notification log; `--worktree` and `--base` still name where the pass
  runs and what it signs. Without `--plan`, selection uses the session and
  worktree.

`agent-plan status PLAN` lists the unsettled steps (neither done,
verified, abandoned nor carried), those done but not `verified`, those
carried, the parts ready to start, the steps ready now, what still
waits on an `:AFTER:` item, keyword, property and structure drift, steps
started with nothing logged for a day, and commits no `done` event names
(a `fixup!`, `amend!` or `squash!` commit counts as itself or as the one
it names, which a plan this one links under Related or was carried from
may record instead, by a done event whose `REPOSITORY` label is the
fixup's or is empty on either). Log
`done` with `--revision REF` in the worktree for each listed commit that
completes a step, or say why none does. A legacy subject-only event can
still be accounted for with `--commit SUBJECT`.

## Finding it again

After a compaction, a /clear, a resume or a hand-off, find the plan before
anything else, then read it, load the skills its `SKILLS` names, and run
`agent-plan status PLAN`:

- Claude Code names it when the session resumes, compacts or is cleared;
  after /clear, the plan the work was last carried to.
- Given a line that runs `agent-plan pickup`, the plan it names, as
  "Carrying and picking up" says.
- Elsewhere, `agent-plan find` lists the plans that match this session,
  or the linked worktree it runs in or that worktree's branch, never a
  repository's main checkout; `--session`, `--worktree` or `--branch` matches the
  one given instead.
- A sub-agent's task names its plan and part.

Read a plan with the file-reading tool; for one section, list the headings
with `grep -n '^\*' PLAN` and read that range of lines. Claude Code refuses
a `sed` with a pattern address, such as `sed -n '/A/,/B/p'`, on a plan.

After a compaction the hooks also add the plan's brief: its goal,
decisions, ready steps and parts, questions for the operator, steps done but not
verified, open follow-ups, and a line on any structure drift, which "The
plan file" says what to do about. `agent-plan brief PLAN` prints it any
time.
Claude Code adds `agent-plan brief PLAN --resume` after a compaction or
/clear instead: it spells out only the decisions since the last hand-back or
sign-pass and names the rest by ID, so the plan file holds the detail.
Log each hand-back and sign-pass when it happens: they are the checkpoints
the brief counts from, and where the status line suggests /clear to the
operator when the context is large or its cache cold.

Only this host's plans, the files named for it, are yours to change; another
host's beside them are read-only here, and `agent-plan` refuses to write
them. To go on with one here, pick it up, as "Carrying and picking up"
says.

## Carrying and picking up

A plan covers one session's work. Before you hand back, settle every
step: done, verified, abandoned with its reason, or carried. A
`handed-back` event on the plan's ID is refused while a step is
unsettled, and names it; a part's hand-back waits on the part's steps
alone. Before carrying, run the review stages over this session's
commits and log the hand-back step done, so only the work left moves.
Then carry it to the next session:

```sh
agent-plan carry PLAN --template NAME
```

It moves every unsettled step, open follow-up and open question, under
the same IDs, to a new plan with this one's title, goal, branches,
workstream, pull requests and skills, and settles each here as
`CARRIED`, the questions `DROPPED`. A step done but not verified stays
here, to be verified here, and the new plan's brief names it.
`--template` is the template this plan started from: the new plan takes
the steps it marks `:STAGE: review` under fresh IDs, waiting on the
carried steps, its own review stages for the rest of the work. A part's
sub-agent settles or hands back its steps first. Run again, carry
finishes a run that stopped and otherwise changes nothing. The carried
plan then takes no new work, only its hand-back and events about the
items it kept. Give the operator the `prompt` carry prints, word for
word: a line to paste into a fresh session in a new terminal tab, which
takes the work from there.

Given such a line, run it before anything else:

```sh
agent-plan pickup PLAN
```

It adds this session to the plan, sets it working, and prints the skills
to load, the open follow-ups and the plan's brief, with the decisions
made before the carry and the steps left to verify in the plan carried
from. Load those skills, read the plan, and go on
from its ready steps. A plan halted after planning is picked up as it
stands, without a carry.

Another host's plan X is picked up the same way, and claimed: pickup
takes X's open work into a plan Z of this host carried from X, picks Z
up, and last logs a `claimed` event on Z, writing nothing of X's; a Z
without one is half-made, and the next pickup of X finishes it. It names
X's branches origin lacks, which stay on X's host, or says it could not
check. X's host settles X
to Z at its next sync, pickup or carry of X, as a carry would, and that
carry then refuses, naming Z; work logged in X
since the claim first becomes a question in X. Until then, `status` and
`brief` on either host show the claim. Meanwhile X and Z each give new
items their own next IDs, so one ID can name different items in each:
neither pickup nor settling copies X's over Z's, and X's stays open in X
after settling, for you to move into Z by hand. `agent-plan withdraw Z` takes the
claim back while X is unsettled; once X is settled to Z, picking Z up on
X's host moves the work back.

## Questions for the operator

Every question for the operator lives in the plan's Questions, with your
recommendation, and nowhere else. Write each with `agent-plan ask`, which
gives it the next ID and the form `agent-plan questions` reads:

```sh
agent-plan ask PLAN --question 'Keep the old flag?' --recommendation 'no, drop it' \
  --context 'Nothing reads it.' --alternative 'keep it' --after Q1 --priority A
```

`--part P1` puts it in that part's file; `--priority A` puts it before the
others, `C` after. Never restate open questions in a message: when a
sub-agent reports, say only what changed, add its new questions with
`agent-plan ask`, and at most give their number. The `questions` skill
presents them to the operator and records each answer with
`agent-plan decide`:

- In Claude Code the operator runs `/questions`. The skill cannot be loaded
  by the model there; when the operator asks for the questions in other
  words, read `~/.claude/skills/questions/SKILL.md` and do as it says.
- In Codex, load it when the operator asks for the questions (`$questions`
  or in words), and as soon as a question becomes askable while
  `request_user_input_async` is offered, which queues it without stopping
  the work.

Retro proposals (`--kind retro`) are the `retro` skill's: /retro presents
them, and /questions leaves them out.

`agent-plan decide PLAN Q1 --answer 'ANSWER'` settles a question in place
and logs `decided`; `--supersedes Q2` marks the earlier decision this one
replaces.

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

It becomes a `TODO` under Follow-ups with the next `F` ID (`--part P1`
for a part's file), and its keyword then follows `agent-plan log` as a
step's does. `agent-plan status` lists those still open, and `carry`
moves them to the next plan, still follow-ups.

A test that fails only because the sandbox denies a path or a tool is a
papercut for the `retro` skill, not a follow-up. Read the failing helper
and its comment before filing one: a path it chose on purpose is no
defect.

Before each hand-back, including one without a commit, handle every open
follow-up for a work repository as below. A work repository is one the
operator or repository instructions explicitly identify as work; its
directory, visibility and the machine running the session do not establish
that. Personal repositories keep the capture-only workflow above.

- **Address:** if inspection shows the follow-up belongs to the current
  goal, add the needed step, implement and verify it on the appropriate
  branch, then log the follow-up `done` and `verified` with that evidence.
  Keep unrelated work outside the branch even when the fix is small.
- **Dismiss:** if it is unnecessary or already resolved, log `abandoned`
  with the evidence. Keep the item and its reason in the record.
- **Track:** search Linear for existing tracking. If an issue covers the
  work, log `done` with its URL and explain that tracking, not implementation,
  is complete. Otherwise prepare a ticket proposal with a title, problem,
  impact, acceptance criteria and the team or project when known. Record
  an approval question through "Questions for the operator", naming the
  F item in its context, and log the question's Q ID on the follow-up.
  Present it through the `questions` skill before hand-back; it must be
  askable while the follow-up is open, so do not set `--after` to that F item.
  Group proposals for presentation, with a separate decision per ticket.

File a proposed ticket only with the operator's authorization covering
that ticket; an existing authorization for it in the session suffices.
After confirming creation, log
`done` on the follow-up with the issue URL. Keep a proposal awaiting an
answer open, naming its Q item in the hand-back. If filing or duplicate
search is unavailable or fails, keep it open and report what remains;
a prepared proposal is not a filed ticket. If the operator declines
tracking, log `abandoned` with their decision and reason, without claiming
the underlying work was unnecessary.

On resume, read the follow-up's log and the Q items it names before proposing
or filing again; after an uncertain creation result, check for the issue
before retrying. Recording the follow-up alone does not handle it: the
hand-back names each disposition and any approval or filing still pending.

## Other hosts

Plans reach every host through the notes repository around the plans
directory: a watcher outside the session commits and pushes this host's
files a few seconds after one changes, and `find`, `status` and `new` pull
first. Never commit, push or pull there yourself; `agent-plan sync` is the
watcher's and `agent-plan reseal` is the operator's, and the guard denies
both. A log refused as changed stays as it is: name it in your report.

## Spikes

When running code is the quickest way to answer a design question, write
the question with `agent-plan ask` first, then answer it with throwaway code
on a local branch `spike/<slug>`, never pushed and never merged. Settle
the question as "Questions for the operator" says, its answer saying what
the spike showed and naming the branch.
The real change is then written fresh under the plan; the spike's code is
not carried into it.

## Claude Code's plan mode

A plan approved in plan mode is written into the session's plan's Goal
and Steps, with `agent-plan section` and `agent-plan step`, before the
first edit, and its questions and decisions through `agent-plan ask`.

## Plan and halt

If the operator asks you to plan, write the plan and stop: no edits outside the
plan's files, and no commits. Log `planned` for the plan's ID, run
`agent-plan set PLAN STATUS halted`, and report the plan's path with its
open questions and the line that picks it up, `agent-plan pickup PLAN`.
The session that builds it picks it up as it stands; a halted plan is not
carried.

## The pipeline

The plan is the first step of the `review-change` skill's pipeline, which
runs the rest and records each stage here.
