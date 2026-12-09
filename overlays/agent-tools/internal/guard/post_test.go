package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// TestPost covers the context added after a tool call that pushed to
// GitHub: Claude Code's and Codex's PostToolUse events.
func TestPost(t *testing.T) {
	t.Parallel()
	claude := func(command, stdout string) string {
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
			"tool_input": map[string]string{"command": command}, "tool_response": map[string]any{"stdout": stdout, "stderr": "", "interrupted": false}})
		return string(event)
	}
	// Codex names shell calls Bash, puts the command in tool_input.command
	// and the output in tool_response as one string.
	codex := func(command, output string) string {
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "turn_id": "t",
			"tool_use_id": "call_1", "permission_mode": "default", "agent_id": "main",
			"tool_input": map[string]string{"command": command}, "tool_response": output})
		return string(event)
	}
	opened := `{"pr": 12, "url": "https://github.com/o/r/pull/12", "draft": true, "branch": "feature", "base": "main"}`
	pushed := `{"pushed": {"b": "2222", "a": "1111"}, "round": 2, "apiCalls": 3}`
	for _, c := range []struct {
		name, event, want string
	}{
		{"Claude Code open", claude("agent-pr open --title T --body-file - feature", opened), "`agent-pr wait ci 12`"},
		{"Claude Code push after cd", claude("cd /r && agent-pr push", pushed), "`agent-pr wait ci a b`"},
		{"Claude Code push and more", claude("agent-pr push && echo done", pushed+"\ndone\n"), "`agent-pr wait ci a b`"},
		{"Claude Code sign-pass --push", claude("git sign-pass --push a", `{"branch": "a", "signed": 1, "pushed": {"a": "3333"}}`), "`agent-pr wait ci a`"},
		{"Codex push", codex("agent-pr push", pushed), "`agent-pr wait ci a b`"},
		{"Codex open after cd", codex("cd /r && agent-pr open --title T feature", "Wall time: 1.2 seconds\nOutput:\n"+opened+"\n"), "`agent-pr wait ci 12`"},
		{"Codex dry run", codex("agent-pr push --dry-run", `{"wouldUpdate": {"a": "1111"}, "objects": {}}`), ""},
		{"Codex push without output", codex("agent-pr push", ""), ""},
		{"Claude Code dry run", claude("agent-pr push --dry-run", `{"wouldUpdate": {"a": "1111"}, "objects": {}}`), ""},
		{"Claude Code push of nothing", claude("agent-pr push", `{"pushed": {}}`), ""},
		{"Claude Code push without output", claude("agent-pr push", ""), ""},
		{"Claude Code status", claude("agent-pr status", pushed), ""},
		{"Claude Code sign-pass", claude("git sign-pass", `{"branch": "a", "signed": 1}`), ""},
		{"Claude Code echo of a push", claude("echo '"+pushed+"'", pushed), ""},
		{"Claude Code Edit", `{"hook_event_name":"PostToolUse","tool_name":"Edit","tool_input":{"file_path":"/x"}}`, ""},
		{"not JSON", `not json`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if code := mainIn(guardCtx(t), []string{"--post"}, strings.NewReader(c.event), &out, io.Discard); code != 0 {
				t.Errorf("%s: exit %d", c.event, code)
			}
			if c.want == "" {
				if out.Len() != 0 {
					t.Errorf("%s: printed %s", c.event, out.String())
				}
				return
			}
			var got struct {
				Specific struct {
					Event   string `json:"hookEventName"`
					Context string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Errorf("%s: %v: %s", c.event, err, out.String())
				return
			}
			context := got.Specific.Context
			if got.Specific.Event != "PostToolUse" {
				t.Errorf("%s: wrong format: %s", c.event, out.String())
			}
			if !strings.Contains(context, c.want) || !strings.Contains(context, "background") {
				t.Errorf("%s: context %q, want %s", c.event, context, c.want)
			}
		})
	}

	t.Run("records facts", testPostRecordsFacts)
	t.Run("records quiet commits in another worktree", testPostRecordsQuietCommits)
	t.Run("links plans on the facts it records", testPostLinksPlans)
	t.Run("skips worktrees and branches of scratch repositories", testPostSkipsScratchRepos)
	t.Run("files a worktree at a scratch path", testPostFilesWorktreeInScratch)
	t.Run("hands over the pull-requests skill", testPostPullRequests)
	t.Run("hands over the retro skill", testPostRetro)
}

// A hand-back logged is followed by the line asking for the retro skill's
// full retro, and a sign-pass ID minted by the line asking to record
// papercuts, so each hand-back asks for one full retro; another log, or a
// call whose output shows it failed, leaves both out.
func testPostRetro(t *testing.T) {
	claude := func(command, stdout string) string {
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
			"tool_input": map[string]string{"command": command}, "tool_response": map[string]any{"stdout": stdout, "stderr": ""}})
		return string(event)
	}
	codex := func(command, output string) string {
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "turn_id": "t",
			"tool_input": map[string]string{"command": command}, "tool_response": output})
		return string(event)
	}
	handBack := "agent-plan log /n/plan.org --item P1 --kind handed-back --command 'git sign-pass' --dir /w"
	handedBack := `{"event": "e1", "time": "[2026-11-16 Mon 11:24]", "kind": "handed-back", "item": "P1"}` + "\n"
	done := `{"event": "e2", "time": "[2026-11-16 Mon 11:24]", "kind": "done", "item": "P1.S1"}` + "\n"
	id := "20261116105936-retro.ngrok.1a2b3c4d\n"
	const full, papercuts = "full", "papercuts"
	for _, c := range []struct {
		name, event string
		want        string
	}{
		{"handed-back logged", claude(handBack, handedBack), full},
		{"handed-back with = after cd", claude("cd /w && agent-plan log /n/plan.org --item P1 --kind=handed-back", handedBack), full},
		{"handed-back in bash -c", claude(`bash -c "`+handBack+`"`, handedBack), full},
		{"handed-back from Codex", codex(handBack, "Exit code: 0\nWall time: 0.1 seconds\nOutput:\n"+handedBack), full},
		{"handed-back after sign-id", claude("agent-plan sign-id --branch b && "+handBack, id+handedBack), full},
		{"sign-id", claude("agent-plan sign-id --branch b", id), papercuts},
		{"sign-id after env and cd", claude("cd /w && env A=1 agent-plan sign-id --plan /n/plan.org --branch b", id), papercuts},
		{"sign-id from Codex", codex("agent-plan sign-id --branch b", "Exit code: 0\nWall time: 0.1 seconds\nOutput:\n"+id), papercuts},
		{"done logged", claude("agent-plan log /n/plan.org --item P1.S1 --kind done", done), ""},
		{"done logged beside a printed hand-back", claude("agent-plan log /n/plan.org --item P1.S1 --kind done && cat /w/event.json", done+handedBack), ""},
		{"handed-back refused", claude(handBack, ""), ""},
		{"handed-back refused in Codex", codex(handBack, "Exit code: 2\nWall time: 0.1 seconds\nOutput:\nagent-plan: refused: no such item\n"), ""},
		{"sign-id refused in Codex", codex("agent-plan sign-id --branch b", "Exit code: 2\nWall time: 0.1 seconds\nOutput:\nagent-plan: refused: no plan of this host names session s\n"), ""},
		{"echo of a hand-back", claude("echo '"+handedBack+"'", handedBack), ""},
		{"echo of a sign-id", claude("echo 20261116105936-retro.ngrok.1a2b3c4d", id), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			mainIn(guardCtx(t), []string{"--post"}, strings.NewReader(c.event), &out, io.Discard)
			printed := out.String()
			got := ""
			switch {
			case strings.Count(printed, "`retro` skill") > 1:
				got = "two reminders"
			case strings.Contains(printed, "run its full retro"):
				got = full
			case strings.Contains(printed, "record each papercut of this session"):
				got = papercuts
			}
			if got != c.want || got != "" && (!strings.Contains(printed, "hookSpecificOutput") ||
				!strings.Contains(printed, "Load the `retro` skill") ||
				!strings.Contains(printed, "agent-plan ask PLAN --kind retro")) {
				t.Errorf("%s: printed %s", c.event, printed)
			}
		})
	}
}

// A command that opens or edits a pull request is followed by the line
// that hands over the pull-requests skill; any other leaves it out.
func testPostPullRequests(t *testing.T) {
	t.Parallel()
	claude := func(command string) string {
		event, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
			"tool_input": map[string]string{"command": command}, "tool_response": map[string]any{"stdout": "", "stderr": ""}})
		return string(event)
	}
	for _, c := range []struct {
		name, event, format string
	}{
		{"gh pr create", claude("gh pr create --draft --title T --body-file b.md"), "hookSpecificOutput"},
		{"gh pr edit after cd", claude("cd /r && gh pr edit 12 --body-file b.md"), "hookSpecificOutput"},
		{"agent-pr open", claude("agent-pr open --title T --body-file b.md feature"), "hookSpecificOutput"},
		{"gh pr view", claude("gh pr view 12"), ""},
		{"agent-pr push", claude("agent-pr push"), ""},
		{"echo of gh pr create", claude("echo gh pr create"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			mainIn(guardCtx(t), []string{"--post"}, strings.NewReader(c.event), &out, io.Discard)
			got := strings.Contains(out.String(), "`pull-requests` skill")
			if got != (c.format != "") || !strings.Contains(out.String(), c.format) {
				t.Errorf("%s: printed %s", c.event, out.String())
			}
		})
	}
}
