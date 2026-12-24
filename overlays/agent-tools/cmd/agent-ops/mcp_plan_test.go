package main

import (
	"slices"
	"testing"
)

// The log tool passes each of agent-plan log's event flags through, so any
// event agent-plan takes can be logged over MCP. The names are agent-plan's
// eventFlags, written out, since agent-plan is a main package of its own:
// a flag added there belongs here too.
func TestPlanToolLog(t *testing.T) {
	t.Parallel()
	tools := planTools(planTool)
	i := slices.IndexFunc(tools, func(tool mcpTool) bool { return tool.name == "agent_plan_log" })
	if i < 0 {
		t.Fatal("agent_plan_log missing")
	}
	log := tools[i]
	for _, flag := range []string{"item", "kind", "summary", "role", "agent", "branch", "commit", "revision", "evidence",
		"review", "outcome", "reopens", "command", "dir"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			argv := log.argv(mcpArgs{"plan": "p.org", flag: "v"})
			if !slices.Contains(argv, "--"+flag+"=v") {
				t.Errorf("argv %q, want --%s=v", argv, flag)
			}
		})
	}
}
