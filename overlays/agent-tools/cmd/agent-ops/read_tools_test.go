package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// Nix uses this catalogue for approval policy, so every entry needs an
// individual audit of local effects as well as remote writes.
func TestReadOnlyTools(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("read-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"github_profile", "github_pr_view", "github_pr_diff", "github_file",
		"agent_pr_list", "agent_pr_ci", "agent_pr_logs", "agent_pr_threads",
		"agent_pr_stack", "agent_pr_merge_preview", "agent_pr_publication_status",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("read-only catalogue = %v; want exactly audited tools %v", names, want)
	}
	for _, name := range names {
		if !slices.ContainsFunc(mcpTools, func(tool mcpTool) bool { return tool.name == name }) {
			t.Errorf("catalogue approves unavailable tool %q", name)
		}
	}
}
