// Command codex-statusline-tests runs the codexStatusLine activation in a
// temporary home and checks that it writes exactly the footer's status line
// items into Codex's config.toml, keeps the settings it does not own, does
// the same when run again, and changes nothing in a dry run:
//
//	codex-statusline-tests -activation FILE
//
// FILE holds the activation's text, which runs in bash.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"

	"github.com/BurntSushi/toml"

	"github.com/wesnel/nix-checks/internal/check"
)

// expected is written out here, not read from the module, so dropping an
// item fails.
var expected = []any{"model-with-reasoning", "current-dir", "context-used", "five-hour-limit", "weekly-limit"}

func main() {
	activationPath := flag.String("activation", "", "a file holding the codexStatusLine activation's text")
	flag.Parse()
	if *activationPath == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-statusline-tests -activation FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
	activation := c.ReadFile(*activationPath)
	home := c.TempDir("", "codex-statusline-tests-")
	configFile := filepath.Join(home, ".codex/config.toml")
	c.Must(os.Mkdir(filepath.Dir(configFile), 0o755), "making .codex")
	const original = "model = \"keep-me\"\n\n[tui]\ntheme = \"dark\"\n\n[tui.notifications]\nenabled = true\n"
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
		tui, _ := config["tui"].(map[string]any)
		if !reflect.DeepEqual(tui["status_line"], expected) {
			c.Errorf("run %d: tui.status_line is %v, not %v", run+1, tui["status_line"], expected)
		}
		if config["model"] != "keep-me" {
			c.Errorf("run %d: activation changed model, a setting it does not own: %v", run+1, config)
		}
		if tui["theme"] != "dark" {
			c.Errorf("run %d: activation changed tui.theme, a setting it does not own: %v", run+1, config)
		}
		if !reflect.DeepEqual(tui["notifications"], map[string]any{"enabled": true}) {
			c.Errorf("run %d: activation changed tui.notifications, a table it does not own: %v", run+1, config)
		}
	}
	c.Exit("Footer status line: exact items, preserved settings, repeat and dry run passed")
}
