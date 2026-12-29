<!-- markdown-toc start - Don't edit this section. Run M-x markdown-toc-refresh-toc -->
**Table of Contents**

- [directory structure](#directory-structure)
- [adding new systems](#adding-new-systems)
    - [secrets](#secrets)
        - [add the machine's age key to sops config](#add-the-machines-age-key-to-sops-config)
        - [update keys with new host](#update-keys-with-new-host)
- [coding agents](#coding-agents)
    - [what nix sets up](#what-nix-sets-up)
    - [committing: unsigned work, one signing pass](#committing-unsigned-work-one-signing-pass)
    - [the review loop](#the-review-loop)
        - [starting a loop](#starting-a-loop)
        - [after the loop](#after-the-loop)
        - [what the wrapper adds](#what-the-wrapper-adds)
    - [MCP servers](#mcp-servers)
- [replacing the devbox](#replacing-the-devbox)
- [updating systems](#updating-systems)
    - [nixOS](#nixos)
    - [nix-darwin](#nix-darwin)
    - [home-manager](#home-manager)
    - [devbox](#devbox)
- [troubleshooting](#troubleshooting)
    - [nixOS](#nixos-1)
        - [stale lockfiles in `.gnupg/public-keys.d/` cause gpg to hang](#stale-lockfiles-in-gnupgpublic-keysd-cause-gpg-to-hang)
        - [error with `command-not-found` helper function](#error-with-command-not-found-helper-function)
    - [macOS](#macos)
        - [`$PATH` gets mangled](#path-gets-mangled)

<!-- markdown-toc end -->
# directory structure

```
.
├── machines
│  ├── nixos
│  │  └── nixOS system configurations
│  └── darwin
│     └── darwin system configurations
├── modules
│  ├── nixos
│  │  └── opinionated nixOS configuration modules
│  ├── home-manager
│  │  └── opinionated home-manager configuration modules
│  └── darwin
│     └── opinionated darwin configuration modules
├── overlays
│  └── packages built here, including agent-tools (see coding agents)
├── flake.lock
├── flake.nix <-- main entrypoint
├── LICENSE.txt
└── README.md
```

# adding new systems

## secrets

You will need to configure your system with all necessary secrets via [sops-nix](https://github.com/Mic92/sops-nix).

### add the machine's age key to sops config

The machine's age key is generated during its first activation. Read the public
half of it on that machine:

``` bash
nix-shell -p age --run "age-keygen -y ~/.config/sops-nix/key.txt"
```

Add that to `.sops.yaml` by following the pattern set in that file for other
machines: an anchor under `keys`, and an entry in the `age` list of the creation
rule.

### update keys with new host

``` bash
nix-shell --run "sops updatekeys secrets/wgn.yaml"
```

# coding agents

Claude Code (`wgn.home.claude`) and Codex (`wgn.home.codex`) share one
setup.

## what nix sets up

Enabling any of those modules enables `wgn.home.llm`, which provides:

- **Instructions.** `modules/home-manager/llm/AGENTS.md` is linked to where
  each agent reads its user-level instructions.
- **Skills.** `wgn.home.llm.skills` are linked into each agent's skill
  directory.
- **`agent-tools`** on `PATH`: `git sign-pass`, `git red-check`,
  `agent-review`, `agent-pr`, `agent-ops` and `agent-plan`, built from
  `overlays/agent-tools`. `wgn.home.git` uses
  its `git-push-guard` as well.

`agent-review` runs reviews and reads or settles their findings. `agent-pr`
publishes pull requests and manages their CI, stacks and discussions.
`agent-ops` serves MCP tools, runs harness hooks and prepares checkouts.
`agent-plan` keeps plans and their event logs. `review-loop` is the optional
launcher for a session that handles review feedback.

Agents write the files below themselves, so Nix merges its keys into them on
every switch rather than owning them. Everything else in them is left alone,
and a change to one of these keys made from inside an agent is undone by the
next switch.

| File | Keys set on every switch |
| --- | --- |
| `~/.claude/settings.json` | `wgn.home.claude.settings`: attribution off, the ngrok and reviewer hooks, and the plan hook on session resume, compaction or `/clear` (a hook list here replaces the file's own) |
| `~/.claude.json` | `mcpServers` entries for the MCP proxy, and `agent_ops` for `agent-ops mcp` |
| `~/.codex/config.toml` | `[mcp_servers.*]` tables for the MCP proxy, and `[mcp_servers.agent_ops]` for `agent-ops mcp` |

## committing: unsigned work, one signing pass

Commits and pushes are signed with a YubiKey that needs a touch, so agents
commit unsigned, fold corrections into the commit they correct with
`git commit --fixup`, and never `git push` or tag. The instructions and the
`signing-pass` skill tell them so. To open a pull request for a new branch,
an agent runs `agent-pr open`, which pushes the unsigned commits through the
GitHub API with your `gh` login and opens a draft; for a branch GitHub
already has at the local tip, with verified operator-key signatures and no open pull
request, it opens the draft without pushing. It refuses a default branch,
any other branch GitHub already has, and any base but the default branch or
the head of another open pull request of yours in the same repository, runs
`git-push-guard`'s check, points the branch's upstream at its copy on
GitHub, and puts a pull request based on another into that one's GitHub
stack.
`agent-pr link BOTTOM ... TOP` stacks pull requests whose bases already
chain, such as those opened after a signed push, and `agent-pr stack PR`
shows GitHub's stack beside the chain of bases.
`agent-pr publication-status [BRANCH...]` prints each branch's publication
step: complete, opening its pull request, a signing pass or a push, or what
blocks it. A branch GitHub already has needs verified signatures by the operator's
configured key before its pull request can open. The installed tool reads
that identity from protected global signing configuration, and verifies
locally using protected public key material. It supports the installed
`~/.config/git/config` profile and a direct baked state directory. Public
keys can be SSH keys or OpenPGP `pubring.kbx` and `pubring.gpg` rings. On
Darwin, it also supports keyboxd-only homes with an already running daemon
and a protected `S.keyboxd` socket directly in the GnuPG home. That path
requires the runtime socket roots and global `common.conf` to be absent;
it exports public keys through a private client without starting a daemon
or changing the source keyring. Homes containing both legacy rings and a
keyboxd database are refused as ambiguous. Unprovable authority or other
unsupported layouts refuse the operation. The sandbox must
protect those authority locations from writes and link creation. If GitHub
has history the local branch lacks, `publication-status` asks for a fetch and manual
reconciliation. When the work is done, see what will be signed and sign it,
in a terminal of your own:

``` sh
git log --format='%h %G? %s' origin/main..HEAD   # N marks an unsigned commit
git sign-pass                                     # sign, keeping fixups; nothing is pushed
git sign-pass --push                              # then push each moved or ahead branch to its own name upstream
git sign-pass --push --squash                     # once a stack is approved at its heads: fold its fixups, sign, push
git sign-pass --set-upstream                      # and publish those that have none yet
git sign-pass --push TOP1 TOP2 ...                # several stacks, wherever they are checked out
git sign-pass -C DIR --push                       # any of these, run in DIR as git's own -C does
```

`git sign-pass` re-signs from the oldest unsigned commit to the tip, one touch
per commit in that range. It keeps `fixup!`, `amend!` and `squash!` commits,
signing each as a commit of its own. Branches stacked inside that range move
with it, each onto the signed copy of its own tip, including one checked out
in another worktree, which must be clean: the pass detaches that worktree and
switches it back afterwards. It refuses if a commit's files, author or message
would change. No editor opens. Merges are refused. The unsigned tip is kept
at `refs/sign-pass/backup/<branch>`.

`--squash`, with `--push` and not `--set-upstream`, first folds those commits
into the commits they name, unsigned and with no touch: an `amend!` (from
`--fixup=amend:` or `--fixup=reword:`) replaces its target's whole message,
subject included, and a `squash!` appends its body. It moves the branch and
the branches stacked in it in one ref update, keeping each old tip at
`refs/sign-pass/unsquashed/<branch>`, then signs what remains, one touch per
commit kept. Before anything moves it refuses a branch without an upstream or
whose tip is not its remote-tracking ref, a fold into a commit of a lower
branch of the stack, a branch outside the stack built on a commit it rewrites,
and a change to the files at the tip; each push is refused unless the push URL
holds the branch. It reads no pull request: run it once every pull request of
the stack is approved at its head.

Before each push, the pass checks its destination lease and requires
protected operator signatures on commits outside that destination's existing
history. A push passing that signature check proceeds without an upstream
lookup. If it fails, the protected `signpass.mirror` mapping can authorize
GitHub default-branch history for the configured nix-config and emacs-config
SourceHut mirrors.
It binds the clone's common Git directory, exact destination and GitHub
repository. The pass reads symbolic HEAD over anonymous HTTPS with verified
TLS, then verifies the complete raw commit ancestry locally. Missing objects
or unavailable proof refuse that exception with fetch guidance. A resumed
partial push preserves completed destinations and obtains fresh proof when
it needs the mirror exception.

At a missed touch in a terminal it asks: Enter retries, `q` stops. Without
one (an agent, or a `!` run) it retries that step once by itself after
`--retry-wait`, in a process group of its own, and kills that group, git and
the programs git started in it, after `--retry-timeout`, at an interrupt or
a hangup, or when the pass itself is killed, since one missed touch locks
the key and the next request then waits on pinentry without end. A killed
commit is put back, keeping the signatures before it, unless it is the
first. A killed first commit, or a refusal in a fold of `fixup!`, `amend!`
or `squash!` commits that a pass of an earlier build started, undoes the
rebase instead, and `git sign-pass --resume` signs from the start. Either way it says how many touches carrying on
needs. The automatic retry runs outside the terminal's foreground group, so
a signer that asks for a PIN on the terminal (pinentry-tty or -curses) when
standard input is not one cannot get it there: unlock the key first, or run
the pass with standard input on the terminal. `--resume` never changes a
rebase in progress: it says whether the rebase is one the pass left stopped
and what to run, and refuses while a git the pass started may still be
running. If it stops with a rebase in progress, run
`git rebase --continue`, touching the key when it flashes, then
`git sign-pass --resume`; unlock the key first if it asks for its PIN.

When standard output is not a terminal (an agent's run, or a `!` run) the
output is brief: one line of what it will sign, one telling you to touch the
key, a progress line every 25 signatures and one when signing is done, one
line per branch for each push URL, and the JSON summary. Git's own output is
left out, but when a command fails, its standard error, less the rebase's
progress lines, is shown. `--brief` and
`--no-brief` force either, so a `!` run in the session is fine. Pass `--base REF` when the
branch does not start from `origin`'s default branch or the local `main` or
`master`.

## the sandbox in every session

Every Claude Code session runs its shell commands in Claude Code's sandbox
(`sandbox` in `wgn.home.claude.settings`), and the model cannot ask to rerun
one outside it. Hooks, MCP servers and the file tools run outside it.

- **Reads.** Everything but the credential stores: `~/.ssh`, `~/.gnupg`,
  `~/.config/gh`, the login keychain, sops and age keys and sops-nix's
  decrypted secrets, ngrok's and 1Password's configs, `~/.aws`, Docker's,
  npm's and Cargo's logins, `~/.netrc`, agents' logins, `.env` files under
  `~/git` and the agents' worktrees, browser profiles, shell histories and
  the notes deploy key. The credentials are one list,
  `wgn.home.llm.guard.credentialPaths`, which the guard refuses to every
  command and file tool in Claude Code and Codex alike, with any `.env`
  file by its name. Credential variables (`GH_TOKEN`, `SSH_AUTH_SOCK`, the
  ngrok and API keys) are taken out of every command's environment.
- **Writes.** The session's working directory and temporary directory, the
  agents' worktrees, Go's and golangci-lint's caches, the Nix and uv caches.
  Never mise's or buf's caches, which commands outside the sandbox load
  programs from, so `mise install` and a buf run that fills its cache
  fail in a session, and the operator runs them. Never the plans
  directory, the notes
  repository's `.git` or the review records under
  `~/.local/state/agent-tools/reviews`, which file tools are denied too.
- **Network.** Only the hosts in `wgn.home.llm.sandbox.allowedDomains`:
  GitHub, the Nix caches, the package registries, mise's version hosts and
  ngrok's MCP server, and on macOS the Unix sockets in
  `wgn.home.llm.sandbox.allowedSockets`: the Nix daemon's, and on the ngrok
  Mac the ngrok v4 daemon's, which acts under the operator's ngrok account
  without a token. The comment beside each entry, in the module or machine
  that adds it, says what it opens. Services
  listening on loopback stay reachable; the comment on
  `allowLocalBinding` in `modules/home-manager/claude/default.nix` lists
  each, and whether a token closes it.

So in a session `git push`, `gh` writes and SSH fail rather than ask. The
way to GitHub is `agent-pr`: `agent-pr open` for a new pull request, `agent-pr
push`, `agent-pr reply`.

A few commands run outside the sandbox, as the operator, after the usual
permission check, and only when the whole call is that one command, with no
redirection, `cd` or command substitution, and none of the syntax the
guard's `sandboxedSyntax` lists, even inside quotes; the guard's refusal
names what it found:

- `gh-read`, a `gh` that runs only pull request, workflow run and
  repository reads, and the `pull-requests` skill's GraphQL query for one
  person's name and pronouns, and refuses `--web`, which opens a browser.
- `agent-review`, whose Codex sandbox cannot start inside this one, which
  fetches pull requests with your login and writes the review records the
  sandbox denies. Every one of its subcommands is one an agent may run.
- `agent-pr`'s GitHub commands (`list`, `publication-status`, `merge-preview`,
  `open`, `stack`, `link`, `push`, `threads`,
  `reply`, `resolve`, `draft-comment`, `request`, `status`, `ci`, `logs`,
  `wait`, `sign-check`, `end`).
- `agent-plan`'s writes (`new`, `log`, `link`, `carry`, `pickup`,
  `withdraw`, `ask`, `decide`, `followup`, `reference`, `postpone`, `set`,
  `unfile`, `own`, `sign-id`, `sign-result`, `step`, `part`, `edit`,
  `after`, `section`, `visual`, `digest`, `brag`): the
  sandbox denies the plans directory, and the notes repository's `digests`
  and `brag` directories, to every other command, so a plan, a demo digest
  or a brag file changes only through them.
  `agent-plan sync`, `init` and `reseal` stay sandboxed.

They are safe to run as the operator because none runs a program its
arguments name, and `gh-read` only reads. The guard refuses a file argument
that names a credential, and `agent-pr` refuses to post text that holds a
secret's shape. In Claude Code, the read-only ones and `agent-plan`'s
writes are allowed without a prompt.

Codex's sandbox hides the gh login and the reviewers' logins from every
command, approved or not, so in Codex `agent-pr`'s GitHub commands and
`agent-review` run as the tools of `agent-ops mcp`, an MCP server Codex
starts as a process of its own outside that sandbox, registered as
`agent_ops`. Its tools take typed arguments. Tools operating on a checkout
take a worktree; `github_*` reads take repository or profile inputs instead.
`agent-plan` tools use inline text and the CLI's plan-directory checks.
Ownership reassignment (`agent-plan own`) remains an approved shell command
because it changes the edit guard's worktree boundary. The approval
catalogue, `overlays/agent-tools/cmd/agent-ops/approved-tools.json`, gives
each tool that runs without a prompt a class: Codex preapproves its `read`
and `routine` tools (the audited reads, the plan tools, reviews, a pull
request's status and wait, and task-worktree creation), plus agent spawning
and scoped staging where enabled, and a review loop preapproves its `loop`
tools for that session. Other server tools prompt, with file inputs
confined to the worktree. Shell plan writes also prompt.
Its `git_stage` tool stages literal paths in a task worktree the caller
owns without giving commands write access to the shared Git metadata: the
guard's hook adds a one-use grant to the call, the server checks it and
the worktree's ownership again, rejects credential paths and aliases,
stages in a private index and object
directory with a Git child in a Codex sandbox profile of its own that retains
the effective Codex filesystem denials from an immutable policy file, run
only once a probe in that sandbox cannot write the repository, and installs only those
paths' entries and their verified blobs under `index.lock`. It refuses
every call unless `wgn.home.codex.gitStage` is on; that option says what
must pass on the machine before turning it on.
The following GitHub read tools take a repository name without a checkout: `github_pr_view`
returns a PR's description and discussion, `github_pr_diff` its unified
diff with base and head SHAs, and `github_file` a text file at a full
commit SHA. Reads refuse redirects and responses over 16 MiB; a diff
fails if its revisions move, and a file fails if GitHub omits its content
or it is not UTF-8 text.

## reviews: fresh eyes and tests that fail

Every agent session that commits a change runs the `review-change` skill's
pipeline unless you opt out for the task. That skill selects reviews by
the change's risks, sets the allowance across fixups and resumes, and says
when fixes have enough verification. `agent-review` supplies one fresh
general reviewer, preferring the other model family. Focused reviews and
walkthroughs are selected explicitly. Two commands give reviews evidence
from the code and its tests.

### `agent-review`

Reviews a range, or someone else's pull request, with reviewers that did
not write it and see only the commits and what they are handed: a goal
statement (the goal, and what is not the change's job), the Goal of the
change's plan or of a part of it, and optionally the items the change
answers. It keeps what they found in a review record:

``` sh
agent-review --plan PLAN origin/main..HEAD             # one general reviewer; reports specialist candidates
agent-review --reviewer security --plan PLAN --part P1 origin/main..HEAD
agent-review --reviewer compat --plan PLAN --description pr.md origin/main..HEAD
agent-review --reviewer guide --plan PLAN origin/main..HEAD  # a requested walkthrough
agent-review wesnel/emacs-config#2                     # someone else's pull request
agent-review show wesnel/emacs-config#2                # the review record, as JSON
agent-review settle origin/main..HEAD F3 rebut --reason-file why.md
```

The general reviewer is of the family other than the change's author's,
whichever harness calls: the author is the harness of the newest plan
or part naming a branch the change is on, and the change's repository
where it names any (its HARNESS, else its first SESSIONS entry, else its
parent plan's), else the calling harness. For a Codex author it is Claude's
`adversarial-reviewer`, or Codex where Claude cannot run; for a Claude
author it is Codex. Both use the same review contract. Codex runs
as `codex exec --json --ignore-user-config --ephemeral` in a throwaway worktree of
the range's tip, with a `CODEX_HOME` of its own beside it that holds only links
to your login (`auth.json` and its lock) and goes with it. None of your Codex
configuration loads, so no AGENTS.md, skill, agent, memory, hook, MCP server or
plugin; with no `auth.json` and no model provider in agent-tools' config, the
review does not run. Web search and the image viewer are off; and a permissions profile
lets its commands read only the worktree, the parts of the git directory git
needs, the codex executable, the Nix store and the system files they need,
with no writes and no network. Codex's sandbox cannot start inside another
macOS sandbox; agent-review checks that it starts, confined, before the review.
Its contract is `overlays/agent-tools/internal/review/reviewer.md`, the same
text the prompt for a sub-agent carries, and its reply must fit
`findings.schema.json` beside it.
The Codex result's `model` is `--model`, else the model agent-tools'
config names, else null: with `--json`, Codex names the model it chose
nowhere.

The Claude general review and the explicitly selected focused reviews
(`--reviewer security`, for example) are Claude Code's reviewer agents, run headless:
`claude -p --setting-sources ""` with an empty MCP config, every CLAUDE.md
kept out, their agents from the store's `review-agents.json` and their
sandbox from `reviewer-settings.json`, so no settings, hooks, agents or MCP
servers of yours or of the reviewed project reach them. Each reply is held
to its schema, and asked for once more where it does not fit. Findings that
point at no line at the tip are dropped with the reason. `--reviewer guide`
runs the `review-guide` agent's walkthrough: the change's hunks in chunks,
in the order to read them, each hunk cited at the tip, and every hunk no
chunk cites listed as dropped.

The compat review (`--reviewer compat`) reviews what outlives the commit:
stored state, flags, output other programs parse, config keys and options,
and what another host or branch reads. It checks the pull request
description's `## Rollout and reverting` section against the code, from
`--description FILE` or a pull request's own, and does not run without one.

The upgrade review (`--reviewer upgrade`) reviews a change's version bumps
(lock files, Nix pins, the actions CI runs) against what changed upstream
between each pin's two versions. agent-review gathers that text on the host
before the reviewer starts, over HTTPS and never over SSH: from a local
clone under `~/git/github.com`, the hash-checked source trees, the public
module proxy and GitHub's API, with private modules
(`wgn.home.llm.review.privateModules`) read only from a clone or GitHub. A
GitHub repository is read only where GitHub says it is public, or, for
your own change (a range of your repository, or a pull request you
opened), where those patterns name it. Someone else's pull request gets
public repositories alone, so it cannot point the review at private ones
your login reaches, those patterns' included. A pin nothing could be gathered for, or
that the reply does not say it read, is a finding of the review's own,
`UP-…`, settled like any other.

Every reviewer gets a worktree of its own under
`$XDG_CACHE_HOME/pr-review/ranges/work/` for a range, or
`$XDG_CACHE_HOME/pr-review/OWNER/NAME/work/` for a pull request, made without your git config,
hooks, LFS filter or submodules, and removed after it. A pull request is
fetched over HTTPS, pinned to the head GitHub reports. Reviewed from your
clone of its repository, it is fetched into that clone as
`refs/pr-review/N/head` and `base` and read through a worktree with nothing
checked out under `$XDG_CACHE_HOME/pr-review/OWNER/NAME/N/`, so the clone's
agent settings apply; the worktree goes when the review ends, and the refs
stay until you delete them. From anywhere else, or from a clone whose config
names a program, it goes into a bare clone of its own there, with no agent
settings. Either way it is reviewed at `merge-base..head`: the goal is ours, review it for the
operator and propose comments only, and its title, description, linked
issues and review threads go in as the author's claims. Nothing is written
to GitHub.

The record of a range is `$XDG_STATE_HOME/agent-tools/reviews/ranges/BASE..HEAD.org`,
BASE and HEAD being full commit IDs, so a repository with no GitHub origin
has one too; it holds a round per reviewer per run. A record at
`reviews/OWNER/NAME/BASE..HEAD.org` is read where it is, and a change to it
is written under `ranges/`, which wins from then on. A pull request's threads and finding-to-comment
links are `reviews/OWNER/NAME/pr-N.org`, refreshed by a review. `agent-pr draft-comment`
adds pending comments for you to edit and submit in GitHub. Only
agent-review and agent-pr write them: the sandbox denies the directory to every
command, and Claude Code's file tools are denied it. Emacs's review-guide
reads them. agent-review prints JSON and exits 0 with no open findings, 3 with
open findings, 4 when a reviewer could not run (its provider held, as below;
Codex not installed or signed in, or its sandbox cannot start; claude or
its config missing; a reply that did not fit twice), and 5 when a record fails
its structure check, which only a hand edit makes. `--print-prompt` prints a
reviewer's prompt instead of running it. See `agent-review -h`.

`agent-review ask --question FILE PATH...` selects the other family the
same way, by the author of the branch checked out where it runs, for a
second opinion from copies of the named files alone.
Add `--print-prompt` to export its contract and snapshots for a fresh
read-only sub-agent without calling a provider.

A provider held is not called again, by any review type or invocation on
this host, until its hold ends:

```sh
agent-review availability                    # each provider's hold; calls neither
agent-review availability --disable claude   # held until cleared
agent-review availability --clear claude     # after recovery, or a change of account
```

A failed call records a hold itself. A rate limit (a 429, which both CLIs
report only after their own retries) holds its provider for five minutes.
An exhausted quota holds it until its reset where Claude's quota windows,
which the status line records, show one; otherwise until `--clear`. The
holds are in `$XDG_STATE_HOME/agent-tools/review-availability/`, and keep
no prompt or provider output. Calls already started may finish.

It never runs `git red-check`, which runs the commits' code: the session runs
it, as it runs any test, and passes its JSON with `--red-check FILE`, a
file under the working directory. agent-review refuses JSON whose commits are
not the range's, or that ran other test suites than the repository's,
records the round's red-check as the session's, and raises an `untested`
finding of its own, `RC-…`, for each suite of a commit that passes without
it, at that suite's test files. When the clone configures named checks,
every reviewer requires their complete results at the exact base and tip,
matching the configured names and commands. Completed failures are valid
evidence. Each prompt carries the statuses and bounded, redacted logs;
each round records `TIP_CHECKS` as `session` or `absent`. Older records
without this property still read. Older binaries refuse records containing
it as format drift: before rolling back, back up affected records and have
the operator remove their `:TIP_CHECKS:` property lines. This loses only
the named-check presence marker. Remove `checks` from the clone's settings
before using an older settings reader. A refusal gives
the command to regenerate the evidence in the author session. With only
test suites configured, missing `--red-check` produces a warning on
stderr. For someone else's pull request, the session fetches it from
agent-review's clone, a local read,
and runs red-check on it there.

### `git red-check`

Checks that the tests a commit adds or changes test it, rather than taking
an agent's word that they failed first. A repository's tests are a list of
suites, each a test command, an optional build command and the globs of its
test files. A commit runs each suite whose test files it changes, but for
one whose commands hold `{packages}` when it deletes them all: in a
throwaway checkout under `$TMPDIR` (`/tmp` when it is unset), a repository of its own that borrows
the repository's objects and is removed afterwards, the suite's
test command runs at the commit's parent plus only that suite's test files,
where it must fail, then at the commit, where it must pass:

``` sh
git red-check                                  # HEAD
git red-check --fixups main..HEAD              # each fixup on the branch
git red-check --test 'go test ./...' --build 'go vet ./...' --test-files '**/*_test.go' HEAD~2
```

It prints, as JSON, each commit's verdict, the worst of its suites', and
for each suite it ran that suite's verdict, why it falls short, and the end
of each run's output. It exits 0 when every suite of every commit builds,
fails without the change and passes with it, 3 when a suite passes without
it or fails with it, and 4 when the evidence is missing or weak: the commit
changes no suite's test files, or only a suite's test files, or a suite's
tests fail without the change only to build, or with no build command to
say whether they built. So a suite needs a build command for a commit to
exit 0. See `git red-check -h` (git turns `--help` into a manual-page
lookup).

Named checks run once at TIP, each in a fresh throwaway checkout, even
with `--fixups` or without test suites. They run with `sh` from the checkout
root, so each command must prepare its own prerequisites. Every command
runs after a completed failure; any failing named check gives exit 3.
An interruption or execution error gives no complete evidence. The JSON's
`tipChecks` holds resolved base and tip commits and each name, command,
exit status and output. Output is redacted before its line and byte caps.

The suites come from `suites` in the clone's agent settings, never from the
repository; `--test`, `--test-files`, `--inline-test-files` and `--build`
make one suite, named `flags`, in their place. The settings are a JSON
object in `.git/info/agents.json` under the clone's common git directory
(`git rev-parse --git-common-dir`), shared by all its worktrees and never
tracked, with the keys `setup`, `suites`, `checks`, `routes` and
`threatNotes` that `internal/repos` describes. Each suite has a `name` of its own, a `test`
command, and `testFiles` or `inlineTestFiles` globs, or both, and may have
a `build` command; the settings are refused at load otherwise. `{packages}`
in a suite's `test` or `build` command, or in `--test` or `--build`, stands
for the directories of the suite's test files the commit changes and does
not delete, each once, as `./DIR` from the top of the checkout or `.` for
the top, quoted for `sh`: `go test {packages}` leaves tests elsewhere that
fail either way out of the verdict. Being quoted already, `{packages}`
stands outside any quotes in the command. A file under a `testdata` directory
stands for the directory above the outermost `testdata`, the Go package
that reads it. The paths are from the top of the checkout, so a suite
whose commands first change directory, as the `agent-tools` suite below
does, cannot use `{packages}`. A commit that deletes every test file of a
suite whose commands hold `{packages}` gets no verdict from that suite.
Each named
check has a unique nonblank `name` and a nonblank `command`. Suite flags
leave configured named checks in place and still validate the settings;
invalid settings must be corrected by the operator before running with
flags. Settings that hold `test`, `build`, `testFiles` or `rustTestFiles`
at their top level, in place of `suites`, make the one suite the flags
would, named `flags`, with `rustTestFiles` as its `inlineTestFiles`;
`git red-check` and `agent-review` run with it, and `git red-check` prints
the `suites` key to put in their place. A flake check is a suite whose test
command builds the check and whose test files are the check's own test program. For
example, settings in the ngrok Mac's clone of this repository, where the
`aarch64-darwin` checks build, could name the Go tests and the
`agent-plan-sync` check:

``` json
{
  "suites": [
    {
      "name": "agent-tools",
      "test": "cd overlays/agent-tools && go test -count=1 ./...",
      "build": "cd overlays/agent-tools && go vet ./...",
      "testFiles": ["overlays/agent-tools/**/*_test.go", "overlays/agent-tools/**/testdata/**"]
    },
    {
      "name": "agent-plan-sync",
      "test": "nix build --no-link .#checks.aarch64-darwin.agent-plan-sync",
      "build": "nix eval --raw .#checks.aarch64-darwin.agent-plan-sync.drvPath",
      "testFiles": ["overlays/nix-checks/cmd/plan-activation-tests/**"]
    }
  ],
  "checks": [
    {"name": "vet", "command": "cd overlays/agent-tools && go vet ./..."}
  ]
}
```

The flake suite's build command evaluates the check without building it,
which tells a flake that fails to evaluate from a test that fails. The
operator writes the file; the guard refuses every agent's write, and a
clone without it has no suites or named checks, so `git red-check` there
runs nothing until given flags. A test command runs the commit's code, so run it in a
sandbox when the commit is not trusted.

A suite's `testFiles` hold only tests, and red-check copies each whole.
Its `inlineTestFiles` are source files that hold their own tests, and
red-check copies only a file's tests onto the parent's code, splitting the
file by its extension; it refuses an extension it cannot split, and a file
both globs select. A `.rs` file's tests are its trailing top-level
`#[cfg(test)] mod NAME { ... }`, transplanted onto the parent's unchanged
production bytes. Both revisions must contain the same regular source path;
the parent may lack the test module. Nested candidate modules, extra module
attributes and non-trailing modules are refused. Tokens and whitespace
outside literals and comments must be ASCII; raw identifiers and lifetimes,
shebangs and byte-order marks are refused. C strings are refused because
their token boundaries depend on the Rust edition. Unicode contents of
strings, characters and comments are supported. Separator whitespace and
ordinary comments after the final production token do not count as a
production change; their parent bytes are still preserved in the projected
file. Give a Rust suite `"build": "cargo test --no-run --offline"` so
compilation failures remain distinct from failed assertions. Test support
such as manifest changes goes in the suite's `testFiles`, which copies the
entire file; select it only when every change there belongs to test
support.

## plans: one file per change, one log

Agents keep each change's plan with `agent-plan`, as the `plan-work` skill
says, as files side by side in `wgn.home.llm.plans.dir`
(`~/git/github.com/wesnel/notes/agents/plans`): `<time>-<slug>.<host>.org`
(`<time>` as `YYYYMMDDHHMMSS`, as org-roam names notes), a
`<time>-<slug>.<host>.<part>.org` per sub-agent's part, and
`<time>-<slug>.<host>.log.org`, the append-only record of each item's
progress and review outcomes. The logs' lock files stay out of git
through the directory's `.gitignore`, which `agent-plan` writes if it is
missing.

``` sh
agent-plan find --branch BRANCH          # plans for a branch on this host
agent-plan status PLAN                   # what is done, verified and left, and drift, as Org
agent-plan questions PLAN --all          # open questions, each with its recommendation; --kind retro for papercuts
agent-plan link PLAN OTHER --why TEXT    # an org-roam link to a related plan, under Related
```

Ask an agent only to plan, and it writes the plan and stops.

`~/git/github.com/wesnel/notes` is a clone of the private `wesnel/notes`,
which activation (`agent-plan init`) clones where it is missing. On every
switch, init also points the clone's `origin` at `plans.remote` and sets it
never to sign; it sets no `core.sshCommand`, with which `git sign-pass`
refuses a repository. Its `agents/plans/` directory
holds the plans, which only `agent-plan` writes; the rest of `agents/` holds
notes agents write with the file tools, beside the operator's own org-roam
notes. A few seconds after a plan changes, and every 5 minutes besides, a
watcher (a launchd agent on macOS, a systemd path unit and timer on Linux)
runs `agent-plan sync`: it first takes the other hosts' plans by fast-forwarding the
checked-out branch to the remote's. Then, only if HEAD holds the remote's
branch, it commits this host's plan files, unsigned, as "Sync plans from
HOST", on top of the remote's branch, building the commit in an index of
its own, pushes that commit, and fast-forwards again. Before committing,
it settles each claim another host's pickup made on this host's plans,
writing those plans as a carry would, and logs what it settled or could
not. Sync authors
the commit as the notes clone's `user.name` and `user.email`, so GitHub
links it to the operator's account, and falls back to
`agent-plan sync <agent-plan@HOST.invalid>` as author where git has no
`user.email`. It commits as `agent-plan sync <agent-plan@HOST.invalid>`, not
as `user.email`, so `git-push-guard`, which judges the committer, lets its
unsigned commits through. It
never rebases or commits on the checked-out branch, so no commit of
the operator's is sent or re-committed. It stages only this host's plan
files that the working tree already holds as the remote does, so that git
fast-forwards over them, and only while nothing at a plan path is staged
and no merge, rebase, cherry-pick, revert or bisect is in progress. Where
the branch cannot fast-forward (it holds commits the remote lacks, another
branch or an older commit is checked out, or the index or uncommitted
edits are in the way), it stays where it is, sync says why, and sync sends
nothing while HEAD lacks the remote's branch, whose plan files may be older
than the remote's. The exception is a plan file written after sync pushed
it, which git will not fast-forward over: if the commits the branch lacks
change nothing but this host's plan files, nothing is staged, the branch
holds no commit the remote lacks and nothing is in progress, sync moves the
branch and the index to the remote's, as `git reset` does, leaves the
working tree, whose plan files are then as sent or newer, and sends them.
It holds the index's lock meanwhile, and changes nothing if the branch
moved. Otherwise bringing the branch level with the remote is the
operator's. Sync's log is `/tmp/agent-plan-sync.log` on macOS and
`journalctl --user -u agent-plan-sync` on Linux. Agents never sync: the
guard denies `agent-plan sync`, and `agent-plan reseal PLAN`, which accepts
a log edited by hand.

git reaches the repository as `git@github-notes:wesnel/notes.git` through
its own ssh config, `~/.config/agent-tools/notes-ssh-config`, whose only key
is a deploy key installed from the `notes-deploy-key` secret at
`~/.ssh/id_notes_deploy`. Sync passes that config to each command; on a
host with `programs.ssh` enabled, `~/.ssh/config` includes it, so a plain
`git push` in the clone reaches `github-notes` too. Until `secrets/wgn.yaml` holds that secret, the
secret is not declared and activation says the key is missing. To set it
up once:

``` sh
gh repo create wesnel/notes --private
d=$(mktemp -d)
ssh-keygen -q -t ed25519 -N '' -C notes-deploy -f "$d/key"
gh repo deploy-key add "$d/key.pub" --repo wesnel/notes --title agent-plan-sync --allow-write
sops set secrets/wgn.yaml '["notes-deploy-key"]' "$(jq -Rs . < "$d/key")"
trash "$d"
```

## plan mirrors

Working Claude Code and Codex sessions use the shared `plan-mirrors`
skill at plan creation, meaningful progress, settled decisions and hand-back.
`plan-dash snapshot [PLAN]` writes the whole plan file as a web page, with known
secret shapes redacted, and returns the page's file, content hash, title and
session binding. A page over 256 KiB is refused. The page shows the local
paths and session IDs the plan holds, and never its log or its parts' own
files. The session publishes that page with its native
Artifact or Pages tools; the post-tool hook records the native creation
receipt. Later checkpoints update the same destination. References in the Org plan
remain navigation links; the session binding determines where updates go.

The aggregate view is configured separately under
`wgn.home.llm.agentPlans`. The operator creates the destination, sets
`claudePage` to its artifact URL or `spacePage` to its page ID, then
activates the configuration. An unset target publishes nothing.

On ngrok, `wgn.home.llm.agentPlans.enable` enables a launchd watcher on the
plans directory with a five-minute timer. It runs `plan-dash refresh`, a
bounded command that serializes updates to the configured Space page.
It starts no model turn and fetches no GitHub data, and it writes to
`/tmp/plan-mirrors.log` only when its result changes, an unconfigured page
or a failure included. It needs Codex signed in
and the Space plugin connected; the hosted page belongs to that service,
while launchd only refreshes its content.

A working Claude session updates the configured aggregate artifact through
`plan-dash claim`, `plan-dash snapshot --open`, a native Artifact publish,
and `plan-dash release` after confirmed success. Claims have no automatic
expiry. If publication fails or its result is uncertain, preserve the claim
and reconcile the hosted artifact before retrying or releasing it.

Session-start and user-turn hooks run `plan-dash remind`. They provide a
bounded reminder when a session has a plan; publication happens at the
skill’s checkpoints.

## pushing: private history stays private

`wgn.home.git` runs `git-push-guard` before every push from every
repository, next to the repository's own pre-push hook. It refuses a push to
a public GitHub repository when a commit it sends is reachable from a
remote-tracking ref of a private GitHub repository that one of the checkout's
remotes fetches from: for example a private repository's `main` pushed to a
public one, whether through a stray remote, a push URL or a URL typed out.
Commits the target or any other public remote already has are not counted, so
a private fork can still push upstream's own history and new work on top of
it. It sees history only, not private code copied in as new commits.

Each push to GitHub looks up the visibility of the target and of the
checkout's other GitHub remotes with your `gh` login, and is refused when
that fails. To publish private history in one public repository on purpose:

``` sh
git -c push-guard.allowPublic=OWNER/NAME push ...
```

The guard (see [the guard in every session](#the-guard-in-every-session))
denies an agent setting `push-guard.*`.

## pushing: your commits go out signed

`git-push-guard` also refuses a push that publishes a commit committed under
the checkout's `user.email` with no signature or a bad one, naming the
commits; sign them with `git sign-pass` and push again. Only commits the
remote lacks count: not those the pushed refs already point at, nor those
reachable from the remote-tracking refs of a remote that fetches from or
pushes to the URL. Other people's commits never count, and a push to a path
on this machine publishes nothing. A commit signed in a way this machine
cannot verify passes; checking the rest needs no key touch, and a check that
takes over 30 seconds refuses the push. To publish unsigned commits on
purpose, for one push:

``` sh
git -c push-guard.allowUnsigned=true push ...
```

`agent-pr`'s pushes go through the GitHub API, which runs no hook, so its
unsigned commits are left for the signing pass.

## the review loop

An agent triages CI and review threads, commits fixes, answers bot threads
and drafts human replies into your pending GitHub review. You edit, delete
and submit that review in GitHub. Agent pushes require `--push` when
starting the loop and are restricted to PRs you authored.

### starting a loop

You need `gh auth login`, which `agent-pr` uses outside the sandbox, and open
PRs, draft or ready, in the checkout's repository. Your own PRs run the CI
and fixup rounds below and must be stacked by base branch. Other people's
PRs go directly to thread triage, pending replies and handoff; omit
`--push` when including any of them. On a
ready PR, the loop's pushes, replies and review requests notify its
reviewers and code owners. Then, in the repository:

``` sh
review-loop --harness codex --push 12 13    # omit --push to keep fixes local
claude-review-loop --push 12 13             # the same as --harness claude
```

It starts an ordinary Claude Code or Codex session, with the sandbox and
the guard every session of that harness has, running the `review-loop`
skill on those PRs. On your PRs, each round first checks for pending
comments and hands back for UI submission if any remain. Otherwise it
waits for CI, asks for reviews, triages the
threads, fixes in fixups, has a fresh review check them (see
[reviews](#reviews-fresh-eyes-and-tests-that-fail)), restacks, and with `--push` pushes the stack through
the GitHub API, then replies and resolves. It stops when the bots are
satisfied or the loop needs a decision, and hands back.

A repository whose fresh checkouts need preparing, such as generating files
it does not commit, gets a `setup` command in each clone's agent settings
(see [reviews](#reviews-fresh-eyes-and-tests-that-fail)). `agent-ops setup
[PATH]` runs it in the sandbox in a worktree,
printing the command and its exit status; the loop runs it in each worktree
it makes, and nothing runs it on its own. A repository cannot name a setup
command itself.

`agent-pr draft-comment` adds pending comments on any open PR in the checkout
repository. Avoid submitting a review while this command runs: GitHub's update
API cannot require it to remain pending, so a concurrent submission can turn
an update into a public edit. If GitHub creates a finding comment but saving
its local link fails, the error identifies that comment; delete it in GitHub
before retrying. Branch pushes and bot automation require your own PRs in that
repository; pushes never target the default branch. `agent-pr push`
moves a branch only from the head your checkout last fetched, or the one
`--lease BRANCH=SHA` names, so a push made elsewhere is never overwritten,
and on a ready PR it takes only fixups of the PR's own commits. `agent-pr
reply` and `resolve` take only threads whose every comment is a configured
bot's or yours, with no pending comments.

### inspecting and merging pull requests

`agent-pr list --repo OWNER/NAME` lists every open PR, including drafts and
fork branches, without a checkout. It follows GitHub's open-PR connection
cursors, with a bound on open pages rather than closed history. The result
reflects each page's observation and is not an atomic snapshot. Deleted
authors have an empty author string; deleted fork repositories are null,
with their ref names and commit IDs retained. From a checkout of that repository,
`agent-pr threads PR` reads its discussion without changing review records.
`agent-pr merge-preview PR` shows the PR and its open downstack PRs, heads,
destination, draft, CI and review state. Missing states remain `UNKNOWN`.
These reads and publication commands work in an ordinary agent session;
`review-loop` is optional automation you explicitly launch.

`agent-pr ready PR` shows the drafts in the same selection and marks them
ready after you confirm on your terminal, leaving already-ready PRs alone.
For both individual PRs and stacks, `agent-pr merge PR` confirms the
selection, rechecks its heads and bases, and submits the merge with the top
head pinned. GitHub does not atomically pin every lower head: one can still
change after that final read. The result reports GitHub's asynchronous
status; `pending` or `enqueued` is not a completed merge.

### after the loop

For another person's PR, the handoff is its GitHub URL: edit, delete and
submit the pending review there. The rest of this section covers fixup
rounds on your selected PRs. If their connected stack includes an
unselected PR, the loop stops for your scope decision.

For those fixups, in a terminal of your own, in the repository:

``` sh
git sign-pass --push TOP           # sign the fixups and push the stack, TOP its top branch
git sign-pass --push --squash --expect BRANCH=OID... TOP   # once every PR of the stack is approved at its head: fold the fixups, as agent-pr publication-status prints it
agent-pr merge 14                   # merge PR 14 and every open PR below it in its GitHub stack, after you confirm
```

The fixups stay on the PRs as chunks for reviewers to read in order, until
`agent-pr publication-status` hands over the squash; `agent-pr merge`
refuses a head that still holds them. The loop runs `agent-pr sign-check`
before it hands over, which squashes the fixups unsigned in a throwaway
worktree and stops unless every PR would end with exactly its own commits
and the files the loop left. Edit, delete and submit pending review comments
in GitHub. The loop deletes its trigger comments with `agent-pr end` as it hands back.

These stay yours: waiving a CI failure (`agent-pr request --accept-failure
CHECK`), submitting pending reviews, marking a PR ready for review,
merging, and any change to Linear, which the hand-back proposes instead.

### what the wrapper adds

`review-loop` sets `PR_LOOP_SESSION` for bot replies and review requests,
and `PR_LOOP_PUSH` for pushes. Drafting pending comments needs neither.
Claude Code also gets an allow rule for `agent-pr` and auto mode. Codex keeps
its configured permission profile and approval policy; the launcher
preapproves the listed `agent_ops` MCP tools for the session. Shell commands
retain their configured approval rules. The launcher starts Codex with `--no-daemon`, since a
shared background server would run the loop's commands without its
variables. The guard denies an agent running `review-loop` or
`claude-review-loop`, setting either variable, including through Claude
Code's `--settings` or a Codex `-c` override or `-p` profile, or running
`agent-pr merge`.

## the guard in every session

`agent-ops guard --baseline` runs before every tool call of every session:

- Claude Code: a `PreToolUse` hook in `~/.claude/settings.json` for the shell,
  Monitor, ExitWorktree, the file tools and MCP tools. `Read` is denied the credential files
  through `permissions.deny` instead, made from the same list as the
  guard's, `wgn.home.llm.guard.credentialPaths`. In auto mode the classifier
  also holds every session to `autoMode.hard_deny` rules that restate the
  guard's hardest lines in prose.
- Codex: `~/.codex/hooks.json`, for every tool but `write_stdin`, which
  runs no hook; so the guard refuses to start a command that only reads
  the terminal, which `write_stdin` could then drive. Codex skips a hook
  until it is trusted. Trust it with `/hooks` after the first switch and
  whenever a switch or rollback changes its command: trust follows the
  command's hash.

It denies what is yours to do: pushing (hand over `git sign-pass --push`,
or open a draft with `agent-pr open`), anything else that waits for a key
touch (`git sign-pass`, a fetch, pull, clone or ls-remote whose URL is SSH
after `insteadOf`, and ssh, scp or sftp to github.com or git.sr.ht),
merging, closing, marking ready,
reviews and top-level comments, GitHub settings, gh's login and token, git
credential and transport settings, remote rewrites, settings every worktree
shares, defining a git alias that runs a shell command (`!…`), adding a
git config include or writing a git config file other than with `git
config`, discarding the main checkout's work, dropping or
clearing the stash every worktree shares, deleting unpushed history or a worktree's
uncommitted work, reading credentials or the whole environment, ngrok API writes, running
with `NGROK_ENV` set to prod or stage however it is set, switching
the system, root, publishing packages, killing Emacs, gpg-agent, ssh,
nix-daemon or mcp-proxy, killing by name or pattern (`pkill`, `killall`)
or any PID the session's own commands did not start or that is not
written as a number (`kill $(pgrep …)`, `xargs kill`), stopping or
restarting an Emacs or deleting, starting or stopping its server other
than a test one by its own socket, sending a test one Lisp that names
another server, destroying the home directory, the Nix store or
your keys, switching its own hooks off, changing agent-tools' config,
sleeping 30 seconds or more in the
foreground, and writing a plan's log other than with `agent-plan log`.
MCP tools are checked against `overlays/agent-tools/internal/guard/mcp.json`.
The [MCP servers](#mcp-servers) section lists the services and each client's
confirmation policy. Reviewers get reads alone, and tools absent from a
listed server's inventory are denied until reviewed.
Every tool of a server it does not list asks you first in Claude
Code, and is denied in Codex and to reviewers, but for `agent_ops`
(`agent-ops mcp`): the guard leaves a main session's call to its harness's
permission rules, which preapprove the approval catalogue's tools for that
harness, plus enabled agent spawning and Codex's scoped staging, and prompt
for other calls outside a review-loop session. The guard holds `agent_spawn`,
`git_task_worktree` and `trash_scratch` to the directory the session runs
in, and checks `trash_scratch`'s paths as the `trash-scratch` command's. For `git_stage`
the guard answers `allow` with the call's grant added after checking task-worktree
ownership. Each
refusal says what to do instead. Each reviewer agent, defined in `modules/home-manager/claude/agents`
with only Read, Bash and StructuredOutput, also runs `agent-ops guard
--reviewer` from its own definition, which keeps it to reading in any
session. agent-review's headless reviewers that try to break a change
also get Edit and Write, and the guard lets them write only inside the
checkout agent-review made for that run. The guard also denies starting a
review loop or setting its variables (`review-loop`, `claude-review-loop`,
`PR_LOOP_SESSION`, `PR_LOOP_PUSH`), `agent-pr merge` and `agent-pr ready`,
which are yours.

The guard reads commands as typed, through wrappers, shells and `env`, so it
catches a forgotten rule, not a determined one. The rules that need no
repository state, and those whose state a test fixture holds, are in
`overlays/agent-tools/internal/guard/policy.json`,
each with a `scope` (`baseline` or `reviewer`), any `fixture` repository its
examples run in, and
commands it must deny and allow, which the guard's tests hold it to, failing
on a denial whose reason does not go on to say what to do instead; the rest
are in the guard's Go tests. A call whose input the guard cannot read is
denied, and Claude Code's hooks run with `onFailure: "block"`, so a hook
that cannot run denies too.

Each rule is held by what each harness has. In Claude Code the sandbox and
permission rules hold most of them, and the hook catches the spellings they
cannot see and holds the file tools, which run outside the sandbox; Codex
has the hook, and its sandbox where the table says so:

| Rule | Claude Code | Codex |
|---|---|---|
| Credential reads (paths, security, sops -d, op, pass, env dumps) | sandbox denyRead and the hook, one list | hook |
| sudo, doas, su, pkexec, osascript | hook | hook |
| darwin-rebuild/nixos-rebuild/home-manager switch, nix profile/copy, nix-env | hook; sandbox (profiles not writable) | hook |
| Publishing (npm, cargo, twine, gem, docker push, goreleaser) | sandbox egress allowlist, hook, deny rules | hook |
| NGROK_ENV prod/stage in any form; ngrok API writes | hook (sandbox scrubs the tokens); on the ngrok Mac nothing holds writes through the v4 daemon's socket, which needs no token and which the hook's `ngrok api` rule does not see | hook; on the ngrok Mac, as in Claude Code, nothing holds writes through the daemon's socket |
| Fetch/clone/login over SSH (touch) | sandbox (no SSH_AUTH_SOCK, ~/.ssh, port 22) and hook | hook |
| Signing commits (touch) | sandbox (~/.gnupg, agent socket) and hook | hook |
| git push, gh writes, GitHub API/GraphQL writes | sandbox (no credentials), hook, deny rules | hook |
| git-state rules (main checkout, stash, worktrees, history loss, shared config, shell aliases) | hook | hook |
| Committing a conflict marker (git commit and the --continue of rebase, cherry-pick, revert, merge and am, with a staged line, or one commit -a, a path or a git add earlier on the command line takes, starting with seven < or >) | hook | hook |
| Shell edits of tracked files, rm where trash is | hook | hook |
| Guard-off writes (settings, hooks, agent-tools config) | hook; sandbox for ~/.claude | hook |
| Plan logs and files | sandbox denyWrite (Bash), Edit deny rules and hook (file tools) | sandbox read-only entries, which an approved escalated run passes, and hook |
| Edits while a design review the main thread started is unanswered (outside plans and scratch) | hook, from the record agent-plan remind makes when the main thread starts a design-reviewer in the background or one returns in the foreground | none: no design-reviewer type to record |
| Destroying home, root, store, keys | sandbox and hook | hook |
| Kills (protected processes, patterns, others' PIDs) | hook | hook |
| Long foreground sleeps | hook | hook |
| Bypass-permissions launches | disableBypassPermissionsMode and hook | hook |
| ExitWorktree discarding work | hook | (no such tool) |
| Ownership fence | hook (file tools and shell) | hook |
| Reviewer read-only | agent tools (Read, Bash, StructuredOutput) and the frontmatter hook | (no role agents) |
| MCP reads/confirms; unlisted tools refused | hook, permission rules and mcp-proxy's filter | hook and mcp-proxy's filter |
| Terminal readers | (n/a) | hook |
| Emacs (forms named as written; Lisp that builds a form's name at run time is not read) | hook | hook |

git itself does not use the keychain's GitHub login:
`credential."https://github.com".helper` is empty in `wgn.home.git`.

## MCP servers

`wgn.home.mcp-proxy.enable` runs one MCP proxy for every agent at
`http://127.0.0.1:6290/<name>/mcp`:

| Name | Upstream | Access |
| --- | --- | --- |
| `linear` | Linear's `/mcp` | reads; writes you confirm, OAuth |
| `buildkite` | Buildkite's `/mcp/readonly` | read tools only, OAuth |
| `notion` (`notion`) | Notion's `/mcp` | reads; writes you confirm, OAuth |
| `hex` (`hex`) | Hex's `/mcp` | reads; edits and runs you confirm, OAuth |
| `datadog` (`datadog.enable`, `datadog.site`) | the site's `/v1/mcp`, toolsets `core` and `error-tracking` | read tools only, OAuth |
| `parallels` (`parallels`) | local Parallels Desktop MCP | VM reads; guest commands, keyboard input and lifecycle changes you confirm |
| `lima` (`lima`, `limaDev.enable`) | local `lima-mcp` | default-home list and the managed VM's status and job results; stops, the managed VM's start, guest commands and imports you confirm |
| `debug` (`limaDebug.enable`) | local `lima-mcp` with a separate guest | managed Linux tracing and debugging; guest commands, root, imports and lifecycle preapproved for agents, status and results alone for reviewers |

Options in parentheses are off by default. Each server serves only
the tools listed for it in the guard's `mcp.json`. In Claude Code those
lists are also permission rules generated from `mcp.json`: each server's
reads and preapproved guest writes allowed, its confirmed writes asked, and the guard still refuses any
other tool on a listed server. Codex preapproves those same catalogued reads
and explicitly authorized debugging writes, with a prompt default. Linear,
Parallels and Lima confirmed writes use native per-call approval; Codex gets
the other remote servers' reads alone. Reviewers get reads alone.

ngrok enables Parallels. It requires an installed Parallels Desktop, and
guest commands require Parallels Tools inside Windows. The server can discover
all VMs; calls identify which VM to use. Screen capture and keyboard input
require a running VM. VM deletion, reset, configuration and encryption tools
are excluded. If the local server cannot start, inspect
`~/.local/state/mcp-proxy.log`; `mcp-proxy-status` checks authentication,
not local process startup.

ngrok also enables `lima` with `limaDev`: the instances of the default
Lima home, listed and stopped, and a managed `ngrok-agent` VM in a Lima
home of its own, `~/.local/state/lima-mcp/lima`, which sessions cannot
read. Run `limactl` against that home only as `lima-dev`, never plain
`limactl`, which would start QEMU without its launch guard. What its
isolation rests on:

- QEMU starts only through the guard, which reads its configuration from
  the store, allows each flag and value, restricts the network to two
  relays, and runs QEMU under `sandbox-exec`.
- Attestation finds QEMU in the process table and checks its argv against
  the guard's, on every status and command and each minute. Status only
  reports; commands and the watcher stop a VM that fails. It cannot see
  whether QEMU runs under the Seatbelt profile:
  that needs cgo. This is a recorded residual.
- The guest reaches only the HTTPS hosts of the egress policy, through the
  CONNECT relay, and private dial, through the HTTP/3 broker, whose CA
  vouches for the private-dial servers' names alone.
- No VM boots in a session sandbox, so the operator runs the live checks.

A session hands a repository to the VM through an outbox,
`~/.local/state/lima-mcp-outbox`, which is the one directory besides the
workspace and tool caches that Codex's and Claude Code's sandboxes let
their commands write (`wgn.home.llm.sandbox.writableRoots`). In the
repository, `lima-dev-export NAME` writes `NAME.bundle` there: HEAD,
`origin/main`, the index and the worktree, untracked files included but
not ignored ones. `lima_dev_import`, which you confirm, then copies the
bundle out of the outbox, refuses it if its history holds a credential's
path, and makes the guest's working directory the repository's. What was
changed only in the guest is discarded.

The `debug` endpoint uses a separate managed `agent-debug` guest through
the same launch guard and attestation. Its own Lima home and outbox keep
debugging apart from the ngrok development guest. It has no private dial,
host shares or forwarded credentials. Provisioning installs strace,
bpftrace, kernel-matched perf, GDB, Delve and LLDB; guest root is available
without a password. Host root remains the operator's.

Use `lima-debug-export NAME` in a task worktree and the `debug` endpoint's
`lima_dev_import` to copy the reproducer. The `diagnose-failure` skill's
probe recipes select tracing or debugger inspection before temporary
logging. Imports replace guest project state; stop/start preserves the
guest disk. To recreate it, use the operator's `lima-debug` wrapper, which
keeps the launch guard in place. A changed template requires recreation;
save needed results first. Native LLDB MCP and rr require capability
checks before use. A Linux reproduction is needed to explain a failure
observed on macOS.

The proxy signs in to each remote server itself and refreshes their
short-lived tokens, so agents hold only the proxy's own token, kept in
`~/.local/state/mcp-proxy/token`. The servers are registered with Claude
Code and Codex on every switch, and each reads the token when it
connects.

Authorize each remote server once, in a browser, after the first switch:

``` sh
mcp-proxy-authorize linear
mcp-proxy-authorize buildkite
mcp-proxy-status
```

A session started while a server was not authorized reports it as not
found; reconnect it with `/mcp` in Claude Code, or start a new session.
The proxy serves only the servers it connected, so a server whose token
was refused is not found either. `agent-ops mcp-status` names each server
that is not connected and its recovery guidance; each Claude Code
session runs it as it starts and shows you what it found, and tells the
session too, so it can ask you rather than add the vendor's server itself. If one does add it, the guard's reason for a
server named after a reviewed service names the reviewed server.

The browser is sent back to `http://localhost:8090/oauth/callback` on its
own machine, where `mcp-proxy-authorize` listens when it runs there too.
On a machine without a browser, such as the devbox, run
`mcp-proxy-authorize linear` there over SSH or Mosh and open the URL it
logs in a browser anywhere. The page it is sent back to normally fails to
load, unless something on the browser's machine serves port 8090; either
way, copy that page's address from the browser's address bar, paste it into
`mcp-proxy-authorize` and press Enter. A pasted address is accepted only
with the state of the sign-in it is waiting for.

Run `mcp-proxy-authorize` again if a server's token stops being accepted.
The proxy logs to `~/.local/state/mcp-proxy.log`.

GitHub is read through `gh`. ngrok's account server is registered in Claude
Code only, signed in from there, and the guard lets through only tools
whose names say they read. Claude's claude.ai connectors belong to the
account rather than this configuration: disconnect them in claude.ai's
settings to keep Claude to the proxy.

# replacing the devbox

The devbox is an Ubuntu host with Nix already on it, in ngrok's devbox AWS
account, reachable as `wesley` with UID 1000 through AWS SSM only. Create it
with ngrok's `nd devbox create`, under the name in the `devbox-name` secret
and in the region in `devbox-region`, passing `--idle-shutdown-timeout 30m`;
`nd devbox idle-shutdown --status` reads the timeout back. When nobody has
been connected for that long, it hibernates, and the next `ssh devbox` wakes
it, which can take several minutes. Processes left running there, agents in
zellij included, freeze until then.

`ssh devbox` runs `devbox-ssh-proxy`, which finds the instance by its `Name`
and `Owner` tags and hands it to ngrok's wake proxy. These are set up once on
the ngrok Mac, the first being the proxy itself:

``` bash
mkdir -p ~/.local/bin && gh api -H 'Accept: application/vnd.github.raw+json' repos/ngrok-private/ngrok/contents/scripts/devbox/ssh-proxy.sh > ~/.local/bin/ngrok-devbox-ssh-proxy && chmod 700 ~/.local/bin/ngrok-devbox-ssh-proxy
bk auth login
```

The AWS SSO login needs no command of its own: when the session has expired,
`ssh devbox` prints a device code to approve.

A recreated devbox needs no secret edit or rebuild, since it is found by name,
but it has a new host key, which ssh refuses until the old one is forgotten:

``` bash
ssh-keygen -R devbox
```

The home-manager generation is carried over by deploying it, but the following
are not. Each runs on the devbox. Until the first is done, the stock GnuPG
socket units hold the paths the agent forwards bind, so a plain `ssh devbox`
fails; run them over a connection without the forwards:

``` bash
ssh -t -o ClearAllForwardings=yes -o ControlPath=none devbox
```

Permit the forwarded GnuPG agent sockets to replace the ones already bound on
the host. The `RemoteForward` lines in the ngrok machine depend on this:

``` bash
echo 'StreamLocalBindUnlink yes' | sudo tee /etc/ssh/sshd_config.d/99-streamlocal-bind-unlink.conf
sudo sshd -t && sudo systemctl reload ssh.service
```

Keep the user's systemd manager running after the last connection closes, so
zellij sessions and the decrypted secrets survive a disconnect. This does not
keep the devbox awake, since the idle shutdown counts SSH sessions:

``` bash
sudo loginctl enable-linger wesley
```

The agent forwards ride the interactive `ssh devbox`, so the YubiKey is touched
only for a command run in the foreground. This naming the card means the SSH
agent is through:

``` bash
ssh devbox 'SSH_AUTH_SOCK=/run/user/1000/gnupg/S.gpg-agent.ssh ssh-add -l'
```

Secrets are decrypted through the other forward, `S.gpg-agent`, and once a
deploy has decrypted them this answers `active`:

``` bash
ssh devbox 'systemctl --user is-active sops-nix'
```

`gpg --card-status` on the devbox answers `Forbidden` even when everything is
working, because the socket it reaches is ngrok's restricted one.

`devz` on the ngrok Mac opens, or reattaches to, the zellij session `main` on
the devbox. When a Claude Code turn ends there and its plan has open
questions, zellij marks the pane as needing you: `Alt a` goes to the next
marked pane, in any tab or session, then to panes whose turn has ended, and
`Alt Shift a` lists them. Visiting a pane, or previewing it in the list,
clears its mark; the next turn's end sets it again while questions stay open.
`Alt a` skips a pane that was on screen when its turn ended, even once you
move to another tab: the pane you are in gets no mark, and one beside it is
marked on its frame alone.

To keep the devbox awake with nobody connected, run `devbox-awake` there: it
holds the idle shutdown off for 4 hours, or for a duration such as `30m` or
`12h`, at most 24 hours. `devbox-awake off` ends it early and
`devbox-awake status` says whether it is on. A reboot, or a later
`nd devbox idle-shutdown`, also ends it.

# updating systems

## nixOS

Assuming you're in this directory:

```bash
sudo nixos-rebuild switch --flake '.#framework'
```

## nix-darwin

Assuming you're in this directory:

```bash
darwin-rebuild switch --flake '.#artifact'
```

## home-manager

Assuming you're in this directory:

```bash
home-manager switch --flake '.#artifact'
```

## devbox

devbox runs Ubuntu rather than nixOS, so only its home-manager generation is
deployed, and it is pushed from another machine rather than switched in place.
From the dev shell in this directory:

``` bash
deploy --skip-checks '.#devbox'
```

The `devbox` host alias is written into `~/.ssh/config` by the ngrok machine, so
this only resolves there, and wakes the devbox if it is hibernated.

`--skip-checks` is required from a darwin machine. It suppresses one thing,
deploy-rs's `nix flake check`, which covers every machine in the flake rather
than the one being deployed; devbox is still evaluated and built. That check
fails here because evaluating the x230 configuration builds its Emacs
configuration, and that build is `x86_64-linux`:

```
error: Cannot build '...-emacs-treesit-grammars.drv'.
       Reason: platform mismatch
       Required system: 'x86_64-linux'
       Current system: 'aarch64-darwin'
```

Passing `--no-build` instead does not help, and cannot be aimed at the check
alone: deploy-rs forwards trailing arguments to its build and eval commands
too, and `nix build` rejects that flag. Deploying from an `x86_64-linux`
machine needs no such flag.

# troubleshooting

## nixOS

### stale lockfiles in `.gnupg/public-keys.d/` cause gpg to hang

Disabling `use_keyboxd` in `.gnupg/common.conf` does not migrate the public
keys in `public-keys.d/pubring.db` to a legacy ring. It can leave both
storage layouts present. The protected signature verifier refuses that
mixed layout; on Linux it supports only legacy public rings. Diagnose the
daemon and lock ownership before choosing a keyring migration.

### error with `command-not-found` helper function

```
DBI connect('dbname=/nix/var/nix/profiles/per-user/root/channels/nixos/programs.sqlite','',...) failed: unable to open database file at /run/current-system/sw/bin/command-not-found line 13.
cannot open database `/nix/var/nix/profiles/per-user/root/channels/nixos/programs.sqlite' at /run/current-system/sw/bin/command-not-found line 13.
```

The fix is to run `sudo nix-channel --update` to update the channel that this command uses to find software.

## macOS

### `$PATH` gets mangled

On MacOS, there is an `/etc/paths` file and an `/etc/paths.d` directory, which a tool called `path_helper` consults to put things on your `$PATH`. The default `/etc/profile` seems to be responsible for executing `path_helper`. This was never relevant to me or my Mac, until I noticed that everything Nix-related in my `$PATH` was suddenly moved to the end of the `$PATH`. This caused a lot of things to break, since, for example, I would end up using the `git` from `/usr/bin` rather than the one from `/etc/profiles/per-user`. I doubt the following is the "correct" way to fix this, but I seem to have resolved this issue by modifying the `/etc/paths` file using Nix.
