// Command claude-mcp-tests runs the claudeMcpServers activation, which
// registers Claude Code's user-scope MCP servers in ~/.claude.json, in
// temporary homes: one whose state file holds a server and a setting of
// its own and a stale agent_ops entry, one with no state file and one
// whose state file is empty. In each it checks that a dry run changes
// nothing, that the activation writes the agent_ops entry Claude Code
// starts `agent-ops mcp` from and keeps what it does not own, and that a
// second run changes nothing. It then starts the server as the entry
// names it and checks the tools it lists:
//
//	claude-mcp-tests -activation FILE [-proxy]
//
// FILE holds the activation's text, which runs in bash. With -proxy the
// MCP proxy's servers must be registered beside agent_ops; without it,
// agent_ops alone.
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

	"github.com/wesnel/nix-checks/internal/check"
)

// loopVars are the variables of the calling Claude Code process the
// server reads. Claude Code expands each reference when it starts the
// server, to nothing where the variable is unset.
var loopVars = []string{"PR_LOOP_SESSION", "PR_LOOP_PUSH", "AGENT_SPAWN_DEPTH"}

// helpers stand in for Home Manager's activation functions.
const helpers = "verboseEcho() { echo \"$@\"; }\nwarnEcho() { echo \"$@\" >&2; }\n"

type home struct {
	name string
	// state is the state file's contents before the activation, nil for
	// no file.
	state *string
	// keeps is what the state file holds that the activation does not own.
	keeps bool
}

func main() {
	activationPath := flag.String("activation", "", "a file holding the claudeMcpServers activation's text")
	proxy := flag.Bool("proxy", false, "expect the MCP proxy's servers beside agent_ops")
	flag.Parse()
	if *activationPath == "" {
		fmt.Fprintln(os.Stderr, "usage: claude-mcp-tests -activation FILE [-proxy]")
		os.Exit(2)
	}
	c := &check.Checker{}
	controls(c)
	activation := helpers + c.ReadFile(*activationPath)
	sample := `{"numStartups": 3, "mcpServers": {"keep": {"command": "keep"}, "agent_ops": {"command": "stale"}}}`
	empty := ""
	var registered map[string]any
	for _, h := range []home{
		{name: "a state file with a server of its own", state: &sample, keeps: true},
		{name: "no state file"},
		{name: "an empty state file", state: &empty},
	} {
		if servers := activate(c, activation, h, *proxy); servers != nil {
			registered = servers
		}
	}
	if registered != nil {
		served(c, registered["agent_ops"])
	}
	c.Exit("Claude Code MCP registration: the agent_ops entry, kept settings, repeat, dry run and served tools passed")
}

// activate runs the activation in a home like h, and returns the servers
// it registered, nil where it registered none.
func activate(c *check.Checker, activation string, h home, proxy bool) map[string]any {
	dir := c.TempDir("", "claude-mcp-tests-")
	stateFile := filepath.Join(dir, ".claude.json")
	if h.state != nil {
		c.WriteFile(stateFile, *h.state, 0o600)
	}
	read := func() *string {
		data, err := os.ReadFile(stateFile)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		c.Must(err, "reading "+stateFile)
		text := string(data)
		return &text
	}
	run := func(dryRun string) {
		cmd := exec.Command("bash", "-eu", "-c", activation)
		cmd.Env = append(os.Environ(), "HOME="+dir, "DRY_RUN="+dryRun)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		c.Must(cmd.Run(), "running the activation with "+h.name+" and DRY_RUN="+dryRun)
	}

	run("1")
	if got := read(); !reflect.DeepEqual(got, h.state) {
		c.Errorf("with %s, a dry run changed the state file", h.name)
		return nil
	}
	run("")
	first := read()
	if first == nil {
		c.Errorf("with %s, the activation wrote no state file", h.name)
		return nil
	}
	var state map[string]any
	if err := json.Unmarshal([]byte(*first), &state); err != nil {
		c.Errorf("with %s, the state file is not a JSON object: %v", h.name, err)
		return nil
	}
	servers, _ := state["mcpServers"].(map[string]any)
	if err := entry(servers["agent_ops"]); err != nil {
		c.Errorf("with %s: %v", h.name, err)
	}
	others := slices.Sorted(maps.Keys(servers))
	others = slices.DeleteFunc(others, func(name string) bool { return name == "agent_ops" })
	if h.keeps {
		if state["numStartups"] != float64(3) {
			c.Errorf("with %s, the activation changed numStartups, a setting it does not own: %v", h.name, state["numStartups"])
		}
		if !reflect.DeepEqual(servers["keep"], map[string]any{"command": "keep"}) {
			c.Errorf("with %s, the activation changed the server keep, which it does not own: %v", h.name, servers["keep"])
		}
		others = slices.DeleteFunc(others, func(name string) bool { return name == "keep" })
	}
	if !proxy && len(others) > 0 {
		c.Errorf("with %s and no MCP proxy, the activation registered %v beside agent_ops", h.name, others)
	}
	if proxy && len(others) == 0 {
		c.Errorf("with %s, the activation registered none of the MCP proxy's servers", h.name)
	}
	for _, name := range others {
		s, _ := servers[name].(map[string]any)
		if url, _ := s["url"].(string); s["type"] != "http" || url == "" {
			c.Errorf("with %s, the MCP proxy's server %s is %v, not an http server with a url", h.name, name, servers[name])
		}
	}
	run("")
	if second := read(); second == nil || *second != *first {
		c.Errorf("with %s, a second run changed the state file", h.name)
	}
	info, err := os.Stat(stateFile)
	c.Must(err, "reading the state file's mode")
	if info.Mode().Perm()&0o077 != 0 {
		c.Errorf("with %s, the state file's mode is %v, which lets others read it", h.name, info.Mode().Perm())
	}
	return servers
}

// entry says what is wrong with the agent_ops server's entry: Claude Code
// must start `agent-ops mcp` over stdio by an absolute path, allow one of
// its calls two hours, name the trash-scratch binary by an absolute path
// and pass each of loopVars as its own value, empty where it is unset.
func entry(e any) error {
	s, ok := e.(map[string]any)
	if !ok {
		return fmt.Errorf("mcpServers.agent_ops is %v, not an object", e)
	}
	if s["type"] != "stdio" {
		return fmt.Errorf("agent_ops type is %v, not stdio", s["type"])
	}
	command, _ := s["command"].(string)
	if !filepath.IsAbs(command) || filepath.Base(command) != "agent-ops" {
		return fmt.Errorf("agent_ops command is %v, not an absolute path of agent-ops", s["command"])
	}
	if !reflect.DeepEqual(s["args"], []any{"mcp"}) {
		return fmt.Errorf("agent_ops args are %v, not [mcp]", s["args"])
	}
	if s["timeout"] != float64(7200000) {
		return fmt.Errorf("agent_ops timeout is %v, not 7200000 milliseconds", s["timeout"])
	}
	env, _ := s["env"].(map[string]any)
	trash, _ := env["AGENT_OPS_TRASH_SCRATCH"].(string)
	if !filepath.IsAbs(trash) || filepath.Base(trash) != "trash-scratch" {
		return fmt.Errorf("agent_ops AGENT_OPS_TRASH_SCRATCH is %v, not an absolute path of trash-scratch", env["AGENT_OPS_TRASH_SCRATCH"])
	}
	for _, name := range loopVars {
		if want := "${" + name + ":-}"; env[name] != want {
			return fmt.Errorf("agent_ops %s is %v, not %s", name, env[name], want)
		}
	}
	return nil
}

// controls checks that entry accepts a right entry and refuses each
// wrong one.
func controls(c *check.Checker) {
	right := func() map[string]any {
		env := map[string]any{"AGENT_OPS_TRASH_SCRATCH": "/store/bin/trash-scratch"}
		for _, name := range loopVars {
			env[name] = "${" + name + ":-}"
		}
		return map[string]any{
			"type": "stdio", "command": "/store/bin/agent-ops", "args": []any{"mcp"},
			"timeout": float64(7200000), "env": env,
		}
	}
	if err := entry(right()); err != nil {
		c.Fatalf("the entry check refused a right entry: %v", err)
	}
	wrong := map[string]func(s, env map[string]any){
		"an http type":                   func(s, _ map[string]any) { s["type"] = "http" },
		"a relative command":             func(s, _ map[string]any) { s["command"] = "agent-ops" },
		"another program":                func(s, _ map[string]any) { s["command"] = "/store/bin/agent-pr" },
		"no mcp argument":                func(s, _ map[string]any) { s["args"] = []any{} },
		"no timeout":                     func(s, _ map[string]any) { delete(s, "timeout") },
		"a five-minute timeout":          func(s, _ map[string]any) { s["timeout"] = float64(300000) },
		"no trash-scratch":               func(_, env map[string]any) { delete(env, "AGENT_OPS_TRASH_SCRATCH") },
		"a relative trash-scratch":       func(_, env map[string]any) { env["AGENT_OPS_TRASH_SCRATCH"] = "trash-scratch" },
		"no PR_LOOP_PUSH":                func(_, env map[string]any) { delete(env, "PR_LOOP_PUSH") },
		"a fixed PR_LOOP_SESSION":        func(_, env map[string]any) { env["PR_LOOP_SESSION"] = "1" },
		"a depth with no empty default":  func(_, env map[string]any) { env["AGENT_SPAWN_DEPTH"] = "${AGENT_SPAWN_DEPTH}" },
		"another variable for the depth": func(_, env map[string]any) { env["AGENT_SPAWN_DEPTH"] = "${PR_LOOP_PUSH:-}" },
	}
	for _, name := range slices.Sorted(maps.Keys(wrong)) {
		s := right()
		wrong[name](s, s["env"].(map[string]any))
		if entry(s) == nil {
			c.Errorf("the entry check accepted an entry with %s", name)
		}
	}
}

// served starts the server as the entry names it, with the variables of
// loopVars unset as in a session outside a review loop, and checks that
// it lists the tools whose shell commands the registration replaces,
// trash_scratch among them: the server lists that one only where its
// environment names the trash-scratch binary.
func served(c *check.Checker, e any) {
	if entry(e) != nil {
		return
	}
	s := e.(map[string]any)
	env := s["env"].(map[string]any)
	trash := env["AGENT_OPS_TRASH_SCRATCH"].(string)
	if info, err := os.Stat(trash); err != nil || info.Mode().Perm()&0o111 == 0 {
		c.Errorf("AGENT_OPS_TRASH_SCRATCH names %s, which is no program: %v", trash, err)
	}
	cmd := exec.Command(s["command"].(string), "mcp")
	cmd.Env = append(os.Environ(), "HOME="+c.TempDir("", "claude-mcp-tests-"), "AGENT_OPS_TRASH_SCRATCH="+trash)
	for _, name := range loopVars {
		cmd.Env = append(cmd.Env, name+"=")
	}
	cmd.Stdin = strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	var names []string
	for line := range strings.Lines(c.Run(cmd)) {
		var reply struct {
			ID     float64
			Result struct{ Tools []struct{ Name string } }
		}
		c.Must(json.Unmarshal([]byte(line), &reply), "reading the server's reply "+line)
		if reply.ID == 2 {
			for _, tool := range reply.Result.Tools {
				names = append(names, tool.Name)
			}
		}
	}
	for _, want := range []string{"trash_scratch", "git_task_worktree", "agent_plan_log", "agent_review", "github_pr_view"} {
		if !slices.Contains(names, want) {
			c.Errorf("the server the entry starts lists no %s among its %d tools", want, len(names))
		}
	}
}
