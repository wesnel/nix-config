// Command devbox-awake-tests runs devbox-awake with a fake sudo, systemctl
// and systemd-run, since ngrok's idle shutdown units exist only on a devbox,
// and checks that it holds the idle shutdown timer off for the time asked,
// within the cap, and that whatever it schedules starts the timer again:
//
//	devbox-awake-tests -awake DEVBOX_AWAKE
//
// The fakes are this program, run through symlinks on PATH. They keep the
// units' state as files in a directory of each case's own, and refuse what
// the real ones refuse: a change without sudo, systemd-run of a loaded
// unit, stop or reset-failed of a unit that is not loaded.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wesnel/nix-checks/internal/check"
)

const (
	idleTimer = "ngrok-devbox-idle-shutdown.timer"
	reset     = "/usr/local/sbin/ngrok-devbox-idle-shutdown"
	// What the fake list-timers gives as the switch's NEXT column, which
	// status reports as its end.
	end = "Thu 2026-12-10 03:17:53 UTC"
	// The scheduled service's command: reset, then the timer started
	// whatever reset returned.
	scheduled = reset + " reset; systemctl start " + idleTimer
)

// The state files under FAKE_STATE.
const (
	installed = "idle-installed" // the idle shutdown timer's unit file exists
	active    = "idle-active"    // the idle shutdown timer runs
	loaded    = "awake-loaded"   // the switch's transient units are loaded
	runArgs   = "run-args"       // systemd-run's arguments, one a line
	resetExit = "reset-exit"     // the status the reset script exits with
	runExit   = "run-exit"       // the status systemd-run fails with
	runKill   = "run-kill"       // systemd-run kills devbox-awake, as a dropped terminal would
	runFires  = "run-fires"      // the switch ends before devbox-awake goes on, as a short one on a slow host can
	calls     = "calls"          // every call, one a line
)

func main() {
	check.RunFake(map[string]func([]string) int{
		"sudo":        sudo,
		"systemctl":   func(args []string) int { return systemctl(false, args) },
		"systemd-run": func(args []string) int { return systemdRun(false, args) },
	})
	awake := flag.String("awake", "", "the devbox-awake program")
	flag.Parse()
	if *awake == "" {
		fmt.Fprintln(os.Stderr, "usage: devbox-awake-tests -awake DEVBOX_AWAKE")
		os.Exit(2)
	}
	c := &check.Checker{}
	root := c.TempDir("", "devbox-awake-tests-")
	bin := filepath.Join(root, "bin")
	c.Must(os.Mkdir(bin, 0o755), "making the fakes' directory")
	for _, name := range []string{"sudo", "systemctl", "systemd-run"} {
		c.LinkFake(bin, name)
	}
	t := &cases{c: c, root: root, bin: bin, awake: *awake}

	// On, for the default and for durations up to the cap: the timer is
	// stopped and the switch scheduled that many seconds out, and the end
	// time reported.
	for _, tc := range []struct {
		args    []string
		seconds int
	}{
		{nil, 4 * 3600},
		{[]string{"30m"}, 1800},
		{[]string{"24h"}, 86400},
		{[]string{"1440m"}, 86400},
	} {
		name := "on " + strings.Join(tc.args, " ")
		r := t.run(name, []string{installed, active}, tc.args...)
		t.expectOn(name, r, tc.seconds)
	}

	// A repeat on clears the switch already scheduled, which systemd-run
	// would otherwise refuse as loaded, and schedules the new one.
	// It resets the idle count before starting the timer the old switch
	// stopped, so a renewal interrupted after that start counts from now,
	// and goes on when the reset fails.
	r := t.run("repeat on", []string{installed, loaded}, "2h")
	t.expectOn("repeat on", r, 7200)
	resetAt := slices.Index(strings.Split(r.calls, "\n"), "sudo "+reset+" reset")
	startAt := slices.Index(strings.Split(r.calls, "\n"), "sudo systemctl start "+idleTimer)
	if resetAt < 0 || startAt < resetAt {
		t.c.Errorf("repeat on: expected the reset before the timer's start, calls:\n%s", r.calls)
	}
	r = t.run("repeat on with reset failing", []string{installed, loaded, resetExit}, "2h")
	t.expectOn("repeat on with reset failing", r, 7200)

	// Durations over the cap, or not a whole number of minutes or hours,
	// are refused before anything changes.
	for _, tc := range []struct{ name, arg, says string }{
		{"over the cap in hours", "25h", "24h"},
		{"over the cap in minutes", "1441m", "24h"},
		{"no unit", "4", "usage"},
		{"days", "1d", "usage"},
		{"zero", "0h", "usage"},
		{"a leading zero", "04h", "usage"},
		{"a fraction", "1.5h", "usage"},
		{"negative", "-1h", "usage"},
		{"too long", "1000000000000000000000m", "usage"},
		{"empty", "", "usage"},
	} {
		r := t.run(tc.name, []string{installed, active}, tc.arg)
		t.expectRefused(tc.name, r, 2, tc.says)
		t.expectState(tc.name, r, true, false)
	}
	r = t.run("two arguments", []string{installed, active}, "1h", "2h")
	t.expectRefused("two arguments", r, 2, "usage")

	// Without ngrok's idle shutdown there is nothing to hold off, and the
	// refusal comes from looking for it.
	r = t.run("timer missing", nil, "1h")
	t.expectRefused("timer missing", r, 1, idleTimer)
	if !check.HasLine(r.calls, "systemctl cat "+idleTimer) {
		t.c.Errorf("timer missing: expected it to look for %s, calls:\n%s", idleTimer, r.calls)
	}

	// A failed systemd-run starts the timer again rather than leave it off
	// with nothing scheduled.
	r = t.run("systemd-run failing", []string{installed, active, runExit}, "1h")
	if r.code == 0 {
		t.c.Errorf("systemd-run failing: devbox-awake succeeded:\n%s", r.stdout)
	}
	t.expectState("systemd-run failing", r, true, false)

	// devbox-awake killed while it schedules the switch leaves the timer
	// running, so no interruption can leave idle shutdown off for good.
	r = t.run("interrupted", []string{installed, active, runKill}, "1h")
	if r.code == 0 {
		t.c.Errorf("interrupted: devbox-awake succeeded:\n%s", r.stdout)
	}
	t.expectState("interrupted", r, true, false)
	// The same for a repeat on, which finds the timer stopped by the
	// switch it replaces.
	r = t.run("repeat interrupted", []string{installed, loaded, runKill}, "1h")
	if r.code == 0 {
		t.c.Errorf("repeat interrupted: devbox-awake succeeded:\n%s", r.stdout)
	}
	t.expectState("repeat interrupted", r, true, false)

	// A switch that has ended by the time devbox-awake stops the timer
	// started the timer already; devbox-awake starts it again rather than
	// leave it stopped with nothing scheduled.
	r = t.run("switch ended early", []string{installed, active, runFires}, "1m")
	t.expectState("switch ended early", r, true, false)

	// Off clears the switch, resets the idle count and starts the timer,
	// and starts it too when the reset fails.
	for _, tc := range []struct {
		name  string
		state []string
		code  int
	}{
		{"off", []string{installed, loaded}, 0},
		{"off with nothing scheduled", []string{installed, active}, 0},
		{"off with reset failing", []string{installed, loaded, resetExit}, 1},
	} {
		r := t.run(tc.name, tc.state, "off")
		if r.code != tc.code {
			t.c.Errorf("%s: expected exit %d, got %d\n%s%s", tc.name, tc.code, r.code, r.stdout, r.stderr)
		}
		if !check.HasLine(r.calls, "sudo "+reset+" reset") {
			t.c.Errorf("%s: expected the reset run with sudo, calls:\n%s", tc.name, r.calls)
		}
		t.expectState(tc.name, r, true, false)
	}

	// Status in each of its three states.
	r = t.run("status on", []string{installed, loaded}, "status")
	if r.code != 0 || !strings.Contains(r.stdout, "on until "+end) {
		t.c.Errorf("status on: expected exit 0 and %q, got %d\n%s%s", "on until "+end, r.code, r.stdout, r.stderr)
	}
	r = t.run("status off", []string{installed, active}, "status")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "off") {
		t.c.Errorf("status off: expected exit 0 and off, got %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	r = t.run("status stopped", []string{installed}, "status")
	if r.code != 1 || !strings.Contains(r.stderr, "devbox-awake off") {
		t.c.Errorf("status stopped: expected exit 1 and a warning naming devbox-awake off, got %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	c.Exit("devbox-awake checks passed")
}

type cases struct {
	c                *check.Checker
	root, bin, awake string
}

type result struct {
	dir, stdout, stderr, calls string
	code                       int
}

// run runs devbox-awake with args, the fakes' state made of the files
// named in state, in a directory of the case's own.
func (t *cases) run(name string, state []string, args ...string) result {
	dir := filepath.Join(t.root, strings.ReplaceAll(name, " ", "-"))
	t.c.Must(os.Mkdir(dir, 0o755), "making "+dir)
	for _, f := range state {
		content := ""
		if f == resetExit || f == runExit {
			content = "1"
		}
		t.c.WriteFile(filepath.Join(dir, f), content, 0o644)
	}
	// The deadline only ends a devbox-awake stuck on a fake.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, t.awake, args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + t.bin + ":/usr/bin:/bin",
		"HOME=" + dir,
		"FAKE_STATE=" + dir,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := check.ExitCode(err)
	// A signal gives no exit code, and is no failure to run.
	var exit *exec.ExitError
	if code < 0 && !errors.As(err, &exit) {
		t.c.Errorf("%s: devbox-awake did not run: %v", name, err)
	}
	callLog, _ := os.ReadFile(filepath.Join(dir, calls))
	return result{dir: dir, stdout: stdout.String(), stderr: stderr.String(), calls: string(callLog), code: code}
}

// expectOn checks that devbox-awake succeeded with the timer stopped and
// the switch scheduled seconds out, running the reset and the timer's
// start.
func (t *cases) expectOn(name string, r result, seconds int) {
	if r.code != 0 {
		t.c.Errorf("%s: exit %d\n%s%s", name, r.code, r.stdout, r.stderr)
		return
	}
	t.expectState(name, r, false, true)
	data, err := os.ReadFile(filepath.Join(r.dir, runArgs))
	if err != nil {
		t.c.Errorf("%s: nothing scheduled: %v", name, err)
		return
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for _, want := range []string{
		"--unit=devbox-awake",
		"--on-active=" + strconv.Itoa(seconds),
		"--timer-property=RemainAfterElapse=no",
	} {
		if !slices.Contains(got, want) {
			t.c.Errorf("%s: expected systemd-run given %s, got\n%s", name, want, data)
		}
	}
	if len(got) < 3 || !slices.Equal(got[len(got)-3:], []string{"/bin/sh", "-c", scheduled}) {
		t.c.Errorf("%s: expected the switch to run /bin/sh -c %q, got\n%s", name, scheduled, data)
	}
	if !strings.Contains(r.stdout, "on until "+end) {
		t.c.Errorf("%s: expected stdout to say %q, got\n%s", name, "on until "+end, r.stdout)
	}
}

// expectRefused checks that devbox-awake exited code, saying says on
// stderr, and ran nothing with sudo.
func (t *cases) expectRefused(name string, r result, code int, says string) {
	if r.code != code {
		t.c.Errorf("%s: expected exit %d, got %d\n%s%s", name, code, r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, says) {
		t.c.Errorf("%s: expected stderr to say %q, got\n%s", name, says, r.stderr)
	}
	for line := range strings.Lines(r.calls) {
		if strings.HasPrefix(line, "sudo ") {
			t.c.Errorf("%s: ran %s", name, strings.TrimSpace(line))
		}
	}
}

// expectState checks whether the idle shutdown timer runs and the switch
// is loaded once devbox-awake has exited.
func (t *cases) expectState(name string, r result, timer, switched bool) {
	if got := exists(filepath.Join(r.dir, active)); got != timer {
		t.c.Errorf("%s: expected the idle shutdown timer running %t, got %t; calls:\n%s", name, timer, got, r.calls)
	}
	if got := exists(filepath.Join(r.dir, loaded)); got != switched {
		t.c.Errorf("%s: expected the switch loaded %t, got %t; calls:\n%s", name, switched, got, r.calls)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// state is the path of a state file of the case the fake runs in.
func state(name string) string {
	return filepath.Join(os.Getenv("FAKE_STATE"), name)
}

func record(line string) {
	if !check.AppendLine(state(calls), line) {
		os.Exit(99)
	}
}

func touch(name string) {
	if err := os.WriteFile(state(name), nil, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(99)
	}
}

func remove(name string) {
	_ = os.Remove(state(name))
}

// exitFrom is the status the state file name holds, 0 where there is none.
func exitFrom(name string) int {
	data, err := os.ReadFile(state(name))
	if err != nil {
		return 0
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 99
	}
	return code
}

// sudo runs what it is given as root: the systemctl and systemd-run fakes,
// or ngrok's reset script.
func sudo(args []string) int {
	record("sudo " + strings.Join(args, " "))
	if len(args) == 0 {
		return 1
	}
	switch args[0] {
	case "systemctl":
		return systemctl(true, args[1:])
	case "systemd-run":
		return systemdRun(true, args[1:])
	case reset:
		if !slices.Equal(args[1:], []string{"reset"}) {
			fmt.Fprintln(os.Stderr, "fake reset: unexpected arguments", args[1:])
			return 99
		}
		return exitFrom(resetExit)
	}
	fmt.Fprintln(os.Stderr, "fake sudo: unexpected command", args[0])
	return 99
}

// unitState is the state file that says whether unit is there (installed
// or loaded), or "" for a unit the fakes do not know.
func unitState(unit string) string {
	switch unit {
	case idleTimer:
		return installed
	case "devbox-awake.timer", "devbox-awake.service":
		return loaded
	}
	return ""
}

func systemctl(root bool, args []string) int {
	if !root {
		record("systemctl " + strings.Join(args, " "))
	}
	if len(args) == 0 {
		return 99
	}
	verb, units := args[0], args[1:]
	switch verb {
	case "cat":
		if len(units) != 1 || unitState(units[0]) == "" {
			return 99
		}
		if !exists(state(unitState(units[0]))) {
			fmt.Fprintf(os.Stderr, "No files found for %s.\n", units[0])
			return 1
		}
		fmt.Printf("# /etc/systemd/system/%s\n", units[0])
		return 0
	case "is-active":
		quiet := len(units) == 2 && units[0] == "--quiet"
		if quiet {
			units = units[1:]
		}
		if len(units) != 1 {
			return 99
		}
		on := false
		switch units[0] {
		case idleTimer:
			on = exists(state(active))
		case "devbox-awake.timer":
			on = exists(state(loaded))
		default:
			return 99
		}
		word, code := "inactive", 3
		if on {
			word, code = "active", 0
		}
		if !quiet {
			fmt.Println(word)
		}
		return code
	case "list-timers":
		if !slices.Equal(units, []string{"--all", "--no-legend", "devbox-awake.timer"}) {
			fmt.Fprintln(os.Stderr, "fake systemctl: unexpected list-timers", units)
			return 99
		}
		if exists(state(loaded)) {
			fmt.Println(end + " 3h 59min - - devbox-awake.timer devbox-awake.service")
		}
		return 0
	}
	if !root {
		fmt.Fprintln(os.Stderr, "Failed: Access denied")
		return 1
	}
	code := 0
	for _, unit := range units {
		file := unitState(unit)
		if file == "" {
			fmt.Fprintln(os.Stderr, "fake systemctl: unexpected unit", unit)
			return 99
		}
		switch {
		case verb == "stop" && unit == idleTimer:
			remove(active)
		case verb == "start" && unit == idleTimer:
			if !exists(state(installed)) {
				code = 5
				continue
			}
			touch(active)
		case (verb == "stop" || verb == "reset-failed") && file == loaded:
			if !exists(state(loaded)) {
				fmt.Fprintf(os.Stderr, "Unit %s not loaded.\n", unit)
				code = map[string]int{"stop": 5, "reset-failed": 1}[verb]
				continue
			}
			if verb == "stop" {
				// Stopping either transient unit unloads both.
				remove(loaded)
			}
		default:
			fmt.Fprintln(os.Stderr, "fake systemctl: unexpected", verb, unit)
			return 99
		}
	}
	return code
}

func systemdRun(root bool, args []string) int {
	if !root {
		record("systemd-run " + strings.Join(args, " "))
		fmt.Fprintln(os.Stderr, "Failed to start transient timer unit: Access denied")
		return 1
	}
	if exists(state(loaded)) {
		fmt.Fprintln(os.Stderr, "Failed to start transient timer unit: Unit devbox-awake.timer was already loaded or has a fragment file.")
		return 1
	}
	if code := exitFrom(runExit); code != 0 {
		return code
	}
	if exists(state(runKill)) {
		// This process is the fake sudo, whose parent is devbox-awake.
		_ = syscall.Kill(os.Getppid(), syscall.SIGKILL)
		return 1
	}
	if err := os.WriteFile(state(runArgs), []byte(strings.Join(args, "\n")+"\n"), 0o644); err != nil {
		return 99
	}
	if exists(state(runFires)) {
		// The switch has run its command and, with RemainAfterElapse=no,
		// unloaded.
		touch(active)
	} else {
		touch(loaded)
	}
	fmt.Fprintln(os.Stderr, "Running timer as unit: devbox-awake.timer")
	return 0
}
