// Command plan-activation-tests checks that the plans' activation and the
// watcher's runner defer agent-plan's init and sync until the notes key is
// readable, and that the runner syncs after a failed init and keeps its
// status:
//
//	plan-activation-tests -activation FILE -runner RUNNER -agent-plan AGENT_PLAN -notes-key KEY -fixture-agent FIXTURE
//
// FILE holds the activation's text and RUNNER is the watcher's runner; the
// copies it runs call FIXTURE, which logs its arguments in PLAN_TEST_LOG
// and exits PLAN_INIT_EXIT from init, in place of AGENT_PLAN, and look for
// a key of their own in place of KEY. The activation runs in bash, as Home
// Manager runs it.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

// activationShell sources the activation ($1) in bash as Home Manager's
// activation does: run --quiet drops stdout and keeps stderr, which is what
// the operator sees of the runner at a switch, and warnEcho's warnings go
// to the file $2.
const activationShell = `set -euo pipefail
activation=$1 warnings=$2
shift 2
run() {
  if [[ "${1-}" == --quiet ]]; then
    shift
    "$@" >/dev/null
  else
    "$@"
  fi
}
warnEcho() { printf '%s\n' "$*" >>"$warnings"; }
source "$activation"
`

func main() {
	activationPath := flag.String("activation", "", "a file holding the activation's text")
	runnerPath := flag.String("runner", "", "the watcher's runner")
	agentPlan := flag.String("agent-plan", "", "the agent-plan the runner calls")
	notesKey := flag.String("notes-key", "", "the notes key the runner waits for")
	fixtureAgent := flag.String("fixture-agent", "", "the agent-plan fixture to call in its place")
	flag.Parse()
	if *activationPath == "" || *runnerPath == "" || *agentPlan == "" || *notesKey == "" || *fixtureAgent == "" {
		fmt.Fprintln(os.Stderr, "usage: plan-activation-tests -activation FILE -runner RUNNER -agent-plan AGENT_PLAN -notes-key KEY -fixture-agent FIXTURE")
		os.Exit(2)
	}
	c := &check.Checker{}
	fixture := c.TempDir("", "plan-activation-tests-")
	log := filepath.Join(fixture, "calls")
	warnings := filepath.Join(fixture, "warnings")
	key := filepath.Join(fixture, "key")
	stderr := filepath.Join(fixture, "stderr")
	runner := filepath.Join(fixture, "runner")
	activation := filepath.Join(fixture, "activation")
	c.Must(os.Setenv("PLAN_TEST_LOG", log), "setting PLAN_TEST_LOG")

	text := strings.ReplaceAll(c.ReadFile(*runnerPath), *agentPlan, *fixtureAgent)
	text = strings.ReplaceAll(text, *notesKey, key)
	if !strings.Contains(text, *fixtureAgent) {
		c.Fatalf("runner fixture did not replace agent-plan")
	}
	if strings.Contains(text, *agentPlan) || strings.Contains(text, *notesKey) {
		c.Fatalf("runner fixture retained a deployed command or key pathname")
	}
	c.WriteFile(runner, text, 0o755)
	text = strings.ReplaceAll(c.ReadFile(*activationPath), *runnerPath, runner)
	if !strings.Contains(text, runner) {
		c.Fatalf("activation fixture did not replace the runner")
	}
	if strings.Contains(text, *runnerPath) {
		c.Fatalf("activation fixture retained its deployed runner")
	}
	c.WriteFile(activation, text, 0o644)

	// run runs cmd with its stderr in the file stderr, or the command's
	// own stderr where stderr is "", after emptying the log.
	run := func(cmd *exec.Cmd, stderrFile string) error {
		c.WriteFile(log, "", 0o644)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if stderrFile != "" {
			f, err := os.Create(stderrFile)
			c.Must(err, "creating "+stderrFile)
			defer f.Close()
			cmd.Stderr = f
		}
		return cmd.Run()
	}
	source := func() *exec.Cmd {
		return exec.Command("bash", "-c", activationShell, "bash", activation, warnings)
	}
	// calls is the log without its trailing newlines. Where nothing may
	// run, the log must hold no bytes at all instead, since a call without
	// arguments logs only a newline.
	calls := func() string { return strings.TrimRight(c.ReadFile(log), "\n") }

	c.Must(run(source(), stderr), "sourcing the activation while the key is missing")
	if got := c.ReadFile(log); got != "" {
		c.Fatalf("activation initialized or synced while its key was missing: %q", got)
	}
	if data, err := os.ReadFile(warnings); err == nil && len(data) > 0 {
		c.Fatalf("activation failed the deferred sync: %s", data)
	}
	if !strings.Contains(c.ReadFile(stderr), key) {
		c.Fatalf("activation did not warn on stderr that the key is missing")
	}

	c.Must(run(exec.Command(runner, "--settle", "5s"), stderr), "running the watcher runner while the key is missing")
	if got := c.ReadFile(log); got != "" {
		c.Fatalf("watcher runner synced while its key was missing: %q", got)
	}
	if !strings.Contains(c.ReadFile(stderr), key) {
		c.Fatalf("watcher runner did not warn on stderr that the key is missing")
	}

	c.WriteFile(key, "", 0o600)
	c.Must(run(source(), ""), "sourcing the activation with a readable key")
	if got := calls(); got != "init\nsync" {
		c.Fatalf("activation did not init and sync with a readable fixture key: %q", got)
	}

	c.Must(run(exec.Command(runner, "--settle", "5s"), ""), "running the watcher runner with a readable key")
	if got := calls(); got != "init\nsync --settle 5s" {
		c.Fatalf("watcher runner did not initialize then forward settle arguments to sync: %q", got)
	}

	cmd := exec.Command(runner)
	cmd.Env = append(os.Environ(), "PLAN_INIT_EXIT=23")
	err := run(cmd, stderr)
	if err == nil {
		c.Fatalf("runner hid initialization failure")
	}
	if status := check.ExitCode(err); status != 23 {
		c.Fatalf("runner changed initialization failure status: %d", status)
	}
	if got := calls(); got != "init\nsync" {
		c.Fatalf("runner did not sync after initialization failed: %q", got)
	}
	if !strings.Contains(c.ReadFile(stderr), "init failed") {
		c.Fatalf("runner did not warn that initialization failed")
	}
	c.Exit("activation key-readiness checks passed")
}
