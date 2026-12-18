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
		`["gh-read *", "agent-review *", "agent-pr wait *", "agent-plan log *", "codex queue *"]}}`), 0o600)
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
	for _, c := range []struct {
		cmd       string
		aloneDeny bool   // refused even alone
		says      string // what the reason holds
	}{
		{"agent-plan log /p.org --item S1 --kind started --summary '> a | b'", false, "may run sandboxed"},
		{"agent-review --plan /p/2026-10-14-x.box.org main..topic", false, "may run sandboxed"},
		{"gh-read pr view 5 -R o/r", false, "may run sandboxed"},
		{"agent-pr wait ci 5", false, "may run sandboxed"},
		// gh cannot read its login in the sandbox, in any form.
		{"gh pr view 5 -R o/r", true, "`gh-read`"},
		{"gh run watch 5 -R o/r", true, "`gh-read`"},
		// gh-read runs the pull-requests skill's pronoun query.
		{`gh api graphql -f query='query{user(login:"octocat"){name pronouns}}'`, true, "`gh-read`"},
	} {
		for i, form := range forms {
			line, deny := form(c.cmd), i > 0 || c.aloneDeny
			t.Run(caseName(deny, line), func(t *testing.T) {
				t.Parallel()
				decision, reason := hook(t, line, false)
				if (decision == "deny") != deny {
					t.Fatalf("decision %q, reason %q", decision, reason)
				}
				if deny && (!strings.Contains(reason, c.says) || !saysInstead(reason)) {
					t.Errorf("reason %q does not hold %q", reason, c.says)
				}
			})
		}
	}
	// After cd, the reason names the refused command's own arguments that
	// take cd's place, and none of another command's: gh-read's differ by
	// subcommand, as gh 2.102's do (`repo view` takes no -R).
	for _, c := range []struct{ cmd, says, not string }{
		{"gh-read pr view 5", "`-R OWNER/NAME` and the pull request's number or branch", "agent-review"},
		{"gh-read pr list", "`-R OWNER/NAME`", "number or branch"},
		{"gh-read run view 5", "`-R OWNER/NAME` and the run's ID", "number or branch"},
		{"gh-read repo view", "`OWNER/NAME` after `repo view`", "-R"},
		{`gh-read api graphql -f query='query{user(login:"octo"){name pronouns}}'`, "names no repository", "OWNER/NAME"},
		{"agent-review main..topic", "OWNER/NAME#N", "`-R OWNER/NAME`"},
		{"agent-plan log /p.org --item S1 --kind done", "absolute paths", "`-R OWNER/NAME`"},
		{"agent-pr wait ci 5", "absolute paths", "agent-review"},
	} {
		line := "cd " + work + " && " + c.cmd
		t.Run(caseName(true, line), func(t *testing.T) {
			t.Parallel()
			decision, reason := hook(t, line, false)
			if decision != "deny" || !strings.Contains(reason, c.says) || strings.Contains(reason, c.not) {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
	}
	// A line chaining agent-plan logs, as one logging several events does,
	// is told log's batch form; one piping or redirecting agent-review, as
	// one keeping a prompt out of the context does, its --out form. Each
	// line is still refused, and neither form is named where it does not
	// fit.
	for _, c := range []struct{ line, says, not string }{
		{"agent-plan log /p.org --item S1 --kind started && agent-plan log /p.org --item S1 --kind done",
			"`agent-plan log PLAN --events-file FILE`", "--out"},
		{"agent-plan log /p.org --item S1 --kind done; agent-plan log /p.org --item S2 --kind started",
			"`agent-plan log PLAN --events-file FILE`", "--out"},
		{"agent-plan log /p.org --item S1 --kind done | cat", "may run sandboxed", "--events-file"},
		{"cd " + work + " && agent-plan log /p.org --item S1 --kind done", "absolute paths", "--events-file"},
		{"agent-plan log /p.org --item S1 --kind done > out.json", "may run sandboxed", "--events-file"},
		{"agent-review --print-prompt --plan /p.org main..topic > prompt.md", "`agent-review --print-prompt --out FILE`",
			"--events-file"},
		{"agent-review --plan /p.org main..topic | tail -5", "`agent-review --print-prompt --out FILE`", "--events-file"},
		{"agent-review --plan /p.org main..topic 2>&1", "`agent-review --print-prompt --out FILE`", "--events-file"},
		{"true && agent-review --plan /p.org main..topic", "may run sandboxed", "--out"},
		// Inside a shell's script, the script and each shell's around it are
		// judged.
		{"bash -c 'agent-review --print-prompt --plan /p.org main..topic > prompt.md'",
			"`agent-review --print-prompt --out FILE`", "--events-file"},
		{`bash -c 'bash -c "agent-review --print-prompt --plan /p.org main..topic" | cat'`,
			"`agent-review --print-prompt --out FILE`", "--events-file"},
		{"bash -c 'agent-plan log /p.org --item S1 --kind started && agent-plan log /p.org --item S1 --kind done'",
			"`agent-plan log PLAN --events-file FILE`", "--out"},
		// Only the command holding the review, at each level, is judged: a
		// pipe elsewhere does not keep its prompt out of the context.
		{"echo x | cat; agent-review --plan /p.org main..topic", "may run sandboxed", "--out"},
		{`bash -c 'echo x | cat; bash -c "agent-review --plan /p.org main..topic"'`, "may run sandboxed", "--out"},
		// Only the review itself takes --out.
		{"agent-review ask --print-prompt --question /tmp/q.md code.txt > prompt.md", "may run sandboxed", "--out"},
		{"agent-review > /tmp/p.md ask --print-prompt --question q.md f", "may run sandboxed", "--out"},
		{"agent-review >& /tmp/p.md ask --print-prompt --question q.md f", "may run sandboxed", "--out"},
		{"agent-review show owner/repo#12 | head -5", "may run sandboxed", "--out"},
		{"agent-pr wait ci 5 && agent-pr wait ci 6", "may run sandboxed", "--events-file"},
	} {
		t.Run(caseName(true, c.line), func(t *testing.T) {
			t.Parallel()
			decision, reason := hook(t, c.line, false)
			if decision != "deny" || !strings.Contains(reason, c.says) || strings.Contains(reason, c.not) ||
				!saysInstead(reason) {
				t.Errorf("decision %q, reason %q, want deny holding %q and not %q", decision, reason, c.says, c.not)
			}
		})
	}
	// Syntax Claude Code reads as more than one command even inside quotes,
	// each beside a line it was seen running outside the sandbox, so a
	// refusal is the syntax's and not the line's.
	for _, c := range []struct{ refused, allowed, says string }{
		{"agent-plan log /p.org --item S1 --kind started --summary 'run `make`'",
			"agent-plan log /p.org --item S1 --kind started --summary 'run make'", "a backtick"},
		{"agent-plan log /p.org --item S1 --kind started --summary 'run $(make)'",
			"agent-plan log /p.org --item S1 --kind started --summary 'run $make and ${make}'", "$("},
		{"agent-plan log /p.org --item S1 --kind started --summary 'diff <(a) b'",
			"agent-plan log /p.org --item S1 --kind started --summary 'diff <a> b'", "<("},
		{"agent-plan log /p.org --item S1 --kind started --summary 'tee >(a) b'",
			"agent-plan log /p.org --item S1 --kind started --summary 'tee > a b'", ">("},
		{"agent-plan log /p.org --item S1 --kind started --summary 'see =code='",
			"agent-plan log /p.org --item S1 --kind started --summary 'see key=value'", "a word starting with ="},
		{"agent-plan log /p.org --item S1 --kind started --summary 'see =code='",
			"agent-plan log /p.org --item S1 --kind started --summary 'checks a == b'", "a word starting with ="},
		{"agent-plan log /p.org --item S1 --kind started --summary 'see =code='",
			"agent-plan log /p.org --item S1 --kind started --summary 'see (=code=)'", "a word starting with ="},
		{"agent-plan log /p.org --item S1 --kind started --summary 'see =code='",
			"agent-plan log /p.org --item S1 --kind started --summary '=word first'", "a word starting with ="},
		{`agent-plan log /p.org --item S1 --kind started --summary "run $(make)"`,
			`agent-plan log /p.org --item S1 --kind started --summary "run $make"`, "$("},
		{"agent-review --goal goal.txt main..topic --items 'a `b`'",
			"agent-review --goal goal.txt main..topic --items 'a b'", "a backtick"},
	} {
		t.Run(caseName(true, c.refused), func(t *testing.T) {
			t.Parallel()
			decision, reason := hook(t, c.refused, false)
			// Most flags have no file form, so the reason offers rewording too.
			if decision != "deny" || !strings.Contains(reason, c.says) || !strings.Contains(reason, "--text-file") ||
				!strings.Contains(reason, "word the value") || strings.Contains(reason, "~verbatim~") || !saysInstead(reason) {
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
	// quoting form, and a command after a comment line.
	for _, line := range []string{
		`gh-read pr view $'\' #' > /tmp/zq49`,
		`gh-read pr view ${x:- #} > /tmp/zq49`,
		`gh-read pr view $"x #" > /tmp/zq49`,
		`gh-read pr view a\ # > /tmp/zq49`,
		`$'gh-read' pr view 1`,
		`$"gh-read" pr view 1`,
		"# c\ngh-read pr view 1",
	} {
		t.Run(caseName(true, line), func(t *testing.T) {
			t.Parallel()
			if decision, reason := hook(t, line, false); decision != "deny" || !strings.Contains(reason, "may run sandboxed") {
				t.Errorf("decision %q, reason %q", decision, reason)
			}
		})
	}
	// A headless reviewer's sandbox excludes nothing, so its hook leaves
	// these lines to whatever else it checks.
	for _, line := range []string{"true && gh-read pr view 5 -R o/r", "gh pr view 5 -R o/r | cat"} {
		data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": work, "tool_input": map[string]string{"command": line}})
		var out bytes.Buffer
		mainIn(ctx, []string{"--reviewer"}, bytes.NewReader(data), &out, io.Discard)
		if strings.Contains(out.String(), "may run sandboxed") || strings.Contains(out.String(), "runs in the sandbox") {
			t.Errorf("a reviewer's %q: %s", line, out.String())
		}
	}
	decision, reason := hook(t, "git -C "+work+" delegate --plan /p/2026-10-14-x.box.org main..topic", false)
	if decision != "deny" || !strings.Contains(reason, "obsolete") {
		t.Errorf("git -C DIR delegate: %q, %q", decision, reason)
	}
	// A subcommand left in the sandbox runs there in any line, and Codex,
	// whose sandbox excludes nothing, runs any line as it is.
	for _, c := range []struct {
		line  string
		codex bool
	}{
		{"agent-plan status /p.org | head", false},
		// A comment's > is no redirection.
		{"agent-pr wait ci 5 # comment > x", false},
		{"gh --version", false},
		// Not a read gh-read runs: it is left to fail, or not, as it would.
		{"gh api repos/o/r", false},
		{"gh issue view 5 -R o/r", false},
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
