// Package prcli dispatches PR commands for agent-pr and agent-ops MCP tools.
package prcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/loop"
	"github.com/wesnel/agent-tools/internal/record"
	"github.com/wesnel/agent-tools/internal/redact"
	"github.com/wesnel/agent-tools/internal/refusal"
)

const Usage = `agent-pr: inspect and publish pull requests; prepare operator handoffs.

Reads (list, publication-status, merge-preview, stack, threads, status, ci,
logs and wait) and opening a draft work in ordinary sessions. ready, merge
belong to the operator and confirm on their terminal. Review-loop
automation is selected explicitly with the review-loop launcher.

Policy: apart from open and draft-comment, every write is to the head of an open PR, draft or
ready, by the authenticated user in the same repository and not the default
branch, re-checked before it is made. A ready PR's pushes add only fixups of
its own commits. open publishes a branch GitHub does not have, or takes one
GitHub has at the local tip, heading no open PR, whose commits beyond GitHub's
base have verified signatures by the protected operator key; never a default branch; and opens it as
a draft PR based on the default branch or on the head of another open PR by
the authenticated user in the same repository. open
refuses a new commit, and push a fixup, whose message breaks the rules git
sign-pass holds messages to: a subject of at most 72 characters without a
trailing period, no attribution lines, and on a fixup only Review-*
trailers.

A review loop is started by the operator with the review-loop launcher.
Bot replies and review requests run inside that session. Pending comments
can be drafted in ordinary sessions; the operator submits them in GitHub.
Where AGENT_PR_DRAFT_ONLY is set, as in a session review-watch starts, only
list, threads, ci, logs and draft-comment run.

Each push, reply, resolve and wait ci's result is logged in the plan of the
session that runs it: the plan naming the harness's session or this
worktree; open also adds the pull request it opened to the plan's
PULL_REQUESTS, linking the plans that name it too; reply --from also logs each thread it answers as finding-settled,
with --review ROUND.THREAD and the file's outcome. A failure to log is
printed on stderr and fails nothing.

  list --repo OWNER/NAME      read all open PRs, including drafts and forks, as JSON;
                              needs neither a checkout nor a review-loop session
  open --title T --body-file F [--base BASE] [--dry-run] [BRANCH]
                              push BRANCH (default HEAD) through the GitHub API, unless
                              GitHub has it at its tip already, and open it as a draft
                              PR against BASE (default: the default branch),
                              in BASE's PR's GitHub stack, as link puts it there; refuses
                              when BRANCH contains a remote branch BASE lacks, and names
                              the BASE to pass instead
  publication-status [--json] [BRANCH...]
                              read each BRANCH's publication step (default HEAD):
                              complete; open (a draft PR, for a branch GitHub
                              lacks, or has at its tip with no PR and verified operator
                              signatures); sign
                              (the operator's git sign-pass --push or --set-upstream,
                              with the agent-plan sign-id that mints its --notify ID,
                              warning of each fixup! it signs with no body);
                              push (a signed branch GitHub is behind); or blocked,
                              including divergent histories, saying what to fix
  merge-preview [PR|BRANCH]   read the PR and its open downstack PRs, destination, heads,
                              draft, CI and review state; UNKNOWN stays unknown
  ready [PR|BRANCH]           operator: confirm marking the preview's drafts ready;
                              PRs already ready are left alone
  stack [PR|BRANCH]           the stack of open PRs containing a PR (default HEAD's), as
                              their bases chain them, and GitHub's stack of that PR as
                              "github" (null when GitHub has it in none)
  link PR...                  put the PRs, by number or branch, bottom first, each based on
                              the one before, into one GitHub stack (see below)
  push [--dry-run] [--lease BRANCH=SHA]... [BRANCH...]
                              push through the GitHub API, a branch at a time, bottom up
                              (default: HEAD's branch alone; see below)
  threads [--all] PR          unresolved threads without pending comments; --all includes
                              pending and resolved threads; leaves review records untouched
  reply THREAD --body-file F  reply inside a bot's review thread (- reads stdin)
  reply --from F --round N    post the replies in a reply file (- reads stdin), each
                              logged as a finding settled in review round N
  resolve THREAD              resolve a bot thread with no pending comments and your answer last
  draft-comment PR (--finding F | --thread T) --body-file F
                              add to your pending review on any open PR in this repository;
                              --finding anchors the newest range at the current PR head;
                              --thread appends a pending reply; write the review summary
                              in GitHub's submission UI
  merge [--method M] [PR|BRANCH]
                              the operator's: merge the PR (default HEAD's) and every open
                              PR below it in its GitHub stack, by M (merge, the default,
                              squash or rebase), once answered y on the terminal (see below);
                              refused while a head holds fixup!, amend! or squash! commits
  request [--bot B] [--accept-failure CHECK] [PR...]
                              ask each bot that has not reviewed the head, once CI allows
                              and every thread it started has a reply
  status [PR...]              CI, each bot's review, open threads
  ci [PR...]                  checks on each head, compared with the base
  logs [--lines N] [--job ID] PR CHECK
                              the end of a failed or cancelled GitHub Actions job's log;
                              --job picks one of several checks named CHECK
  wait ci [--sha REV] [--grace S] [--timeout S] [--interval S] [PR...]
                              block until CI on each head finishes (exit 3 on timeout,
                              4 when a head has no checks)
  wait reviews [--timeout S] [--interval S] [PR...]
                              block until requested reviews land (exit 3 on timeout)
  sign-check                  squash the fixups of HEAD's stack unsigned in a throwaway
                              worktree and check every branch keeps its own commits and
                              its files, as the operator's git sign-pass --squash will
                              once the stack is approved
  end [PR...]                 delete your trigger comments, those holding a bot's
                              request comment

reply and resolve take only a thread whose every comment is a configured
bot's (its login pattern, on an account GitHub types Bot) or the
authenticated user's, on an open PR by the authenticated user in this
repository; a thread read in part is refused. Draft a person's reply with
draft-comment and submit it in GitHub.

merge-preview reads the selection shared by ready and merge. Publication
completion describes publishing the branch; use the preview for remote
merge state. ready lists the selected drafts on /dev/tty, confirms, and
marks them ready; it leaves already-ready PRs alone.

merge lists on /dev/tty the PRs GitHub's merge-async endpoint would merge,
the PR and every open PR below it in its GitHub stack, and asks GitHub once
the operator answers y there; without a terminal it refuses. It refuses a
draft among them, or one not the authenticated user's. The PR's head must
still be the one shown, or GitHub refuses. Heads, bases and membership are
rechecked after confirmation; lower heads can still change between that
read and GitHub's merge. GitHub merges in the background:
"status" is GitHub's answer (pending, merged, enqueued or failed) and "uuid"
the request's. Agents never run it.

push takes a branch's head on GitHub from --lease, else from its remote
tracking ref, and refuses when GitHub's head is another commit, so a push
made elsewhere is never overwritten; without a lease the local branch must
contain that head, so a rebased branch is pushed with --lease. Several
branches go in their stack's order, bottom up.

ci and logs read any accessible PR named by number in this repository,
including another author's, a fork, or a closed or merged PR. Closed and
merged PRs use their recorded head commit even if their branch has moved.
Branch names and the current-branch default select an open PR by the
authenticated user. wait, status, request and end require an open PR by
the authenticated user even when given a number.

link adds the PRs onto the top of the GitHub stack the lowest is in, or the
one the PR it is based on tops, or else makes a new stack of them; PRs
already in it, in order, are left alone. Every open PR in a stack it
changes must be the authenticated user's. When open cannot stack a PR, the
PR stays open and "unstacked" says why and which link to run later.

wait ci prints {"result": R, "prs": [...]}, where R is passed, failed (a check
fails that does not fail on the base), failedOnBase, cancelled (nothing
failed, but a check's latest run was cancelled), noChecks or timedOut. Of the
runs of one job in one workflow file started by one event on a head, only
the latest counts, so a run cancelled in favour of a newer one is neither
failed nor cancelled. It
exits 0 once CI has finished, 3 on timedOut, and 4 on noChecks: nothing
failed, but a head still had no checks --grace seconds (default 180) after
wait ci first saw it as the PR's head, as on a branch no CI runs on. CI that
takes longer than that to report its first check needs a longer --grace; a
--grace beyond --timeout makes such a head time out instead. It waits for the
PR's head to become the commit --sha names, or else the head branch's tip on
GitHub, and never reports an earlier head's checks. Each failed check gives
its state on the base (onBase); each failed or cancelled GitHub Actions job
gives the logs command that prints its log.

agent-pr may run outside the sandbox, with the operator's login. open's
title and body, each reply, draft and request's trigger comment are
refused, before anything is posted, while redaction would change them: name
a secret without its value. A placeholder such as $VAR, ${VAR}, <token> or
{{ .Values.x }}, or an obvious example value, passes.

A reply file has a section per thread: a line "=== thread THREAD OUTCOME",
or "=== thread THREAD OUTCOME resolve" to resolve the thread after
replying, then the Markdown reply up to the next such line. OUTCOME is how
the reply settles the thread: fix, rebut, defer, duplicate-of, belongs-in
or needs-operator. Every line starting "=== thread" is a header. Every
thread is checked before anything is posted. A thread already resolved
still gets its reply, and is reported resolved without being resolved
again.

A review record that fails its structure check, which only a hand edit
makes, refuses draft-comment with exit 5; the operator fixes or
deletes it.


`

// DraftOnlyEnv, set to anything, holds agent-pr to draftOnly's commands.
// review-watch sets it on the sessions it starts.
const DraftOnlyEnv = "AGENT_PR_DRAFT_ONLY"

// draftOnly is what a session that only reviews needs: reads, and the
// comment the operator submits. Any other command, one added later
// included, is refused.
var draftOnly = []string{"list", "threads", "ci", "logs", "draft-comment"}

// checkDraftOnly refuses a command DraftOnlyEnv holds the session from.
func checkDraftOnly(ctx context.Context, command string) error {
	if env.From(ctx).Get(DraftOnlyEnv) == "" || slices.Contains(draftOnly, command) {
		return nil
	}
	return refusal.New("%s holds this session to drafting comments (%s); it cannot run %s",
		DraftOnlyEnv, strings.Join(draftOnly, ", "), command)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// Main handles agent-pr arguments and streams, returning its exit status.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, Usage)
		return 2
	}
	if cli.IsHelp(args[0]) {
		fmt.Fprint(stdout, Usage)
		return 0
	}
	return Run(env.With(context.Background(), env.Process()), args[0], args[1:], stdin, stdout, stderr)
}

// Run dispatches one PR command, in the Env of ctx, and returns its exit
// status.
func Run(ctx context.Context, command string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := checkDraftOnly(ctx, command); err != nil {
		return cli.Report("agent-pr", nil, err, 0, stdout, stderr)
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	var (
		dryRun   = flags.Bool("dry-run", false, "")
		all      = flags.Bool("all", false, "")
		bodyFile = flags.String("body-file", "", "")
		base     = flags.String("base", "", "")
		title    = flags.String("title", "", "")
		from     = flags.String("from", "", "")
		finding  = flags.String("finding", "", "")
		thread   = flags.String("thread", "", "")
		round    = flags.Int("round", 0, "")
		lines    = flags.Int("lines", 200, "")
		job      = flags.Int64("job", 0, "")
		timeout  = flags.Int("timeout", 240, "")
		interval = flags.Int("interval", 30, "")
		sha      = flags.String("sha", "", "")
		grace    = flags.Int("grace", 180, "")
		asJSON   = flags.Bool("json", false, "")
		method   = flags.String("method", "", "")
		repo     = flags.String("repo", "", "")
		bots     multi
		accepted multi
		leases   multi
	)
	flags.Var(&bots, "bot", "")
	flags.Var(&accepted, "accept-failure", "")
	flags.Var(&leases, "lease", "")
	if code, ok := cli.Parse(flags, interleave(args), Usage, stdout, stderr); !ok {
		return code
	}
	rest := flags.Args()
	if command == "list" {
		if len(rest) != 0 {
			return cli.Report("agent-pr", nil, errors.New("list takes --repo OWNER/NAME and no positional arguments"), 0, stdout, stderr)
		}
		result, err := loop.Inventory(ctx, *repo)
		return cli.Report("agent-pr", result, err, 0, stdout, stderr)
	}
	if *repo != "" {
		return cli.Report("agent-pr", nil, errors.New("--repo is supported by list; run other commands in the repository's checkout"), 0, stdout, stderr)
	}
	if err := git.In(ctx).CheckLocation(); err != nil {
		return cli.Report("agent-pr", nil, err, 0, stdout, stderr)
	}
	if err := git.In(ctx).CheckConfig(""); err != nil {
		return cli.Report("agent-pr", nil, err, 0, stdout, stderr)
	}
	need := func(n int) error { return needArgs(command, rest, n) }
	body := func() (string, error) { return commandBody(command, *bodyFile, stdin) }

	var result any
	var err error
	code := 0
	switch command {
	case "open":
		result, err = openCommand(ctx, rest, *base, *title, *dryRun, body)
	case "publication-status":
		var steps []loop.NextStep
		if steps, err = loop.Next(ctx, rest); err == nil && !*asJSON {
			fmt.Fprint(stdout, loop.FormatNext(steps))
			return 0
		}
		result = steps
	case "stack":
		result, err = stackCommand(ctx, rest)
	case "link":
		result, err = loop.Link(ctx, rest)
	case "merge":
		result, err = mergeCommand(ctx, rest, *method)
	case "merge-preview":
		result, err = mergeInspectionCommand(ctx, command, rest)
	case "ready":
		result, err = mergeInspectionCommand(ctx, command, rest)
		return reportReady(result, err, stdout, stderr)
	case "push":
		result, err = pushCommand(ctx, rest, leases, *dryRun)
	case "threads":
		result, err = threadsCommand(ctx, rest, *all)
	case "reply":
		result, err = replyCommand(ctx, rest, *from, *bodyFile, *round, stdin, body)
	case "resolve":
		if err = need(1); err == nil {
			result, err = loop.Resolve(ctx, rest[0])
		}
	case "draft-comment":
		result, err = draftCommentCommand(ctx, rest, *finding, *thread, body)
	case "request":
		result, err = loop.Request(ctx, rest, bots, accepted)
	case "status":
		result, err = loop.Status(ctx, rest)
	case "ci":
		result, err = loop.CIStatuses(ctx, rest)
	case "logs":
		if err = need(2); err == nil {
			var text string
			if text, err = loop.Logs(ctx, rest[0], rest[1], *job, *lines); err == nil {
				fmt.Fprintln(stdout, text)
				return 0
			}
		}
	case "wait":
		result, err, code = waitCommand(ctx, flags, rest, *sha, *timeout, *interval, *grace)
	case "sign-check":
		result, err = loop.SignCheck(ctx)
	case "end":
		result, err = loop.End(ctx, rest)
	default:
		fmt.Fprint(stderr, Usage)
		return 2
	}

	var drift *record.DriftError
	if errors.As(err, &drift) {
		fmt.Fprintf(stderr, "agent-pr: refused: %s\n", drift)
		return record.DriftExit
	}
	return cli.Report("agent-pr", result, err, code, stdout, stderr)
}

func parsePRNumber(arg string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
	if err != nil {
		return 0, fmt.Errorf("%q is not a PR number", arg)
	}
	return n, nil
}

func openCommand(ctx context.Context, rest []string, base, title string, dryRun bool, body func() (string, error)) (any, error) {
	if len(rest) > 1 {
		return nil, errors.New("open takes at most one branch; see agent-pr --help")
	}
	branch := ""
	if len(rest) == 1 {
		branch = rest[0]
	}
	var text string
	var err error
	if err = redact.Outgoing(title); err != nil {
		return nil, err
	}
	if text, err = body(); err == nil {
		return loop.Open(ctx, branch, base, title, text, dryRun)
	}
	return nil, err
}

func stackCommand(ctx context.Context, rest []string) (any, error) {
	if len(rest) > 1 {
		return nil, errors.New("stack takes at most one PR or branch; see agent-pr --help")
	}
	target := ""
	if len(rest) == 1 {
		target = rest[0]
	}
	return loop.Stack(ctx, target)
}

func mergeCommand(ctx context.Context, rest []string, method string) (any, error) {
	if len(rest) > 1 {
		return nil, errors.New("merge takes at most one PR or branch, the top of what to merge; see agent-pr --help")
	}
	target := ""
	if len(rest) == 1 {
		target = rest[0]
	}
	return loop.Merge(ctx, target, method)
}

var runReady = loop.Ready

func mergeInspectionCommand(ctx context.Context, command string, rest []string) (any, error) {
	if len(rest) > 1 {
		return nil, fmt.Errorf("%s takes at most one PR or branch; see agent-pr --help", command)
	}
	target := ""
	if len(rest) == 1 {
		target = rest[0]
	}
	if command == "ready" {
		return runReady(ctx, target)
	}
	return loop.MergePreview(ctx, target)
}

func reportReady(result any, err error, stdout, stderr io.Writer) int {
	if err != nil && result != nil {
		if code := cli.Report("agent-pr", result, nil, 0, stdout, stderr); code != 0 {
			return code
		}
	}
	return cli.Report("agent-pr", result, err, 0, stdout, stderr)
}

func pushCommand(ctx context.Context, rest, leases []string, dryRun bool) (any, error) {
	byBranch := map[string]string{}
	for _, l := range leases {
		b, oid, ok := strings.Cut(l, "=")
		if !ok || b == "" || oid == "" {
			return nil, fmt.Errorf("--lease takes BRANCH=SHA, not %q", l)
		}
		byBranch[b] = oid
	}
	return loop.Push(ctx, rest, byBranch, dryRun)
}

func threadsCommand(ctx context.Context, rest []string, all bool) (any, error) {
	if err := needArgs("threads", rest, 1); err != nil {
		return nil, err
	}
	n, err := parsePRNumber(rest[0])
	if err != nil {
		return nil, err
	}
	return loop.Threads(ctx, n, all)
}

func replyCommand(ctx context.Context, rest []string, from, bodyFile string, round int, stdin io.Reader, body func() (string, error)) (any, error) {
	if from != "" {
		return replyFrom(ctx, from, bodyFile, round, rest, stdin)
	}
	if err := needArgs("reply", rest, 1); err != nil {
		return nil, err
	}
	text, err := body()
	if err != nil {
		return nil, err
	}
	return loop.Reply(ctx, rest[0], text)
}

func draftCommentCommand(ctx context.Context, rest []string, finding, thread string, body func() (string, error)) (any, error) {
	if err := needArgs("draft-comment", rest, 1); err != nil {
		return nil, err
	}
	var targets []loop.DraftTarget
	if finding != "" {
		targets = append(targets, loop.DraftTarget{Kind: "finding", ID: finding})
	}
	if thread != "" {
		targets = append(targets, loop.DraftTarget{Kind: "thread", ID: thread})
	}
	if len(targets) != 1 {
		return nil, errors.New("draft-comment needs one target: --finding or --thread")
	}
	n, err := parsePRNumber(rest[0])
	if err != nil {
		return nil, err
	}
	text, err := body()
	if err != nil {
		return nil, err
	}
	return loop.DraftComment(ctx, n, targets[0], text)
}

func waitCommand(ctx context.Context, flags *flag.FlagSet, rest []string, sha string, timeout, interval, grace int) (any, error, int) {
	var result any
	var err error
	code := 0
	if len(rest) == 0 || (rest[0] != "ci" && rest[0] != "reviews") {
		return nil, errors.New("wait takes ci or reviews"), 0
	}
	target := rest[0]
	rest = rest[1:]
	wait, every := time.Duration(timeout)*time.Second, time.Duration(interval)*time.Second
	ciOnly := sha != ""
	flags.Visit(func(f *flag.Flag) { ciOnly = ciOnly || f.Name == "grace" })
	settled := false
	switch {
	case target == "ci":
		var w *loop.CIWait
		w, settled, err = loop.WaitCI(ctx, rest, sha, wait, every, time.Duration(grace)*time.Second)
		result = w
		if err == nil && w.Result == "noChecks" {
			code = 4
		}
	case ciOnly:
		err = errors.New("--sha and --grace are for wait ci")
	default:
		result, settled, err = loop.WaitReviews(ctx, rest, wait, every)
	}
	if !settled {
		code = 3
	}
	return result, err, code
}

func needArgs(command string, rest []string, n int) error {
	if len(rest) != n {
		return fmt.Errorf("%s takes %d argument(s); see agent-pr --help", command, n)
	}
	return nil
}

// replyFrom posts the replies in a reply file (- for stdin), answering
// review round round.
func replyFrom(ctx context.Context, path, bodyFile string, round int, rest []string, stdin io.Reader) (any, error) {
	if bodyFile != "" || len(rest) != 0 {
		return nil, errors.New("reply --from takes no THREAD and no --body-file; the file names the threads")
	}
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path) //nolint:gosec // the caller's own file; agent_ops and the sandbox refuse a credential's path, and redact.Outgoing what would leak
	}
	if err != nil {
		return nil, err
	}
	plan, err := loop.ParseReplies(string(data))
	if err != nil {
		return nil, err
	}
	for _, r := range plan {
		if err := redact.Outgoing(r.Body); err != nil {
			return nil, fmt.Errorf("the reply to %s: %w", r.Thread, err)
		}
	}
	return loop.ReplyAll(ctx, plan, round)
}

// interleave moves flags ahead of positional arguments, since the standard
// flag package stops at the first positional one.
func interleave(args []string) []string {
	takesValue := map[string]bool{"-body-file": true, "--body-file": true, "-from": true, "--from": true, "-lines": true, "--lines": true,
		"-finding": true, "--finding": true, "-thread": true, "--thread": true,
		"-timeout": true, "--timeout": true, "-interval": true, "--interval": true, "-bot": true, "--bot": true,
		"-accept-failure": true, "--accept-failure": true, "-base": true, "--base": true, "-title": true, "--title": true,
		"-sha": true, "--sha": true, "-grace": true, "--grace": true, "-lease": true, "--lease": true,
		"-method": true, "--method": true, "-job": true, "--job": true}
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if takesValue[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, a)
	}
	return append(flags, positional...)
}

func commandBody(command, bodyFile string, stdin io.Reader) (string, error) {
	var data []byte
	var err error
	switch bodyFile {
	case "":
		err = fmt.Errorf("%s needs --body-file", command)
	case "-":
		data, err = io.ReadAll(stdin)
	default:
		data, err = os.ReadFile(bodyFile) //nolint:gosec // the caller's own file; agent_ops and the sandbox refuse a credential's path, and redact.Outgoing what would leak
	}
	if err == nil {
		err = redact.Outgoing(string(data))
	}
	return string(data), err
}
