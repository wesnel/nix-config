package loop

import (
	"context"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Refusal is a failed policy check.
type Refusal = refusal.Refusal

// Commit is a commit as the signing pass compares it.
type Commit = history.Commit

func refuse(format string, args ...any) error { return refusal.New(format, args...) }

// noTerminal refuses command, which confirms on /dev/tty, where err kept
// it from opening the terminal; why says what it confirms. A `!` line in
// Claude Code has no terminal, and one joined to a push with && pushes and
// then fails here, so the refusal says how to hand the command over.
func noTerminal(ctx context.Context, err error, why, command string) error {
	return refuse("%s, and /dev/tty cannot be opened here (%v): a `!` line has none either. Hand the operator `%s` "+
		"as a plain line to run in %s in their own terminal, joined to no other command", why, err, command, env.From(ctx).Dir())
}

// Refusals shared by several commands, as formats for refuse.
const (
	notHead = "%s is not the head of an open pull request by %s; name a branch that is, or ask the operator to open one"
)

var (
	commitsBetween = history.Between
	subject        = history.Subject
	fold           = history.Fold
	matches        = history.Match
	couldNotApply  = history.CouldNotApply
	noEditor       = history.NoEditor
)

// SessionEnv and PushEnv are set only by the operator's review-loop launcher.
const SessionEnv = "PR_LOOP_SESSION"
const PushEnv = "PR_LOOP_PUSH"

func requireLoop(ctx context.Context, command string) error {
	if env.From(ctx).Get(SessionEnv) != "1" {
		return refuse("`agent-pr %s` requires a review-loop session. Only the operator starts one with `review-loop --harness claude|codex [--push]`; use draft-comment for pending replies outside a loop", command)
	}
	return nil
}
