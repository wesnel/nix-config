package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
)

// The facts a successful shell call leaves for the plan of the session or
// worktree it ran in, recorded by the PostToolUse hook rather than the
// agent: each commit and push in the plan's log, and each new worktree,
// branch and pull request in its properties. Each fact is read from what
// git or agent-pr printed and checked against the repository, so a failed
// command, or one that only prints the same words, records nothing.

// gitCall is a git command a command line runs: the directory it runs in,
// "" when the hook cannot tell, its subcommand and the words after it.
type gitCall struct {
	dir, sub string
	args     []string
}

// gitCalls are the git commands text runs, started in dir.
func gitCalls(ctx context.Context, text, dir string, depth int) []gitCall {
	if depth > maxDepth {
		return nil
	}
	var out []gitCall
	cwd := dir
	v := visitor{
		script: func(text string) string {
			out = append(out, gitCalls(ctx, text, cwd, depth+1)...)
			return ""
		},
		call: func(c call) string {
			c = c.named()
			w := c.words
			switch {
			case len(w) == 0 || c.expands[0]:
			case w[0] == "cd" || w[0] == "pushd":
				cwd = cdTarget(ctx, c, cwd)
			case base(w[0]) == "git":
				if g, ok := locatedGitCall(ctx, w, cwd); ok {
					out = append(out, g)
				}
			}
			return ""
		},
	}
	for _, segment := range segments(text) {
		if words, expands := split(segment); len(words) > 0 {
			unwrap(ctx, call{words: words, expands: expands}, v)
		}
	}
	return out
}

func locatedGitCall(ctx context.Context, w []string, cwd string) (gitCall, bool) {
	where, i := cwd, 1
	for i < len(w) && strings.HasPrefix(w[i], "-") {
		switch {
		case w[i] == "-C" && i+1 < len(w):
			if where = expandPath(ctx, w[i+1], where); !filepath.IsAbs(where) {
				where = ""
			}
		case w[i] == "--git-dir" || w[i] == "--work-tree" || strings.HasPrefix(w[i], "--git-dir=") || strings.HasPrefix(w[i], "--work-tree="):
			where = ""
		}
		if gitValueFlags[w[i]] {
			i++
		}
		i++
	}
	if i < len(w) && where != "" {
		return gitCall{dir: where, sub: w[i], args: w[i+1:]}, true
	}
	return gitCall{}, false
}

// toplevel is the top level of the worktree dir is in, free of symlinks,
// or "".
func toplevel(ctx context.Context, dir string) string {
	top, ok := gitState{dir: dir}.run(ctx, "rev-parse", "--show-toplevel")
	if !ok {
		return ""
	}
	if real, err := filepath.EvalSymlinks(top); err == nil {
		top = real
	}
	return top
}

// inScratchRepo reports whether dir is in a repository whose common git
// directory lies under one of scratchRoots, such as a probe made in the
// session's scratch directory. A worktree of a repository outside them is
// not, even where the worktree itself lies under one. Where git cannot
// say, it reports false.
func inScratchRepo(ctx context.Context, dir string) bool {
	common, ok := gitState{dir: dir}.run(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return ok && slices.ContainsFunc(scratchRoots(env.From(ctx)), func(root string) bool { return within(common, root) })
}

// summaryLine is the line git commit prints for the commit it made.
var summaryLine = regexp.MustCompile(`(?m)^\[(.+?)(?: \(root-commit\))? ([0-9a-f]{7,40})\] (.+?)\s*$`)

// newBranch is the branch a branch-making call made, and the start point
// it names, if any.
func newBranch(g gitCall) (name, start string, switched bool) {
	switch g.sub {
	case "switch", "checkout":
		flags := []string{"-c", "-C", "--create", "--force-create"}
		if g.sub == "checkout" {
			flags = []string{"-b", "-B"}
		}
		if name = branchOption(g.args, flags...); name == "" {
			return "", "", false
		}
		rest := branchOperands(g.args, set(append(flags, "--orphan", "--conflict")...))
		if len(rest) > 0 {
			start = rest[0]
		}
		return name, start, true
	case "branch":
		return plainNewBranch(g.args)
	case "worktree":
		if len(g.args) == 0 || g.args[0] != "add" {
			return "", "", false
		}
		args := g.args[1:]
		if name = branchOption(g.args, "-b", "-B"); name == "" {
			return "", "", false
		}
		rest := branchOperands(args, set("-b", "-B", "--reason"))
		if len(rest) > 1 {
			start = rest[1]
		}
		return name, start, false
	}
	return "", "", false
}

func plainNewBranch(args []string) (name, start string, switched bool) {
	for _, a := range args {
		if strings.HasPrefix(a, "-") && a != "--track" && a != "--no-track" {
			return "", "", false
		}
	}
	rest := branchOperands(args, nil)
	if len(rest) == 0 || len(rest) > 2 {
		return "", "", false
	}
	if len(rest) == 2 {
		start = rest[1]
	}
	return rest[0], start, false
}

func branchOperands(args []string, values map[string]bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return append(out, args[i+1:]...)
		case strings.HasPrefix(a, "-"):
			if values[a] {
				i++
			}
		default:
			out = append(out, a)
		}
	}
	return out
}

func branchOption(args []string, names ...string) string {
	for i, a := range args {
		for _, n := range names {
			if a == n && i+1 < len(args) {
				return args[i+1]
			}
			if strings.HasPrefix(n, "--") && strings.HasPrefix(a, n+"=") {
				return strings.TrimPrefix(a, n+"=")
			}
		}
	}
	return ""
}

// newWorktree is the worktree a `git worktree add` made, or "".
func newWorktree(ctx context.Context, g gitCall) string {
	if g.sub != "worktree" || len(g.args) < 2 || g.args[0] != "add" {
		return ""
	}
	values := set("-b", "-B", "--reason")
	for i := 1; i < len(g.args); i++ {
		switch a := g.args[i]; {
		case a == "--":
			if i+1 < len(g.args) {
				return expandPath(ctx, g.args[i+1], g.dir)
			}
			return ""
		case strings.HasPrefix(a, "-"):
			if values[a] {
				i++
			}
		default:
			return expandPath(ctx, a, g.dir)
		}
	}
	return ""
}

// recordFacts records in the matching plan what the shell call command,
// run in cwd by session, did, by its output texts, and returns lines of
// context for each commit recorded: the plan it went to, what was logged
// for each step its plans.StepTrailer trailers name, and, for a kept
// commit with no such trailer, the steps still unsettled; and for each
// commit it failed to record, a line saying why. A commit no plan
// takes makes a plan for it (plans.Config.RecordCommit), which also logs
// done for the named steps. A commit, branch or pull request recorded
// links the plan to the plans that hard evidence relates it to
// (plans.Config.LinkEvidence). A worktree or branch made in a repository
// inScratchRepo is filed in no plan. Every failure leaves the plan as it
// was.
func recordFacts(ctx context.Context, session, cwd, command string, texts []string, now time.Time) (context []string) {
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		return nil
	}
	output := strings.Join(texts, "\n")
	logged := map[string]bool{}
	printed := map[string]bool{}
	var committedIn []string
	commitCalls := map[string]int{}
	for _, g := range gitCalls(ctx, command, cwd, 0) {
		if g.sub == "commit" {
			context = append(context, recordPrintedCommits(ctx, c, session, g, output, printed, logged, now)...)
			if top := toplevel(ctx, g.dir); top != "" {
				if commitCalls[top]++; commitCalls[top] == 1 {
					committedIn = append(committedIn, top)
				}
			}
			continue
		}
		recordBranchFact(ctx, c, session, g, now)
	}
	for _, dir := range committedIn {
		for _, r := range reflogCommits(ctx, c, dir, commitCalls[dir], logged, now) {
			context = append(context, recordCommitFact(ctx, c, session, dir, r, logged, now)...)
		}
	}
	recordPushFacts(ctx, c, session, cwd, command, texts, now)
	return context
}

func locateFactPlan(ctx context.Context, c plans.Config, session, dir string) (plans.Plan, string, bool) {
	top := ""
	if dir != "" {
		top = toplevel(ctx, dir)
	}
	return c.Locate(ctx, session, top)
}

func recordPrintedCommits(ctx context.Context, c plans.Config, session string, g gitCall, output string, printed, logged map[string]bool, now time.Time) (context []string) {
	for _, m := range summaryLine.FindAllStringSubmatch(output, -1) {
		if printed[m[0]] {
			continue
		}
		if _, ok := (gitState{dir: g.dir}).run(ctx, "cat-file", "-e", m[2]+"^{commit}"); !ok {
			continue
		}
		printed[m[0]] = true
		branch := m[1]
		if strings.ContainsAny(branch, " \t") {
			branch = ""
		}
		r := reflogCommit{revision: m[2], branch: branch, subject: m[3]}
		context = append(context, recordCommitFact(ctx, c, session, g.dir, r, logged, now)...)
	}
	return context
}

// recordCommitFact files the commit r in the plan RecordCommit picks,
// unless its repository is scratch, made to try something, which is no
// plan's work, and returns the context recordFacts describes, or, where
// it could not be filed, the line naming it and why.
func recordCommitFact(ctx context.Context, c plans.Config, session, dir string, r reflogCommit, logged map[string]bool, now time.Time) (context []string) {
	if inScratchRepo(ctx, dir) {
		return nil
	}
	who := session
	if strings.ContainsAny(who, " \t\r\n") {
		who = ""
	}
	top := toplevel(ctx, dir)
	e := plans.Event{Branch: r.branch, Commit: r.subject, Summary: r.subject, Worktree: top}
	if identity, err := plans.CommitIdentity(ctx, top, r.revision); err == nil {
		e.Repository, e.Revision = identity.Repository, identity.Revision
		logged[identity.Revision] = true
	}
	// A fixup!, amend! or squash! completes no step of its own, and an
	// amend! carries the trailers of the commit it is folded into.
	fold := plans.RewritesCommit(r.subject)
	var steps, invalid []string
	if !fold {
		steps, invalid = trailerSteps(ctx, top, e.Revision)
	}
	recorded, err := c.RecordCommit(ctx, who, top, e, steps, now)
	if err != nil {
		// The hook never blocks the call, so the agent, which can fix the
		// cause or log the commit itself, hears of it here.
		return []string{fmt.Sprintf("The commit %q was not logged in any plan: %v", r.subject, err)}
	}
	p, part, created := recorded.Plan, recorded.Part, recorded.Created
	c.LinkEvidence(ctx, p.File(), now)
	if created {
		context = append(context, fmt.Sprintf("No plan named this session or worktree, so %s was made for this commit. "+
			"Write its goal and steps with `agent-plan section` and `agent-plan step` as the plan-work skill says, or, if the work belongs to another plan, say so in your report.", p.File()))
	}
	context = append(context, fmt.Sprintf("The commit %q is logged in %s.", r.subject, p.File()))
	for _, s := range recorded.Steps {
		if line := stepLine(p.File(), part, s); line != "" {
			context = append(context, line)
		}
	}
	for _, value := range invalid {
		context = append(context, fmt.Sprintf("The commit's `%s` trailer value %q is not a list of step IDs such as `S2` or `P1.S2`, "+
			"separated by spaces or commas: nothing is logged for it.", plans.StepTrailer, value))
	}
	events, err := p.Events()
	if err != nil {
		return context
	}
	if who != "" && commits(events, who) == 1 {
		context = append(context, commitRules)
	}
	if len(steps) > 0 || len(invalid) > 0 || fold {
		return context
	}
	if ids := plans.Unsettled(events, part); len(ids) > 0 {
		context = append(context, fmt.Sprintf("The hook found no `%[1]s` trailer closing the commit's message. Unsettled in %[2]s: %[3]s. "+
			"If the commit completes one of them, amend it to close with a `%[1]s: ID` trailer naming the step, which logs its `done`; "+
			"a step no commit completes takes one `agent-plan log --kind done` call.", plans.StepTrailer, p.File(), strings.Join(ids, ", ")))
	}
	return context
}

// trailerSteps is the step IDs the plans.StepTrailer trailers closing the
// message of the commit revision in top name, and the trailers' values
// that are no list of step IDs. A commit git cannot read, one with no
// revision included, names none.
func trailerSteps(ctx context.Context, top, revision string) (steps, invalid []string) {
	out, ok := (gitState{dir: top}).run(ctx, "show", "-s", "--format=%(trailers:key="+plans.StepTrailer+",valueonly,unfold)", revision)
	if !ok {
		return nil, nil
	}
	for value := range strings.SplitSeq(out, "\n") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		ids, ok := plans.TrailerSteps(value)
		if !ok {
			invalid = append(invalid, value)
			continue
		}
		steps = append(steps, ids...)
	}
	return steps, invalid
}

// stepLine tells the agent what the hook did for the step s that a
// commit's trailer names, in the plan in file or its part: "" for a done
// event the log already held.
func stepLine(file, part string, s plans.StepOutcome) string {
	switch s.Result {
	case plans.StepDone:
		return fmt.Sprintf("Logged `done` for step %s of %s, %q, from the commit's `%s` trailer.", s.ID, file, s.Title, plans.StepTrailer)
	case plans.StepVerified, plans.StepAbandoned, plans.StepCarried:
		return fmt.Sprintf("The commit's `%s` trailer names step %s of %s, %q, which is %s: nothing is logged for it.",
			plans.StepTrailer, s.ID, file, s.Title, s.Result)
	case plans.StepOfPart:
		return fmt.Sprintf("The commit's `%s` trailer names %s in the worktree of part %s of %s: nothing is logged for it. "+
			"Amend the trailer to name %s.%s if the commit completes that step.", plans.StepTrailer, s.ID, part, file, part, s.ID)
	case plans.StepUnknown:
		of := file
		if part != "" {
			of = "part " + part + " of " + file
		}
		return fmt.Sprintf("The commit's `%s` trailer names %s, which is no step of %s: nothing is logged for it. "+
			"Amend the trailer to name the step the commit completes.", plans.StepTrailer, s.ID, of)
	}
	return ""
}

func recordBranchFact(ctx context.Context, c plans.Config, session string, g gitCall, now time.Time) {
	name, start, switched := newBranch(g)
	dest := newWorktree(ctx, g)
	if (dest == "" && name == "") || inScratchRepo(ctx, g.dir) {
		return
	}
	checkedOut := name
	made := shownWorktree(ctx, dest)
	if made != "" && (name == "" || strings.ContainsAny(name, "$`")) {
		// The command's words keep a variable such as "$topic"
		// unexpanded, so its branch is the new worktree's HEAD. A name
		// spelled out is kept: the chain may have switched the worktree
		// since.
		if head, _ := (gitState{dir: made}).run(ctx, "branch", "--show-current"); head != "" {
			checkedOut = head
			if name != "" {
				name = head
			}
		}
	}
	// A branch git does not show is checked before any plan is read, so a
	// call that made none costs the hook no scan of the plans.
	value := branchValue(ctx, gitState{dir: g.dir}, name, start, switched)
	if made == "" && value == "" {
		return
	}
	p, part, ok := factPlan(ctx, c, session, g, checkedOut)
	if !ok {
		return
	}
	recordWorktreeFact(p, part, made, now)
	if value == "" {
		return
	}
	if added, _ := p.AddToProperty(part, "BRANCHES", value, now); added {
		c.LinkEvidence(ctx, p.File(), now)
	}
}

// shownWorktree is path with its links resolved where git shows a
// worktree's top there, and "" otherwise: only such a worktree is filed.
func shownWorktree(ctx context.Context, path string) string {
	if path == "" {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || toplevel(ctx, real) != real {
		return ""
	}
	return real
}

// branchValue is the BRANCHES value, start..name, for the branch name a
// call in state's directory made, or "" where it made none git shows:
// name is "", or a switching call left another branch checked out.
func branchValue(ctx context.Context, state gitState, name, start string, switched bool) string {
	if name == "" {
		return ""
	}
	if switched {
		if current, _ := state.run(ctx, "branch", "--show-current"); current != name {
			return ""
		}
		if start == "" {
			start, _ = state.run(ctx, "rev-parse", "--abbrev-ref", "@{-1}")
		}
	} else {
		if _, ok := state.run(ctx, "rev-parse", "--verify", "-q", "refs/heads/"+name); !ok {
			return ""
		}
		if start == "" {
			start, _ = state.run(ctx, "branch", "--show-current")
		}
	}
	if start == "" {
		return name
	}
	return start + ".." + name
}

// factPlan is the plan and part the git call g files what it made in. For
// a git worktree add, whether or not its path resolved, it is the one
// plans.Config.LocateMade gives for branch: the plan Locate finds for the
// session and g's worktree, except that a plan found through g's worktree
// takes it only where that plan names branch already or is the session's
// one plan in progress, and otherwise it goes nowhere. For a branch made
// by any other call it is the plan of the session or of g's worktree.
func factPlan(ctx context.Context, c plans.Config, session string, g gitCall, branch string) (plans.Plan, string, bool) {
	if g.sub != "worktree" {
		return locateFactPlan(ctx, c, session, g.dir)
	}
	return c.LocateMade(ctx, session, toplevel(ctx, g.dir), branch)
}

// recordWorktreeFact files the worktree a `git worktree add` made at path,
// its top with links resolved, "" for none, in part of p.
func recordWorktreeFact(p plans.Plan, part, path string, now time.Time) {
	if path == "" {
		return
	}
	p.AddToProperty(part, "WORKTREES", path, now)
}

func recordPushFacts(ctx context.Context, c plans.Config, session, cwd, command string, texts []string, now time.Time) {
	who := pushers(ctx, command, 0)
	// agent-pr push and open log their pushes, and open its pull request,
	// themselves, in either harness.
	delete(who, "agent-pr push")
	delete(who, "agent-pr open")
	if len(who) == 0 {
		return
	}
	p, part, ok := locateFactPlan(ctx, c, session, cwd)
	if !ok {
		return
	}
	if branches := pushedTo(texts); len(branches) > 0 && len(who) > 0 {
		p.Record(part, plans.Event{Kind: "pushed", Summary: "pushed " + strings.Join(branches, " ")}, now)
	}
}

// reflogWindow is how recent a commit in HEAD's reflog must be for a
// commit call to have made it: longer than any one shell call runs.
const reflogWindow = 10 * time.Minute

type reflogCommit struct{ revision, branch, subject string }

// reflogCommits are the commits the calls commit calls in dir made that git
// did not print a summary line for, as with -q or output sent elsewhere,
// oldest first. Each commit call makes at most one commit, so they are
// among the top calls entries of HEAD's reflog: those git commit wrote in
// the last reflogWindow, skipping those this call recorded (logged), down
// to the first any plan has already recorded, by its object ID.
func reflogCommits(ctx context.Context, c plans.Config, dir string, calls int, logged map[string]bool, now time.Time) []reflogCommit {
	state := gitState{dir: dir}
	text, ok := state.run(ctx, "log", "-g", "-n", fmt.Sprint(calls), "--format=%H%x1f%ct%x1f%gs%x1f%s", "HEAD")
	if !ok {
		return nil
	}
	branch, _ := state.run(ctx, "branch", "--show-current")
	var out []reflogCommit
	for _, line := range strings.Split(text, "\n") {
		f := strings.SplitN(line, "\x1f", 4)
		if len(f) != 4 || !strings.HasPrefix(f[2], "commit") {
			break
		}
		at, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || now.Sub(time.Unix(at, 0)) > reflogWindow {
			break
		}
		if logged[f[0]] {
			continue
		}
		if known, err := c.Commits(plans.CommitOptions{Revision: f[0]}); err != nil || len(known) > 0 {
			break
		}
		out = append(out, reflogCommit{revision: f[0], branch: branch, subject: f[3]})
	}
	slices.Reverse(out)
	return out
}

// commitRules hands over the commit rules, which AGENTS.md keeps in the
// signing-pass skill, on a session's first commit.
const commitRules = "This is the session's first commit. Load the `signing-pass` skill, if it is not loaded: " +
	"its commit rules apply to this commit and every later one, so amend this one, unsigned, if it breaks one."

// commits is how many commits events, a plan's log, record for session.
func commits(events []plans.Event, session string) int {
	n := 0
	for _, e := range events {
		if e.Kind == "committed" && e.Session == session {
			n++
		}
	}
	return n
}

// shellQuote is s as one shell word.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// responseTexts are the strings of a tool's output: Claude Code's
// {"stdout": ...}, or every string of any other JSON.
func responseTexts(response json.RawMessage) []string {
	var value any
	if json.Unmarshal(response, &value) != nil {
		return nil
	}
	var texts []string
	var collect func(any)
	collect = func(v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
		case map[string]any:
			if s, ok := v["stdout"].(string); ok {
				texts = append(texts, s)
				return
			}
			for _, x := range v {
				collect(x)
			}
		case []any:
			for _, x := range v {
				collect(x)
			}
		}
	}
	collect(value)
	return texts
}

// jsonObjects are the JSON objects that start anywhere in texts, in order.
func jsonObjects(texts []string) []map[string]any {
	var out []map[string]any
	for _, text := range texts {
		for i := strings.Index(text, "{"); i >= 0; {
			var result map[string]any
			if json.NewDecoder(strings.NewReader(text[i:])).Decode(&result) == nil {
				out = append(out, result)
			}
			next := strings.Index(text[i+1:], "{")
			if next < 0 {
				break
			}
			i += 1 + next
		}
	}
	return out
}
