// Command codex-ops-tests runs the codexOpsServer activation, which
// registers the agent_ops MCP server in Codex's config.toml, in a
// temporary home, and checks that it preapproves exactly the routine plan
// tools and agent_spawn, prompts for every other, passes the server
// AGENT_SPAWN_DEPTH, keeps the settings it does not own, does the same when
// run again, and changes nothing in a dry run:
//
//	codex-ops-tests -activation FILE
//
// FILE holds the activation's text, which runs in bash.
package main

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/wesnel/nix-checks/internal/check"
)

// expected is the tools the activation preapproves: the routine plan tools
// and agent_spawn, which ngrok enables.
var expected = func() []string {
	names := []string{"agent_spawn"}
	for _, name := range strings.Fields("new log set unfile ask decide followup step part edit after section " +
		"visual digest brag reference link postpone carry pickup withdraw sign_id workstream_new workstream_list find status " +
		"waiting acknowledge audit") {
		names = append(names, "agent_plan_"+name)
	}
	slices.Sort(names)
	return names
}()

func main() {
	activationPath := flag.String("activation", "", "a file holding the codexOpsServer activation's text")
	flag.Parse()
	if *activationPath == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-ops-tests -activation FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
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
		if err := errors.Join(approvals(config), spawnDepth(config)); err != nil {
			c.Fatalf("%v", err)
		}
	}
	tools, _ := server(config)["tools"].(map[string]any)
	tools["agent_pr_open"] = map[string]any{"approval_mode": "approve"}
	if approvals(config) == nil {
		c.Fatalf("approval check accepted publishing without a prompt")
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
// prompts by default and preapproves exactly the routine plan tools.
func approvals(config map[string]any) error {
	s := server(config)
	if s == nil {
		return errors.New("config.toml has no mcp_servers.agent_ops")
	}
	if mode := s["default_tools_approval_mode"]; mode != "prompt" {
		return fmt.Errorf("agent_ops default_tools_approval_mode is %v, not prompt: %v", mode, s)
	}
	tools, _ := s["tools"].(map[string]any)
	if names := slices.Sorted(maps.Keys(tools)); !slices.Equal(names, expected) {
		return fmt.Errorf("agent_ops preapproves %v, not %v", names, expected)
	}
	for name, value := range tools {
		if v, ok := value.(map[string]any); !ok || len(v) != 1 || v["approval_mode"] != "approve" {
			return fmt.Errorf("agent_ops tool %s is %v, not {approval_mode = \"approve\"}", name, value)
		}
	}
	return nil
}
