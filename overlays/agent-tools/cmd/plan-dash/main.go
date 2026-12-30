// Command plan-dash prepares the read-only plan mirrors, which their owning
// sessions publish, and publishes the Agent plans Space page.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
)

const usage = `plan-dash: read-only mirrors of the plans.

  snapshot [PLAN]  prepare the current session's read-only plan mirror;
                   without PLAN, require one exact session match. Print
                   the immutable HTML file, digest and owned destination.
  refresh          prepare the global page and update the configured Space
                   page with it under one local lock. The page holds each
                   plan with the items agent-plan open lists for it, the
                   oldest collapsed to counts until the page fits 256 KiB,
                   and left out where all collapsed do not. Uses no
                   model turn or GitHub status lookup; bounded and safe to
                   retry unless a prior publication outcome needs
                   reconciliation. Prints its result as one line, with
                   the page's bytes and revision, only when it differs
                   from the last, which refresh.json in
                   $XDG_STATE_HOME/agent-plans keeps, or cannot be
                   kept there. An unchanged failure still exits 1.
                   While another refresh holds the lock it prints nothing
                   and keeps refresh.json.
  remind           lifecycle hook: remind an owning session at checkpoints.
  record           post-tool hook: record only a matched native publication
                   receipt. Not a command for sessions to invoke directly.
`

func main() {
	os.Exit(run(env.With(context.Background(), env.Process()), os.Args[1:], os.Stdout, os.Stderr))
}

// run is plan-dash with args, in the Env of ctx.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && cli.IsHelp(args[0]) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) == 2 && args[0] == "snapshot" && !strings.HasPrefix(args[1], "-") {
		return snapshot(ctx, args[1], stdout, stderr)
	}
	if len(args) == 1 {
		switch args[0] {
		case "snapshot":
			return snapshot(ctx, "", stdout, stderr)
		case "refresh":
			return refresh(ctx, stdout, stderr)
		case "remind":
			return mirrorRemind(ctx, os.Stdin, stdout)
		case "record":
			return mirrorRecord(ctx, os.Stdin, stdout, stderr)
		}
	}
	fmt.Fprint(stderr, usage)
	return 2
}
