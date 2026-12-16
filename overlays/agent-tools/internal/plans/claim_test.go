package plans

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// awayPlan is carryFixture's plan made on host "away", with the Config
// of host "box", which shares its directory, as the plans repository does
// once pulled.
func awayPlan(t *testing.T) (Config, Plan) {
	t.Helper()
	c := testConfig(t)
	return c, carryFixtureOn(t, Config{Dir: c.Dir, Host: "away"})
}

// Picking up another host's plan X takes its open work into a plan Z of
// this host and claims X from Z, writing nothing of X's; the owner
// settles X later.
func TestPickupForeign(t *testing.T) {
	t.Parallel()
	pickup := func(t *testing.T, c Config, x Plan) (string, Plan) {
		t.Helper()
		out, err := c.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:fresh"}, later)
		if err != nil {
			t.Fatal(err)
		}
		mine, err := c.ownPlans()
		if err != nil {
			t.Fatal(err)
		}
		if len(mine) != 1 {
			t.Fatalf("pickup left %d plans of this host, not 1", len(mine))
		}
		return out, mine[0]
	}

	t.Run("takes the open work and claims it", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		before := planFiles(t, x)
		xEvents, err := x.Events()
		if err != nil {
			t.Fatal(err)
		}
		out, z := pickup(t, c, x)
		if after := planFiles(t, x); after != before {
			t.Errorf("pickup changed the other host's plan:\n%s\nwas\n%s", after, before)
		}
		if got := itemKeywords(t, z); got != "S2 TODO, S3 TODO, Q1 ASK, F1 TODO" {
			t.Errorf("the new plan holds %s", got)
		}
		props, _ := planHeading(z.file(""))
		if props[propCarriedFrom] != x.Name || props["WORKTREES"] != "" || props["SESSIONS"] != "claude:fresh" {
			t.Errorf("CARRIED_FROM %q, WORKTREES %q, SESSIONS %q", props[propCarriedFrom], props["WORKTREES"], props["SESSIONS"])
		}
		events, err := z.Events()
		if err != nil {
			t.Fatal(err)
		}
		var claims []Event
		for _, e := range events {
			if e.Kind == claimedKind {
				claims = append(claims, e)
			}
		}
		if len(claims) != 1 || claims[0].Watermark != xEvents[len(xEvents)-1].ID {
			t.Errorf("claims %+v, want one with watermark %s", claims, xEvents[len(xEvents)-1].ID)
		}
		if !strings.Contains(out, "Picked up plan "+z.file("")) || !strings.Contains(out, x.Name) {
			t.Errorf("output does not name both plans:\n%s", out)
		}

		again := planFiles(t, z)
		if _, z2 := pickup(t, c, x); z2.Name != z.Name {
			t.Errorf("a second pickup went to %s, not %s", z2.Name, z.Name)
		}
		if after := planFiles(t, z); after != again {
			t.Errorf("a second pickup changed the plan:\n%s\nwas\n%s", after, again)
		}
	})

	t.Run("a plan with nothing open is still claimed", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		x := newPlan(t, Config{Dir: c.Dir, Host: "away"}, "done")
		_, z := pickup(t, c, x)
		events, err := z.Events()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(events, func(e Event) bool { return e.Kind == claimedKind }) {
			t.Errorf("no claim on %s", z.Name)
		}
	})

	t.Run("names a branch origin lacks", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		ctx := testCtx(t)
		top := repoDir(t)
		answerIn(ctx, t, top,
			gittest.Reply{Args: []string{"remote", "get-url", "origin"}, Stdout: "https://github.com/o/r.git\n"},
			gittest.Reply{Args: []string{"rev-parse", "-q", "--verify", "refs/remotes/origin/loop"}, Code: 1},
			gittest.Reply{Args: []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"},
				Stdout: top + "/.git\n" + top + "/.git\n"})
		out, err := c.Pickup(ctx, x.file(""), PickupOptions{Session: "claude:fresh", Worktree: top}, later)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "loop is not on origin") {
			t.Errorf("no warning of the branch:\n%s", out)
		}
		mine, _ := c.ownPlans()
		if props, _ := planHeading(mine[0].file("")); props["WORKTREES"] != top {
			t.Errorf("WORKTREES %q, want the worktree pickup ran in", props["WORKTREES"])
		}
	})

	t.Run("says when it cannot check the branches", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		out, err := c.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:fresh"}, later)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "Could not check that origin has loop") {
			t.Errorf("no word on the unchecked branch:\n%s", out)
		}
	})

	t.Run("an own plan is picked up as before", func(t *testing.T) {
		t.Parallel()
		c, p := carryFixture(t)
		if _, err := c.Pickup(testCtx(t), p.file(""), PickupOptions{Session: "claude:fresh"}, later); err != nil {
			t.Fatal(err)
		}
		mine, _ := c.ownPlans()
		if props, _ := planHeading(p.file("")); len(mine) != 1 || props["SESSIONS"] != "claude:abc claude:fresh" {
			t.Errorf("%d plans, sessions %q", len(mine), props["SESSIONS"])
		}
	})
}
