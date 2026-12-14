package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// TestSandboxDenied covers git commands in Claude Code's shell that rewrite
// the working tree: one whose change from HEAD touches a path Claude
// Code's sandbox denies writing is refused, naming the path and handing the
// operator the command; one touching none, one whose target git cannot
// resolve, and any in Codex, which has no such sandbox, pass.
func TestSandboxDenied(t *testing.T) {
	t.Parallel()
	ctx, h := fakeHome(t)
	r := newRepo(t, filepath.Join(h, "work", "repo"), "main")
	top := r.add(filepath.Join(h, "work", "task"), "task").top
	const skill = ".claude/skills/e2e-case/SKILL.md"
	// The scripted diff is answered only when the guard limits it to the
	// paths the sandbox denies, written out here; a diff of every path
	// would also name what the sandbox lets git write.
	diff := func(stdout string, code int, revs ...string) gittest.Reply {
		args := append([]string{"diff", "--name-only", "-z"}, revs...)
		args = append(args, "--", ":(top).claude/settings.json", ":(top).claude/settings.local.json",
			":(top).claude/skills", ":(top).claude/hooks", ":(top).claude/.cc-writes")
		reply := gittest.Reply{Args: args, Stdout: stdout, Code: code}
		if code != 0 {
			reply.Stderr = "fatal: bad revision '" + revs[len(revs)-1] + "'\n"
		}
		return reply
	}
	ctx = withRepos(t, ctx, []*repo{r},
		diff(skill+"\x00", 0, "HEAD", "main"),
		diff(skill+"\x00", 0, "HEAD...main"),
		diff(skill+"\x00", 0, "HEAD", "@{upstream}"),
		diff("", 0, "HEAD", "clean"),
		diff("", 128, "HEAD", "nosuch"),
		gittest.Reply{Args: []string{"rev-parse", "--verify", "-q", "clean^{commit}"}, Stdout: commitID + "\n"},
		gittest.Reply{Args: []string{"rev-parse", "--verify", "-q", "main^{commit}"}, Stdout: commitID + "\n"},
	)
	for _, c := range []struct {
		name, command string
		codex, deny   bool
	}{
		{"rebase onto a change to a denied path", "git rebase main", false, true},
		{"rebase with options onto a change to a denied path", "git -c commit.gpgsign=false rebase --autosquash main", false, true},
		{"reset --hard to a change to a denied path", "git reset --hard main", false, true},
		{"switch to a change to a denied path", "git switch main", false, true},
		{"merge of a change to a denied path", "git merge main", false, true},
		{"pull of a change to a denied path", "git pull", false, true},
		{"rebase onto a change to no denied path", "git rebase clean", false, false},
		{"checkout of a change to no denied path", "git checkout clean", false, false},
		{"rebase onto a target git cannot resolve", "git rebase nosuch", false, false},
		{"reset --hard to a target git cannot resolve", "git reset --hard nosuch", false, false},
		{"status", "git status", false, false},
		{"rebase continued", "git rebase --continue", false, false},
		{"rebase onto a change to a denied path in Codex", "git rebase main", true, false},
	} {
		t.Run(caseName(c.deny, c.name), func(t *testing.T) {
			t.Parallel()
			event := map[string]any{"session_id": "s", "tool_name": "Bash", "cwd": top,
				"tool_input": map[string]string{"command": c.command}}
			if c.codex {
				event["turn_id"] = "t"
			}
			data, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), &out, io.Discard)
			var decision struct {
				HookSpecificOutput struct{ PermissionDecision, PermissionDecisionReason string }
			}
			json.Unmarshal(out.Bytes(), &decision)
			reason := decision.HookSpecificOutput.PermissionDecisionReason
			if denied := decision.HookSpecificOutput.PermissionDecision == "deny"; denied != c.deny {
				t.Fatalf("%s: deny=%v, reason %q", c.command, denied, reason)
			}
			if !c.deny {
				return
			}
			operator := "`! git -C " + top + " " + strings.TrimPrefix(c.command, "git ") + "`"
			for _, want := range []string{skill, operator} {
				if !strings.Contains(reason, want) {
					t.Errorf("%s: reason %q does not say %q", c.command, reason, want)
				}
			}
		})
	}
}
