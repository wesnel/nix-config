package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/wesnel/agent-tools/internal/claudesession"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/gitgrant"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/loop"
	"github.com/wesnel/agent-tools/internal/prcli"
	"github.com/wesnel/agent-tools/internal/review"
)

// The mcp subcommand serves the GitHub, review and plan operations a Codex
// or Claude Code session cannot run in its sandbox, which denies the gh
// login and the reviewers' credentials to its commands, as tools of a
// stdio MCP server the harness starts as a process of its own, outside
// that sandbox. Each tool runs a GitHub read or one agent-pr, agent-review
// or agent-plan command from typed arguments: no tool takes a shell line,
// gh arguments or argv. The operations read the gh login themselves, as
// they do on the command line, and print what they print there. Each
// harness preapproves the tools approved-tools.json classes for it.

// mcpParam is one argument of a tool.
type mcpParam struct {
	name     string
	kind     paramKind
	required bool
	enum     []string
	max      int // when set, a number is from 1 to max
	desc     string
}

type paramKind int

const (
	text    paramKind = iota // a string
	number                   // an integer
	toggle                   // a boolean
	texts                    // an array of strings
	file                     // a path to a file in the worktree, absolute or relative to it
	literal                  // literal data; plan tools encode it as --flag=value
)

// mcpTool is one tool: its argv from its checked arguments, and what runs
// it. A tool without noWorktree also takes worktree, where it runs.
type mcpTool struct {
	name, desc string
	params     []mcpParam
	noWorktree bool
	// needsEnv names the variable of the server's own environment, set
	// where a harness registers the server, without which the server
	// neither lists nor runs the tool; "" for a tool every server has.
	needsEnv string
	argv     func(a mcpArgs) []string
	run      func(ctx context.Context, argv []string, stdout, stderr io.Writer) int
}

// served are the tools of a server whose environment is e.
func served(e env.Env) []mcpTool {
	return slices.DeleteFunc(slices.Clone(mcpTools), func(t mcpTool) bool {
		return t.needsEnv != "" && e.Get(t.needsEnv) == ""
	})
}

// mcpArgs are a call's arguments, checked against its tool's params, with
// each file resolved to its absolute path.
type mcpArgs map[string]any

func (a mcpArgs) str(name string) string { s, _ := a[name].(string); return s }
func (a mcpArgs) strs(name string) []string {
	s, _ := a[name].([]string)
	return s
}
func (a mcpArgs) on(name string) bool { b, _ := a[name].(bool); return b }

// opt appends flag and the argument's value when the call gives it.
func (a mcpArgs) opt(argv []string, flag, name string) []string {
	switch v := a[name].(type) {
	case string:
		return append(argv, flag, v)
	case int:
		return append(argv, flag, strconv.Itoa(v))
	case bool:
		if v {
			return append(argv, flag)
		}
	case []string:
		for _, s := range v {
			argv = append(argv, flag, s)
		}
	}
	return argv
}

func prTool(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	return prcli.Run(ctx, argv[0], argv[1:], strings.NewReader(""), stdout, stderr)
}

// replyTool requires the loop session before dispatching a bot reply.
func replyTool(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	if env.From(ctx).Get(loop.SessionEnv) != "1" {
		fmt.Fprintln(stderr, "agent-ops: refused: agent_pr_reply requires a review-loop session; use agent_pr_draft_comment for a pending reply")
		return 2
	}
	return prTool(ctx, argv, stdout, stderr)
}

func reviewTool(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	return review.Main(ctx, argv, strings.NewReader(""), stdout, stderr)
}

// The arguments several tools share.
var (
	prsParam   = mcpParam{name: "prs", kind: texts, desc: "PRs by number or branch; default: the worktree's branch's"}
	dryRun     = mcpParam{name: "dry_run", kind: toggle, desc: "check and print what would be done, doing nothing"}
	sourceParm = mcpParam{name: "source", kind: text, required: true,
		desc: "of the worktree's repository, a range BASE..TIP, a branch, or . for its uncommitted work; or a pull request, OWNER/NAME#N or N for origin's"}
)

// mcpTools are the server's tools, each named for the command it runs:
// agent-pr X is agent_pr_X and agent-review X is agent_review_X, dashes as
// underscores, and each flag is the argument of its name.
var mcpTools = []mcpTool{
	{name: "agent_pr_list", desc: "agent-pr list: read every open PR in a repository, including drafts and forks, without a checkout or review-loop mode.",
		params:     []mcpParam{{name: "repo", kind: text, required: true, desc: "GitHub repository OWNER/NAME"}},
		noWorktree: true,
		argv:       func(a mcpArgs) []string { return []string{"list", "--repo", a.str("repo")} }, run: prTool},
	{name: "agent_pr_publication_status", desc: "agent-pr publication-status: read each branch's publication step: open an unsigned draft PR, sign, push, complete, or blocked. Completion describes publication only.",
		params: []mcpParam{{name: "branches", kind: texts, desc: "branches to inspect; default: the worktree's branch"}},
		argv: func(a mcpArgs) []string {
			return append([]string{"publication-status", "--json"}, a.strs("branches")...)
		}, run: prTool},
	{name: "agent_pr_merge_preview", desc: "agent-pr merge-preview: read the PR and its open downstack PRs, destination, heads, draft, CI and review state. Does not mark ready or merge.",
		params: []mcpParam{{name: "target", kind: text, desc: "a PR by number or branch; default: the worktree's branch's"}},
		argv: func(a mcpArgs) []string {
			if target := a.str("target"); target != "" {
				return []string{"merge-preview", target}
			}
			return []string{"merge-preview"}
		}, run: prTool},
	{name: "agent_pr_open", desc: "agent-pr open: push a branch GitHub does not have through the API and open it as a draft PR.",
		params: []mcpParam{{name: "title", kind: text, required: true, desc: "the PR's title"},
			{name: "body_file", kind: file, required: true, desc: "the description, a Markdown file in the worktree"},
			{name: "base", kind: text, desc: "the base branch; default: the default branch"},
			{name: "branch", kind: text, desc: "the branch; default: the worktree's"}, dryRun},
		argv: func(a mcpArgs) []string {
			argv := a.opt([]string{"open", "--title", a.str("title"), "--body-file", a.str("body_file")}, "--base", "base")
			argv = a.opt(argv, "--dry-run", "dry_run")
			if b := a.str("branch"); b != "" {
				argv = append(argv, b)
			}
			return argv
		}, run: prTool},
	{name: "agent_pr_stack", desc: "agent-pr stack: the stack of open PRs containing a PR, and GitHub's stack of it.",
		params: []mcpParam{{name: "target", kind: text, desc: "a PR by number or branch; default: the worktree's branch's"}},
		argv: func(a mcpArgs) []string {
			if t := a.str("target"); t != "" {
				return []string{"stack", t}
			}
			return []string{"stack"}
		}, run: prTool},
	{name: "agent_pr_link", desc: "agent-pr link: put PRs, bottom first, each based on the one before, into one GitHub stack.",
		params: []mcpParam{{name: "prs", kind: texts, required: true, desc: "PRs by number or branch, bottom first"}},
		argv:   func(a mcpArgs) []string { return append([]string{"link"}, a.strs("prs")...) }, run: prTool},
	{name: "agent_pr_push", desc: "agent-pr push: push branches through the GitHub API, bottom up, in a review loop.",
		params: []mcpParam{{name: "branches", kind: texts, desc: "branches, bottom first; default: the worktree's"},
			{name: "lease", kind: texts, desc: "BRANCH=SHA, the head GitHub must have for a rebased branch"}, dryRun},
		argv: func(a mcpArgs) []string {
			argv := a.opt(a.opt([]string{"push"}, "--lease", "lease"), "--dry-run", "dry_run")
			return append(argv, a.strs("branches")...)
		}, run: prTool},
	{name: "agent_pr_threads", desc: "agent-pr threads: read unresolved review threads without pending comments, without changing review records.",
		params: []mcpParam{{name: "pr", kind: number, required: true, desc: "the PR's number"},
			{name: "all", kind: toggle, desc: "include resolved threads and threads with pending comments"}},
		argv: func(a mcpArgs) []string {
			return append(a.opt([]string{"threads"}, "--all", "all"), strconv.Itoa(a["pr"].(int)))
		}, run: prTool},
	{name: "agent_pr_reply", desc: "agent-pr reply --from: post the replies in a reply file, resolving the threads it marks, " +
		"each logged as a finding settled with its outcome.",
		params: []mcpParam{{name: "replies_file", kind: file, required: true,
			desc: "the reply file in the worktree: per thread a line `=== thread THREAD OUTCOME` or " +
				"`=== thread THREAD OUTCOME resolve`, OUTCOME a Triage outcome, then the reply"},
			{name: "round", kind: number, required: true, desc: "the review round the replies answer, from 1"}},
		argv: func(a mcpArgs) []string {
			return []string{"reply", "--from", a.str("replies_file"), "--round", strconv.Itoa(a["round"].(int))}
		}, run: replyTool},
	{name: "agent_pr_resolve", desc: "agent-pr resolve: resolve a bot's review thread that has no pending comments and whose last comment is the viewer's answer.",
		params: []mcpParam{{name: "thread", kind: text, required: true, desc: "the thread's ID, from agent_pr_threads"}},
		argv:   func(a mcpArgs) []string { return []string{"resolve", a.str("thread")} }, run: prTool},
	{name: "agent_pr_draft_comment", desc: "agent-pr draft-comment: add to the viewer pending review for the operator to submit in GitHub.",
		params: []mcpParam{{name: "pr", kind: number, required: true, desc: "the pull request number"},
			{name: "finding", kind: text, desc: "finding ID in the newest review range"},
			{name: "thread", kind: text, desc: "thread ID for a pending reply"},
			{name: "body_file", kind: file, required: true, desc: "Markdown body in the worktree"}},
		argv: func(a mcpArgs) []string {
			args := []string{"draft-comment", strconv.Itoa(a["pr"].(int)), "--body-file", a.str("body_file")}
			args = a.opt(args, "--finding", "finding")
			return a.opt(args, "--thread", "thread")
		}, run: prTool},
	{name: "agent_pr_request", desc: "agent-pr request: ask each configured bot that has not reviewed the head to review, once CI allows.",
		params: []mcpParam{{name: "bot", kind: texts, desc: "only these bots"}, prsParam},
		argv: func(a mcpArgs) []string {
			return append(a.opt([]string{"request"}, "--bot", "bot"), a.strs("prs")...)
		}, run: prTool},
	{name: "agent_pr_status", desc: "agent-pr status: CI, each bot's review and the open threads of PRs.",
		params: []mcpParam{prsParam},
		argv:   func(a mcpArgs) []string { return append([]string{"status"}, a.strs("prs")...) }, run: prTool},
	{name: "agent_pr_ci", desc: "agent-pr ci: the checks on each PR's head, compared with its base. Explicit PR numbers may name any accessible PR, including another author's, a fork, or a closed PR.",
		params: []mcpParam{prsParam},
		argv:   func(a mcpArgs) []string { return append([]string{"ci"}, a.strs("prs")...) }, run: prTool},
	{name: "agent_pr_logs", desc: "agent-pr logs: the end of a failed or cancelled GitHub Actions job's log. Explicit PR numbers may name any accessible PR, including another author's, a fork, or a closed PR.",
		params: []mcpParam{{name: "pr", kind: text, required: true, desc: "the PR by number or branch"},
			{name: "check", kind: text, required: true, desc: "the check's name"},
			// A job ID passes 2^31, which a number argument may not.
			{name: "job", kind: text, desc: "the job's ID, as the check's logs command gives it; picks one of several checks of that name"},
			{name: "lines", kind: number, desc: "lines from the end; default 200"}},
		argv: func(a mcpArgs) []string {
			argv := a.opt(a.opt([]string{"logs"}, "--lines", "lines"), "--job", "job")
			return append(argv, a.str("pr"), a.str("check"))
		}, run: prTool},
	{name: "agent_pr_wait", desc: "agent-pr wait: block until CI on each head finishes (exit 3 on timeout, 4 when a head has no checks), " +
		"or until requested reviews land (exit 3 on timeout).",
		params: []mcpParam{{name: "for", kind: text, required: true, enum: []string{"ci", "reviews"}, desc: "what to wait for"},
			{name: "sha", kind: text, desc: "ci only: the commit the PR's head must become"},
			{name: "grace", kind: number, desc: "ci only: seconds a head may have no checks; default 180"},
			{name: "timeout", kind: number, desc: "seconds; default 240"}, prsParam},
		argv: func(a mcpArgs) []string {
			argv := a.opt(a.opt(a.opt([]string{"wait", a.str("for")}, "--sha", "sha"), "--grace", "grace"), "--timeout", "timeout")
			return append(argv, a.strs("prs")...)
		}, run: prTool},
	{name: "agent_pr_sign_check", desc: "agent-pr sign-check: squash the fixups of the worktree's stack unsigned in a throwaway " +
		"worktree and check every branch keeps its own commits and files.",
		argv: func(mcpArgs) []string { return []string{"sign-check"} }, run: prTool},
	{name: "agent_pr_end", desc: "agent-pr end: delete your review-request trigger comments.",
		params: []mcpParam{prsParam},
		argv:   func(a mcpArgs) []string { return append([]string{"end"}, a.strs("prs")...) }, run: prTool},

	{name: "agent_review", desc: "agent-review: review a range, a branch, uncommitted work or a pull request with reviewers that " +
		"did not write it, and keep their findings in its review record, named by the range it prints. " +
		"Exit 3: open findings; 4: a reviewer could not run here.",
		params: []mcpParam{sourceParm,
			{name: "reviewer", kind: texts, desc: "reviewer types to run (agent-review -h); default: one general review; specialists and guide require explicit selection"},
			{name: "plan", kind: text, desc: "the plan, its file or name, whose Goal is the goal statement; required for all but a pull request"},
			{name: "part", kind: text, desc: "the plan's part whose Goal to read, as P1"},
			{name: "items", kind: file, desc: "the items the change answers, a file in the worktree"},
			{name: "red_check", kind: file, desc: "Author-run git red-check BASE..TIP JSON in the worktree; required for configured named checks, passed to every reviewer with exact endpoint and command validation"},
			{name: "description", kind: file, desc: "the PR description, a file in the worktree"},
			{name: "timeout", kind: number, desc: "seconds before a reviewer is stopped; default 1800"},
			{name: "print_prompt", kind: toggle, desc: "print the one reviewer's prompt and run no review, for a sub-agent to run where the reviewer cannot"},
			{name: "out", kind: text, desc: "with print_prompt: the new file, under a scratch directory such as /tmp, the prompt is written to, its path printed alone"}},
		argv: func(a mcpArgs) []string {
			argv := a.opt(nil, "--reviewer", "reviewer")
			for _, f := range []string{"plan", "part", "items", "red_check", "description", "timeout", "print_prompt", "out"} {
				argv = a.opt(argv, "--"+strings.ReplaceAll(f, "_", "-"), f)
			}
			return append(argv, a.str("source"))
		}, run: reviewTool},
	{name: "agent_review_ask", desc: "agent-review ask: a second opinion on a design question from another model family, " +
		"judged from the named files of the worktree's repository alone.",
		params: []mcpParam{{name: "question", kind: file, required: true, desc: "the question, a file in the worktree"},
			{name: "paths", kind: texts, required: true, desc: "the repository's files the answer rests on"},
			{name: "reviewer", kind: text, desc: "the reviewer type; default: the other model family"},
			{name: "print_prompt", kind: toggle, desc: "print the prompt and ask no one, for a sub-agent to answer where the reviewer cannot run"}},
		argv: func(a mcpArgs) []string {
			argv := a.opt(a.opt([]string{"ask"}, "--reviewer", "reviewer"), "--print-prompt", "print_prompt")
			return append(append(argv, "--question", a.str("question")), a.strs("paths")...)
		}, run: reviewTool},
	{name: "agent_review_availability", desc: "agent-review availability: each review provider's hold, calling neither; " +
		"disable holds one the operator says is exhausted or must not be called, and clear ends its hold.",
		params: []mcpParam{{name: "disable", kind: text, enum: []string{"claude", "codex"}, desc: "the provider to hold"},
			{name: "clear", kind: text, enum: []string{"claude", "codex"}, desc: "the provider whose hold ends"}},
		argv: func(a mcpArgs) []string {
			return a.opt(a.opt([]string{"availability"}, "--disable", "disable"), "--clear", "clear")
		}, run: reviewTool},
	{name: "agent_review_settle", desc: "agent-review settle: record how a finding of a review was settled, in its record.",
		params: []mcpParam{sourceParm, {name: "finding", kind: text, required: true, desc: "the finding's record ID, as F3"},
			{name: "outcome", kind: text, required: true, desc: "the review-change skill's Triage outcome, or open"},
			{name: "target", kind: text, desc: "for duplicate-of and belongs-in: the finding or branch"},
			{name: "reason_file", kind: file, desc: "the reason, a file in the worktree"}},
		argv: func(a mcpArgs) []string {
			argv := []string{"settle", a.str("source"), a.str("finding"), a.str("outcome")}
			return a.opt(a.opt(argv, "--target", "target"), "--reason-file", "reason_file")
		}, run: reviewTool},
	{name: "agent_review_show", desc: "agent-review show: print the review record of a range, a branch, uncommitted work or a pull request.",
		params: []mcpParam{sourceParm},
		argv:   func(a mcpArgs) []string { return []string{"show", a.str("source")} }, run: reviewTool},

	{name: "github_profile", desc: "The name and pronouns a GitHub user's profile lists, null where it lists none.",
		params:     []mcpParam{{name: "login", kind: text, required: true, desc: "the user's login"}},
		noWorktree: true, argv: func(a mcpArgs) []string { return []string{a.str("login")} }, run: githubProfile},
	{name: "github_pr_diff", desc: "Read a PR's unified diff and base/head SHAs without a checkout. Fails if the revisions move or the response is incomplete or exceeds 16 MiB.",
		params: []mcpParam{{name: "repo", kind: text, required: true, desc: "GitHub repository OWNER/NAME"},
			{name: "number", kind: number, required: true, desc: "positive pull request number"}},
		noWorktree: true, argv: func(a mcpArgs) []string { return []string{a.str("repo"), strconv.Itoa(a["number"].(int))} }, run: githubPRDiff},
	{name: "github_pr_view", desc: "Read a PR's metadata, description, discussion comments, reviews and inline comments without a checkout. Reads every page or fails explicitly; discussion may change during collection.",
		params: []mcpParam{{name: "repo", kind: text, required: true, desc: "GitHub repository OWNER/NAME"},
			{name: "number", kind: number, required: true, desc: "positive pull request number"}},
		noWorktree: true, argv: func(a mcpArgs) []string { return []string{a.str("repo"), strconv.Itoa(a["number"].(int))} }, run: githubPRView},
	{name: "github_pr_search", desc: "List a repository's pull requests that match GitHub search qualifiers: each one's number, title, URL, state (open, closed or merged), author, draft flag and times, never its description. " +
		"total_count is how many match in all; incomplete_results says GitHub's search timed out.",
		params: []mcpParam{{name: "repo", kind: text, required: true, desc: "GitHub repository OWNER/NAME"},
			{name: "search", kind: literal, desc: "GitHub search qualifiers, such as `author:@me is:open` or `updated:>=2026-10-30`; default: every pull request"},
			{name: "limit", kind: number, desc: "the most pull requests to list, 1 to 1000; default 100"}},
		noWorktree: true, argv: func(a mcpArgs) []string {
			limit := githubSearchPage
			if n, ok := a["limit"].(int); ok {
				limit = n
			}
			return []string{a.str("repo"), a.str("search"), strconv.Itoa(limit)}
		}, run: githubPRSearch},
	{name: "github_file", desc: "Read a repository text file at an exact commit without a checkout. Returns content and blob SHA; refuses omitted, binary or non-file content. GitHub may resolve an in-repository symlink.",
		params: []mcpParam{{name: "repo", kind: text, required: true, desc: "GitHub repository OWNER/NAME"},
			{name: "commit", kind: text, required: true, desc: "full 40-character commit SHA"},
			{name: "path", kind: literal, required: true, desc: "repository-relative file path, not a local file"}},
		noWorktree: true, argv: func(a mcpArgs) []string { return []string{a.str("repo"), a.str("commit"), a.str("path")} }, run: githubFile},
}

// githubProfile prints the profile of the login argv names.
func githubProfile(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	var data struct {
		User *struct {
			Name     *string `json:"name"`
			Pronouns *string `json:"pronouns"`
		} `json:"user"`
	}
	err := gh.GraphQL(ctx, `query($login: String!) { user(login: $login) { name pronouns } }`, map[string]any{"login": argv[0]}, &data)
	if err == nil && data.User == nil {
		err = fmt.Errorf("GitHub has no user %s", argv[0])
	}
	var result any
	if err == nil {
		result = map[string]any{"login": argv[0], "name": data.User.Name, "pronouns": data.User.Pronouns}
	}
	return cli.Report("agent-ops mcp", result, err, 0, stdout, stderr)
}

// schema is t's input schema, which takes nothing it does not name.
func (t mcpTool) schema() map[string]any {
	properties := map[string]any{}
	required := []string{}
	params := t.params
	if !t.noWorktree {
		params = append([]mcpParam{{name: "worktree", kind: text, required: true,
			desc: "the absolute path of the git worktree to run in"}}, params...)
	}
	for _, p := range params {
		var s map[string]any
		switch p.kind {
		case text, file, literal:
			s = map[string]any{"type": "string"}
		case number:
			s = map[string]any{"type": "integer"}
			if p.max > 0 {
				s["minimum"], s["maximum"] = 1, p.max
			}
		case toggle:
			s = map[string]any{"type": "boolean"}
		case texts:
			s = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
		}
		if p.enum != nil {
			s["enum"] = p.enum
		}
		s["description"] = p.desc
		properties[p.name] = s
		if p.required {
			required = append(required, p.name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

// check returns the call's arguments as its argv takes them, the worktree
// resolved, or why the tool cannot take them. Non-literal strings may not
// start with -, which a command would read as a flag; a file must lie in
// the worktree once its links are followed, and be no credential
// (worktreeFile).
func (t mcpTool) check(ctx context.Context, raw map[string]any) (mcpArgs, string, error) {
	params := map[string]mcpParam{}
	for _, p := range t.params {
		params[p.name] = p
	}
	worktree := ""
	if !t.noWorktree {
		w, ok := raw["worktree"].(string)
		if !ok || !filepath.IsAbs(w) {
			return nil, "", fmt.Errorf("worktree must be the absolute path of a git worktree")
		}
		real, err := filepath.EvalSymlinks(w)
		if info, statErr := os.Stat(real); err != nil || statErr != nil || !info.IsDir() {
			return nil, "", fmt.Errorf("worktree %s is not a directory", w)
		}
		worktree = real
	}
	args := mcpArgs{}
	for name, v := range raw {
		if name == "worktree" && !t.noWorktree {
			continue
		}
		p, ok := params[name]
		if !ok {
			return nil, "", fmt.Errorf("%s takes no argument %s; it takes %s", t.name, name, strings.Join(t.names(), ", "))
		}
		value, err := p.value(ctx, v, worktree)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", name, err)
		}
		args[name] = value
	}
	for _, p := range t.params {
		if _, ok := args[p.name]; p.required && !ok {
			return nil, "", fmt.Errorf("%s needs %s", t.name, p.name)
		}
	}
	return args, worktree, nil
}

// names are the arguments t takes.
func (t mcpTool) names() []string {
	var names []string
	if !t.noWorktree {
		names = append(names, "worktree")
	}
	for _, p := range t.params {
		names = append(names, p.name)
	}
	return names
}

// value is v as p takes it.
func (p mcpParam) value(ctx context.Context, v any, worktree string) (any, error) {
	switch p.kind {
	case number:
		n, ok := v.(float64)
		if !ok || n != math.Trunc(n) || math.Abs(n) > 1<<31 {
			return nil, fmt.Errorf("takes an integer, not %v", v)
		}
		if p.max > 0 && (n < 1 || n > float64(p.max)) {
			return nil, fmt.Errorf("takes an integer from 1 to %d, not %v", p.max, v)
		}
		return int(n), nil
	case toggle:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("takes true or false, not %v", v)
		}
		return b, nil
	case texts:
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("takes an array of strings, not %v", v)
		}
		out := []string{}
		for _, item := range list {
			s, err := p.plain(item)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	case file:
		s, err := p.plain(v)
		if err != nil {
			return nil, err
		}
		return worktreeFile(ctx, s, worktree)
	}
	return p.plain(v)
}

// worktreeFile is the file s names, absolute or in worktree, its links
// followed. It is where an argument of kind file enters the server, whose
// commands read it outside the caller's sandbox and send or store what it
// holds: it refuses a file outside the worktree, and one the guard counts
// a credential by the name given or by where its links lead, since the
// caller chooses the worktree. It checks the name as it stands now and
// returns a name, which the command opens afterwards: the file then read
// is whatever that name leads to by then. A file a text argument names,
// as agent_review_ask's paths do, is checked by its command as it opens
// the file.
func worktreeFile(ctx context.Context, s, worktree string) (string, error) {
	if !filepath.IsAbs(s) {
		s = filepath.Join(worktree, s)
	}
	s = filepath.Clean(s)
	real, err := filepath.EvalSymlinks(s)
	if err != nil {
		return "", fmt.Errorf("no file %s in the worktree", s)
	}
	if guard.IsCredential(ctx, s) || guard.IsCredential(ctx, real) {
		return "", fmt.Errorf("%s is a credential, which no tool reads", s)
	}
	if rel, err := filepath.Rel(worktree, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the worktree %s; write the file there", s, worktree)
	}
	return real, nil
}

func (p mcpParam) plain(v any) (string, error) {
	s, ok := v.(string)
	switch {
	case !ok:
		return "", fmt.Errorf("takes a string, not %v", v)
	case p.kind != literal && strings.HasPrefix(s, "-"):
		return "", fmt.Errorf("%q starts with -, which the command would read as a flag", s)
	case p.enum != nil && !slices.Contains(p.enum, s):
		return "", fmt.Errorf("takes one of %s, not %q", strings.Join(p.enum, ", "), s)
	}
	return s, nil
}

// rpcMessage is a JSON-RPC message from the client: a request, or a
// notification, which has no ID.
type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// mcpProtocols are the MCP versions this server speaks, newest first.
var mcpProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// mcpMain serves MCP on stdin and stdout until stdin ends. The commands
// the tools run write to os.Stdout and read os.Stdin in places, as on a
// terminal, so those point at stderr and nothing while it serves.
func mcpMain(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "agent-ops mcp takes no arguments")
		return 2
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		fmt.Fprintln(stderr, "agent-ops mcp:", err)
		return 1
	}
	defer null.Close()
	os.Stdin, os.Stdout = null, os.Stderr
	if err := serveMCP(ctx, stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "agent-ops mcp:", err)
		return 1
	}
	return 0
}

// serveMCP answers the requests on in, on out, until in ends or a reply
// cannot be written. Each tools/call runs beside the reading, so a long
// one, such as a review, holds up no other request, and
// notifications/cancelled stops the call it names: its context is done,
// and it gets no reply, which its client no longer waits for. Every other
// request is answered in turn. serveMCP returns once every call has ended:
// one still running when in ends is answered first.
func serveMCP(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s := &mcpServer{stop: stop, encoder: json.NewEncoder(out), cancels: map[string]context.CancelFunc{}}
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 64*1024), 16<<20)
	for serving := true; serving && lines.Scan(); {
		if len(bytes.TrimSpace(lines.Bytes())) != 0 {
			serving = s.handle(ctx, lines.Bytes())
		}
	}
	s.running.Wait()
	if s.failed != nil {
		return s.failed
	}
	return lines.Err()
}

// mcpServer is one serveMCP's replies and running tool calls.
type mcpServer struct {
	// stop ends every running call. It is called once a reply cannot be
	// written: the client is gone.
	stop context.CancelFunc
	// running counts the tool calls not yet ended.
	running sync.WaitGroup

	// mu guards the fields below: each call replies from a goroutine of
	// its own.
	mu      sync.Mutex
	encoder *json.Encoder
	// failed is the first error writing a reply, after which none is
	// written.
	failed error
	// cancels holds each running call's cancel, by its request's ID as
	// the client wrote it.
	cancels map[string]context.CancelFunc
}

// handle acts on one message, and reports whether to go on serving.
func (s *mcpServer) handle(ctx context.Context, line []byte) bool {
	var m rpcMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return s.reply(json.RawMessage("null"), nil, map[string]any{"code": -32700, "message": "parse error: " + err.Error()})
	}
	switch {
	case m.Method == "notifications/cancelled":
		s.cancel(m.Params)
	case len(m.ID) == 0:
		// Any other notification, which needs no answer.
	case m.Method == "tools/call":
		return s.call(ctx, m)
	default:
		result, rpcErr := answer(ctx, m)
		return s.reply(m.ID, result, rpcErr)
	}
	return true
}

// reply writes the answer to request id, and reports whether replies can
// still be written.
func (s *mcpServer) reply(id json.RawMessage, result any, rpcErr map[string]any) bool {
	message := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		message["error"] = rpcErr
	} else {
		message["result"] = result
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		if s.failed = s.encoder.Encode(message); s.failed != nil {
			s.stop()
		}
	}
	return s.failed == nil
}

// cancel stops the running call that params, a notifications/cancelled
// message's, names. One that names no running call, such as a call already
// answered, stops nothing.
func (s *mcpServer) cancel(params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel, ok := s.cancels[string(p.RequestID)]; ok {
		cancel()
	}
}

// call starts the tools/call request m beside the reading, and reports
// whether to go on serving. A request whose ID a running call has is
// refused: a cancellation could not tell the two apart.
func (s *mcpServer) call(ctx context.Context, m rpcMessage) bool {
	id := string(m.ID)
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	_, inUse := s.cancels[id]
	if !inUse {
		s.cancels[id] = cancel
	}
	s.mu.Unlock()
	if inUse {
		cancel()
		return s.reply(m.ID, nil, map[string]any{"code": -32600, "message": "a call with request ID " + id + " is still running"})
	}
	s.running.Go(func() {
		defer cancel()
		result, rpcErr := answer(ctx, m)
		s.mu.Lock()
		delete(s.cancels, id)
		s.mu.Unlock()
		if ctx.Err() == nil {
			s.reply(m.ID, result, rpcErr)
		}
	})
	return true
}

// answer is the result of request m, or its JSON-RPC error.
func answer(ctx context.Context, m rpcMessage) (any, map[string]any) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(m.Params, &p)
		version := mcpProtocols[0]
		if slices.Contains(mcpProtocols, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		return map[string]any{"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": guard.OpsServer, "version": "1"}}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := []any{}
		for _, t := range served(env.From(ctx)) {
			tools = append(tools, map[string]any{"name": t.name, "description": t.desc, "inputSchema": t.schema()})
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      struct {
				ThreadID string `json:"threadId"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, map[string]any{"code": -32602, "message": err.Error()}
		}
		return callTool(ctx, p.Name, p.Arguments, p.Meta.ThreadID), nil
	}
	return nil, map[string]any{"code": -32601, "message": "no method " + m.Method}
}

// asCaller is e naming the session a call came from and no other: the
// Codex thread threadID where the call carries one, as Codex's calls do,
// and otherwise the Claude Code session of the process that started this
// server, where it has one.
//
// The session variables this server started with are never the answer:
// Claude Code starts it once and keeps it through /clear and a resume,
// each of which gives the harness a new session, so the calling session is
// read from the harness's own record at each call. A call with neither
// names no session: an ID from before a clear names the conversation the
// operator left, and the plan it worked on.
func asCaller(e env.Env, threadID string) env.Env {
	e = e.Without("CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID")
	if threadID != "" {
		return e.Set("CODEX_THREAD_ID=" + threadID)
	}
	if id := claudesession.Caller(claudesession.Dir(e), claudesession.Running, os.Getppid()); id != "" {
		return e.Set("CLAUDE_CODE_SESSION_ID=" + id)
	}
	return e
}

// refused is the result of a call the server did not run, for err.
func refused(err error) map[string]any {
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text",
		"text": "agent-ops mcp: refused: " + err.Error()}}}
}

// callTool is the result of calling tool name with arguments raw, for the
// Codex thread threadID where the call carries one.
func callTool(ctx context.Context, name string, raw map[string]any, threadID string) map[string]any {
	tools := served(env.From(ctx))
	i := slices.IndexFunc(tools, func(t mcpTool) bool { return t.name == name })
	if i < 0 {
		return refused(fmt.Errorf("no tool %s", name))
	}
	return tools[i].call(ctx, raw, threadID)
}

// call runs t with arguments raw, for the Codex thread threadID where the
// call carries one, in its worktree. Its result holds what the command
// printed on stdout, then its exit status and stderr; it is an error where
// the command failed or refused, not where its status reports a finding, a
// timeout or checks that never ran (3 and 4).
func (t mcpTool) call(ctx context.Context, raw map[string]any, threadID string) map[string]any {
	args, worktree, err := t.check(ctx, raw)
	if err != nil {
		return refused(err)
	}
	if t.name == "git_stage" {
		input := make(map[string]any, len(raw))
		for k, v := range raw {
			if k != "authorization" {
				input[k] = v
			}
		}
		data, err := json.Marshal(input)
		if err != nil {
			return refused(fmt.Errorf("invalid or expired hook authorization"))
		}
		grant, err := gitgrant.Consume(args.str("authorization"), "mcp__agent_ops__git_stage", threadID, data)
		if err != nil {
			return refused(err)
		}
		if err := guard.AuthorizeGitStage(ctx, grant.Session, grant.Agent, worktree); err != nil {
			return refused(err)
		}
		// The worktree whose ownership was just checked, links resolved.
		args["worktree"] = worktree
	}
	// The call runs in the worktree, and what it runs takes it for the
	// calling session's own, as the commands that session runs do: in the
	// Env of its context, leaving this process's own as they were.
	e := env.From(ctx)
	if worktree != "" {
		e = e.In(worktree)
	}
	ctx = env.With(ctx, asCaller(e, threadID))
	var stdout, stderr bytes.Buffer
	code := t.run(ctx, t.argv(args), &stdout, &stderr)
	return map[string]any{"isError": code != 0 && code != 3 && code != 4, "content": []any{
		map[string]any{"type": "text", "text": stdout.String()},
		map[string]any{"type": "text", "text": fmt.Sprintf("exit %d\n%s", code, stderr.String())},
	}}
}
