// Command codex-otel-tests runs the codexOtel activation in a temporary
// home and checks that Codex's [otel] table sends metrics alone to the
// collector, with logs, traces and prompt and response content off, keeps
// the settings it does not own, overwrites a stale setting it owns, does
// the same when run again, and changes nothing in a dry run:
//
//	codex-otel-tests -activation FILE -url URL
//
// FILE holds the activation's text, which runs in bash, and URL is the
// collector's.
package main

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/BurntSushi/toml"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	activationPath := flag.String("activation", "", "a file holding the codexOtel activation's text")
	url := flag.String("url", "", "the collector's URL")
	flag.Parse()
	if *activationPath == "" || *url == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-otel-tests -activation FILE -url URL")
		os.Exit(2)
	}
	// Written out here, not read from the module, so a changed key fails.
	expected := map[string]any{
		"exporter":            "none",
		"trace_exporter":      "none",
		"log_user_prompt":     false,
		"log_agent_responses": false,
		"metrics_exporter": map[string]any{"otlp-http": map[string]any{
			"endpoint": *url + "/v1/metrics", "protocol": "binary",
		}},
	}
	c := &check.Checker{}
	activation := c.ReadFile(*activationPath)
	home := c.TempDir("", "codex-otel-tests-")
	configFile := filepath.Join(home, ".codex/config.toml")
	c.Must(os.Mkdir(filepath.Dir(configFile), 0o755), "making .codex")
	// A stale true from an earlier config must be overwritten.
	const original = "model = \"keep-me\"\n\n[otel]\nlog_agent_responses = true\nenvironment = \"keep-me\"\n"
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
	for run := range 2 {
		activate("")
		config := map[string]any{}
		_, err := toml.Decode(c.ReadFile(configFile), &config)
		c.Must(err, "reading config.toml")
		otel, _ := config["otel"].(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(expected)) {
			if !reflect.DeepEqual(otel[key], expected[key]) {
				c.Errorf("run %d: otel.%s is %v, not %v", run+1, key, otel[key], expected[key])
			}
		}
		if otel["environment"] != "keep-me" {
			c.Errorf("run %d: activation changed otel.environment, a setting it does not own: %v", run+1, otel)
		}
		if config["model"] != "keep-me" {
			c.Errorf("run %d: activation changed model, a setting it does not own: %v", run+1, config)
		}
	}
	c.Exit("Codex [otel]: metrics only to the collector, logs, traces and content off, preserved settings, repeat and dry run passed")
}
