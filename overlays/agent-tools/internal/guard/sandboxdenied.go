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
// session's sandbox configuration lists (denyWithinAllow). The guard holds
// them at the top of every worktree, since it cannot tell which one a
// session's sandbox treats as its project directory.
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

// sandboxDeniedIntro begins every reason checkSandboxDenied gives.
const sandboxDeniedIntro = "This git command rewrites "

// sandboxHandOff reports whether reason is checkSandboxDenied's, which
// hands the command to the operator: one the guard must judge the rest of
// first, such as a rebase's --exec script, so the operator is never handed
// what the guard would refuse.
func sandboxHandOff(reason string) bool {
	return strings.HasPrefix(reason, sandboxDeniedIntro)
}

// checkSandboxDenied is why a git command run in Claude Code's sandbox
// is refused, given its words, which of them the shell expands, and where
// git runs (g, every -C applied): one that rewrites the working tree to a
// commit whose change from HEAD touches a path in sandboxDenied would stop
// halfway, when the sandbox refuses git that write, leaving the worktree
// half rewritten.
//
// A target git cannot resolve lets the command run: a rebase, checkout,
// switch, merge or reset --hard then stops on it before writing anything.
// A pull is judged by its remote-tracking ref as it stands before the
// pull fetches, so what the fetch brings goes unjudged, and where that ref
// does not resolve, as before a branch's first fetch, the pull runs
// unjudged and writes whatever it fetches.
func checkSandboxDenied(ctx context.Context, words []string, expands []bool, sub string, rest []string, g gitState) string {
	if !inClaudeSandbox(ctx) || g.dir == "" {
		return ""
	}
	var touched []string
	for _, revs := range rewrites(ctx, sub, rest, g) {
		// The guard runs outside the sandbox: a revision git diff read as
		// an option, such as --output=FILE, would write where the
		// sandbox forbids, so a revision beginning with - goes unjudged.
		// Git rejects most such targets itself, but --onto takes a ref
		// whose name begins with -, and that rebase runs unjudged.
		if slices.ContainsFunc(revs, func(r string) bool { return strings.HasPrefix(r, "-") && r != headOnlyKept }) {
			continue
		}
		args := append(append([]string{"diff", "--name-only", "-z"}, revs...), "--")
		for _, p := range sandboxDenied {
			args = append(args, ":(top)"+p)
		}
		out, ok := g.run(ctx, args...)
		if !ok {
			continue
		}
		for p := range strings.SplitSeq(out, "\x00") {
			if p != "" {
				touched = append(touched, p)
			}
		}
		if len(touched) > 0 {
			break
		}
	}
	if len(touched) == 0 {
		return ""
	}
	reason := sandboxDeniedIntro + strings.Join(touched, ", ") +
		", which Claude Code's sandbox denies writing, so git would stop halfway and leave the worktree half rewritten. "
	if line, ok := operatorLine(ctx, words, expands, len(words)-len(rest)-1, g.dir); ok {
		return reason + fmt.Sprintf("Hand the operator the command as one line beginning with `!`, so its output lands here: `! %s`.", line)
	}
	return reason + fmt.Sprintf("Hand the operator the command as one line beginning with `!`, so its output lands here, "+
		"run in %s with `git -C` and each shell expansion spelled out.", shellWord(g.dir))
}

// operatorLine is the git command words as one line that runs alike as
// pasted in fish, zsh and bash: `git -C DIR`, then its options before sub
// (at words[sub]) but -C, then sub and the rest. A word the shell expands
// is spelled out where shellPath can, as its HOME or TMPDIR; false when one
// holds an expansion it cannot, or a backslash.
func operatorLine(ctx context.Context, words []string, expands []bool, sub int, dir string) (string, bool) {
	line := []string{"git", "-C", shellWord(dir)}
	for i := 1; i < len(words); i++ {
		if i < sub && words[i] == "-C" {
			i++
			continue
		}
		w := words[i]
		// fish reads a backslash inside single quotes as an escape, zsh
		// and bash as itself.
		if strings.Contains(w, `\`) {
			return "", false
		}
		if i < len(expands) && expands[i] {
			if w = shellPath(ctx, w, true); strings.ContainsAny(w, "$`") {
				return "", false
			}
		} else if w == "~" || strings.HasPrefix(w, "~/") {
			w = shellPath(ctx, w, false)
		}
		line = append(line, shellWord(w))
	}
	return strings.Join(line, " "), true
}

// rewrites are, for a git command that rewrites the working tree to
// another commit, the revisions of `git diff` that give the change it
// writes, one set per commit it writes.
func rewrites(ctx context.Context, sub string, rest []string, g gitState) [][]string {
	switch sub {
	case "rebase":
		return rebaseRewrites(rest)
	case "checkout", "switch":
		// The branch or commit, or a new branch's start point after its
		// name, which subValueFlags skips; a new branch without one writes
		// nothing. switch --orphan, which takes no start point and removes
		// every tracked file, goes unjudged. checkout of one word that
		// names no commit restores a path, and its diff fails; one naming
		// a tree but no commit is compared all the same, though git then
		// refuses to switch to it.
		if changes, word := branchWords(sub, rest); !changes && word == "" {
			return nil
		}
		return firstRewrite(sub, rest)
	case "reset":
		if !hasFlag(rest, "--hard") {
			return nil
		}
		return firstRewrite(sub, rest)
	case "merge":
		return mergeRewrites(rest)
	case "pull":
		return pullRewrites(rest)
	}
	return nil
}

// against is the revisions that compare HEAD with rev, - being the branch
// checked out before.
func against(rev string) []string {
	if rev == "-" {
		rev = "@{-1}"
	}
	return []string{"HEAD", rev}
}

// firstRewrite compares HEAD with the first positional word of args, if
// any.
func firstRewrite(sub string, args []string) [][]string {
	if p := positionals(sub, args); len(p) > 0 {
		return [][]string{against(p[0])}
	}
	return nil
}

// rebaseRewrites compares HEAD with what a rebase replays onto: --onto's
// value, else the upstream, else @{upstream}; with --keep-base, HEAD's
// merge base with the upstream, from which it replays HEAD's own change.
// --root alone, and a rebase in progress continued, skipped or aborted,
// compare nothing.
func rebaseRewrites(rest []string) [][]string {
	if hasFlag(rest, "--continue", "--abort", "--skip", "--quit", "--edit-todo", "--show-current-patch") {
		return nil
	}
	if hasFlag(rest, "--keep-base") {
		upstream := "@{upstream}"
		if p := positionals("rebase", rest); len(p) > 0 {
			upstream = p[0]
		}
		return [][]string{{upstream + "...HEAD"}}
	}
	if onto := flagValue(rest, "--onto"); onto != "" {
		return [][]string{against(onto)}
	}
	if r := firstRewrite("rebase", rest); r != nil {
		return r
	}
	if hasFlag(rest, "--root") {
		return nil
	}
	return [][]string{against("@{upstream}")}
}

// headOnlyKept is the one option a rewrite's revisions may hold: it leaves
// out of a diff the paths only HEAD has.
const headOnlyKept = "--diff-filter=d"

// mergeRewrites compares, for each commit a merge brings in (else
// @{upstream}), its merge base with it: HEAD...COMMIT. With
// --allow-unrelated-histories there may be no merge base, so it also
// compares HEAD's tree with the commit's, leaving out the paths only HEAD
// has, which the merge keeps; HEAD...COMMIT fails where there is none.
func mergeRewrites(rest []string) [][]string {
	if hasFlag(rest, "--abort", "--continue", "--quit") {
		return nil
	}
	p := positionals("merge", rest)
	if len(p) == 0 {
		p = []string{"@{upstream}"}
	}
	unrelated := hasFlag(rest, "--allow-unrelated-histories")
	var revs [][]string
	for _, rev := range p {
		r := against(rev)
		revs = append(revs, []string{r[0] + "..." + r[1]})
		if unrelated {
			revs = append(revs, append([]string{headOnlyKept}, r...))
		}
	}
	return revs
}

// pullRewrites compares HEAD with the remote-tracking ref of the branch a
// pull merges, refs/remotes/REMOTE/BRANCH or @{upstream}; a dry run
// writes nothing.
func pullRewrites(rest []string) [][]string {
	if hasFlag(rest, "--dry-run") {
		return nil
	}
	p := positionals("pull", rest)
	if len(p) >= 2 {
		src, _, _ := strings.Cut(strings.TrimPrefix(p[1], "+"), ":")
		return [][]string{against("refs/remotes/" + p[0] + "/" + strings.TrimPrefix(src, "refs/heads/"))}
	}
	return [][]string{against("@{upstream}")}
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
