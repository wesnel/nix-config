package guard

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The shell's side of the guard: it finds every simple command in a command
// line, and the program each one runs once wrappers, shell keywords and
// assignments are taken off. It reads the line as the agent typed it, so a
// command built at run time is beyond it.

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// redirectionWord is a redirection's operator, with the descriptor before
// it and a duplicated one after it (2>&1, <&-) or an & that sends both
// outputs to the file after it (>& FILE), and any target attached.
var redirectionWord = regexp.MustCompile(`^(?:[0-9]+|&)?(?:<<<|<<|<>|<|>>|>\||>)(?:&(?:[0-9]+|-)?)?`)

// descriptor is what >& duplicates, given as a word of its own (>& 2).
var descriptor = regexp.MustCompile(`^(?:[0-9]+|-)$`)

// redirection reads words[i] as a redirection: op is its operator as
// redirectionWord has it, target the file it names, attached or the next
// word ("" where it duplicates a descriptor), and n how many words it
// takes, 0 where words[i] is no redirection. split has taken the quotes
// off, so a quoted '>' reads as an operator too; a bare operator never
// takes another operator as its target, which leaves the real one its own.
func redirection(words []string, i int) (op, target string, n int) {
	op = redirectionWord.FindString(words[i])
	switch {
	case op == "":
		return "", "", 0
	case len(words[i]) > len(op):
		return op, words[i][len(op):], 1
	case strings.Contains(op, "&") && !strings.HasPrefix(op, "&") && !strings.HasSuffix(op, "&"):
		return op, "", 1
	case strings.HasSuffix(op, "&") && i+1 < len(words) && descriptor.MatchString(words[i+1]):
		return op, "", 2
	case i+1 < len(words) && !redirectionWord.MatchString(words[i+1]):
		return op, words[i+1], 2
	}
	return op, "", 1
}

// withoutRedirections is words without the words that hold a
// redirection's operator, alone or with its target attached. A target
// given as a word of its own stays, since a quoted '<' before it would
// read as an operator: a command's operands then hold one word too many,
// never one too few.
func withoutRedirections(words []string) []string {
	var out []string
	for _, w := range words {
		if !redirectionWord.MatchString(w) {
			out = append(out, w)
		}
	}
	return out
}

// keywords start a command without being one.
var keywords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "do": true,
	"while": true, "until": true, "!": true, "{": true}

// wrapper is a program that runs the command after its own options and
// operands.
type wrapper struct {
	values   map[string]bool // options whose value is the next word
	operands int             // words between the options and the command
}

func set(words ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range words {
		m[w] = true
	}
	return m
}

var wrappers = map[string]wrapper{
	"timeout":    {values: set("-s", "--signal", "-k", "--kill-after"), operands: 1},
	"nice":       {values: set("-n", "--adjustment")},
	"nohup":      {},
	"time":       {},
	"builtin":    {},
	"command":    {},
	"exec":       {values: set("-a")},
	"stdbuf":     {values: set("-i", "-o", "-e", "--input", "--output", "--error")},
	"caffeinate": {values: set("-t", "-w")},
	// GNU's -i, -l and -e take their values attached, if at all.
	"xargs": {values: set("-n", "-L", "-I", "-P", "-s", "-d", "-E", "-a", "-J", "-R", "-S",
		"--max-args", "--max-lines", "--max-procs", "--max-chars", "--delimiter", "--eof", "--arg-file", "--process-slot-var")},
	"watch": {values: set("-n", "--interval", "-q", "--equexit")},
	// They run a package's program, which bears its name.
	"npx":  {values: set("-p", "--package", "-c", "--call")},
	"bunx": {values: set("-p", "--package")},
}

// envValues are env's options whose value is the next word.
var envValues = set("-u", "--unset", "-C", "--chdir", "-P", "-S", "--split-string")

// shells run the script after -c (or a combined flag such as -lc).
var shells = set("bash", "sh", "zsh", "fish", "dash", "ksh")

// shellValues are shell options whose value is the next word.
var shellValues = set("-o", "+o", "-O", "+O", "--rcfile", "--init-file")

// nixValues are nix options whose values are the next words, by how many.
var nixValues = map[string]int{"--override-input": 2, "--option": 2, "--arg": 2, "--argstr": 2,
	"--expr": 1, "-f": 1, "--file": 1, "--inputs-from": 1, "-I": 1, "--include": 1, "--profile": 1,
	"--store": 1, "--eval-store": 1, "-p": 1, "--packages": 1}

// options skips the options at the start of args, by the rules most
// programs share: `--` ends them, and a value is the next word only for an
// option in values. It returns where the options end.
func options(args []string, values map[string]bool) int {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "--":
			return i + 1
		case len(a) > 1 && a[0] == '-':
			if values[a] {
				i++
			}
			i++
		default:
			return i
		}
	}
	return i
}

// call is a simple command once wrappers, keywords and assignments are off:
// the program's words, which of them the shell expands, and the assignments
// made for it. fed says that xargs runs it, adding words the guard does
// not see. assigned holds the NAME=VALUE assignments that commands of
// their own made earlier at the command line's top level (topLevel), less
// those unset since. chdir is the directory a wrapper runs it in, as
// written (env -C DIR), relative to where the line is; walkShell resolves
// it. stdin are the files, as absolute paths, the command before it in a
// pipeline reads or was itself fed, from which its standard input may
// come, and piped says a pipe feeds it at all; walkShell sets both. flake
// is the local flake, as written, that nix run builds the program from,
// which its words name only by its attribute. staged are the paths a git
// add earlier on the command line stages (stagedPaths), which command sets.
type call struct {
	words    []string
	expands  []bool
	env      []string
	fed      bool
	assigned []string
	staged   []string
	chdir    string
	stdin    []string
	piped    bool
	flake    string
}

// named is c from its program on, for the rules that go by the program's
// name: the redirections before it (`< /dev/null git push`) are taken
// off, as the shell makes them whatever the program is. A rule that reads
// what a call writes or reads keeps c's words whole, or reads them with
// redirectedLast. A call of redirections alone is c.
func (c call) named() call {
	if i := leadingRedirections(c.words); i > 0 && i < len(c.words) {
		return call{words: c.words[i:], expands: c.expands[i:], env: c.env, fed: c.fed, chdir: c.chdir, stdin: c.stdin,
			piped: c.piped, flake: c.flake}
	}
	return c
}

// redirectedLast is named with the redirections before the program moved
// after its words, where a rule reading its operands finds them:
// `< gen.py python3` as `python3 < gen.py`.
func (c call) redirectedLast() call {
	n := c.named()
	if i := len(c.words) - len(n.words); i > 0 {
		n.words = slices.Concat(n.words, c.words[:i])
		n.expands = slices.Concat(n.expands, c.expands[:i])
	}
	return n
}

// redirectedIn is c with the files its redirections name, but for a here
// document or string, as absolute paths in line, the directory the shell
// is in, and judged as fencePath judges them: the shell opens them there,
// before a wrapper's chdir moves the command (`env -C X true > f` writes
// f where the line is). A call with no chdir, or a line in a directory
// the guard cannot tell, is c.
func (c call) redirectedIn(ctx context.Context, line string) call {
	if c.chdir == "" || line == "" {
		return c
	}
	words, expands := slices.Clone(c.words), slices.Clone(c.expands)
	for i := 0; i < len(words); {
		op, target, n := redirection(words, i)
		if n == 0 {
			i++
			continue
		}
		if p := fencePath(ctx, target, line); target != "" && !strings.HasSuffix(op, "<<") && !strings.HasSuffix(op, "<<<") &&
			filepath.IsAbs(p) {
			at := i + n - 1
			if n == 1 {
				p = op + p
			}
			words[at], expands[at] = p, false
		}
		i += n
	}
	c.words, c.expands = words, expands
	return c
}

// visitor judges one call, or a script that a call runs, and returns a
// denial's reason or "".
type visitor struct {
	call   func(c call) string
	script func(text string) string
	// in, where set, is the visitor for a command a wrapper runs in chdir
	// (call.chdir), whose script runs there too.
	in func(chdir string) visitor
}

// within is v for a command a wrapper runs in chdir, as in gives it, or v.
func (v visitor) within(chdir string) visitor {
	if chdir == "" || v.in == nil {
		return v
	}
	return v.in(chdir)
}

// unwrap takes the wrappers, keywords and assignments off a simple command
// and hands the command they run, or the script, to v.
func unwrap(ctx context.Context, c call, v visitor) string {
	c = unwrapAssignments(c)
	if len(c.words) == 0 || c.expands[0] {
		return v.call(c)
	}
	name := base(c.words[0])
	args := c.words[1:]
	if w, ok := wrappers[name]; ok {
		i := options(args, w.values) + w.operands
		switch {
		case name == "command" && (contains(args[:min(i, len(args))], "-v") || contains(args[:min(i, len(args))], "-V")):
			return "" // prints where the command is
		case name == "watch":
			// watch runs its words, joined, with sh -c.
			return v.script(strings.Join(args[min(i, len(args)):], " "))
		}
		return unwrap(ctx, wrapperRest(c, i), v)
	}
	return unwrapProgram(ctx, c, v)
}

func unwrapAssignments(c call) call {
	for len(c.words) > 0 {
		w := c.words[0]
		switch {
		case assignment.MatchString(w): // the value may expand; the name never does
			c.env = append(c.env, w)
			c.words, c.expands = c.words[1:], c.expands[1:]
			continue
		case !c.expands[0] && keywords[w]:
			c.words, c.expands = c.words[1:], c.expands[1:]
			continue
		case !c.expands[0] && w == "function" && len(c.words) > 1:
			c.words, c.expands = c.words[2:], c.expands[2:]
			continue
		}
		break
	}
	return c
}

func wrapperRest(c call, from int) call {
	args, expands := c.words[1:], c.expands[1:]
	from = min(from, len(args))
	return call{words: args[from:], expands: expands[from:], env: c.env, fed: c.fed || base(c.words[0]) == "xargs",
		chdir: c.chdir, stdin: c.stdin}
}

func unwrapProgram(ctx context.Context, c call, v visitor) string {
	name := base(c.words[0])
	args, expands := c.words[1:], c.expands[1:]
	switch {
	case name == "env":
		return unwrapEnv(ctx, wrapperRest(c, 0), v)
	case name == "git":
		// A command handed to the operator is judged whole first, so the
		// hand-over never carries a script the guard would refuse.
		reason := v.call(c)
		if reason != "" && !sandboxHandOff(reason) {
			return reason
		}
		if inner := unwrapGit(ctx, c.env, args, expands, v); inner != "" {
			return inner
		}
		return reason
	case name == "direnv" && len(args) > 0 && args[0] == "exec":
		return unwrap(ctx, wrapperRest(c, 2), v)
	case name == "nwrap":
		return unwrapNwrap(ctx, c, v)
	case shells[name]:
		if script, ok := shellScript(args, name == "fish"); ok {
			return v.script(script)
		}
		return v.call(c)
	case name == "eval":
		return v.script(strings.Join(args, " "))
	case name == "nix-shell":
		for i, a := range args {
			if (a == "--run" || a == "--command") && i+1 < len(args) {
				return v.script(args[i+1])
			}
		}
	case name == "nix":
		return unwrapNix(ctx, c, v)
	case name == "find":
		if reason := unwrapFind(ctx, c, v); reason != "" {
			return reason
		}
	case name == "export" || name == "declare" || name == "typeset" || name == "local" || name == "readonly":
		return unwrapExports(ctx, c, v)
	}
	return v.call(c)
}

func unwrapFind(ctx context.Context, c call, v visitor) string {
	args, expands := c.words[1:], c.expands[1:]
	for i := 0; i < len(args); i++ {
		if args[i] != "-exec" && args[i] != "-execdir" && args[i] != "-ok" && args[i] != "-okdir" {
			continue
		}
		end := i + 1
		for end < len(args) && args[end] != ";" && args[end] != "+" {
			end++
		}
		if reason := unwrap(ctx, call{words: args[i+1 : end], expands: expands[i+1 : end], env: c.env}, v); reason != "" {
			return reason
		}
		i = end
	}
	return ""
}

func unwrapExports(ctx context.Context, c call, v visitor) string {
	args := c.words[1:]
	env := c.env
	for _, a := range args {
		if assignment.MatchString(a) {
			env = append(env, a)
		}
	}
	if reason := v.call(call{words: c.words, expands: c.expands, env: env}); reason != "" {
		return reason
	}
	// An exported alias reaches every later git.
	return envAliases(ctx, env, v)
}

func unwrapNix(ctx context.Context, c call, v visitor) string {
	args, expands := c.words[1:], c.expands[1:]
	switch {
	case len(args) > 0 && (args[0] == "shell" || args[0] == "develop"):
		for i, a := range args {
			if a == "-c" || a == "--command" {
				return unwrap(ctx, wrapperRest(c, i+1), v)
			}
		}
	case len(args) > 0 && args[0] == "run":
		return unwrapNixRun(c.env, args[1:], expands[1:], v)
	}
	return v.call(c)
}

// nwrapValues are the options of ngrok's scripts/nwrap whose value is the
// next word, or follows = in the same word; nwrapFlags take none. An
// option nwrap gains goes in one of them, or the guard refuses it.
var (
	nwrapValues = set("-b", "--branch", "-B", "--create-branch", "-s", "--session")
	nwrapFlags  = set("-a", "--attach", "--no-autocommit", "--no-copy-files", "--no-direnv-exec")
)

// nwrapOwn are nwrap's commands that run nothing inside it.
var nwrapOwn = set("list", "-l", "--list", "prune", "-h", "--help")

const nwrapUnknown = "`nwrap` was given `%s`, an option the guard does not know, which could take a value the guard " +
	"would then judge as the command nwrap runs. Use only nwrap's options %s, `attach`, and `--` before the command, " +
	"or run the command without nwrap."

// unwrapNwrap hands on the command ngrok's scripts/nwrap runs, in a
// worktree it mounts at the repository's own path, so the command acts on
// the paths it names as it would without nwrap. With no command nwrap
// starts the user's shell, handed on as a bare `sh`. An option it does not
// know is refused.
func unwrapNwrap(ctx context.Context, c call, v visitor) string {
	args, expands := c.words[1:], c.expands[1:]
	i := 0
options:
	for i < len(args) {
		a := args[i]
		name, _, _ := strings.Cut(a, "=")
		switch {
		case nwrapOwn[a]:
			return v.call(c)
		case a == "--":
			i++
			break options
		case nwrapValues[a]:
			i += 2
		case a == "attach", nwrapFlags[a], strings.HasPrefix(a, "--") && nwrapValues[name]:
			i++
		case strings.HasPrefix(a, "-"):
			var known []string
			for _, o := range slices.Sorted(maps.Keys(nwrapValues)) {
				known = append(known, "`"+o+" VALUE`")
			}
			for _, o := range slices.Sorted(maps.Keys(nwrapFlags)) {
				known = append(known, "`"+o+"`")
			}
			return fmt.Sprintf(nwrapUnknown, a, strings.Join(known, ", "))
		default:
			break options
		}
	}
	if i >= len(args) {
		return v.call(call{words: []string{"sh"}, expands: []bool{false}, env: c.env})
	}
	return unwrap(ctx, call{words: args[i:], expands: expands[i:], env: c.env}, v)
}

// envOptionValue is the value of env's option args[i], spelled long (as
// --long=VALUE or --long VALUE) or short (as -sVALUE or -s VALUE), and the
// index of its last word; "" with none.
func envOptionValue(args []string, i int, long, short string) (string, int) {
	a := args[i]
	switch {
	case strings.HasPrefix(a, long+"="):
		return strings.TrimPrefix(a, long+"="), i
	case strings.HasPrefix(a, short) && len(a) > len(short):
		return a[len(short):], i
	case i+1 < len(args):
		return args[i+1], i + 1
	}
	return "", i
}

// withinDir is d, a -C directory, relative to chdir, the one before it.
func withinDir(chdir, d string) string {
	if chdir != "" && !strings.HasPrefix(d, "/") {
		return chdir + "/" + d
	}
	return d
}

// unwrapEnv reads env's options and assignments, args being c's words, and
// hands on the command they run, in the directory -C or --chdir names, or
// env itself when it runs none; `-S` splits its value into words as a
// shell would.
func unwrapEnv(ctx context.Context, c call, v visitor) string {
	env, args, expands, chdir := c.env, c.words, c.expands, c.chdir
	opts := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case opts && (a == "--" || a == "-"):
			opts = opts && a != "--"
		case opts && (a == "-S" || a == "--split-string" || strings.HasPrefix(a, "--split-string=") || strings.HasPrefix(a, "-S")):
			script, last := envOptionValue(args, i, "--split-string", "-S")
			i = last
			words, x := split(script)
			return unwrapEnv(ctx, call{words: append(words, args[i+1:]...), expands: append(x, expands[i+1:]...), env: env,
				fed: c.fed, chdir: chdir, stdin: c.stdin}, v)
		case opts && (a == "-C" || a == "--chdir") && i+1 < len(args),
			opts && strings.HasPrefix(a, "--chdir="),
			opts && strings.HasPrefix(a, "-C") && len(a) > 2:
			d, last := envOptionValue(args, i, "--chdir", "-C")
			chdir, i = withinDir(chdir, d), last
		case opts && len(a) > 1 && a[0] == '-':
			if envValues[a] {
				i++
			}
		case !expands[i] && assignment.MatchString(a):
			opts = false
			env = append(env, a)
		default:
			return unwrap(ctx, call{words: args[i:], expands: expands[i:], env: env, fed: c.fed, chdir: chdir, stdin: c.stdin},
				v.within(chdir))
		}
	}
	return v.call(call{words: []string{"env"}, expands: []bool{false}, env: env})
}

// unwrapNixRun reads `nix run INSTALLABLE [--] ARGS`, whose program is named
// by the installable's attribute: nixpkgs#gh runs gh. Another installable
// names no program the guard can know, which it treats as one the shell
// expands. A local flake's program (., ./x, /x, path:, git+file:) is the
// flake's code, which the call's flake names, but for its fmt, a
// formatter, nix-fmt.
func unwrapNixRun(env, args []string, expands []bool, v visitor) string {
	i := 0
	for i < len(args) && len(args[i]) > 1 && args[i][0] == '-' && args[i] != "--" {
		i += 1 + nixValues[args[i]]
	}
	if i >= len(args) {
		return ""
	}
	at := i
	i++
	if i < len(args) && args[i] == "--" {
		i++
	}
	program, expanded := "", true
	ref, attribute, _ := strings.Cut(args[at], "#")
	flake := localFlake(ref)
	if attribute != "" {
		program, expanded = attribute[strings.LastIndex(attribute, ".")+1:], expands[at]
		if program == "fmt" {
			program, flake = "nix-fmt", "" // a flake's formatter, not coreutils' fmt
		}
	}
	words := append([]string{program}, args[min(i, len(args)):]...)
	x := append([]bool{expanded}, expands[min(i, len(expands)):]...)
	return v.call(call{words: words, expands: x, env: env, flake: flake})
}

// localFlake is the directory a flake reference names on this machine:
// ".", a path, or path: or git+file: with its query off; "" for any other.
func localFlake(ref string) string {
	if r, ok := strings.CutPrefix(ref, "git+file:"); ok {
		ref = "path:" + strings.TrimPrefix(r, "//")
	}
	if r, ok := strings.CutPrefix(ref, "path:"); ok {
		r, _, _ = strings.Cut(r, "?")
		return r
	}
	if ref == "." || ref == ".." || strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../") || strings.HasPrefix(ref, "/") {
		return ref
	}
	return ""
}

// unwrapGit hands on the command a git command runs for itself, once v
// has judged the git command: a shell alias given for this command alone
// (envAlias), `bisect run`'s, `submodule foreach`'s script and
// `rebase --exec`'s.
func unwrapGit(ctx context.Context, env, args []string, expands []bool, v visitor) string {
	if reason := envAliases(ctx, env, v); reason != "" {
		return reason
	}
	i, reason := unwrapGitOptions(env, args, expands, v)
	if reason != "" {
		return reason
	}
	if i >= len(args) {
		return ""
	}
	sub, rest, x := args[i], args[i+1:], expands[i+1:]
	switch {
	case sub == "bisect" && len(rest) > 1 && rest[0] == "run":
		return unwrap(ctx, call{words: rest[1:], expands: x[1:], env: env}, v)
	case sub == "submodule":
		return unwrapSubmodule(rest, v)
	case sub == "rebase":
		return unwrapRebase(rest, v)
	}
	return ""
}

func unwrapSubmodule(rest []string, v visitor) string {
	for j, w := range rest {
		if w != "foreach" {
			continue
		}
		k := j + 1
		for k < len(rest) && strings.HasPrefix(rest[k], "-") {
			k++
		}
		return v.script(strings.Join(rest[k:], " "))
	}
	return ""
}

func unwrapRebase(rest []string, v visitor) string {
	for j, w := range rest {
		script, ok := "", false
		switch {
		case w == "--exec" && j+1 < len(rest):
			script, ok = rest[j+1], true
		case strings.HasPrefix(w, "--exec="):
			script, ok = strings.TrimPrefix(w, "--exec="), true
		default:
			script, ok = rebaseBundleScript(rest, j)
		}
		if !ok {
			continue
		}
		if reason := v.script(script); reason != "" {
			return reason
		}
	}
	return ""
}

// rebaseBundleScript is the exec script rest[j] gives as a bundle of
// rebase's short options, as git reads one: -x takes the rest of the
// word, else the next word, as in -ix CMD; -s, -X, -C and -S take the
// rest of the word themselves, so an x after one of them is its value.
func rebaseBundleScript(rest []string, j int) (string, bool) {
	w := rest[j]
	if len(w) < 2 || w[0] != '-' || w[1] == '-' {
		return "", false
	}
	for k := 1; k < len(w); k++ {
		switch w[k] {
		case 'x':
			if k+1 < len(w) {
				return w[k+1:], true
			}
			if j+1 < len(rest) {
				return rest[j+1], true
			}
			return "", false
		case 's', 'X', 'C', 'S':
			return "", false
		}
	}
	return "", false
}

func unwrapGitOptions(env, args []string, expands []bool, v visitor) (i int, reason string) {
	i = 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		var entry string // KEY=VALUE, as -c or --config-env gives it
		expanded := false
		switch a := args[i]; {
		case a == "-c" && i+1 < len(args):
			entry, expanded = args[i+1], i+1 < len(expands) && expands[i+1]
		case a == "--config-env" && i+1 < len(args), strings.HasPrefix(a, "--config-env="):
			spec := strings.TrimPrefix(a, "--config-env=")
			if a == "--config-env" {
				spec = args[i+1]
			}
			key, variable, _ := strings.Cut(spec, "=")
			value, ok := envValue(env, variable)
			if !ok && aliasKey(key) {
				return i, aliasUnknown
			}
			entry = key + "=" + value
		}
		if reason := unwrapAliasEntry(entry, expanded, v); reason != "" {
			return i, reason
		}
		if gitValueFlags[args[i]] {
			i++
		}
		i++
	}
	return i, ""
}

func unwrapAliasEntry(entry string, expanded bool, v visitor) string {
	if key, _, _ := strings.Cut(entry, "="); strings.ContainsAny(key, "$`") {
		return aliasUnknown // a key from a variable may be an alias's
	}
	if key, value, ok := strings.Cut(entry, "="); ok {
		if reason := aliasScript(key, value, expanded, v); reason != "" {
			return reason
		}
	}
	return ""
}

// shellScript is the script a shell's arguments run with -c, or a flag
// combining it, such as -lc, and fish's --command and --init-command; ok is
// false when they run a file or nothing.
func shellScript(args []string, fish bool) (string, bool) {
	command := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if command && i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		case strings.HasPrefix(a, "--command=") || strings.HasPrefix(a, "--init-command="):
			_, script, _ := strings.Cut(a, "=")
			return script, true
		case a == "--command" || a == "--init-command" || (fish && a == "-C"):
			if i+1 < len(args) {
				return args[i+1], true
			}
		case shellValues[a]:
			i++
		case strings.HasPrefix(a, "--"):
		case len(a) > 1 && (a[0] == '-' || a[0] == '+'):
			command = command || (a[0] == '-' && strings.Contains(a[1:], "c"))
		default:
			return a, command
		}
	}
	return "", false
}

func base(path string) string {
	return path[strings.LastIndex(path, "/")+1:]
}

func contains(words []string, w string) bool {
	for _, x := range words {
		if x == w {
			return true
		}
	}
	return false
}

// segments splits a command line into its simple commands: at ;, &&, ||, |,
// &, newlines and parentheses, outside quotes. A command substitution, in or
// out of double quotes, is a command of its own, and stands in the command
// around it as `$_`, a word the shell expands.
func segments(text string) []string {
	out, _, _, _ := backgroundSegments(text)
	return out
}

type shellFrame struct {
	cur      strings.Builder
	quote    byte  // the quote this frame is inside, if any
	backtick bool  // the frame is a backquoted substitution
	parens   int   // subshells open inside a $( ) frame
	sub      bool  // the frame is a substitution
	groups   []int // where each subshell open in the frame starts in out
	closed   int   // where the subshell that just closed started, or -1
}

// backgroundSegments is segments, with whether each runs in the
// background (it, or the subshell it is in, ends with a lone &), what
// ends each: "&&", "||", ";", "|", "&", a newline, "(" or ")" where a
// subshell opens or closes, "$" where a command substitution ends, or ""
// at the end of the line, and whether each is nested in a subshell or a
// command substitution.
func backgroundSegments(text string) (out []string, background []bool, ends []string, nested []bool) {
	stack := []*shellFrame{{closed: -1}}
	top := func() *shellFrame { return stack[len(stack)-1] }
	flush := func(end string) {
		f := top()
		out = append(out, f.cur.String())
		background = append(background, false)
		ends = append(ends, end)
		nested = append(nested, len(stack) > 1 || len(f.groups) > 0)
		f.cur.Reset()
	}
	open := func(backtick bool) {
		top().cur.WriteString("$_")
		stack = append(stack, &shellFrame{backtick: backtick, sub: true, closed: -1})
	}
	closeSub := func() {
		flush("$")
		stack = stack[:len(stack)-1]
	}
	for i := 0; i < len(text); i++ {
		c, f := text[i], top()
		if !strings.ContainsRune(" \t&", rune(c)) {
			f.closed = -1
		}
		switch {
		case f.quote == '\'':
			f.quotedByte(c)
		case c == '\\' && i+1 < len(text):
			f.cur.WriteByte(c)
			i++
			f.cur.WriteByte(text[i])
		case c == '$' && i+1 < len(text) && text[i+1] == '(':
			i++
			open(false)
		case c == '`' && f.backtick:
			closeSub()
		case c == '`':
			open(true)
		case f.quote == '"':
			f.quotedByte(c)
		case c == '\'' || c == '"':
			f.quote = c
			f.cur.WriteByte(c)
		case c == ')' && f.sub && !f.backtick && f.parens == 0:
			closeSub()
		case c == '(':
			f.parens++
			flush("(")
			f.groups = append(f.groups, len(out))
		case c == ')':
			f.parens = max(0, f.parens-1)
			flush(")")
			f.popGroup()
		case c == '&' && redirectAmpersand(text, i):
			// A redirection: >&2, 2>&1, <&3, &>file.
			f.cur.WriteByte(c)
		case c == '&' && backgroundAmpersand(text, i):
			from := f.backgroundFrom(len(out))
			flush("&")
			markBackground(background, from)
			f.closed = -1
		case c == ';' || c == '\n' || c == '|' || c == '&':
			end := string(c)
			if pairedSeparator(text, i) {
				end += end // the second of the pair ends an empty segment
			}
			flush(end)
		default:
			f.cur.WriteByte(c)
		}
	}
	for len(stack) > 1 {
		closeSub()
	}
	flush("")
	return out, background, ends, nested
}

func (f *shellFrame) quotedByte(c byte) {
	if c == f.quote {
		f.quote = 0
	}
	f.cur.WriteByte(c)
}

func (f *shellFrame) popGroup() {
	if n := len(f.groups); n > 0 {
		f.closed, f.groups = f.groups[n-1], f.groups[:n-1]
	}
}

func (f *shellFrame) backgroundFrom(next int) int {
	if strings.TrimSpace(f.cur.String()) == "" && f.closed >= 0 {
		return f.closed
	}
	return next
}

func markBackground(background []bool, from int) {
	for j := from; j < len(background); j++ {
		background[j] = true
	}
}

func redirectAmpersand(text string, i int) bool {
	return i > 0 && (text[i-1] == '>' || text[i-1] == '<') || i+1 < len(text) && text[i+1] == '>'
}

func backgroundAmpersand(text string, i int) bool {
	return (i == 0 || text[i-1] != '&' && text[i-1] != '|') && (i+1 == len(text) || text[i+1] != '&')
}

func pairedSeparator(text string, i int) bool {
	c := text[i]
	return (c == '&' || c == '|') && i+1 < len(text) && text[i+1] == c
}

// topLevel reports for each segment of a line, as backgroundSegments
// gives them, whether an assignment it makes holds for the rest of the
// line: it is not nested in a subshell or a command substitution, not in
// a pipeline or the background, which run in subshells too, and not a
// line of a here-document's body.
func topLevel(texts []string, background []bool, ends []string, nested []bool) []bool {
	top := make([]bool, len(texts))
	// The here-documents opened on the line under way, and the delimiter
	// that ends the body being read, if any.
	var opened []string
	body := ""
	lineStart := true
	for i, text := range texts {
		words, _ := split(text)
		if body == "" {
			top[i] = !nested[i] && !background[i] && ends[i] != "|" && (i == 0 || ends[i-1] != "|")
			opened = append(opened, heredocs(words)...)
		} else if lineStart && len(words) == 1 && words[0] == body && (ends[i] == "\n" || ends[i] == "") {
			body = ""
		}
		// A body starts on the line after the one that opens it, or after
		// the body before it.
		lineStart = ends[i] == "\n"
		if body == "" && lineStart && len(opened) > 0 {
			body, opened = opened[0], opened[1:]
		}
	}
	return top
}

// heredocs are the delimiters of the here-documents a command's words
// open, with << or <<-.
func heredocs(words []string) []string {
	var out []string
	for i, w := range words {
		if !strings.HasPrefix(w, "<<") || strings.HasPrefix(w, "<<<") {
			continue
		}
		d := strings.TrimPrefix(strings.TrimPrefix(w, "<<"), "-")
		if d == "" && i+1 < len(words) {
			d = words[i+1]
		}
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// aliasUnknown is why an alias whose name or value the guard cannot read
// is refused.
const aliasUnknown = "This git alias's name or value comes from a variable or an expansion, so the guard cannot read what it runs. " +
	"Give the alias literally (`-c alias.NAME='!CMD'`), or run the command it stands for."

// aliasKey reports whether a git config key defines an alias.
func aliasKey(key string) bool { return strings.HasPrefix(strings.ToLower(key), "alias.") }

// aliasScript hands an alias entry given for one git command (KEY=VALUE)
// to v as the shell command it runs when its value starts with !. A value
// the shell expands, which could become one, is refused.
func aliasScript(key, value string, expanded bool, v visitor) string {
	if !aliasKey(key) {
		return ""
	}
	if script, ok := strings.CutPrefix(strings.TrimLeft(value, " \t"), "!"); ok {
		return v.script(script)
	}
	if expanded && strings.ContainsAny(value, "$`") {
		return aliasUnknown
	}
	return ""
}

// envValue is the value env assigns to name.
func envValue(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if n, value, _ := strings.Cut(env[i], "="); n == name {
			return value, true
		}
	}
	return "", false
}

// envAliases hands to v each shell alias the assignments in env give git:
// GIT_CONFIG_PARAMETERS's entries, each GIT_CONFIG_KEY_n with its
// GIT_CONFIG_VALUE_n, and the aliases of the file GIT_CONFIG_GLOBAL,
// GIT_CONFIG_SYSTEM or GIT_CONFIG names. An alias key whose value env does
// not give, or gives through an expansion, a key that comes from one, and
// such a file the guard cannot read or that includes another, are refused.
func envAliases(ctx context.Context, env []string, v visitor) string {
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case name == "GIT_CONFIG_GLOBAL" || name == "GIT_CONFIG_SYSTEM" || name == "GIT_CONFIG":
			if reason := fileAliases(ctx, value, v); reason != "" {
				return reason
			}
		case name == "GIT_CONFIG_PARAMETERS":
			if reason := parameterAliases(value, v); reason != "" {
				return reason
			}
		case strings.HasPrefix(name, "GIT_CONFIG_KEY_") && strings.ContainsAny(value, "$`"):
			return aliasUnknown
		case strings.HasPrefix(name, "GIT_CONFIG_KEY_") && aliasKey(value):
			val, ok := envValue(env, "GIT_CONFIG_VALUE_"+strings.TrimPrefix(name, "GIT_CONFIG_KEY_"))
			if !ok {
				return aliasUnknown
			}
			if reason := aliasScript(value, val, true, v); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func fileAliases(ctx context.Context, value string, v visitor) string {
	if value == "/dev/null" {
		return ""
	}
	entries, reason := configFileEntries(ctx, shellPath(ctx, value, true))
	if reason != "" {
		return reason
	}
	for _, e := range entries {
		if reason := aliasScript(e[0], e[1], false, v); reason != "" {
			return reason
		}
	}
	return ""
}

func parameterAliases(value string, v visitor) string {
	words, expands := split(value)
	for j, w := range words {
		key, val, _ := strings.Cut(w, "=")
		if strings.ContainsAny(key, "$`") {
			return aliasUnknown
		}
		if reason := aliasScript(key, val, expands[j], v); reason != "" {
			return reason
		}
	}
	return ""
}

// cwds follows where the commands of one command line may run as cd moves
// them: here, the directories the next command may run in ("" for one the
// guard cannot tell), and before, where the line may be instead if a cd
// in the && chain under way fails. A cd holds for certain only over the
// commands joined to it by &&. Past any other end, the shell may be where
// the cd went or, the cd having failed or run in a subshell or pipeline,
// where it was. A cd that is an if's or a while's condition holds over the
// branch it guards, and one that && joins to a { } group over the group.
type cwds struct {
	here, before []string
	// The call under way is the condition of an if, while or until, and a
	// cd.
	condition bool
	// The if, while, until and { } blocks open, each with where the line
	// is if the cd guarding it failed; nil for a block no cd guards.
	blocks []*[]string
}

// walkShell hands visit each simple command of a command line, run in dir,
// with its wrappers off (unwrap) and its leading redirections on, which a
// rule that goes by the program takes off with named, once for each
// directory it may run in, or those a wrapper's chdir moves it to
// (callDirs), where the scripts it runs inline run too, with its
// redirections as the line's directory names them (redirectedIn). It
// follows cd and pushd, handing each on before it moves the directories,
// since its redirections open where it starts; it gives a call after a |
// the files the call before it reads or was fed as its stdin; the scripts
// the line
// runs inline (bash -c, eval) are walked in turn, to maxDepth. Each call's
// words are those expansions gives, with the variables leadingAssignments
// and loopVariables find in the line itself, never in a script it runs
// inline, in place: a call is handed on once for each word
// of a loop it names. first marks the first directory visit is given a
// call in, so that it can tell the calls apart. It returns the first
// reason visit gives, or "".
func walkShell(ctx context.Context, text, dir string, depth int, visit func(c call, cwd string, first bool) string) string {
	if depth > maxDepth {
		return ""
	}
	w := cwds{here: []string{dir}}
	end := ""
	// The files the last call read, where the line may be, and those its
	// own standard input came from, which a command passes on (cat | cat,
	// grep -v), for the call a pipe feeds.
	var read, piped []string
	fed := false // a pipe feeds the segment under way
	visitCall := func(c call) string {
		if len(c.words) == 0 {
			return ""
		}
		c.stdin, c.piped = piped, fed
		var reason string
		if read, reason = visitIn(ctx, c, w.here, visit, slices.Clone(piped)); reason != "" {
			return reason
		}
		if named := c.named(); !named.expands[0] && (named.words[0] == "cd" || named.words[0] == "pushd") {
			w.cd(ctx, named, end)
		}
		return ""
	}
	var in func(chdir string) visitor
	in = func(chdir string) visitor {
		return visitor{in: in, call: visitCall, script: func(text string) string {
			return inEach(w.here, func(line string) string {
				return inEach(callDirs(ctx, chdir, line), func(cwd string) string { return walkShell(ctx, text, cwd, depth+1, visit) })
			})
		}}
	}
	v := in("")
	// A script the line runs inline has its text as split gives it, which
	// the outer shell may already have expanded ($D in bash -c "D=x; ...
	// $D"), so only the line's own variables are followed.
	known, loops := assignedValues{}, map[string]loopVariable{}
	if depth == 0 {
		known = leadingAssignments(ctx, text)
		loops = loopVariables(text, known)
	}
	texts, _, ends, _ := backgroundSegments(text)
	for i, segment := range texts {
		words, expands := split(segment)
		if len(words) == 0 {
			continue
		}
		end = ends[i]
		variants := expansions(words, expands, known, loops, i)
		w.begin(ctx, call{words: variants[0], expands: expands})
		if reason := unwrapEach(ctx, variants, expands, v); reason != "" {
			return reason
		}
		piped, fed = nil, end == "|"
		if fed {
			piped = read
		}
		w.next(end)
	}
	return ""
}

// visitIn hands visit c in each directory it runs in when the line is in
// one of lines (callDirs), with its redirections as the line's directory
// names them (redirectedIn), first set for the first of them. It returns
// read with the files c reads there added (readFiles), and the first
// reason visit gives, or "".
func visitIn(ctx context.Context, c call, lines []string, visit func(c call, cwd string, first bool) string, read []string) ([]string, string) {
	first := true
	reason := inEach(lines, func(line string) string {
		at := c.redirectedIn(ctx, line)
		return inEach(callDirs(ctx, c.chdir, line), func(cwd string) string {
			if reason := visit(at, cwd, first); reason != "" {
				return reason
			}
			first = false
			read = append(read, readFiles(ctx, at, cwd)...)
			return ""
		})
	})
	return read, reason
}

// inEach is the first reason f gives for one of dirs, or "".
func inEach(dirs []string, f func(cwd string) string) string {
	for _, cwd := range dirs {
		if reason := f(cwd); reason != "" {
			return reason
		}
	}
	return ""
}

// callDirs are the directories a call runs in when the line is in cwd and
// its wrapper's chdir (call.chdir) is chdir: the one chdir names, or cwd
// without one. A chdir the guard cannot place, as one the shell expands,
// gives "", for the rules that hold what runs where the guard cannot
// tell, and cwd, where the owner fence judges it as it does a call with
// no chdir.
func callDirs(ctx context.Context, chdir, cwd string) []string {
	if chdir == "" {
		return []string{cwd}
	}
	to := cdTarget(ctx, call{words: []string{"cd", chdir}, expands: []bool{false, strings.ContainsAny(chdir, "$`")}}, cwd)
	if to == "" && cwd != "" {
		return []string{"", cwd}
	}
	return []string{to}
}

// readFiles are the files c, run in cwd, names as operands or as a <
// redirection's, before its program or after, as absolute paths: where the
// standard input of the call a pipe feeds may come from.
func readFiles(ctx context.Context, c call, cwd string) []string {
	n := c.redirectedLast()
	if len(n.words) < 2 {
		return nil
	}
	files, _ := operands(n.words[1:])
	var out []string
	for _, f := range files {
		if p := expandPath(ctx, f, cwd); filepath.IsAbs(p) {
			out = append(out, p)
		}
	}
	return out
}

// begin moves w for the shell keyword a call c starts with, before c is
// judged: it opens or closes a block, or enters an else branch, which runs
// where the guarding cd's failure left the line.
func (w *cwds) begin(ctx context.Context, c call) {
	w.condition = false
	if len(c.words) == 0 || c.expands[0] {
		return
	}
	switch c.words[0] {
	case "if", "while", "until":
		w.blocks = append(w.blocks, nil)
		cd := len(c.words) > 2 && !c.expands[1] && (c.words[1] == "cd" || c.words[1] == "pushd")
		// until's body runs while the cd fails, and while's runs the cd
		// again from where the body left it, the same place only for an
		// absolute path.
		w.condition = cd && (c.words[0] == "if" ||
			c.words[0] == "while" && strings.HasPrefix(shellPath(ctx, c.words[2], c.expands[2]), "/"))
	case "{":
		var outside *[]string
		if len(w.before) > 0 { // a cd's && chain runs into the group
			before := w.before
			outside, w.before = &before, nil
		}
		w.blocks = append(w.blocks, outside)
	case "else", "elif":
		if n := len(w.blocks); n > 0 && w.blocks[n-1] != nil {
			w.here = slices.Clone(*w.blocks[n-1])
		}
	case "fi", "done", "}":
		w.endBlock()
	}
}

func (w *cwds) endBlock() {
	if n := len(w.blocks); n > 0 {
		if outside := w.blocks[n-1]; outside != nil {
			for _, d := range *outside {
				w.here = addDir(w.here, d)
			}
		}
		w.blocks = w.blocks[:n-1]
	}
}

// cd moves w for a cd or pushd call c that end ends.
func (w *cwds) cd(ctx context.Context, c call, end string) {
	var to []string
	for _, d := range w.here {
		to = addDir(to, cdTarget(ctx, c, d))
	}
	if n := len(w.blocks); w.condition && n > 0 && (end == ";" || end == "\n") {
		outside := w.here
		w.blocks[n-1], w.here = &outside, to
		return
	}
	if end == "&&" {
		for _, d := range w.here {
			w.before = addDir(w.before, d)
		}
		w.here = to
		return
	}
	for _, d := range to {
		w.here = addDir(w.here, d)
	}
}

// next moves w past the end of a call. A pipeline binds tighter than &&,
// so a cd's && chain runs on through its pipes: `cd X && cat f | sh` runs
// sh in X or not at all.
func (w *cwds) next(end string) {
	if end == "&&" || end == "|" {
		return
	}
	for _, d := range w.before {
		w.here = addDir(w.here, d)
	}
	w.before = nil
}

// addDir is dirs with d, once.
func addDir(dirs []string, d string) []string {
	if slices.Contains(dirs, d) {
		return dirs
	}
	return append(dirs, d)
}

// split splits one segment into words the way a shell would, removing quotes,
// and reports for each word whether the shell expands part of it: a $ or a
// backquote outside single quotes and not escaped.
func split(segment string) (words []string, expands []bool) {
	var cur strings.Builder
	in, quote, expand := false, byte(0), false
	end := func() {
		words, expands = append(words, cur.String()), append(expands, expand)
		cur.Reset()
		in, expand = false, false
	}
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == '"' && c == '\\' && i+1 < len(segment):
			i++
			cur.WriteByte(segment[i])
		case quote != 0:
			expand = expand || quote == '"' && (c == '$' || c == '`')
			cur.WriteByte(c)
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == '\\' && i+1 < len(segment):
			i++
			cur.WriteByte(segment[i])
			in = true
		case c == ' ' || c == '\t':
			if in {
				end()
			}
		case c == '#' && !in:
			return words, expands
		default:
			expand = expand || c == '$' || c == '`'
			cur.WriteByte(c)
			in = true
		}
	}
	if in {
		end()
	}
	return words, expands
}
