package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
)

// post is `agent-ops guard --post`, after a shell call: the PostToolUse of
// Claude Code or Codex. It records the call's facts in the plan of its
// session or worktree (recordFacts), and after a push to GitHub adds one
// line of context naming the `agent-pr wait ci` to start, read from the
// command's JSON output. After a command that opens or edits a pull
// request, on a session's first commit, and after a command that logs a
// hand-back or mints a sign-pass ID, as its output shows, it adds the line
// that hands over the skill whose rules apply. Otherwise it prints nothing.
func post(ctx context.Context, stdin io.Reader, stdout io.Writer) int {
	var in struct {
		ToolInput    json.RawMessage `json:"tool_input"`
		ToolResponse json.RawMessage `json:"tool_response"`
		Cwd          string          `json:"cwd"`
		SessionID    string          `json:"session_id"`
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
	texts := responseTexts(in.ToolResponse)
	lines := recordFacts(ctx, in.SessionID, in.Cwd, args.Command, texts, time.Now())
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
	if len(lines) == 0 {
		return 0
	}
	json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PostToolUse", "additionalContext": strings.Join(lines, "\n")}})
	return 0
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
