// Command review-watch reviews the pull requests that request the
// operator, one at a time, into their pending GitHub review
// (internal/reviewwatch). A systemd user timer runs `review-watch poll`;
// the other subcommands are the operator's, but turn-ended, which each
// review session's Stop hook runs.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/wesnel/agent-tools/internal/agentspawn"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/repos"
	"github.com/wesnel/agent-tools/internal/reviewwatch"
)

const usage = `usage: review-watch status [--short]
       review-watch off | on
       review-watch retry OWNER/NAME#N
       review-watch dismiss OWNER/NAME#N
       review-watch poll
       review-watch -h

Reviews the pull requests that request you or one of your teams, one at a
time, in an agent session in your Emacs, and leaves the comments it
proposes in your pending GitHub review for you to edit and submit.

status   whether it is on, and the review of each pull request that requests
         you, or whose review still runs or fell short. --short prints one
         line, and only when something needs you.
off      starts no more reviews, until on. One already running goes on.
retry    reviews the head again at a later poll. It refuses while off,
         while that review's session starts or still runs, or where the
         pull request no longer requests you.
dismiss  stops reporting a review, and lets the next one start.
poll     looks for requests once, and starts at most one review. A timer
         runs it.

A finished review's session stays open in Emacs until the next review
starts, which ends it; claude --resume opens it again.

The organizations it acts in come from agent-tools' config, which a
home-manager switch writes. Exit status: 0 nothing needs you, 3 a review
fell short or could not be prepared (status and poll) or the last poll
failed (status), 2 refused or a usage error, 1 otherwise, such as a poll
that failed.
`

func main() {
	os.Exit(run(env.With(context.Background(), env.Process()), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run is review-watch with args, run as ctx's Env (env.From) describes.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	misused := func() int {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if len(args) == 0 {
		return misused()
	}
	if cli.IsHelp(args[0]) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	command := args[0]
	flags := flag.NewFlagSet("review-watch "+command, flag.ContinueOnError)
	short := new(bool)
	if command == "status" {
		short = flags.Bool("short", false, "print one line, and only when something needs the operator")
	}
	if code, ok := cli.Parse(flags, args[1:], usage, stdout, stderr); !ok {
		return code
	}
	operands := 0
	if command == "retry" || command == "dismiss" {
		operands = 1
	}
	if flags.NArg() != operands {
		return misused()
	}
	failed := func(err error) int { return cli.Report("review-watch", nil, err, 0, stdout, stderr) }

	var state *reviewwatch.State
	var err error
	switch command {
	case "status":
		state, err = reviewwatch.Read(env.From(ctx))
	case "poll":
		state, err = poll(ctx)
	case "on", "off":
		if state, err = reviewwatch.Switch(ctx, command == "off"); err == nil {
			text, _ := state.Status()
			fmt.Fprint(stdout, text)
			return 0
		}
	case "retry":
		err = reviewwatch.Watcher{Now: time.Now, Alive: reviewwatch.Host{Proc: "/proc"}.Alive}.Retry(ctx, flags.Arg(0))
	case "dismiss":
		err = reviewwatch.Dismiss(ctx, flags.Arg(0))
	case "turn-ended":
		// Never 2, which would keep the session from stopping.
		if err := turnEnded(ctx, stdin); err != nil {
			fmt.Fprintf(stderr, "review-watch: %s\n", err)
			return 1
		}
		return 0
	default:
		return misused()
	}
	if err != nil {
		return failed(err)
	}
	if state == nil {
		return 0
	}
	text, reported := state.Status()
	switch {
	case !*short:
		fmt.Fprint(stdout, text)
	case reported:
		fmt.Fprintln(stdout, "review-watch: a review or the watcher failed; run `review-watch status`")
	}
	if reported {
		return 3
	}
	return 0
}

func poll(ctx context.Context) (*reviewwatch.State, error) {
	w, err := watcher(repos.Path(env.From(ctx)))
	if err != nil {
		return reviewwatch.Polled(ctx, err)
	}
	return w.Poll(ctx)
}

// watcher is this host's Watcher, as agent-tools' config at path has it.
func watcher(path string) (w reviewwatch.Watcher, err error) {
	config, err := reviewwatch.Load(path)
	if err != nil {
		return w, err
	}
	emacs, err := agentspawn.Load(path)
	if err != nil {
		return w, err
	}
	program, err := os.Executable()
	if err != nil {
		return w, err
	}
	host := reviewwatch.Host{Emacs: emacs, Program: program, Proc: "/proc"}
	return reviewwatch.Watcher{Config: config, Now: time.Now, Prepare: host.Prepare, Spawn: host.Spawn,
		Alive: host.Alive}, nil
}

// turnEnded reads a Stop hook's input and records the end of the session's
// turn. A turn that leaves background tasks running has not ended: the
// session wakes when its agent-review finishes.
func turnEnded(ctx context.Context, stdin io.Reader) error {
	var input struct {
		Session string            `json:"session_id"`
		Tasks   []json.RawMessage `json:"background_tasks"`
	}
	if err := json.NewDecoder(stdin).Decode(&input); err != nil {
		return fmt.Errorf("reading the Stop hook's input: %w", err)
	}
	if len(input.Tasks) > 0 {
		return nil
	}
	return reviewwatch.TurnEnded(ctx, input.Session, time.Now())
}
