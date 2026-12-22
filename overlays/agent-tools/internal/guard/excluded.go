package guard

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// excludedNotAlone is why a command line is refused that names a command
// Claude Code's sandbox excludes anywhere but as the whole line, with %s
// the command and then its inPlaceOfCd.
const excludedNotAlone = "`%[1]s` is sure to run outside the sandbox only as a command line of its own: piped, chained, " +
	"redirected, after cd or an assignment, or inside another command, it may run sandboxed, where it fails as if " +
	"it were missing. " +
	"Run `%[1]s` bare, as a command of its own in a call of its own, with absolute paths and its own arguments " +
	"in place of cd%[2]s."

// inPlaceOfCd is, for each excluded program or subcommand with them, the
// arguments that name what a cd before it would; excludedNotAlone gives
// others none, since their arguments differ. gh-read's are gh 2.102's, as
// mkGhRead in the Claude Code module lists which of its subcommands take
// -R.
var inPlaceOfCd = map[string]string{
	"gh-read pr view":     ghPR,
	"gh-read pr diff":     ghPR,
	"gh-read pr checks":   ghPR,
	"gh-read pr list":     ghRepo,
	"gh-read pr status":   ghRepo,
	"gh-read run view":    ghRun,
	"gh-read run watch":   ghRun,
	"gh-read run list":    ghRepo,
	"gh-read repo view":   ": the repository as `OWNER/NAME` after `repo view`",
	"gh-read api graphql": ": the pronoun query names no repository, so it needs none",
	"agent-review":        ": a pull request as `OWNER/NAME#N`, or the range, which it resolves from any worktree of the repository",
}

const (
	ghRepo = ": `-R OWNER/NAME`"
	ghPR   = ghRepo + " and the pull request's number or branch"
	ghRun  = ghRepo + " and the run's ID"
)

// cdAdvice is inPlaceOfCd's entry for the longest of the command words'
// first three, the program first, that it holds, or none.
func cdAdvice(words []string) string {
	for n := min(3, len(words)); n > 0; n-- {
		if advice, ok := inPlaceOfCd[strings.Join(words[:n], " ")]; ok {
			return advice
		}
	}
	return ""
}

// bareForms is, for an excluded program or subcommand, its form that does
// bare what a line does with it, when the line does that: logs several
// events, or keeps a review prompt out of the caller's context. A
// subcommand with no such form has no does: agent-review's others take
// no --out.
var bareForms = map[string]struct {
	does   func(l level) bool
	advice string
}{
	"agent-plan log": {logsSeveral, " To log several events in one call, write them to a file under $TMPDIR, one JSON " +
		"object of log's flags a line, and run `agent-plan log PLAN --events-file FILE`."},
	"agent-review": {pipedOrRedirected, " To keep a review prompt out of your context, run " +
		"`agent-review --print-prompt --out FILE` with FILE under /tmp, which prints only FILE's path, and give " +
		"the sub-agent FILE to read."},
	"agent-review ask":          {},
	"agent-review availability": {},
	"agent-review settle":       {},
	"agent-review show":         {},
}

// bareForm is bareForms' advice for the longest of the command words'
// first three that it holds, if one of in does what that form does bare.
// in are the whole line and the script of each shell between it and the
// command, any of which may pipe or redirect the shell inside it.
func bareForm(in []level, words []string) string {
	for n := min(3, len(words)); n > 0; n-- {
		form, ok := bareForms[strings.Join(words[:n], " ")]
		if !ok {
			continue
		}
		if form.does != nil && slices.ContainsFunc(in, form.does) {
			return form.advice
		}
		return ""
	}
	return ""
}

// logsSeveral reports whether l's text runs agent-plan log more than once.
func logsSeveral(l level) bool {
	logs := 0
	for _, segment := range segments(l.text) {
		if words, _ := split(segment); len(words) > 1 && base(words[0]) == "agent-plan" && words[1] == "log" {
			logs++
		}
	}
	return logs > 1
}

// pipedOrRedirected reports whether the segment of l's text holding the
// command pipes its output or redirects it.
func pipedOrRedirected(l level) bool {
	segments, _, ends, _ := backgroundSegments(l.text)
	return ends[l.at] == "|" || unquoted(segments[l.at], "<>")
}

// excludedSandboxed is why a line naming an excluded command is refused
// for holding sandboxedSyntax, with %s the command and then the syntax
// found.
const excludedSandboxed = "`%s` runs outside the sandbox only when Claude Code reads its line as that command alone, " +
	"and it reads a line holding %s as more, even inside quotes, so the line may run sandboxed, where it fails as if " +
	"it were missing. Where the value has a file form, as agent-plan's `--text-file FILE` takes the place of --text " +
	"and --context, put it in a file under $TMPDIR and pass that; otherwise word the value without that syntax."

// sandboxedSyntax is the syntax Claude Code was seen to read as more than
// one command even inside quotes, which sends an excluded command alone on
// its line into the sandbox. It is what was seen, not documented, and a
// Claude Code upgrade may change it.
var sandboxedSyntax = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"a backtick", regexp.MustCompile("`")},
	{"$(", regexp.MustCompile(`\$\(`)},
	{"<(", regexp.MustCompile(`<\(`)},
	{">(", regexp.MustCompile(`>\(`)},
	// After a space only, and not ==: a value starting with =, (=x=) and
	// a == b were seen running outside.
	{"a word starting with =", regexp.MustCompile(`\s=[^\s=]`)},
}

// sandboxedBy is the name of each sandboxedSyntax text holds.
func sandboxedBy(text string) []string {
	var found []string
	for _, s := range sandboxedSyntax {
		if s.pattern.MatchString(text) {
			found = append(found, s.name)
		}
	}
	return found
}

// checkExcludedAlone refuses a Claude Code command line that names one of
// the commands its sandbox excludes (excludedCommands in the guard's
// settings, which the Claude Code module sets to its sandbox's list)
// anywhere but as the whole line. Claude Code matches an exclusion against
// the text of the line: a pattern `NAME SUB *` takes a line that starts
// with those words and holds one command, with no redirection. Some other
// lines run outside the sandbox too, but not every one, and one that runs
// in it fails; the command alone always runs outside it, so every other
// line is refused, and so is the command alone holding sandboxedSyntax,
// whose refusal names the syntax wherever the line holds it. A `codex
// queue` alone holding a word the shell expands is refused too: outside
// the sandbox, that word could bring options queueOnly never saw.
func checkExcludedAlone(ctx context.Context, text string) string {
	patterns := excludedPatterns(ctx)
	if len(patterns) == 0 {
		return ""
	}
	// The named call's words, its program by base name and the
	// redirections before its first argument left out, as the shell takes
	// `agent-review > FILE ask` for `agent-review ask`.
	var words []string
	named, in := firstCallIn(ctx, text, 0, func(c call) []string {
		pattern := excludedCall(c, patterns)
		if pattern != nil {
			args := c.words[1:]
			words = append([]string{base(c.words[0])}, args[leadingRedirections(args):]...)
		}
		return pattern
	})
	if named == nil {
		return ""
	}
	if found := sandboxedBy(text); len(found) > 0 {
		return fmt.Sprintf(excludedSandboxed, strings.Join(named, " "), strings.Join(found, ", "))
	}
	if !ExcludedAlone(text, named) {
		return fmt.Sprintf(excludedNotAlone, strings.Join(named, " "), cdAdvice(words)) + bareForm(in, words)
	}
	if slices.Equal(named, []string{"codex", "queue"}) && (unquoted(text, "${*?[") || dollarOutsideSingleQuotes(text)) {
		return codexQueueExpands
	}
	return ""
}

// dollarOutsideSingleQuotes reports whether text holds a $ that is not
// inside single quotes. Inside double quotes zsh still expands it, and its
// (@) flag there makes one word several.
func dollarOutsideSingleQuotes(text string) bool {
	quote := byte(0)
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '$':
			return true
		case c == '\\':
			i++
		case quote == '"' && c == '"':
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		}
	}
	return false
}

// codexQueueExpands is why a `codex queue` line is refused that holds a
// word the shell expands.
const codexQueueExpands = "`codex queue` runs outside the sandbox with only its thread, message and remote, " +
	"and a word the shell expands ($ outside single quotes, or braces or a glob outside quotes) can become several, " +
	"bringing other options. Put the thread and the message in single quotes."

// codexQueueOptions is why a `codex queue` holding more than its thread
// and message is refused.
const codexQueueOptions = "`codex queue` runs outside the sandbox, so it takes only `--remote unix:// --thread ID --message TEXT`: " +
	"its config, profile, feature, directory and resume options, and any other remote, could run a program or " +
	"reach a host the sandbox keeps from you. Queue the message with those alone, and hand the operator anything more."

// queueOnly reports whether args, those after `codex queue`, are only its
// --thread and --message, --remote to the default control socket, or its
// help. A separate value starting with - could be read as an option, so
// it is refused; --message=TEXT carries one. The rest of its options load
// configuration that can name a program, change its directory, resume the
// thread or send to another server (codex queue --help), and it runs
// outside the sandbox (the Claude Code module's excludedCommands).
func queueOnly(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "--thread" || a == "--message") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-"):
			i++
		// The bare unix:// is Codex's own control socket under its home,
		// where the operator's live sessions listen; any other remote is
		// another server.
		case a == "--remote" && i+1 < len(args) && args[i+1] == "unix://":
			i++
		case strings.HasPrefix(a, "--thread=") || strings.HasPrefix(a, "--message="), a == "-h" || a == "--help", a == "--remote=unix://":
		default:
			return false
		}
	}
	return true
}

// excludedPatterns are the words of each excludedCommands pattern, its
// trailing ` *` left off, from the settings the Env of ctx names.
func excludedPatterns(ctx context.Context) [][]string {
	var patterns [][]string
	for _, p := range loadSettings(ctx).ExcludedCommands {
		if words := strings.Fields(strings.TrimSuffix(p, " *")); len(words) > 0 {
			patterns = append(patterns, words)
		}
	}
	return patterns
}

// plainGh is why a Claude Code command line running one of gh's reads is
// refused where the sandbox excludes gh-read: gh there cannot read its
// login, and fails with an error that reads as if there were no gh at all.
const plainGh = "`gh` runs in the sandbox, which hides its login, so it cannot reach GitHub from here. " +
	"Run `gh-read` with the same arguments, as a command of its own; it runs gh's reads of pull requests, runs " +
	"and repositories and the pull-requests skill's pronoun query, and says which when it refuses one. " +
	"Make changes on GitHub with `agent-pr`, or put them in your report for the operator."

// ghReadRuns is what gh-read runs: the case at the top of mkGhRead in
// modules/home-manager/claude/default.nix. Change the two together; a
// read only one names is sent to a gh-read that refuses it, or left to
// fail in the sandbox while gh-read could run it.
var ghReadRuns = map[string]bool{"pr view": true, "pr list": true, "pr diff": true, "pr checks": true,
	"pr status": true, "run view": true, "run list": true, "run watch": true, "repo view": true,
	"api graphql": true}

// checkPlainGh refuses a Claude Code command line that runs one of the
// reads gh-read runs (ghReadRuns), where the sandbox excludes gh-read.
// Any other gh read is left to fail, or not, as it would. It runs after
// the other rules, so a gh write meets its own refusal first.
func checkPlainGh(ctx context.Context, text string) string {
	if !slices.ContainsFunc(excludedPatterns(ctx), func(p []string) bool { return slices.Equal(p, []string{"gh-read"}) }) {
		return ""
	}
	gh := firstCall(ctx, text, 0, func(c call) []string {
		if len(c.words) < 3 || c.expands[0] || base(c.words[0]) != "gh" || !ghReadRuns[c.words[1]+" "+c.words[2]] {
			return nil
		}
		return c.words[:1]
	})
	if gh == nil {
		return ""
	}
	return plainGh
}

// firstCall is what match says of the first command in text it names,
// once wrappers, assignments and shells are taken off, or nil.
func firstCall(ctx context.Context, text string, depth int, match func(c call) []string) []string {
	named, _ := firstCallIn(ctx, text, depth, match)
	return named
}

// level is a script a command is inside and the index, among its
// segments, of the one holding the command.
type level struct {
	text string
	at   int
}

// firstCallIn is firstCall's answer and the scripts that command is
// inside: text, then the script of each shell between it and the command,
// as `bash -c SCRIPT`, the one the command is a line of last.
func firstCallIn(ctx context.Context, text string, depth int, match func(c call) []string) ([]string, []level) {
	if depth > maxDepth {
		return nil, nil
	}
	var named []string
	var in []level
	var v visitor
	v = visitor{
		call: func(c call) string {
			// A redirection before the program, as `< /dev/null CMD`.
			if n := c.named(); len(n.words) < len(c.words) {
				return unwrap(ctx, n, v)
			}
			if named = match(c); named != nil {
				return "named"
			}
			return ""
		},
		script: func(script string) string {
			if named, in = firstCallIn(ctx, script, depth+1, match); named != nil {
				return "named"
			}
			return ""
		},
	}
	for i, segment := range segments(text) {
		if words, expands := split(segment); len(words) > 0 && unwrap(ctx, call{words: words, expands: expands}, v) != "" {
			return named, append([]level{{text, i}}, in...)
		}
	}
	return nil, nil
}

// leadingRedirections is how many of words, from the first, are
// redirections and the targets of those whose target is the next word.
func leadingRedirections(words []string) int {
	i := 0
	for i < len(words) {
		_, _, n := redirection(words, i)
		if n == 0 {
			return i
		}
		i += n
	}
	return i
}

// excludedCall is the pattern whose words c's program and first arguments
// are, with a path's directory and git's own options before its command
// left out, or nil. A program named in $'…' or $"…" quotes, which split
// leaves as $NAME, counts as that name.
func excludedCall(c call, patterns [][]string) []string {
	if len(c.words) == 0 {
		return nil
	}
	program := c.words[0]
	if c.expands[0] {
		name, quoted := strings.CutPrefix(program, "$")
		if !quoted || strings.ContainsAny(name, "$`") {
			return nil
		}
		program = name
	}
	words := append([]string{base(program)}, c.words[1:]...)
	if words[0] == "git" {
		i := 1
		for i < len(words) && strings.HasPrefix(words[i], "-") {
			if gitValueFlags[words[i]] {
				i++
			}
			i++
		}
		words = append([]string{"git"}, words[min(i, len(words)):]...)
	}
	for _, p := range patterns {
		if len(words) >= len(p) && slices.Equal(words[:len(p)], p) {
			return p
		}
	}
	return nil
}

// ExcludedAlone reports whether text is pattern's command alone, as
// Claude Code matches an exclusion against the line's text: one command,
// the line's text starting with the pattern's words, unquoted and one
// space apart, with no redirection. It does not look for sandboxedSyntax,
// which checkExcludedAlone refuses: agent-plan's quota stop lets such an
// agent-plan line through, to the guard's refusal saying what to change.
func ExcludedAlone(text string, pattern []string) bool {
	texts, _, ends, _ := backgroundSegments(text)
	var only string
	commands := 0
	for i, segment := range texts {
		if words, _ := split(segment); len(words) > 0 {
			commands++
			only = segment
			if ends[i] != "" {
				return false
			}
		}
	}
	if commands != 1 || unquoted(only, "<>") {
		return false
	}
	line, prefix := strings.TrimLeft(text, " \t"), strings.Join(pattern, " ")
	return line == prefix || strings.HasPrefix(line, prefix+" ")
}

// unquoted reports whether a simple command holds one of chars outside
// quotes, unescaped and before any comment: a < or > the shell reads as a
// redirection, or a $, {, *, ? or [ it expands. $'…' quotes take
// backslash escapes, and a # inside ${…} or after an escaped blank starts
// no comment; one of chars inside ${…} counts, which errs on refusing.
func unquoted(segment, chars string) bool {
	quote := byte(0) // ', ", or a for $'…'
	braces := 0      // ${ … } open around this point
	escaped := -1    // the index of the last character a \ outside quotes escaped
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		next := byte(0)
		if i+1 < len(segment) {
			next = segment[i+1]
		}
		switch {
		case quote == 'a' && c == '\\':
			i++
		case quote == 'a':
			if c == '\'' {
				quote = 0
			}
		case quote != 0 && c == quote:
			quote = 0
		case quote == '"' && c == '\\':
			i++
		case quote != 0:
		case c == '\\':
			i++
			escaped = i
		case c == '$' && next == '\'':
			quote = 'a'
			i++
		case c == '$' && next == '{':
			if strings.IndexByte(chars, '$') >= 0 {
				return true
			}
			braces++
			i++
		case c == '}' && braces > 0:
			braces--
		case c == '#' && braces == 0 && commentAt(segment, i, escaped):
			return false
		case c == '\'' || c == '"':
			quote = c
		case strings.IndexByte(chars, c) >= 0:
			return true
		}
	}
	return false
}

// commentAt reports whether a # at index i of segment, outside quotes,
// starts a comment: it does at the start or after a blank, unless a
// backslash escaped that blank, escaped being the index of the last
// character a backslash escaped.
func commentAt(segment string, i, escaped int) bool {
	if i == 0 {
		return true
	}
	blank := segment[i-1] == ' ' || segment[i-1] == '\t'
	return blank && escaped != i-1
}
