// Package gittest writes the answers a test gives git.Fake.
package gittest

import (
	"slices"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
)

// Reply is what git says to a command whose args begin with Args: Stdout,
// Stderr and the exit code Code.
type Reply struct {
	Args           []string
	Stdout, Stderr string
	Code           int
}

// Script is an answer giving each command the first of replies whose Args
// begin its args, as git.Answer says they arrive: any `-C DIR` the caller
// gave comes first. A command no reply matches fails t, naming its args,
// and gets code 128, git's code for a fatal error (an unknown subcommand
// gets 1):
//
//	ctx := git.Fake(t.Context(), gittest.Script(t,
//		gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
//	))
func Script(t testing.TB, replies ...Reply) git.Answer {
	t.Helper()
	return func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		for _, r := range replies {
			if len(args) >= len(r.Args) && slices.Equal(args[:len(r.Args)], r.Args) {
				return []byte(r.Stdout), r.Stderr, r.Code
			}
		}
		t.Errorf("git %q has no scripted reply", args)
		return nil, "fatal: unscripted", 128
	}
}
