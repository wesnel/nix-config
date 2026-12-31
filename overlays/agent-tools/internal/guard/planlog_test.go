package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plansHome gives the test a home directory whose agent-tools config puts
// the plans under ~/git/notes/agents, and returns the context whose Env
// names it (fakeHome), and a plan's file there.
func plansHome(t *testing.T) (ctx context.Context, h, plan string) {
	t.Helper()
	ctx, h = fakeHome(t)
	plans := filepath.Join(h, "git", "notes", "agents")
	os.MkdirAll(plans, 0o755)
	for _, f := range []string{"2026-10-14-x.box.org", "2026-10-14-x.box.P1.org", "2026-10-14-x.box.log.org",
		"2026-10-14-x.box.log.org.lock"} {
		os.WriteFile(filepath.Join(plans, f), nil, 0o644)
	}
	config := filepath.Join(h, "config.json")
	data, _ := json.Marshal(map[string]any{"plans": map[string]string{"dir": plans, "host": "box"}})
	os.WriteFile(config, data, 0o644)
	return withVars(ctx, "AGENT_TOOLS_CONFIG="+config), h, filepath.Join(plans, "2026-10-14-x.box.org")
}

// planLogPaths makes the home plansHome does, with a work directory in it,
// and returns its context, a replacer that puts its paths for the
// placeholders PLANSDIR (the plans directory), PLANFILE (the plan), LOGFILE
// (the plan's log) and WORKDIR, and the work directory itself.
func planLogPaths(t *testing.T) (context.Context, *strings.Replacer, string) {
	t.Helper()
	ctx, h, plan := plansHome(t)
	plans := filepath.Dir(plan)
	work := filepath.Join(h, "work")
	os.MkdirAll(work, 0o755)
	return ctx, strings.NewReplacer("PLANSDIR", plans, "PLANFILE", plan,
		"LOGFILE", filepath.Join(plans, "2026-10-14-x.box.log.org"), "WORKDIR", work), work
}

// With a config agent-plan cannot read, the guard still protects the
// plans directory agent-plan defaults to.
func TestPlansDirs(t *testing.T) {
	t.Parallel()
	ctx, h := fakeHome(t)
	config := filepath.Join(h, "config.json")
	os.WriteFile(config, []byte("not JSON"), 0o644)
	ctx = withVars(ctx, "AGENT_TOOLS_CONFIG="+config)
	if dirs := plansDirs(ctx); len(dirs) == 0 || dirs[0] != filepath.Join(h, "git", "github.com", "wesnel", "notes", "agents", "plans") {
		t.Errorf("plans directories %v", dirs)
	}
}

// A plan's log is appended to by agent-plan alone: no file tool may change
// it.
func TestPlanLog(t *testing.T) {
	t.Parallel()
	patch := func(header, path string) map[string]string {
		return map[string]string{"command": "*** Begin Patch\n*** " + header + ": " + path + "\n@@\n+x\n*** End Patch\n"}
	}
	files := []struct {
		name  string
		deny  bool
		tool  string
		input any
	}{
		{"the log", true, "Edit", map[string]string{"file_path": "LOGFILE", "old_string": "a", "new_string": "b"}},
		{"the log", true, "Write", map[string]string{"file_path": "LOGFILE", "content": "* done S1\n"}},
		{"the log's lock", true, "Write", map[string]string{"file_path": "LOGFILE.lock", "content": "0 x\n"}},
		{"another host's log", true, "Write", map[string]string{"file_path": "PLANSDIR/2026-10-14-y.other.log.org", "content": "x\n"}},
		{"the log", true, "MultiEdit", map[string]any{"file_path": "LOGFILE", "edits": []map[string]string{{"old_string": "a", "new_string": "b"}}}},
		{"the log", true, "apply_patch", patch("Update File", "LOGFILE")},
		{"the log, deleted", true, "apply_patch", patch("Delete File", "LOGFILE")},
		{"a log's name outside the plans", false, "Write", map[string]string{"file_path": "WORKDIR/2026-10-14-x.box.log.org", "content": "mine\n"}},
		{"another log.org", false, "Write", map[string]string{"file_path": "WORKDIR/log.org", "content": "mine\n"}},
	}
	for _, c := range files {
		t.Run(caseName(c.deny, c.tool+" of "+c.name), func(t *testing.T) {
			t.Parallel()
			ctx, paths, work := planLogPaths(t)
			data, _ := json.Marshal(c.input)
			input := []byte(paths.Replace(string(data)))
			reason := check(ctx, c.tool, input, baseline, work)
			if (reason != "") != c.deny {
				t.Errorf("%s %s: deny=%v, reason %q", c.tool, input, !c.deny, reason)
			}
			if reason != "" && !saysInstead(reason) {
				t.Errorf("%s: reason %q does not say what to do instead", c.tool, reason)
			}
		})
	}
}

// A plan file is changed by agent-plan alone, which checks its structure:
// no file tool may change one in the plans directory, and the refusal
// names the commands to use. Files of the same names elsewhere pass.
func TestPlanFile(t *testing.T) {
	t.Parallel()
	patch := func(header, path string) map[string]string {
		return map[string]string{"command": "*** Begin Patch\n*** " + header + ": " + path + "\n@@\n+x\n*** End Patch\n"}
	}
	files := []struct {
		name  string
		deny  bool
		tool  string
		input any
	}{
		{"the plan", true, "Edit", map[string]string{"file_path": "PLANFILE", "old_string": "a", "new_string": "b"}},
		{"the plan", true, "Write", map[string]string{"file_path": "PLANFILE", "content": "* Plan\n"}},
		{"the plan", true, "MultiEdit", map[string]any{"file_path": "PLANFILE", "edits": []map[string]string{{"old_string": "a", "new_string": "b"}}}},
		{"a part", true, "Write", map[string]string{"file_path": "PLANSDIR/2026-10-14-x.box.P1.org", "content": "* Plan\n"}},
		{"a new plan", true, "Write", map[string]string{"file_path": "PLANSDIR/2026-10-15-y.box.org", "content": "* Plan\n"}},
		{"another host's plan", true, "Edit", map[string]string{"file_path": "PLANSDIR/2026-10-14-y.other.org", "old_string": "a", "new_string": "b"}},
		{"the plan", true, "apply_patch", patch("Update File", "PLANFILE")},
		{"a plan's name outside the plans", false, "Write", map[string]string{"file_path": "WORKDIR/2026-10-14-x.box.org", "content": "mine\n"}},
		{"another org file in the plans", false, "Write", map[string]string{"file_path": "PLANSDIR/notes.org", "content": "mine\n"}},
		// A workstream holds only what a person writes; agents make one
		// with agent-plan workstream new.
		{"a workstream", true, "Edit", map[string]string{"file_path": "PLANSDIR/workstream-agent-tooling.box.org", "old_string": "a", "new_string": "b"}},
		{"another host's workstream", true, "Write", map[string]string{"file_path": "PLANSDIR/workstream-codex.other.org", "content": "x\n"}},
		{"a workstream's name outside the plans", false, "Write", map[string]string{"file_path": "WORKDIR/workstream-agent-tooling.box.org", "content": "mine\n"}},
	}
	for _, c := range files {
		t.Run(caseName(c.deny, c.tool+" of "+c.name), func(t *testing.T) {
			t.Parallel()
			ctx, paths, work := planLogPaths(t)
			data, _ := json.Marshal(c.input)
			input := []byte(paths.Replace(string(data)))
			reason := check(ctx, c.tool, input, baseline, work)
			if (reason != "") != c.deny {
				t.Errorf("%s %s: deny=%v, reason %q", c.tool, input, !c.deny, reason)
			}
			if reason != "" && (!saysInstead(reason) || !strings.Contains(reason, "`agent-plan step") || !strings.Contains(reason, "`agent-plan new")) {
				t.Errorf("%s: reason %q does not name the commands to use", c.tool, reason)
			}
		})
	}
}

// A reviewer reads plans; it neither creates them nor logs to them.
func TestReviewerPlans(t *testing.T) {
	t.Parallel()
	for command, deny := range map[string]bool{
		"agent-plan log PLANFILE --item S1 --kind verified": true,
		"agent-plan new --title T --slug t":                 true,
		"agent-plan status PLANFILE":                        false,
		"agent-plan goal PLANFILE --part P1":                false,
		"agent-plan find --branch x":                        false,
		"agent-plan questions PLANFILE --all":               false,
		"agent-plan open --kind retro --json":               false,
	} {
		t.Run(caseName(deny, command), func(t *testing.T) {
			t.Parallel()
			ctx, paths, _ := planLogPaths(t)
			command := paths.Replace(command)
			input, _ := json.Marshal(map[string]string{"command": command})
			reason := check(ctx, "Bash", input, reviewer, "")
			if (reason != "") != deny {
				t.Errorf("reviewer %q: deny=%v, reason %q", command, !deny, reason)
			}
			if reason := check(ctx, "Bash", input, baseline, ""); reason != "" {
				t.Errorf("baseline %q: denied %q", command, reason)
			}
		})
	}
}

// The hook, as Claude Code calls it, lets agent-plan through and stops an
// Edit of a log.
func TestPlanLogHook(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, event, want string }{
		{"agent-plan log", `{"tool_name":"Bash","cwd":"PLANSDIR","tool_input":{"command":"agent-plan log PLANFILE --item S1 --kind done"}}`, ""},
		{"Edit of a log", `{"tool_name":"Edit","cwd":"PLANSDIR","tool_input":{"file_path":"PLANSDIR/2026-10-14-x.box.log.org","old_string":"a","new_string":"b"}}`, `"permissionDecision":"deny"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, paths, _ := planLogPaths(t)
			event := paths.Replace(c.event)
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, strings.NewReader(event), &out, io.Discard)
			if (c.want == "" && out.Len() != 0) || !strings.Contains(out.String(), c.want) {
				t.Errorf("%s: printed %s", event, out.String())
			}
		})
	}
}
