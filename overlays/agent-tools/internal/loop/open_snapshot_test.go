package loop

import (
	"errors"
	"slices"
	"testing"
)

// Open checks the tip it read, not one the local branch moves to after:
// the branch is published unsigned, and moves to the signed commit just
// after Open reads it.
func TestOpenCapturedTip(t *testing.T) {
	t.Parallel()
	f := pushedBranch(t)
	operatorProfile(t, f)
	c := f.repo
	read := []string{"rev-parse", "--verify", "-q", "refs/heads/feat"}
	ctx := f.answering(t, func(dir string, env []string, stdin []byte, args []string) ([]byte, string, int) {
		stdout, stderr, code := c.answer(dir, env, stdin, args)
		if len(args) >= len(read) && slices.Equal(args[len(args)-len(read):], read) {
			c.ref("refs/heads/feat", signedFeatID)
		}
		return stdout, stderr, code
	})
	_, err := Open(ctx, "feat", "", "Add feat", "Why it is needed.", false)
	var policy Refusal
	if !errors.As(err, &policy) || len(f.calls) != 0 {
		t.Fatalf("published captured tip was not validated: %v, mutations %v", err, f.calls)
	}
	if got := c.at("refs/heads/feat"); got != signedFeatID {
		t.Fatal("fixture did not move the local ref")
	}
}
