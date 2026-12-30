---
name: pull-requests
description: Inspect, open, describe and answer pull requests, and prepare operator readiness or merge handoffs. Use for ordinary PR assistance, before `agent-pr open`, `gh pr create` or `gh pr edit`, before writing a PR title or description, and before replying in review threads.
---

# Pull requests

## Inspection and operator handoff

Use `agent-pr list --repo OWNER/NAME` to read every open PR, including drafts
and fork branches, without a checkout. `agent-pr` has no tool for
`reply THREAD`, `ready` or `merge`: a loop answers bot threads through a
reply file; readiness and merging stay with the operator.
`agent-pr draft-comment` adds pending comments without submitting.

From a checkout of the repository, `agent-pr threads PR` reads discussion
without changing review records, and `agent-pr merge-preview PR` the remote
PRs, heads, destination, draft, CI and review states the operator's merge
would use. Preserve an `UNKNOWN` state as unknown in the report.

For an individual PR or the top of a stack, hand over `agent-pr ready PR`
to mark its drafts ready, or `agent-pr merge PR` to merge, plain and on a
line of its own, since each confirms on the operator's terminal. Report
GitHub's returned status; `pending` and `enqueued` do not mean merged.
`agent-pr merge` refuses a head still holding `fixup!`, `amend!` or
`squash!` commits until the squash (the `signing-pass` skill's Handing
over).

## Opening

- Open every pull request as a draft. Marking it ready for review notifies
  its code owners, and is the operator's call.
- When `agent-pr publication-status <branch>` names the step `open`, as the
  `signing-pass` skill's Handing over says, use `agent-pr open`, which
  pushes a branch GitHub does not have yet, unsigned, and opens the pull
  request:

  ```sh
  agent-pr open --title "Say what changed" --body-file description.md feature
  ```

  The base is the default branch, or with `--base` the branch of an open
  pull request of the operator's that this one stacks on, whose GitHub stack
  open adds it to; when it cannot, `unstacked` in its output says why and
  which `agent-pr link` stacks it later. Later commits reach GitHub through
  the `signing-pass` skill's pass.
- After every push to a pull request, watch its CI as the `signing-pass`
  skill's "After a push" says.

## The description

- Describe the change as it stands, as if the diff had always looked this
  way: no history of how it got there, no list of review follow-ups, and no
  line numbers, line counts or commit counts, all of which go stale. Stack
  position and links to other pull requests are fine.
- Explain the approach, not each file in turn; the diff already gives that
  tour. A validation section names only what was checked that a reviewer
  cannot see from CI, never a lint, format, typecheck or codegen run.
- When a commit is cut into chunks (the `signing-pass` skill's Chunks for
  review), the description opens by asking reviewers to read the commits
  in order: each `fixup!` is the next chunk of the commit it names or, when
  its message ends in `Review-*` trailers, a review or CI fix that overrides
  earlier chunks; all are folded in once approved. Say both from the start.
- Under `## Weak spots, assumptions and decisions`, point reviewers, and
  the review bots that read the description, at what deserves their doubt,
  one line per item; a small change may have a single item:
  - the weakest places in the change: a rough edge, the part hardest to get
    right, the code you are least sure of, each by file or function, with
    why;
  - the assumptions it rests on, about callers, data, the environment or
    another system's behaviour, each with what goes wrong if it does not
    hold;
  - each decision this pull request's code rests on, from the questions
    its plan settled, as the choice and an alternative a reviewer could
    argue for;
  - each spec or doc the change keeps true, the why summarized and the
    commit whose body holds it named by short SHA, as the
    `docs-and-comments` skill's "Keep contracts true" says.

  An item that review settled leaves the section or is restated as it now
  stands.
- Under `## Rollout and reverting`, say how the change reaches its users
  (behind which flag, in what deploy order), how to tell once it is out
  that it works (the metric or log line to watch, and what a bad reading
  looks like), whether it is easy to back out (a two-way door) or not (a
  one-way door: a migration, a stored format, a published interface), what
  it could break if it is wrong, and what reverting its commits leaves
  behind: data written in a new format, settings people made for it, state
  on other hosts. A compat review refuses a description without this
  section.
- Under `## Qualities`, only when the change moves a quality its plan's
  Goal budgets, give each one's budget and its numbers before and after,
  copied from the plan's log, with the command that measured them; with
  no quality moved, leave the section out.
- Under `## Out of scope`, list the work the change leaves for later by
  its tickets' keys, a few words each, from the plan's follow-ups tracked
  as the `plan-work` skill's "Follow-ups" says. Write an item out in full
  only where the work has no tracker, as in a personal repository. With
  nothing left for later, leave the section out.
- Under `## Visuals`, give reviewers a picture of what the change does or
  how its parts fit, the one that serves the operator reading the change
  locally too:
  - how parts call each other, the order things happen in, or the states
    something moves through: a diagram from the review's diagram pass, as
    the `review-change` skill's Diagrams says. Take a diagram `agent-review
    show BASE..TIP` gives the verdict `holds` or `corrected`, BASE..TIP
    being the `range` the review printed, also where it was given a
    BRANCH, and paste its `mermaid` into a `mermaid` code block, which
    GitHub renders.
  - whenever a user of the program could see the change, what they see:
    for a command-line program, a recording made with VHS
    (https://github.com/charmbracelet/vhs) from a `.tape` file; for a
    screen or page, a screenshot.
  - otherwise, a fenced block of the output `git red-check` keeps for the
    change's tests: the run that fails without the change, then the run
    that passes with it, local paths such as `/var/folders/` cut out,
    since `agent-pr open` refuses a body that names one.

  Record each diagram, tape and screenshot in the plan with
  `agent-plan visual`, as the `plan-work` skill's Visuals says; the test
  runs live in the description alone.
  GitHub takes an image into a description only through its web editor:
  for a recording or a screenshot, make the file, write the line saying
  what it shows, and name the file in the hand-back for the operator to
  attach. Leave the section out only when none of these can be made, such
  as for a wording change with no test, and say why in the hand-back.
- Write it as the `docs-and-comments` skill's "Write plainly" says.
- Write for a reader who has never seen the tools that made the change:
  link a review thread by its URL, a commit by its short SHA and a ticket by
  its key, and keep plan IDs, loop terms, local paths and session IDs to
  yourself. `agent-pr`, the guard and the signing pass refuse text naming
  them, commit messages included.

## Review threads

Answer review comments in their threads, never as new top-level comments.
On any open PR in the checkout repository, `agent-pr threads` reads them, and the
`review-change` skill says how to settle each one and who posts its answer.
A reply is written for the same reader as the description.

## People

Before naming or referring to a reviewer, author or code owner, read the
name and pronouns their GitHub profile lists, with the `github_profile`
tool. A null field means none is listed: use their `@LOGIN` and they/them.
