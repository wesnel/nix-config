package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExcludedAlone covers the commands Claude Code's sandbox excludes,
// which run outside it only as a command line of their own: anywhere else
// on a line they run sandboxed and fail as if missing, so the guard
// refuses the line and says to run them bare.
func TestExcludedAlone(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, []byte(`{"guard": {"excludedCommands": `+
		`["agent-pr wait *", "agent-plan own *", "agent-plan sign-result *", "codex queue *"]}}`), 0o600)
	ctx := withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config)
	work := t.TempDir()
	// hook runs the baseline hook on a shell call, as Claude Code makes it
	// or, with codex, as Codex does, and returns its decision and reason.
	hook := func(t *testing.T, line string, codex bool) (string, string) {
		t.Helper()
		event := map[string]any{"tool_name": "Bash", "cwd": work, "tool_input": map[string]string{"command": line}}
		if codex {
			event["turn_id"] = "t"
		}
		data, _ := json.Marshal(event)
		var out bytes.Buffer
		mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), &out, io.Discard)
		var decision struct {
			HookSpecificOutput struct{ PermissionDecision, PermissionDecisionReason string }
		}
		json.Unmarshal(out.Bytes(), &decision)
		return decision.HookSpecificOutput.PermissionDecision, decision.HookSpecificOutput.PermissionDecisionReason
	}
	// Each form a line can give a command, the first the command alone.
	// Claude Code runs some of them outside its sandbox all the same (the
	// timeout, nice and nohup wrappers, 2>&1, and && or ; between excluded
	// commands); they are refused by design, since the command alone always
	// runs outside it, and the reason says only that the line may not.
	forms := []func(cmd string) string{
		func(cmd string) string { return cmd },
		func(cmd string) string { return cmd + " | cat" },
		func(cmd string) string { return "true && " + cmd },
		func(cmd string) string { return cmd + "; true" },
		func(cmd string) string { return cmd + " &" },
		func(cmd string) string { return "cd " + work + " && " + cmd },
		func(cmd string) string { return "FOO=1 " + cmd },
		func(cmd string) string { return "env X=1 " + cmd },
		func(cmd string) string { return "timeout 60 " + cmd },
		func(cmd string) string { return "command " + cmd },
		func(cmd string) string { return cmd + " > out.json" },
		func(cmd string) string { return cmd + " 2>&1" },
		func(cmd string) string { return cmd + " $(cat args)" },
		func(cmd string) string { return "bash -c '" + cmd + "'" },
		// Redirections before the program, spaced and attached.
		func(cmd string) string { return "< /dev/null " + cmd },
		func(cmd string) string { return "2>/dev/null " + cmd },
		func(cmd string) string { return "2>&1 " + cmd },
		func(cmd string) string { return "</dev/null timeout 60 " + cmd },
		func(cmd string) string { return "FOO=1 > out.json " + cmd },
		func(cmd string) string { return "true; < /dev/null " + cmd },
		// The program's name quoted, which Claude Code's match of the
		// line's text does not take for it.
		func(cmd string) string {
			program, rest, _ := strings.Cut(cmd, " ")
			return `"` + program + `" ` + rest
		},
	}
	for _, cmd := range []string{
		"agent-pr wait ci 5",
		"agent-plan own /p.org --worktree /w --agent main",
		"agent-plan sign-result 5f3a --wait",
	} {
		for i, form := range forms {
			line, deny := form(cmd), i > 0
			t.Run(caseName(deny, line), func(t *testing.T) {
				t.Parallel()
				decision, reason := hook(t, line, false)
				if (decision == "deny") != deny {
					t.Fatalf("decision %q, reason %q", decision, reason)
				}
				if deny && (!strings.Contains(reason, "may run sandboxed") || !saysInstead(reason)) {
					t.Errorf("reason %q does not hold %q", reason, "may run sandboxed")
				}
			})
		}
		// After cd, the reason names what takes cd's place.
		line := "cd " + work + " && " + cmd
		t.Run("absolute paths after "+caseName(true, line), func(t *testing.T) {
			t.Parallel()
			if decision, reason := hook(t, line, false); decision != "deny" || !strings.Contains(reason, "absolute paths") {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
	}
	// Syntax Claude Code reads as more than one command even inside quotes,
	// each beside a line it was seen running outside the sandbox, so a
	// refusal is the syntax's and not the line's.
	const queue = "codex queue --remote unix:// --thread t --message "
	for _, c := range []struct{ refused, allowed, says string }{
		{queue + "'run `make`'", queue + "'run make'", "a backtick"},
		{queue + "'run $(make)'", queue + "'run $make and ${make}'", "$("},
		{queue + "'diff <(a) b'", queue + "'diff <a> b'", "<("},
		{queue + "'tee >(a) b'", queue + "'tee > a b'", ">("},
		{queue + "'see =code='", queue + "'see key=value'", "a word starting with ="},
		{queue + "'see =code='", queue + "'checks a == b'", "a word starting with ="},
		{queue + "'see =code='", queue + "'see (=code=)'", "a word starting with ="},
		{queue + "'see =code='", queue + "'=word first'", "a word starting with ="},
		{`agent-pr wait ci "$(cat pr)"`, `agent-pr wait ci "$pr"`, "$("},
		{"agent-plan own /p.org --worktree /w --agent 'a `b`'", "agent-plan own /p.org --worktree /w --agent 'a b'", "a backtick"},
	} {
		t.Run(caseName(true, c.refused), func(t *testing.T) {
			t.Parallel()
			decision, reason := hook(t, c.refused, false)
			// No kept exclusion takes its value from a file, so the reason
			// offers rewording alone.
			if decision != "deny" || !strings.Contains(reason, c.says) || strings.Contains(reason, "--text-file") ||
				!strings.Contains(reason, "word the value") || !saysInstead(reason) {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
		t.Run(caseName(false, c.allowed), func(t *testing.T) {
			t.Parallel()
			if decision, reason := hook(t, c.allowed, false); decision == "deny" {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
	}
	// codex queue runs outside the sandbox with only the options the guard
	// lets through, so a word the shell expands into several, which could
	// bring others, is refused, beside the same text quoted.
	for _, c := range []struct{ refused, allowed string }{
		{"codex queue --remote unix:// --thread t --message {hi,--remote,ws://h}",
			"codex queue --remote unix:// --thread t --message '{hi,--remote,ws://h}'"},
		{"codex queue --remote unix:// --thread t${IFS}-c${IFS}x --message m",
			"codex queue --remote unix:// --thread t --message 'costs ${IFS} and $5'"},
		{"codex queue --remote unix:// --thread t --message m*",
			"codex queue --remote unix:// --thread t --message \"done? m*\""},
		{"codex queue --remote unix:// --thread t --message [-]c",
			`codex queue --remote unix:// --thread t --message \[-]c`},
		{`codex queue --remote unix:// --thread t --message "${(@s:,:)${:-hi,-c,x}}"`,
			`codex queue --remote unix:// --thread t --message '"${(@s:,:)${:-hi,-c,x}}"'`},
		{`codex queue --remote unix:// --thread t --message a\ # --message {x,-c,y}`,
			`codex queue --remote unix:// --thread t --message 'a # {x,-c,y}'`},
	} {
		t.Run(caseName(true, c.refused), func(t *testing.T) {
			t.Parallel()
			if decision, reason := hook(t, c.refused, false); decision != "deny" || !strings.Contains(reason, "quote") {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
		t.Run(caseName(false, c.allowed), func(t *testing.T) {
			t.Parallel()
			if decision, reason := hook(t, c.allowed, false); decision == "deny" {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
	}
	// Lines the shell reads otherwise than as the command alone: a
	// redirection after a # that is no comment's, a program named in a
	// quoting form, a command after a comment line, two excluded commands
	// chained, and the command inside a shell's script, however deep.
	for _, line := range []string{
		`agent-pr wait ci $'\' #' > /tmp/zq49`,
		`agent-pr wait ci ${x:- #} > /tmp/zq49`,
		`agent-pr wait ci $"x #" > /tmp/zq49`,
		`agent-pr wait ci a\ # > /tmp/zq49`,
		`$'agent-pr' wait ci 1`,
		`$"agent-pr" wait ci 1`,
		"# c\nagent-pr wait ci 1",
		"agent-pr wait ci 5 && agent-pr wait ci 6",
		"echo x | cat; agent-pr wait ci 5",
		`bash -c 'bash -c "agent-pr wait ci 5" | cat'`,
		`bash -c 'echo x | cat; bash -c "agent-pr wait ci 5"'`,
	} {
		t.Run(caseName(true, line), func(t *testing.T) {
			t.Parallel()
			if decision, reason := hook(t, line, false); decision != "deny" || !strings.Contains(reason, "may run sandboxed") {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
	}
	// A headless reviewer's sandbox excludes nothing, so its hook leaves
	// this line to whatever else it checks.
	data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": work,
		"tool_input": map[string]string{"command": "true && agent-pr wait ci 5"}})
	var out bytes.Buffer
	mainIn(ctx, []string{"--reviewer"}, bytes.NewReader(data), &out, io.Discard)
	if strings.Contains(out.String(), "may run sandboxed") {
		t.Errorf("a reviewer's chained wait: %s", out.String())
	}
	decision, reason := hook(t, "git -C "+work+" delegate --plan /p/2026-10-14-x.box.org main..topic", false)
	if decision != "deny" || !strings.Contains(reason, "obsolete") {
		t.Errorf("git -C DIR delegate: %q, %q", decision, reason)
	}
	// A command left in the sandbox runs there in any line, to fail, or
	// not, as it would; and Codex, whose sandbox excludes nothing, runs any
	// line as it is.
	for _, c := range []struct {
		line  string
		codex bool
	}{
		{"agent-plan status /p.org | head", false},
		{"agent-plan log /p.org --item S1 --kind started --summary 'run `make`' | cat", false},
		// A comment's > is no redirection.
		{"agent-pr wait ci 5 # comment > x", false},
		{"gh --version", false},
		{"gh api repos/o/r", false},
		{"gh pr view 5 -R o/r", false},
		{"gh run watch 5 -R o/r", false},
		{`gh api graphql -f query='query{user(login:"octocat"){name pronouns}}'`, false},
		{"gh issue list -R o/r", false},
		{"gh auth status", false},
		{"cd " + work + " && agent-pr wait ci 5", true},
		{"gh pr view 5 -R o/r", true},
	} {
		if decision, reason := hook(t, c.line, c.codex); decision == "deny" {
			t.Errorf("%q (codex %v) is refused: %q", c.line, c.codex, reason)
		}
	}
}
