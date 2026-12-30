package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/taskworktree"
)

// post is `agent-ops guard --post`, after a shell call: the PostToolUse of
// Claude Code or Codex. It records the call's facts in the plan of its
// session or worktree (recordFacts), and after a push to GitHub adds one
// line of context naming the `agent-pr wait ci` to start, read from the
// command's JSON output. After a command that opens or edits a pull
// request, on a session's first commit, and after a command that logs a
// hand-back or mints a sign-pass ID, as its output shows, it adds the line
// that hands over the skill whose rules apply. After a Claude Code call
// that runs git it adds the line worktreeRefusal gives, which is all it
// adds after a call that failed, Claude Code's PostToolUseFailure.
// Otherwise it prints nothing.
func post(ctx context.Context, stdin io.Reader, stdout io.Writer) int {
	var in struct {
		Event        string          `json:"hook_event_name"`
		ToolInput    json.RawMessage `json:"tool_input"`
		ToolResponse json.RawMessage `json:"tool_response"`
		Error        string          `json:"error"`
		Cwd          string          `json:"cwd"`
		SessionID    string          `json:"session_id"`
		// Only Codex sends a turn's ID.
		TurnID string `json:"turn_id"`
	}
	if json.NewDecoder(stdin).Decode(&in) != nil {
		return 0
	}
	var args struct {
		Command string `json:"command"`
	}
	json.Unmarshal(in.ToolInput, &args)
	if args.Command == "" {
		return 0
	}
	if in.Cwd == "" {
		in.Cwd = env.From(ctx).Dir()
	}
	failed := in.Event == "PostToolUseFailure"
	texts := responseTexts(in.ToolResponse)
	if failed {
		texts = []string{in.Error}
	}
	var refusal []string
	if in.TurnID == "" && runsGit(ctx, args.Command, 0) {
		if hint := worktreeRefusal(strings.Join(texts, "\n"), in.Cwd); hint != "" {
			refusal = []string{hint}
		}
	}
	if failed {
		return addContext(stdout, in.Event, refusal)
	}
	lines := append(refusal, recordFacts(ctx, in.SessionID, in.Cwd, args.Command, texts, time.Now())...)
	if targets := pushedTo(texts); len(targets) > 0 && pushes(ctx, args.Command, 0) {
		lines = append(lines, fmt.Sprintf("You just pushed to GitHub. Start `agent-pr wait ci %s` in the background now, "+
			"and act on its result as the signing-pass skill's \"After a push\" says.", strings.Join(targets, " ")))
	}
	if writesPullRequest(ctx, args.Command, 0) {
		lines = append(lines, pullRequestRules)
	}
	switch ran := handsBack(ctx, args.Command, 0); {
	case ran["log"] && loggedHandBack(texts):
		lines = append(lines, fullRetroRules)
	case ran["sign-id"] && mintedSignID(texts):
		lines = append(lines, retroRules)
	}
	return addContext(stdout, "PostToolUse", lines)
}

// addContext prints the hook output that adds lines to the session's
// context after event, or nothing when there are none, and returns the
// hook's exit status.
func addContext(stdout io.Writer, event string, lines []string) int {
	if len(lines) > 0 {
		json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": event, "additionalContext": strings.Join(lines, "\n")}})
	}
	return 0
}

// sandboxRefusals are the errors a write Claude Code's sandbox refuses ends
// in: macOS's, then Linux's.
var sandboxRefusals = []string{": Operation not permitted", ": Read-only file system"}

// worktreeRefusal reads a call's error text or output for git refused a
// write under a linked worktree's git directory, MAIN/.git/worktrees/NAME,
// with one of sandboxRefusals after the path on the same line, as git's
// lock and state-directory errors print it. Claude Code's sandbox lets a
// session write there only for a worktree it entered with EnterWorktree.
// From the launch directory EnterWorktree takes any registered worktree but
// refuses one a Bash cd made the current directory, hence the cd to MAIN
// first. From inside another linked worktree, cwd's, it switches without an
// approval prompt only to a worktree directly under the repository's own
// taskworktree.Dir, so the task of any other goes to a fresh session that
// agent-spawn starts in the worktree. It returns the line naming the fix,
// or "" when no line holds such a refusal or there is no worktree to enter:
// NAME is none git knows, as when `git worktree add` was refused, or its
// .git file is gone, as when `git worktree remove` was refused after
// deleting it.
func worktreeRefusal(text, cwd string) string {
	for _, line := range strings.Split(text, "\n") {
		main, name := refusedWorktree(line)
		if name == "" {
			continue
		}
		gitDir := filepath.Join(main, ".git", "worktrees", name)
		worktree := existingWorktree(gitDir)
		if worktree == "" {
			continue
		}
		if own := linkedWorktreeAdmin(cwd); own != "" && own != gitDir {
			sameRepository := filepath.Dir(own) == filepath.Dir(gitDir)
			if sameRepository && filepath.Dir(worktree) == filepath.Join(main, filepath.FromSlash(taskworktree.Dir)) {
				return fmt.Sprintf("Claude Code's sandbox refused git a write under %s: a session writes a task "+
					"worktree's git directory only once it has entered that worktree. Call EnterWorktree with path "+
					"%s, then run the git command again; do not hand the commit to the operator.", gitDir, worktree)
			}
			return fmt.Sprintf("Claude Code's sandbox refused git a write under %s: a session writes a task worktree's "+
				"git directory only once it has entered that worktree, and a session working in another worktree "+
				"cannot enter it without an approval prompt. Leave that task to a fresh session: call the `agent_ops` server's "+
				"`agent_spawn` tool with `harness` claude, `dir` %s and the task as `prompt`, as the "+
				"agent-spawn skill says; do not hand the commit to the operator.", gitDir, worktree)
		}
		return fmt.Sprintf("Claude Code's sandbox refused git a write under %s: a session writes a task worktree's "+
			"git directory only once it has entered that worktree. Run `cd %s` as a command of its own, then "+
			"EnterWorktree with path %s, then run the git command again; do not hand the commit to the operator.",
			gitDir, shellQuote(main), worktree)
	}
	return ""
}

// refusedWorktree is the MAIN, an absolute path, and the NAME of the
// MAIN/.git/worktrees/NAME that line says the sandbox refused a write
// under, or both "" when it says no such thing.
func refusedWorktree(line string) (main, name string) {
	const marker = "/.git/worktrees/"
	at := strings.Index(line, marker)
	if at < 0 || !slices.ContainsFunc(sandboxRefusals, func(refusal string) bool {
		return strings.Contains(line[at:], refusal)
	}) {
		return "", ""
	}
	// git quotes a lock's path, which may hold spaces; an unquoted path
	// ends at a space.
	main = line[strings.LastIndexAny(line[:at], " '\"")+1 : at]
	if q := strings.LastIndexAny(line[:at], "'\""); q >= 0 && filepath.IsAbs(line[q+1:at]) &&
		strings.IndexByte(line[at:], line[q]) >= 0 {
		main = line[q+1 : at]
	}
	name = line[at+len(marker):]
	if end := strings.IndexAny(name, "/'\": "); end >= 0 {
		name = name[:end]
	}
	if !filepath.IsAbs(main) || name == "" {
		return "", ""
	}
	return main, name
}

// existingWorktree is the path of the worktree whose git directory is
// gitDir, or "" when git keeps none there or its .git file is gone. The path
// comes from the gitdir file git keeps, since gitDir's name need not be the
// worktree's directory's name.
func existingWorktree(gitDir string) string {
	dotGit, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return ""
	}
	// git writes the path relative to gitDir under worktree.useRelativePaths.
	worktree := filepath.Dir(strings.TrimSpace(string(dotGit)))
	if !filepath.IsAbs(worktree) {
		worktree = filepath.Join(gitDir, worktree)
	}
	//nolint:gosec // the path git's own gitdir file names, only checked to exist.
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err != nil {
		return ""
	}
	return worktree
}

// linkedWorktreeAdmin is the git directory of the linked worktree holding
// dir, MAIN/.git/worktrees/NAME as its .git file names it, or "" when dir
// is in a main checkout, a submodule or no repository.
func linkedWorktreeAdmin(dir string) string {
	for d := filepath.Clean(dir); filepath.IsAbs(d); d = filepath.Dir(d) {
		info, err := os.Lstat(filepath.Join(d, ".git"))
		switch {
		case err == nil && info.IsDir():
			return ""
		case err == nil && info.Mode().IsRegular():
			body, err := os.ReadFile(filepath.Join(d, ".git"))
			admin, ok := strings.CutPrefix(strings.TrimSpace(string(body)), "gitdir: ")
			if err != nil || !ok {
				return ""
			}
			if !filepath.IsAbs(admin) {
				admin = filepath.Join(d, admin)
			}
			if filepath.Base(filepath.Dir(admin)) != "worktrees" {
				return ""
			}
			return filepath.Clean(admin)
		}
		if d == filepath.Dir(d) {
			return ""
		}
	}
	return ""
}

// pullRequestRules hands over the pull request rules, which AGENTS.md keeps
// in a skill, at the moment they apply.
const pullRequestRules = "You just opened or edited a pull request. Load the `pull-requests` skill, if it is not loaded, " +
	"and bring the pull request's title and description in line with it."

// writesPullRequest reports whether a command line runs `gh pr create`,
// `gh pr edit` or `agent-pr open`.
func writesPullRequest(ctx context.Context, text string, depth int) bool {
	if depth > maxDepth {
		return false
	}
	found := false
	v := visitor{
		script: func(text string) string {
			found = found || writesPullRequest(ctx, text, depth+1)
			return ""
		},
		call: func(c call) string {
			c = c.named()
			w := c.words
			if len(w) < 2 || c.expands[0] {
				return ""
			}
			switch base(w[0]) {
			case "gh":
				found = found || len(w) > 2 && w[1] == "pr" && (w[2] == "create" || w[2] == "edit")
			case "agent-pr":
				found = found || w[1] == "open"
			}
			return ""
		},
	}
	for _, segment := range segments(text) {
		if words, expands := split(segment); len(words) > 0 {
			unwrap(ctx, call{words: words, expands: expands}, v)
		}
	}
	return found
}

// fullRetroRules asks for the retro skill's full retro when a session logs
// its hand-back. It starts a sub-agent, so only handed-back, logged once per
// hand-back, asks for it: a sign-pass ID comes before the same hand-back.
const fullRetroRules = "You just logged a hand-back. Load the `retro` skill, if it is not loaded, " +
	"and run its full retro: a read-only sub-agent studies this session's transcript and plan log. " +
	"Record each new papercut with `agent-plan ask PLAN --kind retro`, and list their IDs in the hand-back."

// runsGit is whether a command line runs git, without which a refusal it
// prints, such as that of a touch under a worktree's git directory, gets no
// hint. It does not tell git's own refusal from one quoted by a line that
// runs git, as `git status; cat out.log` may, which gets the hint.
func runsGit(ctx context.Context, text string, depth int) bool {
	if depth > maxDepth {
		return false
	}
	found := false
	var v visitor
	v = visitor{
		script: func(text string) string {
			found = found || runsGit(ctx, text, depth+1)
			return ""
		},
		call: func(c call) string {
			// A redirection before the program, as `< /dev/null env git`.
			if n := c.named(); len(n.words) < len(c.words) {
				return unwrap(ctx, n, v)
			}
			found = found || len(c.words) > 0 && !c.expands[0] && base(c.words[0]) == "git"
			return ""
		},
	}
	for _, segment := range segments(text) {
		if words, expands := split(segment); len(words) > 0 {
			unwrap(ctx, call{words: words, expands: expands}, v)
		}
	}
	return found
}

// retroRules hands over the retro skill when a session mints a sign-pass ID,
// the moment its papercuts go into the plan and the hand-back.
const retroRules = "You just minted a sign-pass ID. Load the `retro` skill, if it is not loaded, " +
	"record each papercut of this session with `agent-plan ask PLAN --kind retro`, and list their IDs in the hand-back."

// handsBack is what a command line runs that hands work back, each once:
// "log" for `agent-plan log` with --kind handed-back, and "sign-id" for
// `agent-plan sign-id`.
func handsBack(ctx context.Context, text string, depth int) map[string]bool {
	found := map[string]bool{}
	if depth > maxDepth {
		return found
	}
	v := visitor{
		script: func(text string) string {
			for name := range handsBack(ctx, text, depth+1) {
				found[name] = true
			}
			return ""
		},
		call: func(c call) string {
			c = c.named()
			w := c.words
			if len(w) < 2 || c.expands[0] || base(w[0]) != "agent-plan" {
				return ""
			}
			switch {
			case w[1] == "log" && contains(optionValues(w[2:], "-kind", "--kind"), "handed-back"):
				found["log"] = true
			case w[1] == "sign-id":
				found["sign-id"] = true
			}
			return ""
		},
	}
	for _, segment := range segments(text) {
		if words, expands := split(segment); len(words) > 0 {
			unwrap(ctx, call{words: words, expands: expands}, v)
		}
	}
	return found
}

// loggedHandBack reports whether a tool's output texts hold the event
// `agent-plan log` prints once it has logged a hand-back; a refused log
// prints none.
func loggedHandBack(texts []string) bool {
	for _, event := range jsonObjects(texts) {
		if event["kind"] == "handed-back" {
			return true
		}
	}
	return false
}

// mintedSignID reports whether a line of a tool's output texts is the ID
// `agent-plan sign-id` prints once it has minted one; a refused call
// prints none.
func mintedSignID(texts []string) bool {
	for _, text := range texts {
		for _, line := range strings.Split(text, "\n") {
			if plans.CheckSignID(strings.TrimSpace(line)) == nil {
				return true
			}
		}
	}
	return false
}

// pushes reports whether a command line runs a command that pushes to
// GitHub (pushers).
func pushes(ctx context.Context, text string, depth int) bool {
	return len(pushers(ctx, text, depth)) > 0
}

// pushers are the commands a command line runs that push to GitHub, each
// once: `agent-pr open` or `agent-pr push` without --dry-run, or
// `git sign-pass` with --push or --set-upstream.
func pushers(ctx context.Context, text string, depth int) map[string]bool {
	found := map[string]bool{}
	if depth > maxDepth {
		return found
	}
	v := visitor{
		script: func(text string) string {
			for name := range pushers(ctx, text, depth+1) {
				found[name] = true
			}
			return ""
		},
		call: func(c call) string {
			if name := pushingCommand(c); name != "" {
				found[name] = true
			}
			return ""
		},
	}
	for _, segment := range segments(text) {
		if words, expands := split(segment); len(words) > 0 {
			unwrap(ctx, call{words: words, expands: expands}, v)
		}
	}
	return found
}

func pushingCommand(c call) string {
	c = c.named()
	w := c.words
	if len(w) == 0 || c.expands[0] {
		return ""
	}
	switch name := base(w[0]); {
	case name == "agent-pr" && len(w) > 1 && (w[1] == "open" || w[1] == "push"):
		if !hasFlag(w[1:], "--dry-run", "-dry-run") {
			return "agent-pr " + w[1]
		}
	case name == "git-sign-pass", name == "git" && contains(w[1:], "sign-pass"):
		if hasFlag(w[1:], "--push", "--set-upstream") {
			return "git sign-pass"
		}
	}
	return ""
}

// pushedTo reads a tool's output texts (responseTexts) for what agent-pr or
// git sign-pass reports it pushed: the PR `open` opened, or the branches
// under "pushed".
func pushedTo(texts []string) []string {
	for _, result := range jsonObjects(texts) {
		if n, ok := result["pr"].(float64); ok && result["url"] != nil {
			return []string{strconv.Itoa(int(n))}
		}
		if pushed, ok := result["pushed"].(map[string]any); ok {
			var branches []string
			for b := range pushed {
				branches = append(branches, b)
			}
			sort.Strings(branches)
			return branches
		}
	}
	return nil
}
