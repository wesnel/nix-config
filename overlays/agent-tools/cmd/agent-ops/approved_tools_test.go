package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The catalogue is approval policy: Nix renders each class into the
// settings that run its tools without asking, so every entry needs an
// individual audit of what the tool does on this host as well as what it
// writes elsewhere. The lists are written out here so that a tool added to
// the catalogue fails until this test names it too.
func TestApprovedTools(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("approved-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var classes map[string][]string
	if err := json.Unmarshal(data, &classes); err != nil {
		t.Fatal(err)
	}
	routine := []string{}
	for _, name := range strings.Fields("new log set unfile ask decide followup step part edit after section " +
		"visual digest brag reference link postpone carry pickup withdraw sign_id sign_result workstream_new workstream_list " +
		"find status waiting acknowledge audit") {
		routine = append(routine, "agent_plan_"+name)
	}
	want := map[string][]string{
		"read": {
			"github_profile", "github_pr_view", "github_pr_diff", "github_file", "github_pr_search",
			"agent_pr_list", "agent_pr_ci", "agent_pr_logs", "agent_pr_threads",
			"agent_pr_stack", "agent_pr_merge_preview", "agent_pr_publication_status",
		},
		"routine": append(routine,
			"agent_review", "agent_review_ask", "agent_review_settle", "agent_review_show",
			"agent_pr_status", "agent_pr_wait", "git_task_worktree"),
		"claude": {"trash_scratch", "agent_review_availability"},
		"loop": {
			"agent_pr_open", "agent_pr_push", "agent_pr_link", "agent_pr_request",
			"agent_pr_reply", "agent_pr_resolve", "agent_pr_draft_comment",
			"agent_pr_sign_check", "agent_pr_end",
		},
	}
	for class, names := range classes {
		if _, known := want[class]; !known {
			t.Errorf("catalogue has unknown class %q", class)
		}
		for _, name := range names {
			if !slices.ContainsFunc(mcpTools, func(tool mcpTool) bool { return tool.name == name }) {
				t.Errorf("class %q approves %q, which the server does not define", class, name)
			}
		}
	}
	for class, names := range want {
		if !slices.Equal(classes[class], names) {
			t.Errorf("class %q = %v; want exactly the audited tools %v", class, classes[class], names)
		}
	}
}
