# Someone else's pull request

`agent-review OWNER/NAME#N` (or N for origin's), run from a clone of that
repository, fetches the pull request into the clone as
`refs/pr-review/N/head` and `refs/pr-review/N/base`, so the clone's agent
settings apply. Run anywhere else, or in a clone whose git config names a
program, it fetches into a clone of its own under
`$XDG_CACHE_HOME/pr-review/OWNER/NAME/N/`, with no settings. It reviews
`merge-base..head` with the same reviewers, whose headless Claude
reviewers run its tests in their own checkouts with the host's network
allow list; it refreshes the pull request's threads too. A run takes
minutes: wait for it to finish before you stop or report. Propose
comments with `agent-pr draft-comment PR --finding F
--body-file FILE`; the operator edits and submits them in GitHub.

1. The plan's goal is ours, never the pull request's text: "review
   OWNER/NAME#N at its head for the operator; propose comments only".
   agent-review writes the reviewer's goal statement itself; `--plan PLAN`
   adds ours.
2. For its tests, where this clone's settings hold test suites or named
   checks, run red-check once agent-review has fetched, in a checkout of
   this clone, and settle the findings with its evidence:
   - Fetched into this clone: `git merge-base refs/pr-review/N/base
     refs/pr-review/N/head` prints MERGE_BASE, then `git red-check
     MERGE_BASE..refs/pr-review/N/head > red-check.json`. Where the clone's
     settings hold named checks, the first review refuses without this
     evidence: run it again with `--red-check FILE`, FILE the absolute path.
     With test suites alone, pass it to a targeted follow-up, within the
     same review allowance, only for a question the evidence leaves
     unanswered.
   - Fetched into its own: `git fetch
     $XDG_CACHE_HOME/pr-review/OWNER/NAME/N/clone refs/pr-review/head
     refs/pr-review/base`, a local read the sandbox allows, then
     `git red-check MERGE_BASE..FETCH_HEAD > red-check.json`. agent-review
     takes no `--red-check` here.
3. Triage only proposes. Each finding's outcome is `propose`, `rebut`,
   `duplicate-of` (with `--target`) or `needs-operator`: never fix, push,
   publish or resolve on someone else's pull request. Write a proposed
   finding's reason as the comment the operator would post.
4. Record each outcome with `agent-review settle OWNER/NAME#N FINDING
   OUTCOME [--target X] [--reason-file F]`. The pull request's range
   record, `$XDG_STATE_HOME/agent-tools/reviews/ranges/BASE..HEAD.org` by
   full commit IDs, is the one record of them, every round's, and `agent-review show
   OWNER/NAME#N` prints it with the threads. The plan's log gets only the
   round and the counts: `agent-plan log PLAN --item ID --kind reviewed
   --summary 'round 1: 5 findings, 3 proposed'`.
5. A review of the same head adds a round to its record; a new head is a
   new record, whose reviewers are given the last one's findings.
