// Command plan-dash prepares the read-only plan mirrors, which their owning
// sessions publish, and publishes the Agent plans Space page.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
)

const usage = `plan-dash: read-only mirrors of the plans.

  snapshot [PLAN]  prepare the current session's read-only plan mirror;
                   without PLAN, require one exact session match. Print
                   the immutable HTML file, digest and owned destination.
  snapshot --open prepare the aggregate for the Claude aggregate's owner:
                   each plan with the items agent-plan open lists for it,
                   the oldest collapsed to counts until the page fits
                   256 KiB, and left out where all collapsed do not.
  refresh          prepare the aggregate as snapshot --open does and update
                   the configured Space page under one local lock. Uses no
                   model turn or GitHub status lookup; bounded and safe to
                   retry unless a prior publication outcome needs
                   reconciliation. Prints its result as one line, with
                   the page's bytes and revision, only when it differs
                   from the last, which refresh.json in
                   $XDG_STATE_HOME/agent-plans keeps;
                   an unchanged failure prints nothing and still exits 1.
                   While another refresh holds the lock it prints nothing
                   and keeps refresh.json.
  claim            claim the configured Claude aggregate for this session.
  release          release this session's aggregate claim after confirmed
                   completion. An uncertain write keeps its claim.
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
	if len(args) >= 1 && args[0] == "snapshot" && len(args) <= 2 {
		return snapshot(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 1 {
		switch args[0] {
		case "refresh":
			return refresh(ctx, stdout, stderr)
		case "claim":
			return mirrorClaim(ctx, false, stdout, stderr)
		case "release":
			return mirrorClaim(ctx, true, stdout, stderr)
		case "remind":
			return mirrorRemind(ctx, os.Stdin, stdout)
		case "record":
			return mirrorRecord(ctx, os.Stdin, stdout, stderr)
		}
	}
	fmt.Fprint(stderr, usage)
	return 2
}
