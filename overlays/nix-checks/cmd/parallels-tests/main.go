// Command parallels-tests checks the ngrok Mac's local MCP servers as
// mcp-proxy serves them and the clients register them: the Parallels,
// Lima and debugging servers' commands, arguments and tool filters, against
// the guard's inventory; lima-mcp started with each rendered configuration;
// none of them on the devbox; and the Codex and Claude Code registrations
// the activations write, with native approval, kept settings, dry runs and
// repeats.
//
//	parallels-tests -serve SERVE -inventory MCP_JSON -binary PDFM_MCP -devbox-endpoints JSON
//	  -agent-config CONFIG -codex-activation FILE -claude-activation FILE
//
// SERVE is the script mcp-proxy's launchd agent runs, which names its
// -config; JSON is the devbox's endpoints; CONFIG is agent-tools'
// config.json; each FILE is an activation's text, which runs in bash.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/wesnel/nix-checks/internal/check"
)

type inputs struct {
	serve, inventory, binary, devboxEndpoints, agentConfig, codexActivation, claudeActivation string
}

func main() {
	var in inputs
	flag.StringVar(&in.serve, "serve", "", "the script mcp-proxy's launchd agent runs")
	flag.StringVar(&in.inventory, "inventory", "", "the guard's MCP inventory, mcp.json")
	flag.StringVar(&in.binary, "binary", "", "the packaged pdfm-mcp")
	flag.StringVar(&in.devboxEndpoints, "devbox-endpoints", "", "the devbox's mcp-proxy endpoints, as JSON")
	flag.StringVar(&in.agentConfig, "agent-config", "", "agent-tools' config.json")
	flag.StringVar(&in.codexActivation, "codex-activation", "", "a file holding the codexMcpServers activation's text")
	flag.StringVar(&in.claudeActivation, "claude-activation", "", "a file holding the claudeMcpServers activation's text")
	flag.Parse()
	if slices.Contains([]string{in.serve, in.inventory, in.binary, in.devboxEndpoints, in.agentConfig, in.codexActivation, in.claudeActivation}, "") {
		fmt.Fprintln(os.Stderr, "usage: parallels-tests -serve SERVE -inventory MCP_JSON -binary PDFM_MCP -devbox-endpoints JSON -agent-config CONFIG -codex-activation FILE -claude-activation FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
	t := tests{c: c, in: in}
	t.servers()
	t.registration()
	c.Exit("Parallels proxy and client registration passed")
}

type tests struct {
	c         *check.Checker
	in        inputs
	inventory map[string]any
}

// expect fails the check, saying what failed, where ok is false.
func (t *tests) expect(ok bool, format string, args ...any) {
	if !ok {
		t.c.Errorf(format, args...)
	}
}

func (t *tests) readJSON(path string) any {
	var v any
	t.c.Must(json.Unmarshal([]byte(t.c.ReadFile(path)), &v), "reading "+path)
	return v
}

// get is the value at keys in nested maps, or nil.
func get(v any, keys ...string) any {
	for _, k := range keys {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func strs(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, item := range list {
		out = append(out, str(item))
	}
	return out
}

func index(v any, i int) string {
	list := strs(v)
	if i < len(list) {
		return list[i]
	}
	return ""
}

func number(v any) float64 {
	switch n := v.(type) {
	case int64:
		return float64(n)
	case float64:
		return n
	}
	return 0
}

func anyList(names []string) []any {
	out := []any{}
	for _, name := range names {
		out = append(out, name)
	}
	return out
}

func filter(names []string) map[string]any {
	return map[string]any{"mode": "allow", "list": anyList(names)}
}

func sameSet(a, b []string) bool {
	return reflect.DeepEqual(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func has(v any, key string) bool {
	switch c := v.(type) {
	case map[string]any:
		_, ok := c[key]
		return ok
	case []any:
		return slices.Contains(c, any(key))
	}
	return false
}

// servers checks the servers mcp-proxy serves, against the inventory.
func (t *tests) servers() {
	c := t.c
	m := regexp.MustCompile(`-config (\S+)`).FindStringSubmatch(c.ReadFile(t.in.serve))
	if m == nil {
		c.Fatalf("%s names no -config", t.in.serve)
	}
	config := t.readJSON(m[1])
	proxy := get(config, "mcpServers", "parallels")
	lima := get(config, "mcpServers", "lima")
	debug := get(config, "mcpServers", "debug")
	t.inventory, _ = t.readJSON(t.in.inventory).(map[string]any)

	linear := t.inventory["linear"]
	linearAllowed := slices.Concat(strs(get(linear, "reads")), strs(get(linear, "confirms")))
	linearFilter := get(config, "mcpServers", "linear", "options", "toolFilter")
	t.expect(reflect.DeepEqual(linearFilter, filter(linearAllowed)), "Linear's proxy filter must allow exactly the catalogued reads and confirmed writes")

	debugInventory := t.inventory["debug"]
	debugReads := strs(get(debugInventory, "reads"))
	debugAllowed := slices.Concat(debugReads, strs(get(debugInventory, "confirms")), strs(get(debugInventory, "preapprovedWrites")))
	t.expect(sameSet(debugAllowed, []string{
		"lima_dev_status", "lima_dev_job_result", "lima_dev_start", "lima_dev_stop",
		"lima_dev_exec_start", "lima_dev_import", "lima_dev_job_cancel",
	}), "the inventory allows the debugging server %v", debugAllowed)
	t.expect(slices.Equal(debugReads, []string{"lima_dev_status", "lima_dev_job_result"}), "the debugging server's reads are %v", debugReads)
	t.expect(len(strs(get(debugInventory, "confirms"))) == 0, "the debugging server has confirms: %v", get(debugInventory, "confirms"))
	t.expect(reflect.DeepEqual(get(debug, "options", "toolFilter"), filter(debugAllowed)), "the debugging server's tool filter is %v, not the inventory's %v", get(debug, "options", "toolFilter"), debugAllowed)
	t.expect(str(get(debug, "transportType")) == "stdio" && strings.HasSuffix(str(get(debug, "command")), "/bin/lima-mcp"), "the debugging server is not lima-mcp over stdio: %v", debug)
	t.expect(index(get(debug, "args"), 0) == "--config" && strings.HasSuffix(index(get(debug, "args"), 1), "-lima-debug.json"), "the debugging server's arguments are %v", get(debug, "args"))
	t.expect(index(get(debug, "args"), 1) != index(get(lima, "args"), 1), "the debugging and development servers share the configuration %s", index(get(debug, "args"), 1))
	debugConfig := t.readJSON(index(get(debug, "args"), 1))
	devConfig := t.readJSON(index(get(lima, "args"), 1))
	t.expect(get(debugConfig, "limaHome") != get(devConfig, "limaHome"), "the debugging and development guests share the Lima home %v", get(debugConfig, "limaHome"))
	t.expect(get(debugConfig, "outbox") != get(devConfig, "outbox"), "the debugging and development guests share the outbox %v", get(debugConfig, "outbox"))
	denied := strs(get(debugConfig, "deniedReads"))
	t.expect(slices.Contains(denied, str(get(debugConfig, "limaHome"))), "the debugging guest's reads do not deny its own Lima home: %v", denied)
	t.expect(slices.Contains(denied, str(get(devConfig, "limaHome"))), "the debugging guest's reads do not deny the development Lima home: %v", denied)

	t.expect(str(get(lima, "transportType")) == "stdio", "the Lima server's transport is %v, not stdio", get(lima, "transportType"))
	t.expect(strings.HasSuffix(str(get(lima, "command")), "/bin/lima-mcp"), "the Lima server's command is %v, not lima-mcp", get(lima, "command"))
	limaInventory := t.inventory["lima"]
	limaReads, limaConfirms := strs(get(limaInventory, "reads")), strs(get(limaInventory, "confirms"))
	t.expect(slices.Contains(limaConfirms, "lima_dev_exec_start") && slices.Contains(limaReads, "lima_dev_status"), "the inventory's Lima reads %v and confirms %v", limaReads, limaConfirms)
	t.expect(reflect.DeepEqual(get(lima, "options", "toolFilter"), filter(slices.Concat(limaReads, limaConfirms))), "the Lima server's tool filter is %v, not the inventory's", get(lima, "options", "toolFilter"))
	// The ngrok Mac serves the managed VM, whose configuration lima-mcp
	// parses at start, exiting on an invalid one.
	t.expect(index(get(lima, "args"), 0) == "--config" && strings.HasSuffix(index(get(lima, "args"), 1), "-lima-dev.json"), "the Lima server's arguments are %v", get(lima, "args"))

	tools := t.limaTools(lima)
	t.expect(slices.Equal(tools, strs(get(lima, "options", "toolFilter", "list"))), "lima-mcp lists %v, not the filter's %v", tools, strs(get(lima, "options", "toolFilter", "list")))
	// The debug configuration is accepted by the real managed runtime. The
	// proxy's reviewed filter keeps generic instance operations unexposed.
	tools = t.limaTools(debug)
	for _, name := range debugAllowed {
		t.expect(slices.Contains(tools, name), "lima-mcp with the debugging configuration lacks %s: %v", name, tools)
	}

	parallels := t.inventory["parallels"]
	allowed := slices.Concat(strs(get(parallels, "reads")), strs(get(parallels, "confirms")))
	t.expect(str(get(proxy, "transportType")) == "stdio", "the Parallels server's transport is %v, not stdio", get(proxy, "transportType"))
	t.expect(str(get(proxy, "command")) == t.in.binary, "the Parallels server's command is %v, not %s", get(proxy, "command"), t.in.binary)
	t.expect(slices.Equal(strs(get(proxy, "args")), []string{"--allow-tools", strings.Join(allowed, ",")}), "the Parallels server's arguments are %v", get(proxy, "args"))
	t.expect(reflect.DeepEqual(get(proxy, "options", "toolFilter"), filter(allowed)), "the Parallels server's tool filter is %v, not the inventory's %v", get(proxy, "options", "toolFilter"), allowed)
	t.expect(str(get(proxy, "env", "PDFM_MCP_TELEMETRY_DISABLED")) == "true", "the Parallels server's telemetry is not disabled: %v", get(proxy, "env"))
	t.expect(slices.Contains(strings.Split(str(get(proxy, "env", "PATH")), ":"), "/usr/local/bin"), "the Parallels server's PATH lacks /usr/local/bin: %v", get(proxy, "env", "PATH"))
	t.expect(str(get(proxy, "timeout")) == "6m", "the Parallels server's timeout is %v, not 6m", get(proxy, "timeout"))

	var devbox any
	c.Must(json.Unmarshal([]byte(t.in.devboxEndpoints), &devbox), "reading the devbox's endpoints")
	for _, name := range []string{"parallels", "lima", "debug"} {
		t.expect(!has(devbox, name), "the devbox serves %s", name)
	}
	agentProxy := get(t.readJSON(t.in.agentConfig), "mcpProxy")
	t.expect(slices.Equal(strs(get(agentProxy, "localServers")), []string{"debug", "lima", "parallels"}), "agent-tools' local servers are %v", get(agentProxy, "localServers"))
	t.expect(str(get(agentProxy, "endpoints", "parallels")) == "/parallels/mcp", "agent-tools' Parallels endpoint is %v", get(agentProxy, "endpoints", "parallels"))
}

// limaTools starts the lima-mcp server, as the proxy would, and returns
// the tools it lists after an initialize it answers at protocol
// 2025-06-18.
func (t *tests) limaTools(server any) []string {
	c := t.c
	cmd := exec.Command(str(get(server, "command")), strs(get(server, "args"))...)
	cmd.Stdin = strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	out := c.Run(cmd)
	// The replies may come in either order: lima-mcp answers concurrently.
	replies := map[float64]any{}
	for line := range strings.Lines(out) {
		var reply any
		c.Must(json.Unmarshal([]byte(line), &reply), "reading lima-mcp's reply "+line)
		replies[number(get(reply, "id"))] = reply
	}
	t.expect(str(get(replies[1], "result", "protocolVersion")) == "2025-06-18", "lima-mcp answered initialize with %v", replies[1])
	var names []string
	list, _ := get(replies[2], "result", "tools").([]any)
	for _, tool := range list {
		names = append(names, str(get(tool, "name")))
	}
	return names
}

// registration runs the client activations in a temporary home and checks
// what they register.
func (t *tests) registration() {
	c := t.c
	home := c.TempDir("", "parallels-tests-")
	c.Must(os.Mkdir(filepath.Join(home, ".codex"), 0o755), "making .codex")
	codex := filepath.Join(home, ".codex/config.toml")
	claude := filepath.Join(home, ".claude.json")
	c.WriteFile(codex, "[mcp_servers.keep]\ncommand = \"keep\"\n"+
		"[mcp_servers.linear]\ndefault_tools_approval_mode = \"approve\"\n"+
		"[mcp_servers.linear.tools.UpdateIssue]\napproval_mode = \"approve\"\n"+
		"[mcp_servers.parallels.tools.parallels_vm_exec]\napproval_mode = \"approve\"\n"+
		"[mcp_servers.lima.tools.lima_exec]\napproval_mode = \"approve\"\n"+
		"[mcp_servers.debug.tools.lima_stop]\napproval_mode = \"approve\"\n", 0o644)
	c.WriteFile(claude, `{"mcpServers": {"keep": {"command": "keep"}}}`, 0o644)
	files := func() string { return c.ReadFile(codex) + "\x00" + c.ReadFile(claude) }
	activate := func(dryRun bool) {
		for _, script := range []string{t.in.codexActivation, t.in.claudeActivation} {
			cmd := exec.Command("bash", "-e", script)
			cmd.Env = append(os.Environ(), "HOME="+home)
			if dryRun {
				cmd.Env = append(cmd.Env, "DRY_RUN=1")
			}
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			c.Must(cmd.Run(), "running "+script)
		}
	}

	before := files()
	activate(true)
	if files() != before {
		c.Fatalf("dry run changed client files")
	}
	activate(false)
	var codexConfig map[string]any
	_, err := toml.Decode(c.ReadFile(codex), &codexConfig)
	c.Must(err, "reading config.toml")
	codexServers := codexConfig["mcp_servers"]
	claudeServers := get(t.readJSON(claude), "mcpServers")
	t.approvals(codexServers)

	limaServer := get(codexServers, "lima")
	t.expect(str(get(limaServer, "default_tools_approval_mode")) == "prompt", "Codex's Lima approval mode is %v, not prompt", get(limaServer, "default_tools_approval_mode"))
	t.expect(str(get(limaServer, "url")) == "http://127.0.0.1:6290/lima/mcp", "Codex's Lima URL is %v", get(limaServer, "url"))
	t.expect(number(get(limaServer, "tool_timeout_sec")) > 300, "Codex's Lima tool timeout is %v, not over 300", get(limaServer, "tool_timeout_sec"))

	debugServer := get(codexServers, "debug")
	t.expect(str(get(debugServer, "default_tools_approval_mode")) == "prompt", "Codex's debugging approval mode is %v, not prompt", get(debugServer, "default_tools_approval_mode"))
	t.expect(number(get(debugServer, "tool_timeout_sec")) > 300, "Codex's debugging tool timeout is %v, not over 300", get(debugServer, "tool_timeout_sec"))
	t.expect(str(get(debugServer, "url")) == "http://127.0.0.1:6290/debug/mcp", "Codex's debugging URL is %v", get(debugServer, "url"))
	t.expect(get(claudeServers, "debug", "url") == get(debugServer, "url"), "Claude Code's debugging URL %v is not Codex's %v", get(claudeServers, "debug", "url"), get(debugServer, "url"))

	entry := get(codexServers, "parallels")
	t.expect(str(get(entry, "default_tools_approval_mode")) == "prompt", "native approval is not prompt: %v", get(entry, "default_tools_approval_mode"))
	t.expect(number(get(entry, "tool_timeout_sec")) > 360, "Codex's Parallels tool timeout is %v, not over 360", get(entry, "tool_timeout_sec"))
	t.expect(str(get(entry, "url")) == "http://127.0.0.1:6290/parallels/mcp", "Codex's Parallels URL is %v", get(entry, "url"))
	t.expect(str(get(entry, "http_headers_helper")) != "", "Codex's Parallels entry has no http_headers_helper")
	t.expect(get(claudeServers, "parallels", "url") == get(entry, "url"), "Claude Code's Parallels URL %v is not Codex's %v", get(claudeServers, "parallels", "url"), get(entry, "url"))
	t.expect(str(get(claudeServers, "parallels", "type")) == "http", "Claude Code's Parallels type is %v, not http", get(claudeServers, "parallels", "type"))
	t.expect(get(claudeServers, "parallels", "headersHelper") == get(entry, "http_headers_helper"), "Claude Code's Parallels headersHelper %v is not Codex's %v", get(claudeServers, "parallels", "headersHelper"), get(entry, "http_headers_helper"))
	keep := map[string]any{"command": "keep"}
	t.expect(reflect.DeepEqual(get(codexServers, "keep"), keep) && reflect.DeepEqual(get(claudeServers, "keep"), keep), "registration changed a server it does not own: Codex %v, Claude Code %v", get(codexServers, "keep"), get(claudeServers, "keep"))

	before = files()
	activate(false)
	if files() != before {
		c.Fatalf("registration is not idempotent")
	}
}

// nativeApprovals checks the complete override map, so unknown tools and
// confirmed writes cannot inherit a stale approval from an earlier activation.
func nativeApprovals(server, inventory any) bool {
	if get(server, "default_tools_approval_mode") != "prompt" {
		return false
	}
	approved := map[string]any{}
	for _, name := range slices.Concat(strs(get(inventory, "reads")), strs(get(inventory, "preapprovedWrites"))) {
		approved[name] = map[string]any{"approval_mode": "approve"}
	}
	return reflect.DeepEqual(get(server, "tools"), approved)
}

func (t *tests) approvals(servers any) {
	for _, name := range []string{"linear", "parallels", "lima", "debug", "buildkite", "notion", "hex", "datadog"} {
		_, present := get(servers, name).(map[string]any)
		t.expect(present, "Codex is missing ngrok's configured %s server", name)
	}
	for name, inventory := range t.inventory {
		server, ok := get(servers, name).(map[string]any)
		if !ok {
			continue
		}
		t.expect(nativeApprovals(server, inventory), "%s approvals must contain exactly its catalogued reads and authorized writes with a prompt default", name)
		broken := maps.Clone(server)
		broken["default_tools_approval_mode"] = "approve"
		t.expect(!nativeApprovals(broken, inventory), "%s check accepted an approve default", name)
		broken["default_tools_approval_mode"] = "prompt"
		actual, _ := server["tools"].(map[string]any)
		for _, tool := range slices.Concat([]string{"unknown_future_tool"}, strs(get(inventory, "confirms")), strs(get(inventory, "refuses"))) {
			overrides := maps.Clone(actual)
			if overrides == nil {
				overrides = map[string]any{}
			}
			overrides[tool] = map[string]any{"approval_mode": "approve"}
			broken["tools"] = overrides
			t.expect(!nativeApprovals(broken, inventory), "%s check accepted preapproved %s", name, tool)
		}
		for _, tool := range strs(get(inventory, "reads")) {
			overrides := maps.Clone(actual)
			delete(overrides, tool)
			broken["tools"] = overrides
			t.expect(!nativeApprovals(broken, inventory), "%s check accepted missing read %s", name, tool)
		}
	}
	for _, tool := range []string{"RetrieveEntities", "SearchEntities", "SearchDocumentation"} {
		t.expect(get(servers, "linear", "tools", tool, "approval_mode") == "approve", "Linear read %s is not preapproved", tool)
	}
	t.expect(get(servers, "linear", "tools", "UpdateIssue") == nil, "Linear writes must still prompt")
	t.expect(!slices.Contains(strs(get(t.inventory["lima"], "reads")), "lima_dev_job_cancel"), "Lima cancellation is a write, not a read")
	t.expect(get(servers, "lima", "tools", "lima_dev_job_cancel") == nil, "ordinary Lima cancellation must still prompt")
	t.expect(get(servers, "debug", "tools", "lima_dev_job_cancel", "approval_mode") == "approve", "debug cancellation lost its explicit authorization")
}
