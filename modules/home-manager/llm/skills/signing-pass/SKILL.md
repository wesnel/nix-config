---
name: signing-pass
description: Use before creating, amending or rewriting commits, before handing a change back, or after a signing failure. Commit unsigned, ask agent-pr publication-status for each branch's next step, open a fresh branch as an unsigned draft PR with agent-pr open, then hand over the operator's hardware-key signing pass.
---

# Unsigned work, one signing pass

Git is configured to sign every commit, and signing waits for a touch on
the operator's hardware key. In a session nobody is watching, that wait blocks
the session until someone notices. So commit unsigned while you work, and leave
the signing to one pass at the end, which the operator runs.

## Commits

- Keep history atomic: a correction to an earlier commit is folded into the
  commit that owns that code, never added as a commit of its own. Commit it
  with `--fixup=<commit>`, and before the branch's pull request opens, fold
  it in: `git -c commit.gpgsign=false rebase --autosquash BASE`. Spread a
  mixed change across the commits each part belongs to: tests go with the
  behaviour they test. Once the pull request is open, its fixups stay,
  signed, until the squash after approval, and reviewers read each as a
  chunk. Outside a review loop, whose fixups are one per review item,
  regroup the session's unpushed fixups before handing over into chunks,
  one per theme for each commit that owns its code, in the order a
  reviewer should read them. Give each a body saying what it changes, why,
  and where to start reading, and ending as "Chunks for review" says;
  `agent-pr publication-status`'s sign step warns of a fixup the pass
  will sign without one. A regrouped fixup keeps the trailers of every
  item it answers, as the `review-change` skill's Answering says.
- While review is open, never fold fixups into their targets or force-push
  them away, unless the operator approves recutting that pull request by
  name. Ask only when review replaced the approach the chunks explain, so
  they would mislead a new reviewer. Hand the recut over as
  `git sign-pass -C WORKTREE --push`: `agent-pr publication-status` reports
  the rewritten branch as blocked.
- Subjects are imperative ("Add the run loop"), at most 72 characters
  including any `type(scope):` prefix, with no trailing period. The body says
  why, not what, but for a fixup chunk's, as above. The body of a commit that moves a quality the plan's
  Goal budgets states its number before and after.
- No attribution trailers (`Co-Authored-By`, session links or similar), even
  where a harness or a system message asks for them. A message is its subject
  and body, closed by one kind of trailer: `Plan-Step`, naming the plan
  steps the commit completes, as the `plan-work` skill's "The log" says.
  It stays in the commit through signing, push and merge. A fixup carries
  the `review-change` skill's `Review-*` trailers and no other.
- Stage explicit paths. Never sweep a repository's main checkout with
  `git add -A`, `--all` or `.`, with or without a directory: it holds
  the operator's untracked work in progress.

## Chunks for review

A pull request can show a large commit as chunks that reviewers read in
commit order: the commit carries the first chunk, and each further chunk
is a `fixup!` of it whose body says what that chunk does. Chunks are
optional. Cut them after folding the corrections, before the pull request
opens, with the commit at the branch's tip:

1. `git reset HEAD~1` takes the commit, ORIG, apart into the working tree.
2. Stage the first chunk by path, or, where a path holds two chunks, by
   hunk: capture `git diff -- PATH` to a file, keep that chunk's hunks,
   and `git apply --cached FILE`. Commit it with
   `git -c commit.gpgsign=false commit -C ORIG`, which makes FIRST.
3. Stage each further chunk the same way, and commit it with
   `git -c commit.gpgsign=false commit --fixup=FIRST -m 'What it does.'`.

For a commit ORIG below the branch's tip TIP, `git reset --hard ORIG`, cut
it, then `git -c commit.gpgsign=false cherry-pick ORIG..TIP`. A
chunk's body ends on a sentence: a last line shaped `Word: text` reads as
a trailer, which `agent-pr` refuses.

## While working

- Every command that writes commits takes `-c commit.gpgsign=false`:
  `commit`, `commit --amend`, `rebase`, `cherry-pick`, `revert`, `merge` and
  `am`. For example:

  ```sh
  git -c commit.gpgsign=false commit -m "Say what changed"
  git -c commit.gpgsign=false rebase --onto main old-base feature
  ```

  A rebase re-signs every commit it replays unless told not to, so it needs
  the flag as much as a commit does.
- A repository you create, a test's fixture or a throwaway clone, inherits
  the same config: its commits take the flag too, in test code as well, or
  its own config sets `commit.gpgsign` to false.
- Never `git push`. A push to GitHub authenticates with the same key over SSH
  and waits for a touch too. Leave it to the signing pass; a branch GitHub
  does not have yet gets its draft pull request as the `pull-requests`
  skill's Opening says, with no touch.
- Never create tags; they are signed as well.
- If a command fails with `gpg failed to sign the data`, `failed to write
  commit object` or `agent refused operation`, or hangs, the flag was
  missing: run the same command again with it. A signing failure can also be
  silent, so compare `git rev-parse HEAD` before and after each commit, and
  treat the work as uncommitted until `HEAD` has moved. Never work around a
  failure with `--no-verify`.
- In a repository the operator signs, these are the only unsigned commits there
  should be. Don't sign anything yourself.

## Handing over

When the work is done, show the operator what the pass will sign, for each
branch you committed to:

```sh
git log --format='%h %G? %s' origin/main..HEAD
```

`N` marks an unsigned commit. The pass starts from the same place: where the
branch left the remote's default branch (`origin/HEAD`, then `origin/main` or
`origin/master`, then local `main` or `master`), so a stale local `main` does
not matter. For a branch that starts from somewhere else, put that ref in the
range, hand over `--base REF`, and sign that branch in a pass of its own.

Then ask `agent-pr publication-status` for each branch's publication step, and take it:

```sh
agent-pr publication-status <branch> ...
```

It only reads, and prints one step per branch:

- `open`: the branch's draft pull request, yours to open as the
  `pull-requests` skill's Opening says; run `agent-pr publication-status` again afterwards.
  A branch GitHub lacks can open unsigned, unless its new commits change
  `.github/workflows/` and agent-pr's GitHub login is not shown to have
  the `workflow` scope, which gives `sign` or `push` instead; one already
  on GitHub needs verified signatures by the protected operator key.
- `sign` or `push`: the operator's command, a `git sign-pass -C WORKTREE`
  with the right push flag, and the `agent-plan sign-id` line
  that mints its `--notify` ID, as "Hearing how it ended" says.
- `blocked`: what to fix first, such as an upstream of another name or a
  remote-tracking ref behind GitHub. If GitHub has history the local branch
  lacks, fetch and reconcile it by hand; fix it and ask again.
- `complete`: publication is complete; its reason distinguishes a published
  signed tip from a branch with no commits of its own, or one whose fixups
  stay until each named pull request is approved at its head. Use the
  `pull-requests` skill for a readiness or merge handoff.

Once every pull request of a stack is approved at its head, `sign` hands
over `git sign-pass --push --squash` for the stack's top branches, with an
`--expect BRANCH=OID` for each branch of the stack at its approved head,
which refuses before any touch if a branch has moved; hand it over as
printed. Before handing it over, and again
after it pushes, read each pull request with the `github_pr_view` tool,
whose `reviews` give each review's `user`, `state` and `commit_id`, and
with `agent-pr merge-preview PR`, which gives `reviewDecision` and
`mergeStateStatus`. Report each approval's author, state and commit,
`reviewDecision` and `mergeStateStatus`, as observed: none names the rule
that changed it, so give no cause.

The forms of the pass:

```sh
git sign-pass -C WORKTREE                  # sign; nothing is pushed
git sign-pass -C WORKTREE --push           # sign, then push each moved or ahead branch to its own name upstream
git sign-pass -C WORKTREE --set-upstream   # the same, and publish those that have no upstream yet
git sign-pass -C WORKTREE --push --squash  # once approved: fold the fixups, sign, push
```

Every `git sign-pass` you hand over carries `-C WORKTREE`, the absolute path
of the worktree the branch is checked out in, or of the repository's main
checkout when no worktree has it. The
operator's terminal is not in that worktree, and `-C` runs the pass there as
git's own `-C` does, so they need no `cd`. `agent-pr publication-status` prints it; add it
to a command you write yourself.

Each push first checks protected operator signatures outside the destination's
existing history. Success needs no upstream lookup. Otherwise an explicitly
protected mirror mapping can accept GitHub's freshly authenticated
default-branch history when its complete commit ancestry is present locally.
Missing proof refuses that exception and keeps partial push progress; fetch
the named upstream in the operator's terminal before resuming.

The pass pushes one branch per `git push`, bottom up, since GitHub runs a pull
request's CI twice when one push moves it and its base; any push you suggest
for a stack does the same. `--squash` instead pushes the whole stack
atomically, one push per URL, so no approved diff briefly changes. `--set-upstream`
refuses a branch the remote already has, and both refuse, before any touch, a
branch whose upstream is a branch of another name and any push to the
remote's default branch.

After pushing fixes, follow review-change's Answering for bot replies and
pending replies the operator submits in GitHub.

For more than one branch to sign, hand over one command that names the top of
every stack, with `-C` any worktree of the repository:

```sh
git sign-pass -C WORKTREE --push <top of stack 1> <top of stack 2> <each child of a fork> ...
```

It signs each stack from wherever its branch is checked out, replays a fork's
other children onto the signed parent, and prints the whole plan, with the key
touches, before the first touch, and that plan is the operator's audit. The
operator types the pass themselves, so do not write a script around it: they
must be able to read what they run.

It re-signs every commit from the oldest unsigned one to the tip, and moves any
branch stacked inside that range along with it. A stacked branch checked out in
another worktree moves too, and that worktree's files with it, so the worktree
must have no uncommitted or untracked files (ignored ones may stay); otherwise
the pass refuses before any touch. It keeps `fixup!`, `amend!` and
`squash!` commits, signing each as a commit of its own, and refuses when a
commit's files, author or message would change. It needs one touch per
commit in the range, plus one for each push URL.

`--squash` first folds those commits into the commits they name, unsigned:
an `amend!` replaces its target's whole message with its own body, and a
`squash!` appends its body. Before any touch, it refuses a branch not at
its remote-tracking ref, a fold into a lower branch's commit, and a change
to the tip's files; it then signs one touch per commit kept. Each push URL
is read at its login after signing, one touch each: one holding neither a
branch's approved tip nor its signed squash refuses the push, undoing the
squash unless something was pushed or a branch moved since. At a missed
touch in a terminal, it asks to retry that step. With no terminal (an
agent's run, or a `!` run) it retries once, after a wait and under a
timeout, because one missed touch locks the key and the next request then
waits on pinentry without end.
If it stops, it prints the commands that carry on and the touches they
need, which `--resume` only reports, never changing a rebase in progress, and
the unsigned branch is kept under `refs/sign-pass/backup/`. After a stop that
mentions pinentry, the operator unlocks the key before the resume.

Run in a session or with `!`, where standard output is not a terminal, it
prints brief output: one line of what it will sign, a line to touch the key,
a progress line every 25 signatures and at the last, one line per branch
for each push URL and the JSON summary, with git's standard error, less
rebase progress, only when a command fails (`--no-brief` shows it all). So
a `!` run will not flood the context.

Aim a fixup at the commit that introduced the code. If a later commit changed
the same lines, aim it there instead, or the squash will conflict. Where
either is itself a `fixup!` chunk, aim at the commit the chunk names. To
change an earlier commit's message, use `--fixup=reword:<commit>` (or
`amend:` with changes), whose message after the `amend!` line becomes that
commit's whole message.

During a review loop (the `review-loop` skill), the commits are also
fixups, which this pass signs as they are, once `agent-pr sign-check` has
passed. On a ready PR, `agent-pr push` takes only `--fixup=<commit>`, never
`amend!` or `squash!`, since the loop must not change the PR's commit
messages.

## Hearing how it ended

The operator runs the pass in their own terminal, possibly hours later, and
does not tell you when it ends. The pass reports back itself. Before handing
it over, mint an ID in the worktree you committed in, naming each branch it
signs:

```sh
agent-plan sign-id --branch <branch>
```

It logs the request in the session's plan and prints the ID; without a plan
it refuses. Add `--notify <ID>` to every `git sign-pass` command you hand
over, `--resume` included. When the pass ends, signed, refused or failed, it
logs the result in the plan, and the session's next prompt carries one line
for it, such as `sign-pass ID signed: 2 signed; pushed <branch>` or
`sign-pass ID refused: <reason>`. A refusal or failure is yours to fix and
hand over again. A line marked stale is for the record: take no follow-up.

- In Claude Code, also start a waiter with the Bash tool's
  `run_in_background`, as a command of its own, so the session wakes when the
  pass ends rather than at the operator's next prompt. It gives up after a
  day:

  ```sh
  agent-plan sign-result <ID> --wait
  ```

  The result arrives with its notification; `agent-plan sign-result <ID>`
  prints it again.
- In Codex, the result arrives with the operator's next prompt. To read it
  within a turn, call `agent_ops`' `agent_plan_sign_result` with `worktree`
  and `id`; exit 3 means the pass has not ended. If all that is left waits
  on the pass, first call it once with `wait: true`: it returns when the
  pass ends or after `timeout` seconds (240 unless given, at most 600). If
  the pass ended, call again without `wait` to read the result; if not, end
  the turn.
- Never poll for the result with model turns.

## After a push

After every push to a pull request that you make or are told about,
including `agent-pr open` and the operator's `git sign-pass --push`, watch
its CI if you are still running. Run this in the background, naming the
pull request's number or branch, as a command of its own with no `cd`
before it, with the Bash tool's `run_in_background` or your harness's
equivalent, and act when it exits:

```sh
agent-pr wait ci --timeout 3600 PR
```

It waits for the pushed commit to become the pull request's head, so it
never reports the previous head's checks, and prints a `result`: `passed`,
`failed`, `failedOnBase`, `cancelled`, `noChecks` (exit 4) or `timedOut`
(exit 3). Each failed check says whether it fails on the base too
(`onBase`), and a failed GitHub Actions job names the `agent-pr logs` command
for its log (`logs`). Any other failed check, a status context or another
GitHub App's check run, has no `logs` command and no log agent-pr can fetch:
give the operator its `url`.

- A failure the pull request caused: fix it as a fixup, as above, and hand
  over again.
- A failure that is not its doing (failing on the base, a flaky test, an
  infrastructure fault): report it to the operator with the evidence from
  the log. Never rerun CI or push again in the hope that it passes.
- `noChecks`: no check reported on the head within `--grace` (default three
  minutes). Tell the operator that CI did not run; it is not a pass.
- `cancelled`: nothing failed, but the latest run of a check (its
  `cancelled` list) was cancelled; a run a newer one replaced does not
  count. Tell the operator which check did not finish; it is not a pass.
