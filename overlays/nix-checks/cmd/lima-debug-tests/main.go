// Command lima-debug-tests checks the debugging guest's rendered
// provisioning and isolation contract:
//
//	lima-debug-tests -template-json JSON -config CONFIG
//
// JSON is the template's value and CONFIG the guest's configuration. It
// then proves the check rejects both a missing tool and a host-sharing
// regression, by running it again on copies of the template with each.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	templatePath := flag.String("template-json", "", "the template's value, as JSON")
	configPath := flag.String("config", "", "the guest's configuration, JSON")
	flag.Parse()
	if *templatePath == "" || *configPath == "" {
		fmt.Fprintln(os.Stderr, "usage: lima-debug-tests -template-json JSON -config CONFIG")
		os.Exit(2)
	}
	c := &check.Checker{}
	data := c.ReadFile(*templatePath)
	// load is a fresh copy of the template, for a violation to change.
	load := func() map[string]any {
		var template map[string]any
		c.Must(json.Unmarshal([]byte(data), &template), "reading the template")
		return template
	}
	var config map[string]any
	c.Must(json.Unmarshal([]byte(c.ReadFile(*configPath)), &config), "reading the configuration")
	for _, failure := range checkGuest(load(), config) {
		c.Errorf("%s", failure)
	}

	// Prove the check rejects both a missing tool and a host-sharing
	// regression.
	violations := map[string]func(map[string]any){
		"package": func(t map[string]any) {
			first := t["provision"].([]any)[0].(map[string]any)
			first["script"] = strings.Replace(first["script"].(string), " strace ", " ", 1)
		},
		"mount": func(t map[string]any) {
			t["mounts"] = []any{map[string]any{"location": "~", "writable": true}}
		},
	}
	for _, name := range []string{"package", "mount"} {
		broken := load()
		violations[name](broken)
		if len(checkGuest(broken, config)) == 0 {
			c.Errorf("accepted deliberate %s violation", name)
		}
	}
	c.Exit("Debug guest provisioning and isolation passed; deliberate violations rejected")
}

// checkGuest returns what in template and config breaks the debugging
// guest's contract.
func checkGuest(template, config map[string]any) []string {
	var failures []string
	expect := func(ok bool, format string, args ...any) {
		if !ok {
			failures = append(failures, fmt.Sprintf(format, args...))
		}
	}
	scripts := map[string]string{}
	provision, _ := template["provision"].([]any)
	for _, p := range provision {
		step, _ := p.(map[string]any)
		mode, _ := step["mode"].(string)
		scripts[mode], _ = step["script"].(string)
	}
	system := scripts["system"]
	words := strings.Fields(system)
	for _, pkg := range []string{"strace", "bpftrace", "gdb", "delve", "lldb", "linux-tools-common"} {
		found := false
		for _, word := range words {
			found = found || word == pkg
		}
		expect(found, "debug provisioning lacks %s", pkg)
	}
	expect(strings.Contains(system, `"linux-tools-$(uname -r)"`), "perf must match the running kernel")
	for _, want := range []string{
		"%sudo ALL=(ALL:ALL) NOPASSWD: ALL",
		"visudo -cf /etc/sudoers.d/90-agent-debug",
		"mount -t tracefs tracefs /sys/kernel/tracing",
		"test -r /sys/kernel/btf/vmlinux",
		"perf version",
	} {
		expect(strings.Contains(system, want), "system provisioning lacks %q", want)
	}
	expect(strings.Contains(scripts["user"], "sudo -n true"), "user provisioning does not check sudo -n true")
	str := func(key string) string { s, _ := config[key].(string); return s }
	expect(str("instance") == "agent-debug", "instance is %v, not agent-debug", config["instance"])
	expect(str("workdir") == "src/project", "workdir is %v, not src/project", config["workdir"])
	expect(strings.HasSuffix(str("limaHome"), "/lima-debug/lima"), "limaHome %v is not .../lima-debug/lima", config["limaHome"])
	expect(strings.HasSuffix(str("outbox"), "/lima-debug-outbox"), "outbox %v is not .../lima-debug-outbox", config["outbox"])
	expect(falsy(config["quic"]) && falsy(config["shim"]), "the debugging guest has a QUIC relay %v or shim %v", config["quic"], config["shim"])
	egress, _ := config["egress"].(map[string]any)
	expect(isEmptyList(egress["quicServers"]), "egress.quicServers is %v, not []", egress["quicServers"])
	allowed, _ := egress["allow"].([]any)
	expect(len(allowed) > 0 && !slices.Contains(allowed, any("mcp.ngrok.com")), "egress.allow is %v, which is empty or holds mcp.ngrok.com, a host only the host's sandboxes need", egress["allow"])
	expect(isEmptyList(config["privateDialEndpoints"]), "privateDialEndpoints is %v, not []", config["privateDialEndpoints"])
	expect(isEmptyList(template["mounts"]) && isEmptyList(template["networks"]), "mounts %v and networks %v are not empty", template["mounts"], template["networks"])
	expect(template["plain"] == true, "plain is %v, not true", template["plain"])
	for key, want := range map[string]any{
		"ssh":          map[string]any{"loadDotSSHPubKeys": false, "forwardAgent": false, "forwardX11": false},
		"hostResolver": map[string]any{"enabled": false},
		"portForwards": []any{map[string]any{"guestIP": "0.0.0.0", "guestPortRange": []any{1.0, 65535.0}, "proto": "any", "ignore": true}},
	} {
		expect(reflect.DeepEqual(template[key], want), "%s is %v, not %v", key, template[key], want)
	}
	_, hasCA := template["caCerts"]
	expect(!hasCA, "the debugging guest trusts a CA: %v", template["caCerts"])
	expect(!strings.Contains(system, "ngrok-agent") && !strings.Contains(system, "lima-udp-shim"), "the debugging guest provisions ngrok-agent or lima-udp-shim")
	for mode, script := range scripts {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			failures = append(failures, fmt.Sprintf("the %s script does not parse: %v\n%s", mode, err, out))
		}
	}
	return failures
}

// falsy is what Python reads as false: absent, null, false, "", 0 or an
// empty list or object.
func falsy(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case bool:
		return !v
	case string:
		return v == ""
	case float64:
		return v == 0
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// isEmptyList reports whether v is an empty JSON list.
func isEmptyList(v any) bool {
	list, ok := v.([]any)
	return ok && len(list) == 0
}
