package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// commandLine is a line of usage that starts a command's entry.
var commandLine = regexp.MustCompile(`(?m)^  ([a-z][a-z-]*)`)

// Each command's --help prints that command's entries of usage, not all of
// it; the commands are read from usage, so a new one is covered.
func TestHelp(t *testing.T) {
	t.Parallel()
	ctx, _ := setup(t)
	var commands []string
	for _, m := range commandLine.FindAllStringSubmatch(usage, -1) {
		if !slices.Contains(commands, m[1]) {
			commands = append(commands, m[1])
		}
	}
	if len(commands) < 40 {
		t.Fatalf("read only %d commands from usage: %v", len(commands), commands)
	}
	for _, command := range commands {
		for _, flag := range []string{"--help", "-h"} {
			t.Run(command+flag, func(t *testing.T) {
				code, out, errs := agentPlan(ctx, t, "", command, flag)
				if code != 0 || errs != "" {
					t.Fatalf("exit %d, stderr %q", code, errs)
				}
				starts := commandLine.FindAllStringSubmatch(out, -1)
				if len(starts) == 0 {
					t.Fatalf("no entry of %s in %q", command, out)
				}
				for _, m := range starts {
					if m[1] != command {
						t.Fatalf("help of %s holds the entry of %s:\n%s", command, m[1], out)
					}
				}
			})
		}
	}
	// A subcommand's --help prints its own entry, not its siblings', with
	// workstream's flags before the subcommand or after it.
	for _, args := range [][]string{{"new"}, {"list"}, {"--json", "list"}, {"--title=t", "new"}, {"--title", "t", "new"}} {
		sub := args[len(args)-1]
		t.Run("workstream "+strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			code, out, errs := agentPlan(ctx, t, "", append(append([]string{"workstream"}, args...), "--help")...)
			if code != 0 || errs != "" || !strings.HasPrefix(out, "  workstream "+sub+" ") {
				t.Fatalf("exit %d, stderr %q, stdout %q", code, errs, out)
			}
			if starts := commandLine.FindAllString(out, -1); len(starts) != 1 {
				t.Fatalf("help of workstream %s holds %d entries:\n%s", sub, len(starts), out)
			}
		})
	}
	t.Run("top level", func(t *testing.T) {
		if code, out, _ := agentPlan(ctx, t, "", "--help"); code != 0 || out != usage {
			t.Fatalf("exit %d, not the whole usage: %q", code, out)
		}
	})
	t.Run("bad flag", func(t *testing.T) {
		code, out, errs := agentPlan(ctx, t, "", "open", "--bogus")
		if code != 2 || out != "" || !strings.Contains(errs, "  open [") || strings.Contains(errs, "  decide ") {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
		}
	})
	t.Run("enumerations", func(t *testing.T) {
		_, out, _ := agentPlan(ctx, t, "", "open", "--help")
		if !strings.Contains(out, "\nOKIND: ") || strings.Contains(out, "\nQKIND: ") {
			t.Fatalf("open's help lacks OKIND or holds QKIND:\n%s", out)
		}
		// edit's --kind takes a question's kind, not an event's.
		_, out, _ = agentPlan(ctx, t, "", "edit", "--help")
		if !strings.Contains(out, "\nQKIND: ") || strings.Contains(out, "\nKIND: ") {
			t.Fatalf("edit's help lacks QKIND or holds KIND:\n%s", out)
		}
	})
}
