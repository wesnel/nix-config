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
// gets 1). So a more specific reply goes before a broader one: a reply
// whose Args a shorter earlier reply's Args begin can never answer, and
// fails t; Over puts a case's replies before the usual ones without
// leaving such a reply. A reply with the same Args as an earlier one is
// an override's default and is allowed.
//
//	ctx := git.Fake(t.Context(), gittest.Script(t,
//		gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
//	))
func Script(t testing.TB, replies ...Reply) git.Answer {
	t.Helper()
	for i, later := range replies {
		for j, earlier := range replies[:i] {
			if len(earlier.Args) < len(later.Args) && begins(later.Args, earlier.Args) {
				t.Errorf("gittest.Script reply %d %q can never answer: reply %d %q answers its commands first",
					i+1, later.Args, j+1, earlier.Args)
				break
			}
		}
	}
	return func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		for _, r := range replies {
			if begins(args, r.Args) {
				return []byte(r.Stdout), r.Stderr, r.Code
			}
		}
		t.Errorf("git %q has no scripted reply", args)
		return nil, "fatal: unscripted", 128
	}
}

// Over is overrides, then each of defaults whose commands no override
// answers first: a default whose Args an override's Args begin is left out,
// so no override shadows a default. A reply that another in its own list
// shadows is kept, for Script to report.
func Over(overrides, defaults []Reply) []Reply {
	kept := slices.DeleteFunc(slices.Clone(defaults), func(d Reply) bool {
		return slices.ContainsFunc(overrides, func(o Reply) bool { return begins(d.Args, o.Args) })
	})
	return slices.Concat(overrides, kept)
}

// begins reports whether prefix begins args.
func begins(args, prefix []string) bool {
	return len(args) >= len(prefix) && slices.Equal(args[:len(prefix)], prefix)
}
