---
name: pull-requests
description: Inspect, open, describe and answer pull requests, and prepare operator readiness or merge handoffs. Use for ordinary PR assistance, before `agent-pr open`, `gh pr create` or `gh pr edit`, before writing a PR title or description, and before replying in review threads.
---

# Pull requests

## Inspection and operator handoff

Use `agent-pr list --repo OWNER/NAME` to read every open PR, including drafts
and fork branches, without a checkout. In Codex use `agent_pr_list` on the
`agent_ops` server. Its other `agent_pr_X` tools run `agent-pr X`, dashes
as underscores, and `agent_pr_reply` runs `reply --from`. It has none for
`reply THREAD`, `resolve`, `ready` or `merge`: a loop resolves bot threads
through a reply file's `resolve` header; readiness and merging stay with
the operator. `agent_pr_draft_comment` adds pending comments without submitting.

From a checkout of the repository, `agent-pr threads PR` reads discussion
without changing review records. `agent-pr publication-status BRANCH` reads
what remains to publish a branch; `complete` means publication is complete.
Use `agent-pr merge-preview PR` for the remote PRs, heads, destination,
draft, CI and review states the operator's merge would use. Preserve an
`UNKNOWN` state as unknown in the report.

For an individual PR or the top of a stack, hand over `agent-pr ready PR`
to mark its drafts ready, or `agent-pr merge PR` to merge. Each shows its
selection on the operator's terminal for confirmation and rechecks it
before writing, so hand it over plain, on a line of its own: a `!` line
has no terminal. Readiness can notify reviewers; merging is irreversible.
The merge request pins the top head; lower heads can still change between
the final read and GitHub's asynchronous merge. Report GitHub's returned
status; `pending` and `enqueued` do not mean merged. `agent-pr merge`
refuses a head still holding `fixup!`, `amend!` or `squash!` commits until
the squash (the `signing-pass` skill's Handing over).

The operator launches `review-loop [--push]` for review automation;
`--push` permits agent pushes only on their own PRs. Ordinary inspection,
pending comments and publication need no loop session.

## Opening

- Open every pull request as a draft. Marking it ready for review notifies
  its code owners, and is the operator's call.
- `agent-pr publication-status <branch>` says whether publication needs
  opening its PR, the operator's signing pass or push, or is complete; take the
  step it names.
- Open one with `agent-pr open`, which pushes a branch GitHub does not have
  yet through the GitHub API, unsigned, or takes one GitHub already has at
  the local tip with signatures verified against the operator's protected
  global signing identity, and opens the pull request as a draft:

  ```sh
  agent-pr open --title "Say what changed" --body-file description.md feature
  ```

  The base is the default branch, or with `--base` the branch of an open
  pull request of the operator's that this one stacks on, whose GitHub stack
  open adds it to; when it cannot, `unstacked` in its output says why and
  which `agent-pr link` stacks it later. It refuses a branch that already
  heads an open pull request, a branch GitHub has at another commit or with
  commits whose signatures do not prove that identity, and a branch that contains a remote
  branch its base lacks; later commits reach GitHub through the
  `signing-pass` skill's pass.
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
  earlier chunks; all are folded in once approved. Say both from the start,
  so no push makes it untrue.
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
    its plan settled, as the choice and an alternative the question
    recorded, so a reviewer can argue for that alternative;
  - each spec or doc the change keeps true, the why summarized and the
    commit whose body holds it named by short SHA, as the
    `docs-and-comments` skill's "Keep contracts true" says.

  Write each as the change stands: an alternative is one not taken, never a
  step tried, and an item that review settled leaves the section or is
  restated as it now stands. How the change reaches users and what backing
  it out does go under `## Rollout and reverting`, and what was checked
  goes in the validation section.
- Under `## Rollout and reverting`, say how the change reaches its users
  (behind which flag, in what deploy order), how to tell once it is out
  that it works (the metric or log line to watch, and what a bad reading
  looks like), whether it is easy to back out (a two-way door) or not (a
  one-way door: a migration, a stored format, a published interface), what
  it could break if it is wrong, and what reverting its commits leaves
  behind: data written in a new format, settings people made for it, state
  on other hosts. A compat review (the `review-change` skill's focused
  reviews) checks this section against the code, and refuses a description
  without it.
- Under `## Qualities`, only when the change moves a quality its plan's
  Goal budgets, give each one's budget and its numbers before and after,
  copied from the plan's log, with the command that measured them; with
  no quality moved, leave the section out.
- Under `## Out of scope`, list the work the change leaves for later by
  its tickets' keys, a few words each, from the plan's follow-ups tracked
  as the `plan-work` skill's "Follow-ups" says: the tracker holds that work.
  Write an item out in full only where the work has no tracker, as in a
  personal repository, whose follow-ups that section only captures; add a
  ticket still awaiting approval by its key once it is filed. With
  nothing left for later, leave the section out.
- Under `## Visuals`, give reviewers a picture of what the change does or
  how its parts fit, the one that serves the operator reading the change
  locally too:
  - how parts call each other, the order things happen in, or the states
    something moves through: a diagram from the review's diagram pass,
    which runs whenever the `review-change` skill's Diagrams says, and
    which review-guide shows the operator. Take a diagram `agent-review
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
  `agent-plan visual`, as the `plan-work` skill's Visuals says, once
  each: when the operator has attached a tape's recording, give the
  tape's entry that URL rather than adding an entry for it. The demo
  digest shows a diagram and links an entry's URL. The test runs live in
  the description alone.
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
name and pronouns their GitHub profile lists, which only the GraphQL API
returns. `gh-read` runs this query, written exactly so, and no other
`gh api` call:

```sh
gh-read api graphql -f query='query{user(login:"LOGIN"){name pronouns}}'
```

In Codex, the `agent_ops` server's `github_profile` tool reads them.
A null field means none is listed: use their `@LOGIN` and they/them.
