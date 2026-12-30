---
name: restack-branches
description: Amend or rewrite a branch that has dependent branches stacked on it, then rebase the children onto it. Use when a stacked pull request's base branch changes, when review feedback requires amending a parent commit, or when the whole stack must move onto an updated upstream.
---

# Restacking dependent branches

Rewriting a branch orphans every branch stacked on it. The children still point at
the *old* commits, so they must be replayed onto the new tip. `git rebase --onto`
needs each child's **fork point**, where it left the parent, as the exclusive
lower bound, which is why it has to be recorded before the parent is rewritten:
afterwards `git merge-base` no longer finds it.

## Procedure

Work in the parent branch's task worktree, never in the main checkout. In a
worktree made for this, and again after each checkout or rebase there, run
`agent-ops setup DIR` where agent-pr is installed: it runs the setup command
the operator configured for the repository, such as generating files it does
not commit. Write each loop below to a script file and run that file.

**1. Map the stack and keep a backup of every branch.** Stacks fork, so the
branches form a tree. For each branch, the deepest other branch that is its
ancestor (`git merge-base --is-ancestor`) is its parent; the branches no other
branch builds on are the fork tips. Record the fork point of every child of the
branch you are about to change, one per fork that starts there. If the
branches will be replayed one at a time (step 4), record every branch's fork
point on its own parent instead:

```bash
for c in <each child of the parent-branch>; do   # --onto needs these
  git update-ref "refs/fork-point/$c" "$(git merge-base "$c" <parent-branch>)"
done
for b in <every branch in the stack>; do
  git update-ref "refs/backup/$b" "$b"           # not a branch: --update-refs moves branches
done
```

Record them again before every later change to the parent.

**2. Confirm the parent is checked out, and make the change there.**

**3. Fold the change into the commit that owns it**, unsigned, as the
`signing-pass` skill's Commits says, and confirm `git rev-parse HEAD` moved.
An unchanged SHA means the commit failed: run nothing destructive until it
has landed.

**4. Replay each fork tip once.** `--update-refs` moves every branch between the
parent and the tip along with it, so a chain of many branches takes one rebase:

```bash
git -c commit.gpgsign=false rebase --update-refs --onto <parent-branch> refs/fork-point/<child> <fork-tip>
```

`<child>` is the branch on that fork directly above the parent. Forks that
start at the same parent each get their own rebase, each with its own child's
fork point. Always take it from the record, never from a parent tip remembered
from earlier: a tip from before an extra fixup on the parent leaves that fixup
in the range, and the rebase can replay it onto the new parent as a duplicate.

`--update-refs` silently skips a branch checked out in another worktree, such
as each PR's worktree during a review loop. When the stack's
branches are checked out elsewhere, replay them one at a time, bottom-up, each
in the worktree that has it, onto its own parent from its own recorded fork
point. Either way, check afterwards that every branch in the stack moved.

**5. Validate every branch independently.** First check that each branch differs
from its backup only in the files you meant to change, which catches a bad
conflict resolution anywhere in the replay:

```bash
for b in <every branch in the stack>; do
  echo "== $b"; git diff --name-only "refs/backup/$b" "$b"
done
```

A rebase that applies cleanly can still produce a broken tree, so check each
branch out, build and test it, and search it for unresolved `<<<<<<<`
markers.

**6. Hand over for the signing pass**, which also pushes, as one command that
names every fork tip, as the `signing-pass` skill's Handing over says.
Once everything is pushed, the backups can go:
`git for-each-ref --format='%(refname)' refs/backup/ refs/fork-point/ | xargs -n1 git update-ref -d`.

## Resolving conflicts in a restack

The parent's new content is `HEAD`/`--ours`; the child's commit being replayed is
`--theirs`. Two patterns recur:

- **The child re-adds something the parent removed.** If the parent deleted or
  relocated content deliberately, drop the child's copy — do not resurrect it
  because the conflict presented it.
- **Both added adjacent content.** Usually both belong: merge them, then
  re-read the result in full.

## Afterwards

Stacked pull requests keep their bases across the signing pass's push, but if the upstream
branch was deleted (merged), each base needs retargeting — the parent to the
default branch, children to the parent. That is a forge operation, so confirm
before doing it.
