package guard

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// sandboxDenied are the paths, relative to a worktree's top, that Claude
// Code's sandbox denies writing under its project directory. They are
// Claude Code's own, set nowhere the guard can read: these are the ones a
// session's sandbox configuration listed (denyWithinAllow) on 2026-12-11.
// The guard holds them at the top of every worktree, since it cannot tell
// which one a session's sandbox treats as its project directory.
var sandboxDenied = []string{".claude/settings.json", ".claude/settings.local.json",
	".claude/skills", ".claude/hooks", ".claude/.cc-writes"}

// claudeSandboxKey is the context key that marks a call run in Claude
// Code's sandboxed shell.
type claudeSandboxKey struct{}

// inClaudeSandbox reports whether ctx is that of a call run in Claude
// Code's sandboxed shell, as judgeInput marks one.
func inClaudeSandbox(ctx context.Context) bool {
	in, _ := ctx.Value(claudeSandboxKey{}).(bool)
	return in
}

// checkSandboxDenied is why a git command run in Claude Code's sandbox
// is refused, given its words, the directory it is run in, and where git
// runs (g): one that rewrites the working tree to a commit whose change
// from HEAD touches a path in sandboxDenied would stop halfway, when the
// sandbox refuses git that write, leaving the worktree half rewritten. A
// target git cannot resolve is git's to refuse, before it writes.
func checkSandboxDenied(ctx context.Context, words []string, cwd, sub string, rest []string, g gitState) string {
	if !inClaudeSandbox(ctx) || g.dir == "" || cwd == "" {
		return ""
	}
	var touched []string
	for _, revs := range rewrites(ctx, sub, rest, g) {
		args := append(append([]string{"diff", "--name-only", "-z"}, revs...), "--")
		for _, p := range sandboxDenied {
			args = append(args, ":(top)"+p)
		}
		out, ok := g.run(ctx, args...)
		if !ok {
			continue
		}
		for p := range strings.SplitSeq(out, "\x00") {
			if p != "" && !slices.Contains(touched, p) {
				touched = append(touched, p)
			}
		}
	}
	if len(touched) == 0 {
		return ""
	}
	line := []string{"git", "-C", shellWord(cwd)}
	for _, w := range words[1:] {
		line = append(line, shellWord(w))
	}
	return fmt.Sprintf("This git command rewrites %s, which Claude Code's sandbox denies writing, so git would stop halfway and leave the worktree half rewritten. "+
		"Hand the operator the command as one line beginning with `!`, so its output lands here: `! %s`.",
		strings.Join(touched, ", "), strings.Join(line, " "))
}

// rewrites are, for a git command that rewrites the working tree to
// another commit, the revisions of `git diff` that give the change it
// writes: HEAD and the commit for a rebase, a checkout or switch of a
// branch, reset --hard and pull, whose target before it fetches is what
// is compared, and HEAD...COMMIT for each commit a merge brings in.
func rewrites(ctx context.Context, sub string, rest []string, g gitState) [][]string {
	target := func(rev string) []string {
		if rev == "-" {
			rev = "@{-1}"
		}
		return []string{"HEAD", rev}
	}
	switch sub {
	case "rebase":
		if hasFlag(rest, "--continue", "--abort", "--skip", "--quit", "--edit-todo", "--show-current-patch") {
			return nil
		}
		if onto := flagValue(rest, "--onto"); onto != "" {
			return [][]string{target(onto)}
		}
		if p := positionals(sub, rest); len(p) > 0 {
			return [][]string{target(p[0])}
		}
		if hasFlag(rest, "--root") {
			return nil
		}
		return [][]string{target("@{upstream}")}
	case "checkout", "switch":
		if !changesBranch(ctx, sub, rest, g) || hasFlag(rest, "--orphan") {
			return nil
		}
		// The branch or commit, or a new branch's start point after its
		// name; a new branch without one starts at HEAD.
		if p := positionals(sub, rest); len(p) > 0 {
			return [][]string{target(p[0])}
		}
		return nil
	case "reset":
		if !hasFlag(rest, "--hard") {
			return nil
		}
		if p := positionals(sub, rest); len(p) > 0 {
			return [][]string{target(p[0])}
		}
		return nil
	case "merge":
		if hasFlag(rest, "--abort", "--continue", "--quit") {
			return nil
		}
		p := positionals(sub, rest)
		if len(p) == 0 {
			p = []string{"@{upstream}"}
		}
		var revs [][]string
		for _, rev := range p {
			if rev == "-" {
				rev = "@{-1}"
			}
			revs = append(revs, []string{"HEAD..." + rev})
		}
		return revs
	case "pull":
		p := positionals(sub, rest)
		if len(p) >= 2 {
			src, _, _ := strings.Cut(strings.TrimPrefix(p[1], "+"), ":")
			return [][]string{target("refs/remotes/" + p[0] + "/" + strings.TrimPrefix(src, "refs/heads/"))}
		}
		return [][]string{target("@{upstream}")}
	}
	return nil
}

// flagValue is the value of the last flag in args, given as --flag=VALUE
// or as the word after it, or "".
func flagValue(args []string, flag string) string {
	value := ""
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			value = v
		} else if a == flag && i+1 < len(args) {
			value = args[i+1]
		}
	}
	return value
}

// plainWord matches a word fish, zsh and bash all read as itself,
// unquoted; fish expands braces, as in @{upstream}.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+:,./-][A-Za-z0-9_@%+=:,./-]*$`)

// shellWord is s as one shell word: itself where the shell reads it so,
// else quoted.
func shellWord(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return shellQuote(s)
}
