package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/wesnel/nix-checks/internal/check"
)

func TestServiceRegistration(t *testing.T) {
	if scenario := os.Getenv("NIX_CHECKS_REGISTRATION_CASE"); scenario != "" {
		inventory := map[string]any{
			"linear":    map[string]any{"reads": anyList([]string{"RetrieveEntities", "SearchEntities", "SearchDocumentation"})},
			"lima":      map[string]any{},
			"debug":     map[string]any{"preapprovedWrites": anyList([]string{"lima_dev_job_cancel"})},
			"parallels": map[string]any{},
			"buildkite": map[string]any{},
			"notion":    map[string]any{},
			"hex":       map[string]any{},
			"datadog":   map[string]any{},
		}
		servers := map[string]any{}
		for name := range inventory {
			servers[name] = map[string]any{"default_tools_approval_mode": "prompt", "tools": map[string]any{}}
		}
		servers["linear"].(map[string]any)["tools"] = map[string]any{
			"RetrieveEntities":    map[string]any{"approval_mode": "approve"},
			"SearchEntities":      map[string]any{"approval_mode": "approve"},
			"SearchDocumentation": map[string]any{"approval_mode": "approve"},
		}
		servers["debug"].(map[string]any)["tools"] = map[string]any{"lima_dev_job_cancel": map[string]any{"approval_mode": "approve"}}
		if scenario != "complete" {
			delete(servers, scenario)
		}
		c := &check.Checker{}
		(&tests{c: c, inventory: inventory}).approvals(servers)
		c.Exit("registration accepted")
	}
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"complete", "buildkite", "notion", "hex", "datadog"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestServiceRegistration$")
			cmd.Env = []string{"NIX_CHECKS_REGISTRATION_CASE=" + scenario}
			out, err := cmd.CombinedOutput()
			want := 1
			if scenario == "complete" {
				want = 0
			}
			if got := check.ExitCode(err); got != want {
				t.Fatalf("registration exit %d, want %d: %s", got, want, out)
			}
		})
	}
}
