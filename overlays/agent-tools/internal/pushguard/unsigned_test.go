package pushguard

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// TestCheckUnsigned pushes from the checkout history describes. Each case
// names the commit it pushes by subject; the recorded answers say who
// authored and committed it, whether it is signed and whether the signature
// verifies, and the config the case set.
func TestCheckUnsigned(t *testing.T) {
	t.Parallel()
	branch := func(local, remote string) []Update {
		return []Update{{"refs/heads/x", local, "refs/heads/x", remote}}
	}
	const url = "git@github.com:org/repo.git"

	cases := []struct {
		name string
		// push is what is pushed, from the checkout's commits by subject,
		// and to which remote, as git names it to the hook, and URL.
		push    func(c map[string]string) (remote, url string, updates []Update)
		refused bool
	}{
		{"own unsigned commit", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["mine"], zero)
		}, true},
		{"own signed commit", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["mine"], zero)
		}, false},
		{"own address in another case", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["mine"], zero)
		}, true},
		{"someone else's unsigned commit", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["theirs"], zero)
		}, false},
		{"theirs, committed by the operator", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["picked"], zero)
		}, true},
		{"the operator's, committed by someone else", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["rebased"], zero)
		}, false},
		{"unsigned commit the remote ref already has", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["signed"], c["pushed before"])
		}, false},
		{"unsigned commits replaced by signed ones", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["signed"], c["unsigned"])
		}, false},
		{"history the remote's tracking refs hold, by remote name", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["signed"], zero)
		}, false},
		{"history the remote's tracking refs hold, by push URL", func(c map[string]string) (string, string, []Update) {
			return "git@git.sr.ht:~me/repo", "git@git.sr.ht:~me/repo", branch(c["signed"], zero)
		}, false},
		{"history another remote holds", func(c map[string]string) (string, string, []Update) {
			return "git@github.com:org/fork.git", "git@github.com:org/fork.git", branch(c["signed"], zero)
		}, true},
		{"signed where this machine cannot verify it", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["signed"], zero)
		}, false},
		// forged is signed's header and signature with another message.
		{"bad signature", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["forged"], zero)
		}, true},
		// tag v1 is an annotated tag of tagged, an unsigned commit.
		{"annotated tag", func(c map[string]string) (string, string, []Update) {
			return "origin", url, []Update{{"refs/tags/v1", c["tag v1"], "refs/tags/v1", zero}}
		}, true},
		{"tag of a tree", func(c map[string]string) (string, string, []Update) {
			return "origin", url, []Update{{"refs/tags/t", c["tree"], "refs/tags/t", zero}}
		}, false},
		{"deleting a branch", func(c map[string]string) (string, string, []Update) {
			return "origin", url, []Update{{"(delete)", zero, "refs/heads/x", c["mine"]}}
		}, false},
		{"to a path on this machine", func(c map[string]string) (string, string, []Update) {
			return "/srv/repo.git", "/srv/repo.git", branch(c["mine"], zero)
		}, false},
		{"to a file URL", func(c map[string]string) (string, string, []Update) {
			return "file:///srv/repo.git", "file:///srv/repo.git", branch(c["mine"], zero)
		}, false},
		{"allowed for this push", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["mine"], zero)
		}, false},
		{"allowance turned off", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["mine"], zero)
		}, true},
		{"no identity configured", func(c map[string]string) (string, string, []Update) {
			return "origin", url, branch(c["mine"], zero)
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, commits := answered(t)
			remote, url, updates := c.push(commits)
			err := CheckUnsigned(ctx, remote, url, updates)
			var r refusal.Refusal
			if c.refused && !errors.As(err, &r) || !c.refused && err != nil {
				t.Errorf("err = %v, want refused = %v", err, c.refused)
			}
		})
	}
}

// TestCheckUnsignedReason checks that a refusal names each commit and both
// ways forward. The checkout holds, on "published unsigned", the operator's
// unsigned "first change", their signed "signed change", and "second
// change", authored by someone else and committed unsigned by the operator.
func TestCheckUnsignedReason(t *testing.T) {
	t.Parallel()
	ctx, c := answered(t)
	err := CheckUnsigned(ctx, "origin", "git@github.com:org/repo.git", []Update{{"refs/heads/x", c["second change"], "refs/heads/x", zero}})
	var r refusal.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("not refused: %v", err)
	}
	msg := r.Error()
	for _, want := range []string{
		c["first change"][:7] + " first change",
		c["second change"][:7] + " second change",
		"`git sign-pass`",
		"git -c push-guard.allowUnsigned=true push",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "signed change") || strings.Contains(msg, "published unsigned") {
		t.Errorf("refusal names a commit it should not:\n%s", msg)
	}
	if !refusal.SaysInstead(msg) {
		t.Errorf("refusal does not say what to do instead:\n%s", msg)
	}
}

// TestCheckUnsignedTimeout checks that a signature check that outlasts its
// bound, as one waiting on an agent or a key would, refuses the push rather
// than passing it, and that the bound stops each of its git commands. A
// Fake's answer cannot be interrupted, so each case ends the bound before a
// command starts, and that command, given the bound, fails unanswered. Not
// parallel: it changes verifyTimeout for the package.
func TestCheckUnsignedTimeout(t *testing.T) {
	defer func(d time.Duration) { verifyTimeout = d }(verifyTimeout)
	h := recorded["TestCheckUnsignedTimeout"]
	push := []Update{{"refs/heads/x", h.commits["signed"], "refs/heads/x", zero}}
	refused := func(t *testing.T, err error) {
		t.Helper()
		var r refusal.Refusal
		if !errors.As(err, &r) || !strings.Contains(r.Error(), "took over") || !strings.Contains(r.Error(), UnsignedKey) {
			t.Errorf("err = %v, want a refusal for the time taken naming %s", err, UnsignedKey)
		}
	}

	t.Run("a passed bound stops the log of commits", func(t *testing.T) {
		verifyTimeout = 0
		recordedAnswer := h.answer(t)
		ctx := git.Fake(t.Context(), func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
			if args[0] == "log" || slices.Equal(args, []string{"cat-file", "--batch"}) {
				t.Errorf("git %q ran after the bound had passed", args)
			}
			return recordedAnswer(dir, environ, stdin, args)
		})
		refused(t, CheckUnsigned(ctx, "origin", "git@github.com:org/repo.git", push))
	})

	t.Run("an ended check stops the signature verifier", func(t *testing.T) {
		verifyTimeout = time.Minute
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		recordedAnswer := h.answer(t)
		ctx = git.Fake(ctx, func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
			switch {
			case slices.Equal(args, []string{"cat-file", "--batch"}):
				cancel()
			case args[0] == "log" && args[1] == "--no-walk=unsorted":
				t.Errorf("git %q ran after the check had ended", args)
			}
			return recordedAnswer(dir, environ, stdin, args)
		})
		refused(t, CheckUnsigned(ctx, "origin", "git@github.com:org/repo.git", push))
	})
}
