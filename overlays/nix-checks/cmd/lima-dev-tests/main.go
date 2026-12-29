// Command lima-dev-tests checks the managed Lima VM's rendered template and
// configuration:
//
//	lima-dev-tests -template TEMPLATE -template-json JSON -config CONFIG \
//	  -guard-config GUARD_CONFIG -limactl LIMACTL
//
// TEMPLATE is the rendered YAML template, which limactl validates, and
// JSON the value it was rendered from, as JSON, which the assertions read.
// flake.nix's lima-dev-template check runs it with the ngrok Mac's
// template, configuration and pinned limactl. It asserts what the VM's
// isolation rests on, so that a change to the template or its options that
// loosens one fails here: no mounts, networks, forwards or host resolver,
// plain mode, the broker CA at its fixed path, a pinned image, the guest's
// proxy and private-dial names pointing only at the relays, a guard beside
// the store firmware, and an import's store git and outbox outside the
// Lima home.
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	templatePath := flag.String("template", "", "the rendered YAML template")
	templateJSON := flag.String("template-json", "", "the template's value, as JSON")
	configPath := flag.String("config", "", "the instance's configuration, JSON")
	guardConfigPath := flag.String("guard-config", "", "the guard's configuration, JSON")
	limactl := flag.String("limactl", "", "the pinned limactl")
	flag.Parse()
	if *templatePath == "" || *templateJSON == "" || *configPath == "" || *guardConfigPath == "" || *limactl == "" {
		fmt.Fprintln(os.Stderr, "usage: lima-dev-tests -template TEMPLATE -template-json JSON -config CONFIG -guard-config GUARD_CONFIG -limactl LIMACTL")
		os.Exit(2)
	}
	c := &check.Checker{}
	var template, config, guardConfig map[string]any
	c.Must(json.Unmarshal([]byte(c.ReadFile(*templateJSON)), &template), "reading the template")
	c.Must(json.Unmarshal([]byte(c.ReadFile(*configPath)), &config), "reading the configuration")
	expect := func(ok bool, format string, args ...any) {
		if !ok {
			c.Errorf(format, args...)
		}
	}

	// Lima itself accepts the template.
	home := os.Getenv("TMPDIR")
	if home == "" {
		home = os.TempDir()
	}
	validate := exec.Command(*limactl, "validate", *templatePath)
	validate.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	c.Run(validate)

	// Every top-level key is one reviewed here: a new one (additionalDisks,
	// env, firmware, rosetta, ...) fails until it is.
	keys := []string{"vmType", "arch", "plain", "cpus", "memory", "disk", "images", "mounts", "networks", "ssh",
		"hostResolver", "portForwards", "propagateProxyEnv", "containerd", "upgradePackages", "video",
		"caCerts", "provision"}
	slices.Sort(keys)
	got := slices.Sorted(maps.Keys(template))
	expect(slices.Equal(got, keys), "the template's keys are %v, not %v", got, keys)
	expect(template["vmType"] == "qemu" && template["arch"] == "aarch64", "vmType %v and arch %v, not qemu and aarch64", template["vmType"], template["arch"])
	expect(template["plain"] == true, "plain is %v, not true", template["plain"])
	expect(isEmptyList(template["mounts"]) && isEmptyList(template["networks"]), "mounts %v and networks %v are not empty", template["mounts"], template["networks"])
	equal := func(key string, want any) {
		expect(reflect.DeepEqual(template[key], want), "%s is %v, not %v", key, template[key], want)
	}
	equal("ssh", map[string]any{"loadDotSSHPubKeys": false, "forwardAgent": false, "forwardX11": false})
	equal("hostResolver", map[string]any{"enabled": false})
	equal("portForwards", []any{map[string]any{"guestIP": "0.0.0.0", "guestPortRange": []any{1.0, 65535.0}, "proto": "any", "ignore": true}})
	equal("propagateProxyEnv", false)
	equal("containerd", map[string]any{"system": false, "user": false})
	equal("video", map[string]any{"display": "none"})
	equal("caCerts", map[string]any{"files": []any{str(config, "limaHome") + "/_mcp/ca.pem"}})
	images, _ := template["images"].([]any)
	for _, image := range images {
		i, _ := image.(map[string]any)
		expect(strings.HasPrefix(str(i, "location"), "https://"), "an image is not fetched over HTTPS: %v", image)
		digest := str(i, "digest")
		expect(strings.HasPrefix(digest, "sha256:") && len(digest) == 71, "an image has no SHA-256 digest: %v", image)
	}

	provision, _ := template["provision"].([]any)
	var system, user []string
	modes := map[string]bool{}
	for _, p := range provision {
		step, _ := p.(map[string]any)
		mode := str(step, "mode")
		modes[mode] = true
		switch mode {
		case "system":
			system = append(system, str(step, "script"))
		case "user":
			user = append(user, str(step, "script"))
		}
	}
	expect(len(system) == 1, "%d system provisioning scripts, not 1", len(system))
	delete(modes, "system")
	delete(modes, "user")
	expect(len(modes) == 0, "provisioning modes other than system and user: %v", slices.Sorted(maps.Keys(modes)))
	script := strings.Join(system, "\n")
	proxy := "http://" + str(config, "connect")
	expect(strings.Contains(script, "https_proxy="+proxy+"\n") && strings.Contains(script, `Acquire::https::Proxy "`+proxy+`";`),
		"the guest's proxy is not %s for both the environment and apt", proxy)
	// Each private-dial server resolves to the guest's shim, and the shim
	// reaches only the QUIC relay.
	egress, _ := config["egress"].(map[string]any)
	servers, _ := egress["quicServers"].([]any)
	expect(len(servers) > 0, "the configuration names no QUIC servers")
	for _, server := range servers {
		expect(strings.Contains(script, fmt.Sprintf("echo '127.0.1.1 %v'", server)), "the private-dial server %v does not resolve to the shim", server)
	}
	expect(strings.Contains(script, "-listen 127.0.1.1:443 -connect "+str(config, "quic")+"\n"), "the shim does not reach only the QUIC relay %s", str(config, "quic"))
	expect(strings.Contains(script, `"private_endpoint_server_transport":"h3"`), "the agent's private-dial transport is not h3")
	expect(strings.Contains(script, `"private_endpoint_server_url":"us.h2.connect-endpoint.ngrok.com:443"`), "the agent's private-dial server is not us.h2.connect-endpoint.ngrok.com:443")

	// The relays' addresses are the ones the guard forwards.
	expect(config["connect"] == "192.168.5.100:3128" && config["quic"] == "192.168.5.101:443",
		"the relays are %v and %v, not 192.168.5.100:3128 and 192.168.5.101:443", config["connect"], config["quic"])
	expect(config["template"] == *templatePath, "the configuration's template is %v, not %s", config["template"], *templatePath)
	// Guest commands run in the configured workdir, which provisioning makes.
	expect(len(user) == 1 && strings.Contains(strings.Join(user, ""), `mkdir -p "$HOME/`+str(config, "workdir")+`"`),
		"the user provisioning does not make the workdir %v: %v", config["workdir"], user)
	allowed, ok := egress["allow"].([]any)
	expect(ok, "egress.allow is %v, not a list of hosts", egress["allow"])
	for _, host := range allowed {
		h, ok := host.(string)
		expect(ok, "egress.allow holds %v, not a host", host)
		expect(strings.TrimPrefix(h, "*.") != "connect-endpoint.ngrok.com" && !strings.HasSuffix(h, ".connect-endpoint.ngrok.com"),
			"the egress allows the connect endpoint %s, which the guard must deny", h)
		expect(h != "mcp.ngrok.com", "the egress allows %s, which only the host's sandboxes need", h)
	}

	// An import checks bundles with the store's git, from an outbox outside
	// the Lima home, which sessions may not read.
	git := str(config, "git")
	expect(strings.HasPrefix(git, "/nix/store/") && filepath.Base(git) == "git", "git is %s, not the store's git", git)
	if info, err := os.Stat(git); err != nil || !info.Mode().IsRegular() {
		c.Errorf("git %s is not a file: %v", git, err)
	}
	outbox := str(config, "outbox")
	expect(strings.HasPrefix(outbox, str(config, "home")+"/") && path.Clean(outbox) == outbox, "the outbox %s is not a clean path under the home", outbox)
	expect(!strings.HasPrefix(outbox+"/", str(config, "limaHome")+"/"), "the outbox %s is in the Lima home", outbox)

	// Lima finds the firmware beside the guard, and the guard runs
	// lima-mcp's qemu-guard with its own configuration from the store,
	// never one in the Lima home, which QEMU and lima-mcp write.
	guard := str(config, "guard")
	expect(filepath.Base(guard) == "qemu-system-aarch64", "the guard %s is not qemu-system-aarch64", guard)
	firmware := filepath.Join(filepath.Dir(filepath.Dir(guard)), "share/qemu/edk2-aarch64-code.fd")
	if info, err := os.Stat(firmware); err != nil || !info.Mode().IsRegular() {
		c.Errorf("no firmware beside the guard at %s: %v", firmware, err)
	}
	expect(strings.HasPrefix(*guardConfigPath, "/nix/store/"), "the guard's configuration %s is not in the store", *guardConfigPath)
	guardBytes := []byte(c.ReadFile(guard))
	expect(bytes.Contains(guardBytes, []byte("qemu-guard --config "+*guardConfigPath+" --")), "the guard does not run qemu-guard --config %s", *guardConfigPath)
	expect(!bytes.Contains(guardBytes, []byte("_mcp/config.json")), "the guard names _mcp/config.json in the Lima home")
	// The guard's configuration is the configuration's guard part, naming
	// no guard.
	c.Must(json.Unmarshal([]byte(c.ReadFile(*guardConfigPath)), &guardConfig), "reading the guard's configuration")
	guardKeys := slices.Sorted(maps.Keys(guardConfig))
	wantKeys := []string{"connect", "deniedReads", "home", "instance", "limaHome", "qemu", "quic"}
	expect(slices.Equal(guardKeys, wantKeys), "the guard's configuration has keys %v, not %v", guardKeys, wantKeys)
	for key, value := range guardConfig {
		expect(reflect.DeepEqual(config[key], value), "the guard's %s is %v, the configuration's %v", key, value, config[key])
	}
	qemu := str(guardConfig, "qemu")
	expect(strings.HasPrefix(qemu, "/nix/store/") && strings.HasSuffix(qemu, "/bin/qemu-system-aarch64"), "the guard's qemu %s is not the store's", qemu)
	// The shim is a Linux arm64 executable: ELF, machine 183 (AArch64).
	shim := []byte(c.ReadFile(str(config, "shim")))
	expect(len(shim) >= 20 && bytes.Equal(shim[:4], []byte("\x7fELF")) && binary.LittleEndian.Uint16(shim[18:20]) == 183,
		"the shim is not an AArch64 ELF executable: %q", shim[:min(len(shim), 20)])
	c.Exit("Lima template and configuration passed")
}

// str is m[key] where it is a string, else "".
func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// isEmptyList reports whether v is an empty JSON list.
func isEmptyList(v any) bool {
	list, ok := v.([]any)
	return ok && len(list) == 0
}
