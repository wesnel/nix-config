// Command codex-ops-tests runs the codexOpsServer activation, which
// registers the agent_ops MCP server in Codex's config.toml, in a
// temporary home, and checks that it preapproves exactly the approval
// catalogue's read and routine tools, agent_spawn and, with -git-stage, git_stage;
// prompts for every other; passes the server AGENT_SPAWN_DEPTH,
// keeps the settings it does not own, does the same when
// run again, and changes nothing in a dry run:
//
//	codex-ops-tests -activation FILE
//
// FILE holds the activation's text, which runs in bash.
// For enabled staging, add -git-stage -profile PROFILE, where PROFILE
// holds the selected Codex profile's filesystem map as JSON.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/wesnel/nix-checks/internal/check"
)

// expected fixes the approved effects independently of the production catalogue.
var expected = func() []string {
	names := strings.Fields("agent_spawn github_profile github_pr_view github_pr_diff github_file github_pr_search " +
		"agent_pr_list agent_pr_ci agent_pr_logs agent_pr_threads agent_pr_stack " +
		"agent_pr_merge_preview agent_pr_publication_status " +
		"agent_review agent_review_ask agent_review_settle agent_review_show " +
		"agent_pr_status agent_pr_wait git_task_worktree")
	for _, name := range strings.Fields("new log set unfile ask decide followup step part edit after section " +
		"visual digest brag reference link postpone carry pickup withdraw sign_id sign_result workstream_new workstream_list find status " +
		"waiting acknowledge audit") {
		names = append(names, "agent_plan_"+name)
	}
	slices.Sort(names)
	return names
}()

func main() {
	activationPath := flag.String("activation", "", "a file holding the codexOpsServer activation's text")
	gitStage := flag.Bool("git-stage", false, "expect scoped staging to be enabled and preapproved")
	profilePath := flag.String("profile", "", "the effective Codex filesystem profile as JSON, required with -git-stage")
	flag.Parse()
	if *activationPath == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-ops-tests -activation FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
	expectedDenials := map[string]string{}
	if *gitStage {
		var profile map[string]any
		c.Must(json.Unmarshal([]byte(c.ReadFile(*profilePath)), &profile), "reading effective filesystem profile")
		for path, access := range profile {
			if access == "deny" {
				expectedDenials[path] = "deny"
			}
		}
		for _, missing := range slices.Sorted(maps.Keys(expectedDenials)) {
			broken := maps.Clone(expectedDenials)
			delete(broken, missing)
			data, err := json.Marshal(broken)
			c.Must(err, "encoding missing-denial control")
			if denialPolicy(data, expectedDenials) == nil {
				c.Fatalf("staging policy check accepted missing denial %s", missing)
			}
		}
	}
	activation := c.ReadFile(*activationPath)
	home := c.TempDir("", "codex-ops-tests-")
	configFile := filepath.Join(home, ".codex/config.toml")
	c.Must(os.Mkdir(filepath.Dir(configFile), 0o755), "making .codex")
	const original = "model = \"keep-me\"\n[mcp_servers.agent_ops]\ndefault_tools_approval_mode = \"approve\"\n"
	c.WriteFile(configFile, original, 0o644)

	activate := func(dryRun string) {
		cmd := exec.Command("bash", "-eu", "-c", activation)
		cmd.Env = append(os.Environ(), "HOME="+home, "DRY_RUN="+dryRun)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		c.Must(cmd.Run(), "running the activation with DRY_RUN="+dryRun)
	}
	activate("1")
	if got := c.ReadFile(configFile); got != original {
		c.Fatalf("a dry run changed config.toml:\n%s", got)
	}
	var config map[string]any
	for range 2 {
		activate("")
		config = map[string]any{}
		_, err := toml.Decode(c.ReadFile(configFile), &config)
		c.Must(err, "reading config.toml")
		if config["model"] != "keep-me" {
			c.Fatalf("activation changed model, a setting it does not own: %v", config["model"])
		}
		if err := errors.Join(approvals(config, *gitStage), staging(config, *gitStage, expectedDenials), spawnDepth(config)); err != nil {
			c.Fatalf("%v", err)
		}
	}
	tools, _ := server(config)["tools"].(map[string]any)
	for _, name := range []string{"agent_pr_open", "agent_pr_resolve", "agent_review_availability", "trash_scratch", "unknown_future_tool"} {
		tools[name] = map[string]any{"approval_mode": "approve"}
		if approvals(config, *gitStage) == nil {
			c.Fatalf("approval check accepted %s without a prompt", name)
		}
		delete(tools, name)
	}
	delete(tools, "github_pr_view")
	if approvals(config, *gitStage) == nil {
		c.Fatalf("approval check accepted a missing GitHub read")
	}
	tools["github_pr_view"] = map[string]any{"approval_mode": "approve"}
	server(config)["default_tools_approval_mode"] = "approve"
	if approvals(config, *gitStage) == nil {
		c.Fatalf("approval check accepted an approve default")
	}
	server(config)["default_tools_approval_mode"] = "prompt"
	if *gitStage {
		delete(tools, "git_stage")
	} else {
		tools["git_stage"] = map[string]any{"approval_mode": "approve"}
	}
	if approvals(config, *gitStage) == nil {
		c.Fatalf("approval check accepted the wrong staging approval")
	}
	vars, _ := server(config)["env"].(map[string]any)
	for _, name := range []string{"PR_LOOP_CODEX", "PR_LOOP_CODEX_DENIALS"} {
		broken := maps.Clone(vars)
		if *gitStage {
			delete(broken, name)
		} else {
			broken = map[string]any{name: "/unexpected/value"}
		}
		server(config)["env"] = broken
		if staging(config, *gitStage, expectedDenials) == nil {
			c.Fatalf("staging check accepted the wrong %s configuration", name)
		}
	}
	c.Exit("MCP registration: exact approvals, preserved settings, repeat and dry run passed")
}

func server(config map[string]any) map[string]any {
	servers, _ := config["mcp_servers"].(map[string]any)
	s, _ := servers["agent_ops"].(map[string]any)
	return s
}

// spawnDepth says what is wrong with the environment variables the
// agent_ops server is passed: without AGENT_SPAWN_DEPTH, a spawned Codex
// session's server counts from depth 0.
func spawnDepth(config map[string]any) error {
	vars, _ := server(config)["env_vars"].([]any)
	if !slices.Contains(vars, any("AGENT_SPAWN_DEPTH")) {
		return fmt.Errorf("agent_ops env_vars %v lacks AGENT_SPAWN_DEPTH", server(config)["env_vars"])
	}
	return nil
}

// approvals says what is wrong with the agent_ops server's approvals: it
// prompts by default and preapproves exactly the expected operations.
func approvals(config map[string]any, gitStage bool) error {
	s := server(config)
	if s == nil {
		return errors.New("config.toml has no mcp_servers.agent_ops")
	}
	if mode := s["default_tools_approval_mode"]; mode != "prompt" {
		return fmt.Errorf("agent_ops default_tools_approval_mode is %v, not prompt: %v", mode, s)
	}
	tools, _ := s["tools"].(map[string]any)
	want := slices.Clone(expected)
	if gitStage {
		want = append(want, "git_stage")
		slices.Sort(want)
	}
	if names := slices.Sorted(maps.Keys(tools)); !slices.Equal(names, want) {
		return fmt.Errorf("agent_ops preapproves %v, not %v", names, want)
	}
	for name, value := range tools {
		if v, ok := value.(map[string]any); !ok || len(v) != 1 || v["approval_mode"] != "approve" {
			return fmt.Errorf("agent_ops tool %s is %v, not {approval_mode = \"approve\"}", name, value)
		}
	}
	return nil
}

func staging(config map[string]any, enabled bool, expected map[string]string) error {
	vars, _ := server(config)["env"].(map[string]any)
	launcher, present := vars["PR_LOOP_CODEX"]
	path, _ := launcher.(string)
	if enabled && (!present || !filepath.IsAbs(path)) {
		return errors.New("enabled staging lacks an absolute PR_LOOP_CODEX launcher")
	}
	if !enabled && present {
		return errors.New("disabled staging still configures PR_LOOP_CODEX")
	}
	policy, present := vars["PR_LOOP_CODEX_DENIALS"]
	if !enabled {
		if present {
			return errors.New("disabled staging still configures PR_LOOP_CODEX_DENIALS")
		}
		return nil
	}
	path, _ = policy.(string)
	if !strings.HasPrefix(path, "/nix/store/") {
		return errors.New("enabled staging lacks immutable PR_LOOP_CODEX_DENIALS")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return denialPolicy(data, expected)
}

func denialPolicy(data []byte, expected map[string]string) error {
	var denials map[string]string
	if err := json.Unmarshal(data, &denials); err != nil || len(denials) == 0 {
		return errors.New("staging denial policy is missing or malformed")
	}
	for _, access := range denials {
		if access != "deny" {
			return errors.New("staging denial policy contains a grant")
		}
	}
	if !reflect.DeepEqual(denials, expected) {
		return errors.New("staging denial policy differs from the effective Codex profile")
	}
	return nil
}
