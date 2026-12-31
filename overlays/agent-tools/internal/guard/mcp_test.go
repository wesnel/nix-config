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

// TestMCPTools covers MCP tools as each harness's hook sends their calls:
// on a server the guard lists, reads pass, confirmed writes ask where the
// harness can ask, and every other tool is refused; on agent-ops mcp, a
// main session's call gets no decision once it names the session's
// directory where the tool acts on it; on any other server, every tool
// asks in a main session that can ask and is refused elsewhere.
func TestMCPTools(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"mcpProxy":{"endpoints":{"parallels":"/parallels/mcp","lima":"/lima/mcp","linear":"/linear/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		ask  = `"permissionDecision":"ask"`
		deny = `"permissionDecision":"deny"`
	)
	claude := func(tool string) string { return `{"tool_name":"` + tool + `","tool_input":{}}` }
	codex := func(tool string) string { return `{"tool_name":"` + tool + `","turn_id":"t","tool_input":{}}` }
	for _, c := range []struct {
		name  string
		args  []string // nil for a review loop's hook
		event string
		want  string // "" to let the call through
		says  string // what a denial's reason must say
	}{
		{"Codex task message", []string{"--baseline"}, codex("mcp__codex_tui__send_message_to_thread"), "", ""},
		{"Codex task message from subagent", []string{"--baseline"}, `{"tool_name":"mcp__codex_tui__send_message_to_thread","turn_id":"t","agent_id":"reviewer-1","tool_input":{}}`, deny, "Codex cannot ask"},
		{"Codex task read", []string{"--baseline"}, codex("mcp__codex_tui__read_thread"), "", ""},
		{"Codex task message from reviewer", []string{"--reviewer"}, codex("mcp__codex_tui__send_message_to_thread"), deny, "reviewer only reads"},
		{"Codex task message from Claude asks", []string{"--baseline"}, claude("mcp__codex_tui__send_message_to_thread"), ask, ""},
		{"Codex task unknown tool", []string{"--baseline"}, codex("mcp__codex_tui__delete_everything"), deny, "delete_everything"},
		{"Codex task lookalike", []string{"--baseline"}, codex("mcp__codex_tui_other__send_message_to_thread"), deny, "unreviewed"},
		{"Linear entity search", []string{"--baseline"}, claude("mcp__linear__SearchEntities"), "", ""},
		{"Linear entity fields", []string{"--reviewer"}, codex("mcp__linear__DescribeEntityTypes"), "", ""},
		{"Linear skill guide", []string{"--baseline"}, codex("mcp__linear__ReadSkillGuide"), "", ""},
		{"Linear write asks", []string{"--baseline"}, claude("mcp__linear__UpdateIssue"), ask, "Linear"},
		{"Linear tool not reviewed", []string{"--baseline"}, claude("mcp__linear__DeleteWorkspace"), deny, "DeleteWorkspace"},
		{"Linear connector write asks", []string{"--baseline"}, claude("mcp__claude_ai_Linear__PostComment"), ask, ""},
		{"Linear document write asks", []string{"--baseline"}, claude("mcp__linear__UpdateDocument"), ask, "Linear"},
		{"Linear comment deletion", []string{"--baseline"}, claude("mcp__claude_ai_Linear__DeleteComment"), deny, "DeleteComment"},
		{"Linear pull request merge", []string{"--baseline"}, claude("mcp__linear__MergePullRequest"), deny, "MergePullRequest"},
		{"Linear write from a reviewer", []string{"--reviewer"}, claude("mcp__linear__UpdateIssue"), deny, "reviewer only reads"},
		{"Linear read from a reviewer", []string{"--reviewer"}, claude("mcp__linear__SearchEntities"), "", ""},
		{"Linear write uses native Codex approval", []string{"--baseline"}, codex("mcp__linear__UpdateIssue"), "", ""},
		{"Linear write from Codex reviewer", []string{"--reviewer"}, codex("mcp__linear__UpdateIssue"), deny, "reviewer only reads"},
		{"Linear deletion from Codex", []string{"--baseline"}, codex("mcp__linear__DeleteComment"), deny, "DeleteComment"},
		{"Linear connector write from Codex", []string{"--baseline"}, codex("mcp__claude_ai_Linear__UpdateIssue"), deny, "Claude Code"},
		{"Linear read from Codex", []string{"--baseline"}, codex("mcp__linear__RetrieveEntities"), "", ""},
		{"Lima list", []string{"--baseline"}, codex("mcp__lima__lima_list"), "", ""},
		{"Lima stop asks", []string{"--baseline"}, claude("mcp__lima__lima_stop"), ask, "Lima"},
		{"Lima stop uses native Codex approval", []string{"--baseline"}, codex("mcp__lima__lima_stop"), "", ""},
		{"Lima stop from a reviewer", []string{"--reviewer"}, codex("mcp__lima__lima_stop"), deny, "reviewer only reads"},
		{"Lima cancellation asks", []string{"--baseline"}, claude("mcp__lima__lima_dev_job_cancel"), ask, "Lima"},
		{"Lima cancellation uses native Codex approval", []string{"--baseline"}, codex("mcp__lima__lima_dev_job_cancel"), "", ""},
		{"Lima cancellation from a reviewer", []string{"--reviewer"}, codex("mcp__lima__lima_dev_job_cancel"), deny, "reviewer only reads"},
		{"Lima exec refused", []string{"--baseline"}, codex("mcp__lima__lima_exec"), deny, "lima_exec"},
		{"Lima deletion", []string{"--baseline"}, codex("mcp__lima__lima_delete"), deny, "lima_delete"},
		{"Parallels read", []string{"--baseline"}, claude("mcp__parallels__parallels_list_vms"), "", ""},
		{"Parallels read from Codex", []string{"--baseline"}, codex("mcp__parallels__parallels_vm_capture"), "", ""},
		{"Parallels exec asks", []string{"--baseline"}, claude("mcp__parallels__parallels_vm_exec"), ask, "Parallels"},
		{"Parallels exec uses native Codex approval", []string{"--baseline"}, codex("mcp__parallels__parallels_vm_exec"), "", ""},
		{"Parallels input uses native Codex approval", []string{"--baseline"}, codex("mcp__parallels__parallels_vm_type"), "", ""},
		{"Parallels read from a reviewer", []string{"--reviewer"}, codex("mcp__parallels__parallels_vm_info"), "", ""},
		{"Parallels exec from a reviewer", []string{"--reviewer"}, codex("mcp__parallels__parallels_vm_exec"), deny, "reviewer only reads"},
		{"Parallels deletion", []string{"--baseline"}, codex("mcp__parallels__parallels_vm_delete"), deny, "parallels_vm_delete"},
		{"Parallels unknown tool", []string{"--baseline"}, codex("mcp__parallels__parallels_vm_future"), deny, "parallels_vm_future"},
		{"Parallels lookalike from Codex", []string{"--baseline"}, codex("mcp__parallels_direct__parallels_vm_exec"), deny, "unreviewed"},
		{"Notion read", []string{"--baseline"}, claude("mcp__notion__notion-fetch"), "", ""},
		{"Notion write asks", []string{"--baseline"}, claude("mcp__notion__notion-create-pages"), ask, "Notion"},
		{"Notion connector write asks", []string{"--baseline"}, claude("mcp__claude_ai_Notion__notion-update-page"), ask, ""},
		{"Notion page deletion", []string{"--baseline"}, claude("mcp__notion__notion-delete-pages"), deny, "notion-delete-pages"},
		{"Notion database deletion", []string{"--baseline"}, claude("mcp__claude_ai_Notion__notion-delete-databases"), deny, "notion-delete-databases"},
		{"Notion comment deletion", []string{"--baseline"}, claude("mcp__notion__notion-delete-comment"), deny, "notion-delete-comment"},
		{"Hex read", []string{"--baseline"}, claude("mcp__hex__get_cell_output"), "", ""},
		{"Hex run asks", []string{"--baseline"}, claude("mcp__hex__run_cell"), ask, "Hex"},
		{"Hex run from Codex", []string{"--baseline"}, codex("mcp__hex__run_cell"), deny, "Claude Code"},
		{"Hex cell deletion", []string{"--baseline"}, claude("mcp__hex__delete_cell"), deny, "delete_cell"},
		{"Datadog read", []string{"--baseline"}, claude("mcp__datadog__search_datadog_logs"), "", ""},
		{"Datadog notebook write", []string{"--baseline"}, claude("mcp__datadog__create_datadog_notebook"), deny, "create_datadog_notebook"},
		{"Datadog connector read", []string{"--baseline"}, claude("mcp__claude_ai_Datadog_2__get_datadog_trace"), "", ""},
		{"Buildkite read", []string{"--baseline"}, claude("mcp__buildkite__get_build"), "", ""},
		{"Buildkite write", []string{"--baseline"}, claude("mcp__buildkite__create_build"), deny, "create_build"},
		{"Buildkite token", []string{"--baseline"}, claude("mcp__buildkite__access_token"), deny, "access_token"},
		{"Buildkite cluster secret", []string{"--baseline"}, claude("mcp__buildkite__get_cluster_secret"), deny, "get_cluster_secret"},
		{"Buildkite cluster secrets from the connector", []string{"--baseline"}, claude("mcp__claude_ai_mcp_buildkite_com__list_cluster_secrets"), deny, "list_cluster_secrets"},
		{"Slack read", []string{"--baseline"}, claude("mcp__claude_ai_Slack__slack_read_thread"), "", ""},
		{"Slack message", []string{"--baseline"}, claude("mcp__claude_ai_Slack__slack_send_message"), deny, "slack_send_message"},
		{"Slack draft", []string{"--baseline"}, claude("mcp__claude_ai_Slack__slack_send_message_draft"), deny, ""},
		{"ngrok read", []string{"--baseline"}, claude("mcp__ngrok__list_endpoints"), "", ""},
		{"ngrok read with a writing verb", []string{"--baseline"}, claude("mcp__ngrok__get_and_delete_endpoint"), deny, "get_and_delete_endpoint"},
		{"ngrok write", []string{"--baseline"}, claude("mcp__ngrok__create_endpoint"), deny, ""},
		{"ngrok connector write", []string{"--baseline"}, claude("mcp__claude_ai_mcp_ngrok_com__update_domain"), deny, ""},
		// A server mcp.json does not list has had none of its tools reviewed.
		{"Gmail read asks", []string{"--baseline"}, claude("mcp__claude_ai_Gmail__search_threads"), ask, "mcp.json"},
		{"Gmail read from Codex", []string{"--baseline"}, codex("mcp__claude_ai_Gmail__search_threads"), deny, "mcp.json"},
		{"GitHub connector read asks", []string{"--baseline"}, claude("mcp__claude_ai_Github__get_pull_request"), ask, "mcp.json"},
		{"GitHub connector read from Codex", []string{"--baseline"}, codex("mcp__claude_ai_Github__get_pull_request"), deny, "mcp.json"},
		{"GitHub connector read from a reviewer", []string{"--reviewer"}, claude("mcp__claude_ai_Github__get_pull_request"), deny, "mcp.json"},
		{"unlisted server asks", []string{"--baseline"}, claude("mcp__somewhere__get_thing"), ask, "mcp.json"},
		{"unlisted plugin server asks", []string{"--baseline"}, claude("mcp__plugin_x_files__write_file"), ask, "mcp.json"},
		{"unlisted server from Codex", []string{"--baseline"}, codex("mcp__somewhere__get_thing"), deny, "mcp.json"},
		{"unlisted server from a reviewer", []string{"--reviewer"}, claude("mcp__somewhere__get_thing"), deny, "mcp.json"},
		// agent-ops mcp's approvals are each harness's own permission rules.
		{"ops tool from Codex", []string{"--baseline"}, codex("mcp__agent_ops__agent_pr_push"), "", ""},
		{"ops tool from Claude Code", []string{"--baseline"}, claude("mcp__agent_ops__agent_pr_push"), "", ""},
		// Another server, which a project could name, is not agent-ops mcp.
		{"tool on a server named in another case", []string{"--baseline"}, claude("mcp__Agent_Ops__agent_pr_push"), ask, "confirms each call"},
		{"ops tool from a reviewer", []string{"--reviewer"}, codex("mcp__agent_ops__agent_pr_threads"), deny, "reviewer only reads"},
		{"ops tool from a Claude Code reviewer", []string{"--reviewer"}, claude("mcp__agent_ops__agent_pr_threads"), deny, "reviewer only reads"},
		// agent_spawn, git_task_worktree and trash_scratch act on the
		// directory they run in as the caller's, so the worktree each is
		// given must be the one the session runs in.
		{"agent_spawn from the session's directory", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__agent_spawn","turn_id":"t","cwd":"/w/repo","tool_input":{"worktree":"/w/repo/"}}`, "", ""},
		{"agent_spawn naming another worktree", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__agent_spawn","turn_id":"t","cwd":"/w/repo","tool_input":{"worktree":"/w/other"}}`, deny, "agent_spawn"},
		{"agent_spawn naming no worktree", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__agent_spawn","turn_id":"t","cwd":"/w/repo","tool_input":{}}`, deny, "agent_spawn"},
		{"git_task_worktree from the session's directory", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__git_task_worktree","cwd":"/w/repo","tool_input":{"worktree":"/w/repo","branch":"b","base":"origin/main"}}`, "", ""},
		{"git_task_worktree naming another worktree", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__git_task_worktree","cwd":"/w/repo","tool_input":{"worktree":"/w/other","branch":"b","base":"origin/main"}}`, deny, "git_task_worktree"},
		{"git_task_worktree naming another worktree from Codex", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__git_task_worktree","turn_id":"t","cwd":"/w/repo","tool_input":{"worktree":"/w/other","branch":"b","base":"origin/main"}}`, deny, "git_task_worktree"},
		{"git_task_worktree naming no worktree", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__git_task_worktree","cwd":"/w/repo","tool_input":{"branch":"b","base":"origin/main"}}`, deny, "git_task_worktree"},
		{"trash_scratch naming another worktree", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__trash_scratch","cwd":"/w/repo","tool_input":{"worktree":"/w/other","paths":["new"]}}`, deny, "trash_scratch"},
		{"trash_scratch naming no worktree", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__trash_scratch","cwd":"/w/repo","tool_input":{"paths":["new"]}}`, deny, "trash_scratch"},
		// trash_scratch's paths are read as the trash-scratch command's.
		{"trash_scratch of the settings", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__trash_scratch","cwd":"/w/repo","tool_input":{"worktree":"/w/repo","paths":["new",".claude/settings.json"]}}`, deny, "stay on"},
		{"trash-scratch of the settings", []string{"--baseline"},
			`{"tool_name":"Bash","cwd":"/w/repo","tool_input":{"command":"trash-scratch new .claude/settings.json"}}`, deny, "stay on"},
		{"trash_scratch of a .env file", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__trash_scratch","cwd":"/w/repo","tool_input":{"worktree":"/w/repo","paths":["new",".env"]}}`, deny, "credential"},
		{"trash_scratch of paths it cannot read", []string{"--baseline"},
			`{"tool_name":"mcp__agent_ops__trash_scratch","cwd":"/w/repo","tool_input":{"worktree":"/w/repo","paths":"new"}}`, deny, "cannot read this call's input"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			mainIn(withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config), c.args, strings.NewReader(c.event), &out, io.Discard)
			if c.want == "" {
				if out.Len() != 0 {
					t.Errorf("%s: printed %s, want nothing", c.event, out.String())
				}
				return
			}
			if !strings.Contains(out.String(), c.want) {
				t.Fatalf("%s: printed %s, want %s", c.event, out.String(), c.want)
			}
			var printed struct {
				Hook struct {
					Reason string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			json.Unmarshal(out.Bytes(), &printed)
			reason := printed.Hook.Reason
			if !strings.Contains(reason, c.says) || !saysInstead(reason) {
				t.Errorf("%s: reason %q does not say %q and what to do instead", c.event, reason, c.says)
			}
		})
	}
}

func TestMCPNativeRegistration(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, config, server string
		denied               bool
	}{
		{"registered proxy", `{"mcpProxy":{"endpoints":{"parallels":"/parallels/mcp"}}}`, "parallels", false},
		{"not registered", `{"mcpProxy":{"endpoints":{}}}`, "parallels", true},
		{"different spelling", `{"mcpProxy":{"endpoints":{"parallels":"/parallels/mcp"}}}`, "PARALLELS", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			config := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(config, []byte(c.config), 0o600); err != nil {
				t.Fatal(err)
			}
			event := `{"tool_name":"mcp__` + c.server + `__parallels_vm_exec","turn_id":"t","tool_input":{}}`
			var out bytes.Buffer
			mainIn(withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config), []string{"--baseline"}, strings.NewReader(event), &out, io.Discard)
			if c.denied {
				if !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
					t.Fatalf("printed %q, want refusal without registered native approval", out.String())
				}
			} else if out.Len() != 0 {
				t.Fatalf("printed %q, want handoff to native approval", out.String())
			}
		})
	}
}

// TestMCPListsMatchServer holds each service with a recorded tools/list in
// testdata/tools (SERVICE.json, by its key in mcp.json) to that list: every
// tool the server offers is a read, a confirmed write or a refused tool,
// and every tool mcp.json names is one the server offers. A tool the server
// adds fails here until it is reviewed into one of the three lists.
func TestMCPListsMatchServer(t *testing.T) {
	t.Parallel()
	lists := mcpLists(t)
	files, err := filepath.Glob(filepath.Join("testdata", "tools", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no recorded tools/list under testdata/tools: %v", err)
	}
	for _, file := range files {
		id := strings.TrimSuffix(filepath.Base(file), ".json")
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			l, ok := lists[id]
			if !ok {
				t.Fatalf("%s: mcp.json has no service %s", file, id)
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var recorded struct {
				Tools []struct{ Name string }
			}
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			offered := map[string]bool{}
			for _, tool := range recorded.Tools {
				offered[tool.Name] = true
			}
			listed := map[string]bool{}
			for _, names := range [][]string{l.Reads, l.Confirms, l.PreapprovedWrites, l.Refuses} {
				for _, name := range names {
					listed[name] = true
					if !offered[name] {
						t.Errorf("%s names %s, which the server does not offer", id, name)
					}
				}
			}
			for _, tool := range recorded.Tools {
				if !listed[tool.Name] {
					t.Errorf("the %s server offers %s, which is in none of reads, confirms and refuses", id, tool.Name)
				}
			}
		})
	}
}

// mcpLists is each service's lists as mcp.json writes them, refuses
// included, which the guard does not read: a refused tool is refused as
// any tool in neither of the others is.
func mcpLists(t *testing.T) map[string]struct{ Reads, Confirms, PreapprovedWrites, Refuses []string } {
	t.Helper()
	var lists map[string]struct{ Reads, Confirms, PreapprovedWrites, Refuses []string }
	if err := json.Unmarshal(mcpJSON, &lists); err != nil {
		t.Fatal(err)
	}
	return lists
}

// readOnly records membership in Linear's separate /mcp/readonly listing.
func TestLinearPermissions(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "tools", "linear.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Tools []struct {
			Name     string
			ReadOnly bool
		}
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	l := mcpLists(t)["linear"]
	reads, refused := set(l.Reads...), set(l.Refuses...)
	if len(l.PreapprovedWrites) != 0 {
		t.Errorf("Linear writes must never be preapproved: %v", l.PreapprovedWrites)
	}
	for _, tool := range recorded.Tools {
		name := tool.Name
		if reads[name] != tool.ReadOnly {
			t.Errorf("%s: read = %v, want %v from /mcp/readonly", name, reads[name], tool.ReadOnly)
		}
		if strings.HasPrefix(name, "Delete") || strings.HasPrefix(name, "Merge") ||
			name == "EnablePullRequestAutoMerge" || name == "RemoveTeamMember" {
			if !refused[name] {
				t.Errorf("%s must be refused", name)
			}
		}
	}
	for _, name := range l.Refuses {
		for _, server := range []string{"linear", "claude_ai_Linear"} {
			var out bytes.Buffer
			mainIn(guardCtx(t), []string{"--baseline"}, strings.NewReader(`{"tool_name":"mcp__`+server+`__`+name+`","tool_input":{}}`), &out, io.Discard)
			if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), name) {
				t.Errorf("mcp__%s__%s: printed %s, want a denial naming it", server, name, out.String())
			}
		}
	}
}

// TestMCPListsDisjoint holds every listed server to tools that are in at
// most one approval class, and to lists mcp-proxy can use:
// an empty allow list there exposes every tool.
func TestMCPListsDisjoint(t *testing.T) {
	t.Parallel()
	for id, l := range mcpLists(t) {
		in := map[string]string{}
		for list, names := range map[string][]string{"reads": l.Reads, "confirms": l.Confirms, "preapprovedWrites": l.PreapprovedWrites, "refuses": l.Refuses} {
			for _, name := range names {
				if other, ok := in[name]; ok {
					t.Errorf("%s: %s is in both %s and %s", id, name, other, list)
				}
				in[name] = list
			}
		}
	}
	for id, s := range mcpServices {
		if !s.readsByName && len(s.reads) == 0 {
			t.Errorf("%s: lists no reads", id)
		}
	}
}

// TestMCPLookalike covers a server mcp.json does not list whose name says
// a reviewed service, as one added directly in place of an mcp-proxy server
// that is not connected: it still asks in Claude Code and is refused in
// Codex, and its reason names the service's reviewed servers and, where
// this host's mcp-proxy serves the service, the command that connects it.
func TestMCPLookalike(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, []byte(`{"mcpProxy": {"url": "http://127.0.0.1:6290",
		"endpoints": {"linear": "/linear/mcp", "notion": "/notion/mcp", "buildkite": "/buildkite/mcp", "parallels": "/parallels/mcp"},
		"localServers": ["parallels"]}}`), 0o600)
	claude := func(tool string) string { return `{"tool_name":"` + tool + `","tool_input":{}}` }
	codex := func(tool string) string { return `{"tool_name":"` + tool + `","turn_id":"t","tool_input":{}}` }
	decide := func(t *testing.T, args []string, event string) (decision, reason string) {
		t.Helper()
		var out bytes.Buffer
		mainIn(withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config), args, strings.NewReader(event), &out, io.Discard)
		var printed struct {
			Hook struct {
				Decision string `json:"permissionDecision"`
				Reason   string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
			t.Fatalf("%s: printed %q: %v", event, out.String(), err)
		}
		return printed.Hook.Decision, printed.Hook.Reason
	}
	covered := map[string]bool{}
	for _, c := range []struct {
		key, tool, reviewed string
		authorize           bool // the proxy serves it, so the reason names mcp-proxy-authorize KEY
	}{
		{"codex_tui", "mcp__codex_tui_other__read_thread", "mcp.json", false},
		{"codex_apps", "mcp__codex_apps_other__chatgpt_space__read_page", "mcp.json", false},
		{"linear", "mcp__linear-server__RetrieveEntities", "mcp__linear__", true},
		{"notion", "mcp__notion_direct__notion-fetch", "mcp__notion__", true},
		{"buildkite", "mcp__my_buildkite__get_build", "mcp__buildkite__", true},
		{"hex", "mcp__hex-local__get_project", "mcp__hex__", false},
		{"datadog", "mcp__datadog.eu__search_datadog_logs", "mcp__claude_ai_Datadog_2__", false},
		{"slack", "mcp__slack__slack_read_thread", "mcp__claude_ai_Slack__", false},
		{"ngrok", "mcp__ngrok-dev__list_endpoints", "mcp__ngrok__", false},
		{"parallels", "mcp__parallels-direct__parallels_vm_info", "mcp__parallels__", false},
		{"lima", "mcp__lima-direct__lima_list", "mcp__lima__", false},
		{"debug", "mcp__debug-direct__lima_dev_status", "mcp__debug__", false},
	} {
		covered[c.key] = true
		for _, h := range []struct {
			harness, event, want string
		}{{"Claude Code", claude(c.tool), "ask"}, {"Codex", codex(c.tool), "deny"}} {
			t.Run(c.key+" from "+h.harness, func(t *testing.T) {
				t.Parallel()
				decision, reason := decide(t, []string{"--baseline"}, h.event)
				if c.key == "parallels" && !strings.Contains(reason, "mcp-proxy service log") {
					t.Errorf("local server recovery %q does not name the service log", reason)
				}
				if decision != h.want {
					t.Errorf("%s: decision %q, want %q", c.tool, decision, h.want)
				}
				if !strings.Contains(reason, c.reviewed) || !saysInstead(reason) {
					t.Errorf("%s: reason %q does not name %s and say what to do instead", c.tool, reason, c.reviewed)
				}
				if got := strings.Contains(reason, "`mcp-proxy-authorize "+c.key+"`"); got != c.authorize {
					t.Errorf("%s: reason %q names mcp-proxy-authorize %s: %v, want %v", c.tool, reason, c.key, got, c.authorize)
				}
			})
		}
	}
	for key := range mcpServices {
		if !covered[key] {
			t.Errorf("no case for a server whose name says %s", key)
		}
	}
	t.Run("unrelated server", func(t *testing.T) {
		t.Parallel()
		decision, reason := decide(t, []string{"--baseline"}, claude("mcp__somewhere__get_thing"))
		if decision != "ask" || strings.Contains(reason, "mcp-proxy-authorize") || strings.Contains(reason, "mcp__") {
			t.Errorf("decision %q, reason %q: want ask, naming no reviewed server", decision, reason)
		}
	})
}
