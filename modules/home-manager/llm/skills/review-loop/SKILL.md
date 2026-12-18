---
name: review-loop
description: Run launched review automation, with optional agent pushes on the operator's PRs, then hand back for signing.
disable-model-invocation: true
---

# Review loop

The operator starts this session with
`review-loop --harness claude|codex [--push] PR...`
(`claude-review-loop` selects Claude), which sets `PR_LOOP_SESSION=1`
and `PR_LOOP_PUSH`. Without `--push`, commit fixes locally and hand
over signing and pushing. With it, the launcher checks every PR's author
against the viewer; `agent-pr push` checks again before writing.
Never push to another person's PR.

This flow is for open PRs in the checkout's repository.
A loop session may request bot reviews and post public replies as the
`review-change` skill's Answering allows. Other answers go into the viewer's pending review with
`agent-pr draft-comment PR --thread THREAD --body-file FILE`.
The operator edits, deletes and submits it in GitHub's UI. Threads with pending
comments are excluded from the unresolved work list, so the loop does not answer
its own drafts.

Without `PR_LOOP_SESSION=1`, use the `pull-requests` skill for ordinary
PR assistance. Pending comments need no loop session.

Commit as the `signing-pass` skill says. Every write to GitHub goes through
`agent-pr`; when it stops a command, that is a decision for the operator, so
stop rather than route around it. On a PR that is ready for review, every
push, reply and review request also notifies its reviewers and code owners.

Every commit the loop makes is a fixup of one of the PR's own commits, one
per review item, with the trailers the `review-change` skill's Answering
gives. On a ready PR, `agent-pr push` takes nothing else. The signing pass
keeps the fixups until every PR of the stack is approved at its head; the
squash then folds them, leaving each PR only its atomic commits.

Never change Linear, post a top-level PR comment yourself, submit a review,
edit a PR, mark it ready for review, or merge. Put any of those you think
necessary in the hand-back. The one top-level comment the loop makes is a
bot's trigger, which `agent-pr request` posts and `agent-pr end` deletes.

## Scope

Each PR exists to deliver its Linear ticket. Its scope statement (Setup
below) is its goal statement, against which every proposed change is
measured as the `review-change` skill's goal statement says.

The decisions of the plan the PR was written under (Setup step 4) bind it
too. A thread asking for what one of them rejected is settled as the
`review-change` skill's Triage says, with that decision's reason as the
evidence: `rebut` where the reason shows the suggestion wrong for this
code, `defer` where it puts the work outside the PR's goal. The reply
restates the reason in words a reader of the PR alone follows. Where the
reason no longer holds, the thread is `needs-operator`: reopening a
settled decision is the operator's call.

## Setup

For another person's PR, read `agent-pr threads PR`, triage against its
description, draft answers as `review-change`'s Answering says, and hand
over its GitHub URL. The remaining setup, rounds and hand-back cover only
the selected viewer-authored PRs; pass their numbers to every command
taking PR targets.

1. `agent-pr stack` from each PR's branch. If any PR is outside the selection
   or `linear` is false, stop and ask. If its PRs chain by their bases but GitHub's stack (`github`) is
   null or leaves some out, run `agent-pr link` once with them, bottom first.
2. Write a scope statement per PR as the Goal of a part of the plan (the
   `plan-work` skill), each command titled with the PR's number and title:
   `agent-plan part PLAN --title '#12 Add the flag'` adds the part,
   `agent-plan new --parent PLAN --part P1 --title '#12 Add the flag'`
   makes its file, and `agent-plan section PLAN Goal --text TEXT --part P1`
   writes its Goal. It holds the goal
   from the PR description and its Linear ticket (read-only; the ticket ID
   is usually in the branch name, e.g. `agent-911` is `AGENT-911`), and
   what is explicitly not this PR's job, with the lines the `plan-work`
   skill's Goal defines.
3. Work on each PR's branch in a worktree at
   `<main checkout>/.claude/worktrees/<branch>`, made with `git task-worktree <branch> origin/<branch>`, or
   `git task-worktree <branch> <branch>` where a local branch of that name
   is at another commit, with `git config --worktree
   commit.gpgsign false` in it. In each new worktree run `agent-ops setup`,
   which runs the setup command the operator configured for the repository,
   such as generating files it does not commit. If a setup fails, stop and
   hand back its output.
4. Find the plan each PR was written under, any host's. In the PR's
   worktree, run `agent-plan commits --repo OWNER/NAME --revision OID` for
   each of the PR's own commits, its `fixup!` commits left out (`git log
   --format='%H %s' BASE..HEAD`), and keep the associations whose subject
   is the commit's own: a `fixup!` subject belongs to a review loop's plan.
   Each kept association's `plan` names the plan, and its `item` the step
   or part that made the commit, a part's starting with its ID (`P2`,
   `P2.S1`). Link it with `agent-plan link PLAN NAME --why '#12 was
   written under it'`, and read, before triage, its goal (`agent-plan goal
   NAME`, with `--part P2` for a part) and the decisions that bind the PR:
   for the plan, `agent-plan decisions NAME`; for a part, `agent-plan
   decisions NAME --all`, keeping the plan's own and that part's (IDs
   starting `P2.`).
   Scope above says how they bind it. A PR whose commits no plan logged
   has none. Keep each association's `session` too, this session's left
   out, for step 10 to message those AGENTS.md says you can reach; name
   the rest in the hand-back.
5. Read each PR's discussion with `agent-pr threads <number>`.

## Each round

Before starting or resuming a round, read `agent-pr threads PR --all` for
each selected PR. If any comment is pending, hand back its PR URL for the
operator to submit in GitHub before requesting another review. Otherwise
continue below.

At the start of the round, record every branch's tip, where the Review
step's range starts, and each child's fork point,
`git merge-base <child> <parent>`, which the restack needs once the parent
has changed. Bot threads already open on the PRs, such as Qodo's review on
opening, are answered before any bot is asked again: when `agent-pr status PR...`
shows a bot's `unansweredThreads`, the first round runs steps 4 to 10 and the
next one starts at step 1.

1. **CI.** `agent-pr wait ci PR`, run in the background or under Monitor
   (repeat while it exits 3); its `result` and exit code decide what
   follows, since `agent-pr ci` reports neither. If it exits 4
   (`noChecks`), CI never reported on a head, and no bot can be asked until
   it does: stop and say so in the hand-back. If the result is `cancelled`,
   or `failedOnBase` with checks in its `cancelled` list, a check's latest
   run never finished, and `agent-pr request` refuses
   until the operator reruns it or waives it with `--accept-failure`: stop
   and name the check in the hand-back. For every failure whose
   `onBase` is not `failed`, read the log its `logs` command prints, or,
   for a check with no `logs` (one outside GitHub Actions), what its `url`
   shows, and either
   fix it or show it is not the PR's doing (a flaky test, an infrastructure
   fault). Waiving a failure is the operator's decision: put the evidence in
   the hand-back with `agent-pr request --accept-failure CHECK PR` for them.
   While CI has failures of the PR's own, they are the round's only work:
   skip to step 5.
2. **Request reviews.** `agent-pr request PR...`, after the first green CI on a
   head and after every push once CI is green. It asks each configured bot
   that has not reviewed the head and was not asked already, drafts
   included, once every thread the bot started has an answer. Then
   `agent-pr wait reviews PR...` (repeat while it exits 3); reviews take 5 to 15
   minutes.
3. **Status.** `agent-pr status PR...`. Check the stop conditions below.
4. **Triage.** `agent-pr threads <number>` lists unresolved threads without
   pending comments. Use `review-change`'s Answering to choose a public
   reply or pending draft for each thread.
   Also read each bot review submitted since the last
   round, with `gh-read pr view <number> --json reviews`, each review's
   `author`, `submittedAt` and `body` (plain `gh` cannot reach GitHub from
   the sandbox; in Codex, where gh-read has no login, the `github_pr_view`
   MCP tool with `repo` and `number`):
   a review is the parent of its inline threads, and its body can hold a
   finding no thread carries, such as Copilot's "previously missed issue"
   in a later round. Decide each thread's outcome, and each finding
   in a body, as the `review-change` skill's Triage says, against the code.
   A body finding has no thread to reply in or resolve: a fix is a fixup
   like any other, and its outcome goes in the hand-back. Draft answers
   ineligible for public replies into the pending review and log each
   outcome with `agent-plan log --kind finding-settled`, as the
   `review-change` skill says. Leave submission, resolving those threads
   and re-requesting their reviewers to the operator's GitHub UI.
5. **Fix.** One fixup per review item or CI failure, in the PR's worktree,
   with the relevant tests and linters run, and a drafted public reply
   per eligible thread
   in the format `agent-pr reply --from` reads. A reply is read by people
   who have never seen the loop: it links other threads by URL and commits
   by subject, as the `review-change` skill says, and `agent-pr reply`
   refuses one naming a thread's ID or key, a plan ID or the loop's own
   terms.
6. **Verify fixes** as the `review-change` skill's Fresh review loop says,
   using the PR's stable review item and remaining allowance across bot
   rounds. The delta is from the branch's tip at round start to the branch.
   At the review allowance limit, hand back unresolved findings and
   unverified fixes before pushing them. The goal statement is the
   PR's scope statement, its part's Goal (`--plan PLAN --part P1`), and
   the items are the threads and checks the
   fixups answer. A selected `compat` review
   also takes `--description FILE`, the PR's
   description as it stands. A finding still standing goes out with the
   push and into the hand-back.
7. **Restack**, bottom-up:
   `git -c commit.gpgsign=false rebase --onto <parent-branch> <child's recorded fork point> <branch>`
   for each child, resolving conflicts as the `restack-branches` skill says,
   with its tests run again.
8. **Push**, only with `PR_LOOP_PUSH=1`. Otherwise hand back the local
   fixes for signing and pushing before answering that they are fixed.
   Run `agent-pr push BRANCH...`, bottom up, as the `signing-pass`
   skill says a stack is pushed. A rebased branch no longer contains its
   head on GitHub, so name that head: `--lease BRANCH=SHA`, the `remoteOid`
   `agent-pr stack` shows. If GitHub moved underneath it, stop.
9. **Reply and resolve**, after the push so replies can cite pushed
   commits: `agent-pr reply --from <file> --round N` for each PR's drafted
   eligible public replies, N this round's number, which answer and resolve threads as
   their outcomes say and log each as `finding-settled`.
10. **Tell the authors.** Send each session Setup step 4 kept at most one
    message, naming the PR and what the loop needs from it or did to its
    branch. Read its answer next round, without waiting for it.

## Stop conditions

Stop and hand back when any of these holds:

- Every bot has reviewed every head, Copilot's verdict is `approval`, and no
  bot thread is open except deferred and `needs-operator` ones.
- Copilot's verdict on a head is `closer-look` with no new comments: it is
  handing over to a person.
- Every bot reviewed every head without new comments, no review body holds
  a finding not yet triaged, and the only open threads are deferred or
  need the operator.
- `agent-pr` stopped a push, CI keeps failing after two rounds spent on it,
  or a CI failure was shown not to be the PR's doing.
- A bot reopens a problem already fixed twice on the same thread.
- Six rounds have run.

## Hand-back

1. Keep the task worktrees through the signing pass and its verification,
   as the `coordinate-subagents` skill's Hand back and After the push say.
2. Report, for each PR:
   - each bot's verdict;
   - CI state and any failures for the operator to accept;
   - the commits added;
   - threads by outcome, with links, and people's threads with their
     proposed or drafted answers;
   - review findings per round: fixed, rebutted, and any left standing;
   - each authoring session the loop could not message, with its
     `session` as `agent-plan commits` printed it.

   Also list the Linear changes and follow-up tickets you propose but did
   not make.
3. Refresh Setup step 1's stack check before `agent-pr sign-check` on the
   top branch: the rehearsal covers the whole connected stack. It squashes
   unsigned in a throwaway worktree and checks each PR retains its own
   commits and unchanged files. Report a refusal for the operator to decide.
   On success, hand over the signing pass as the `signing-pass`
   skill's Handing over says, naming the stack's top branch.
4. `agent-pr end PR...` deletes the loop's trigger comments. Link the pending
   review for the operator to submit in GitHub; no agent command submits it.
5. Log each PR's part done, `agent-plan log PLAN --item P1 --kind done`,
   so `agent-plan status` no longer lists it as ready to start.
