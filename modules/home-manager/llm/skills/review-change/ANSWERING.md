# Answering a finding or thread

- Every fix is a fixup carrying trailers that name what it answers, in a
  review loop or not; the squash drops them with the fixup's message. They
  are the only trailers a fixup carries.

  ```sh
  git -c commit.gpgsign=false commit --fixup=<commit> \
    -m "<what it changes, why, and where to start reading>" \
    --trailer "Review-Thread: <thread URL>" \
    --trailer "Review-Bot: <bot>" \
    --trailer "Review-Round: <round>"
  ```

  These three answer a review bot's thread, in that bot's round; a person's
  thread takes `Review-Thread` alone. For a CI failure,
  `Review-Check: <check>` replaces all three. For a reviewer's finding,
  `Review-Finding: <round>.<id>` does, with the fresh review loop's round
  and the finding's `id`. A fixup that answers several items carries each
  one's trailers.
- A reply names commits by subject, never by SHA: the signing pass rewrites
  every SHA.
- **Public replies in a loop session:** a thread qualifies when its PR is
  open, in the checkout's repository and authored by the viewer; none of
  its comments are pending; and every comment is authored by the viewer or
  an account whose login matches a configured bot and whose `type` is `Bot`.
  Check every comment, regardless of the thread's label. Write one reply
  file per PR, containing only eligible threads
  (`agent-pr --help`): `=== thread THREAD OUTCOME`, with `resolve`
  appended when appropriate, then the reply. Once fixes are pushed,
  `agent-pr reply --from FILE --round N` posts the replies and logs each
  as `finding-settled`. It has no terminal mode.
- **Any other reply on an open PR in the checkout's repository:** write its body under
  the worktree and run `agent-pr draft-comment PR --thread THREAD
  --body-file FILE`. This appends to the viewer's pending review.
  Log the outcome separately with `agent-plan log PLAN --item ID --kind
  finding-settled --review N.THREAD --outcome OUTCOME --evidence TEXT`,
  where N is the review round.
  Hand over the PR URL for editing, deleting and submitting in GitHub's
  UI; resolving threads and re-requesting human reviewers are the
  operator's there too.
- **A proposed finding:** `agent-pr draft-comment PR --finding F
  --body-file FILE` anchors it from the PR's newest range record, whose
  head must match GitHub. Repeating it updates its linked pending comment,
  recreates a deleted comment, and refuses a submitted one. `agent-review
  show` reads its live body and state; a failed read shows `unknown`.
  Write the review summary in GitHub's submission UI. Drafting never submits.
- **After bot fixes and published replies:** a loop requests reviews on each moved
  head once CI is green, as the `review-loop` skill says. Outside a loop,
  hand over signing and pushing as `signing-pass` says, then the command
  `gh pr edit N --add-reviewer @copilot` for each PR that needs it.
  The review-requested timeline event confirms the request; the command's
  URL and an empty requested-reviewers list do not.
- **Then wait for requested reviews:** once the push and request are
  observed, run `agent-pr status PR...`, then `agent-pr wait reviews --timeout
  3600 PR...` in the background. Restart on exit 3 at most three times;
  report any other failure. On success, read `agent-pr threads PR` for each
  selected PR and triage new findings. Stop when each requested bot reviewed the current head
  without new findings, or after six rounds, handing back what remains.
