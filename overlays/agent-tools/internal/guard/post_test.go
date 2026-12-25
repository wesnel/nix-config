package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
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
	t.Run("reports a commit it could not log", testPostReportsUnloggedCommit)
	t.Run("links plans on the facts it records", testPostLinksPlans)
	t.Run("names steps with no started event", testPostNamesUnstartedSteps)
	t.Run("skips worktrees and branches of scratch repositories", testPostSkipsScratchRepos)
	t.Run("files a worktree at a scratch path", testPostFilesWorktreeInScratch)
	t.Run("files a new worktree in its plan", testPostFilesNewWorktreeInItsPlan)
	t.Run("hands over the pull-requests skill", testPostPullRequests)
	t.Run("hands over the retro skill", testPostRetro)
	t.Run("names the fix for a refused worktree write", testPostWorktreeRefusal)
}

// A Bash call that fails because the sandbox refused git a write under the
// repository's .git/worktrees/NAME, Claude Code's PostToolUseFailure, is
// followed by the line that names the fix, with the main checkout and the
// worktree's path, which the worktree's name alone does not give; any other
// failure prints nothing.
func testPostWorktreeRefusal(t *testing.T) {
	t.Parallel()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	main, linked := filepath.Join(root, "main"), filepath.Join(root, "elsewhere", "task")
	repo := newRepo(t, main, "main")
	repo.add(linked, "task")
	gitDir := main + "/.git/worktrees/task"
	// git quotes a lock's path, so a space in the main checkout's path is
	// part of it.
	spaced, spacedLinked := filepath.Join(root, "My Repo"), filepath.Join(root, "elsewhere", "spaced")
	newRepo(t, spaced, "main").add(spacedLinked, "task")
	// Its gitdir file holds a path relative to its git directory, as `git
	// worktree add --relative-paths` writes it.
	relative := filepath.Join(root, "elsewhere", "relative")
	relativeAdmin := repo.add(relative, "relative").gitDir
	toDotGit, err := filepath.Rel(relativeAdmin, filepath.Join(relative, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(relativeAdmin, "gitdir"), toDotGit+"\n")
	// The session's directory is neither the main checkout nor the worktree,
	// so the hint's paths come from the error and the gitdir file alone.
	failedIn := func(cwd, command, errText string) string {
		event, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": cwd, "hook_event_name": "PostToolUseFailure",
			"tool_name": "Bash", "tool_input": map[string]string{"command": command}, "tool_use_id": "toolu_1",
			"error": errText, "is_interrupt": false, "duration_ms": 12})
		return string(event)
	}
	failed := func(command, errText string) string { return failedIn(root, command, errText) }
	// A session already working in another linked worktree cannot enter a
	// second one (Claude Code allows that switch only into the repository's
	// own .claude/worktrees), so the hint sends the task to a fresh session.
	own := filepath.Join(root, "elsewhere", "own")
	repo.add(own, "own")
	// git names a worktree's git directory after its own directory, so the
	// space is in a parent's name.
	spacedTask := filepath.Join(root, "my work", "mytask")
	repo.add(spacedTask, "mytask")
	spawnFor := func(linked string) string {
		// Quoted, so a worktree with a space in its path pastes as one word.
		return "agent-spawn --harness claude --dir '" + linked + "' --prompt-file"
	}
	hintFor := func(main, linked string) string {
		// Quoted, so a main checkout with a space in its path pastes as one word.
		return "Run `cd '" + main + "'` as a command of its own, then EnterWorktree with path " + linked +
			", then run the git command again"
	}
	hint := hintFor(main, linked)
	for _, c := range []struct {
		name, event, want string
	}{
		{"index lock", failed("git -C "+linked+" add file",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': Operation not permitted"), hint},
		{"index lock under a main checkout with a space", failed("git add file",
			"Exit code 128\nfatal: Unable to create '"+spaced+"/.git/worktrees/spaced/index.lock': Operation not permitted"),
			hintFor(spaced, spacedLinked)},
		{"index lock of a worktree with a relative gitdir", failed("git add file",
			"Exit code 128\nfatal: Unable to create '"+main+"/.git/worktrees/relative/index.lock': Operation not permitted"),
			hintFor(main, relative)},
		{"rebase state after other output", failed("git -c commit.gpgsign=false rebase --autosquash main",
			"Exit code 1\nwarning: something first\nerror: could not create temporary "+gitDir+"/rebase-merge: Operation not permitted"), hint},
		{"git behind a redirection and env", failed("< /dev/null env git add file",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': Operation not permitted"), hint},
		{"git in an inline shell", failed("bash -c 'git add file'",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': Operation not permitted"), hint},
		{"ref lock", failed("git commit -m x",
			"Exit code 128\nfatal: cannot lock ref 'HEAD': Unable to create '"+gitDir+"/HEAD.lock': Operation not permitted"), hint},
		{"index lock from a session in another worktree", failedIn(own, "git -C "+linked+" add file",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': Operation not permitted"), spawnFor(linked)},
		{"index lock from a subdirectory of another worktree", failedIn(filepath.Join(own, "sub"), "git -C "+linked+" add file",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': Operation not permitted"), spawnFor(linked)},
		{"index lock of a worktree with a space, from another worktree", failedIn(own, "git -C '"+spacedTask+"' add file",
			"Exit code 128\nfatal: Unable to create '"+main+"/.git/worktrees/mytask/index.lock': Operation not permitted"),
			spawnFor(spacedTask)},
		{"index lock from the main checkout", failedIn(main, "git -C "+linked+" add file",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': Operation not permitted"), hint},
		{"unrelated failure", failed("go test ./...", "Exit code 1\n--- FAIL: TestX\nFAIL"), ""},
		{"refusal in the main checkout's git dir", failed("git add file",
			"Exit code 128\nfatal: Unable to create '"+main+"/.git/index.lock': Operation not permitted"), ""},
		{"refusal outside any git dir", failed("touch /etc/x", "Exit code 1\ntouch: /etc/x: Operation not permitted"), ""},
		{"a command that runs no git", failed("touch "+gitDir+"/x",
			"Exit code 1\ntouch: "+gitDir+"/x: Operation not permitted"), ""},
		{"another error under the worktree's git dir", failed("git add file",
			"Exit code 128\nfatal: Unable to create '"+gitDir+"/index.lock': File exists."), ""},
		{"a worktree git does not know", failed("git worktree add ../x",
			"Exit code 128\nfatal: could not create directory of '"+main+"/.git/worktrees/x': Operation not permitted"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if code := mainIn(guardCtx(t), []string{"--post"}, strings.NewReader(c.event), &out, io.Discard); code != 0 {
				t.Errorf("exit %d", code)
			}
			if c.want == "" {
				if out.Len() != 0 {
					t.Errorf("printed %s", out.String())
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
				t.Fatalf("%v: %q", err, out.String())
			}
			if got.Specific.Event != "PostToolUseFailure" || strings.Contains(got.Specific.Context, "\n") ||
				!strings.Contains(got.Specific.Context, c.want) ||
				!strings.Contains(got.Specific.Context, "do not hand the commit to the operator") {
				t.Errorf("printed %s, want one PostToolUseFailure line holding %q", out.String(), c.want)
			}
		})
	}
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
