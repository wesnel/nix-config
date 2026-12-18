package plans

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
			if e.Kind == "claimed" {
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

	// The refusal's line is pasted on any host, so it names the plan the
	// work went to by its name, not this host's path to it.
	t.Run("a plan carried elsewhere names the plan to pick up by its name", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		other := newPlan(t, Config{Dir: c.Dir, Host: "away"}, "other")
		if err := x.markCarried(other, later); err != nil {
			t.Fatal(err)
		}
		_, err := c.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:fresh"}, later)
		if err == nil || !strings.Contains(err.Error(), "`agent-plan pickup "+other.Name+"`") || strings.Contains(err.Error(), c.Dir) {
			t.Errorf("the refusal does not name %s by its name alone: %v", other.Name, err)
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
		if !slices.ContainsFunc(events, func(e Event) bool { return e.Kind == "claimed" }) {
			t.Errorf("no claim on %s", z.Name)
		}
	})

	t.Run("a pickup that fails to take the session claims nothing", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		if _, err := c.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:two words"}, later); err == nil {
			t.Fatal("pickup took a session of two words")
		}
		mine, err := c.ownPlans()
		if err != nil || len(mine) != 1 {
			t.Fatalf("pickup left %d plans of this host: %v", len(mine), err)
		}
		if got := itemKeywords(t, mine[0]); got != "S2 TODO, S3 TODO, Q1 ASK, F1 TODO" {
			t.Errorf("the new plan holds %s", got)
		}
		events, err := mine[0].Events()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Kind == "claimed" {
				t.Errorf("a plan no session took claims %s: %+v", x.Name, e)
			}
		}
	})

	t.Run("names a branch origin lacks", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		ctx := testCtx(t)
		top := repoDir(t)
		answerIn(ctx, t, top,
			gittest.Reply{Args: []string{"remote", "get-url", "origin"}, Stdout: "https://github.com/o/r.git\n"},
			gittest.Reply{Args: []string{"for-each-ref", "--format=%(refname)", "refs/remotes/origin/"}, Stdout: "refs/remotes/origin/main\n"},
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

	t.Run("reads origin's branches once for all of the plan's", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		if err := x.SetProperty("", "BRANCHES", []string{"main..loop", "loop..flag"}, later); err != nil {
			t.Fatal(err)
		}
		ctx := testCtx(t)
		top := repoDir(t)
		answerIn(ctx, t, top,
			gittest.Reply{Args: []string{"remote", "get-url", "origin"}, Stdout: "https://github.com/o/r.git\n"},
			gittest.Reply{Args: []string{"for-each-ref", "--format=%(refname)", "refs/remotes/origin/"}, Stdout: "refs/remotes/origin/main\nrefs/remotes/origin/loop\n"},
			gittest.Reply{Args: []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"},
				Stdout: top + "/.git\n" + top + "/.git\n"})
		a := ctx.Value(answersKey{}).(*answers)
		a.mu.Lock()
		script := a.byDir[top]
		var reads atomic.Int32
		a.byDir[top] = func(dir string, env []string, in []byte, args []string) ([]byte, string, int) {
			if len(args) > 0 && args[0] == "for-each-ref" {
				reads.Add(1)
			}
			return script(dir, env, in, args)
		}
		a.mu.Unlock()
		out, err := c.Pickup(ctx, x.file(""), PickupOptions{Session: "claude:fresh", Worktree: top}, later)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "flag is not on origin") || strings.Contains(out, "loop is not on origin") {
			t.Errorf("want a warning of flag alone:\n%s", out)
		}
		if n := reads.Load(); n != 1 {
			t.Errorf("origin's refs read %d times, want once for both branches", n)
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

// claimedPlan is carryFixture's plan X of host "box", which host "away"
// has picked up into its plan Z, with box's Config c.
func claimedPlan(t *testing.T) (c Config, x, z Plan) {
	t.Helper()
	c = testConfig(t)
	x = carryFixtureOn(t, c)
	away := Config{Dir: c.Dir, Host: "away"}
	if _, err := away.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:fresh"}, later); err != nil {
		t.Fatal(err)
	}
	mine, err := away.ownPlans()
	if err != nil || len(mine) != 1 {
		t.Fatalf("away has %d plans: %v", len(mine), err)
	}
	return c, x, mine[0]
}

// replaceIn replaces the one line of file matching pattern with line.
func replaceIn(t *testing.T, file, pattern, line string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("(?m)^" + pattern + "$")
	if n := len(re.FindAllIndex(data, -1)); n != 1 {
		t.Fatalf("%s has %d lines matching %q, want 1", file, n, pattern)
	}
	if err := os.WriteFile(file, re.ReplaceAll(data, []byte(line)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// settledToClaim is carryFixture's plan's keywords once settled to its
// claim.
const settledToClaim = "S1 VERIFIED, S2 CARRIED, S3 CARRIED, S4 VERIFIED, Q1 DROPPED, Q2 DECIDED, F1 CARRIED, F2 DONE"

// The owner of a plan another host claimed settles it to the claiming
// plan as a local carry would, asking first about what it did after the
// claim; it applies only a claim that stands.
func TestApplyClaims(t *testing.T) {
	t.Parallel()
	applied := later.Add(time.Hour)

	t.Run("settles the claimed plan, once", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		zBefore := planFiles(t, z)
		lines := c.applyClaims("", applied)
		if len(lines) != 1 || !strings.Contains(lines[0], x.Name) || !strings.Contains(lines[0], z.Name) {
			t.Errorf("report %q names not both plans", lines)
		}
		if got := itemKeywords(t, x); got != settledToClaim {
			t.Errorf("the claimed plan holds %s", got)
		}
		if x.CarriedTo() != z.Name {
			t.Errorf("CARRIED_TO %q, want %s", x.CarriedTo(), z.Name)
		}
		if after := planFiles(t, z); after != zBefore {
			t.Errorf("applying changed the claiming plan:\n%s\nwas\n%s", after, zBefore)
		}
		xBefore := planFiles(t, x)
		if again := c.applyClaims("", applied.Add(time.Hour)); len(again) != 0 {
			t.Errorf("a second pass reports %q", again)
		}
		if after := planFiles(t, x); after != xBefore {
			t.Errorf("a second pass changed the plan:\n%s\nwas\n%s", after, xBefore)
		}
	})

	t.Run("asks once about work done after the claim", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := x.Log(Event{Kind: "done", Item: "S2"}, later); err != nil {
			t.Fatal(err)
		}
		c.applyClaims("", applied)
		if got := itemKeywords(t, x); got != "S1 VERIFIED, S2 DONE, S3 CARRIED, S4 VERIFIED, Q1 DROPPED, Q2 DECIDED, Q3 ASK, F1 CARRIED, F2 DONE" {
			t.Errorf("the claimed plan holds %s", got)
		}
		qs, err := x.Questions(false)
		if err != nil {
			t.Fatal(err)
		}
		if len(qs) != 1 || !strings.Contains(qs[0].Question, z.Name) || !strings.Contains(qs[0].Context, "S2") {
			t.Errorf("questions %+v, want one naming %s and S2", qs, z.Name)
		}
	})

	t.Run("asks about work done after the claim on an item the claiming plan lacks", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		added, err := x.AddEntry(EntryOptions{Section: "Steps", Title: "Owner's own"}, later)
		if err != nil {
			t.Fatal(err)
		}
		c.applyClaims("", applied)
		qs, err := x.Questions(false)
		if err != nil {
			t.Fatal(err)
		}
		if len(qs) != 1 || !strings.Contains(qs[0].Question, z.Name) || !strings.Contains(qs[0].Context, added.ID) {
			t.Errorf("questions %+v, want one naming %s and %s", qs, z.Name, added.ID)
		}
	})

	t.Run("names another host's plan it could not open", func(t *testing.T) {
		t.Parallel()
		c, x, _ := claimedPlan(t)
		stray := "20261017130500-stray.away"
		if err := os.WriteFile(filepath.Join(c.Dir, stray+".org"), []byte("* Plan\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		lines := c.applyClaims("", applied)
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, stray) }) {
			t.Errorf("applying the claims said %q, want a line naming %s", lines, stray)
		}
		if got := itemKeywords(t, x); !strings.Contains(got, "S2 CARRIED") {
			t.Errorf("the claimed plan holds %s, want it settled all the same", got)
		}
	})

	t.Run("a claim that cannot be applied asks nothing", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := x.Log(Event{Kind: "done", Item: "S2"}, later); err != nil {
			t.Fatal(err)
		}
		if _, err := x.AddEntry(EntryOptions{Section: "Distribution", Title: "A part"}, later); err != nil {
			t.Fatal(err)
		}
		lines := c.applyClaims("", applied)
		if len(lines) != 1 || !strings.Contains(lines[0], "parts' P1 are open") {
			t.Fatalf("applying the claim said %q, want the open part's refusal", lines)
		}
		qs, err := x.Questions(false)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range qs {
			if strings.Contains(q.Question, z.Name) {
				t.Errorf("asked %s %q, though the claim was not applied", q.ID, q.Question)
			}
		}
	})

	t.Run("a question already naming the claim is not asked again", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := x.Log(Event{Kind: "done", Item: "S2"}, later); err != nil {
			t.Fatal(err)
		}
		if _, err := x.Ask(AskOptions{Question: "Keep S2, done after " + z.Name + " claimed it?", Recommendation: "yes"}, later); err != nil {
			t.Fatal(err)
		}
		c.applyClaims("", applied)
		if got := itemKeywords(t, x); got != "S1 VERIFIED, S2 DONE, S3 CARRIED, S4 VERIFIED, Q1 DROPPED, Q2 DECIDED, Q3 ASK, F1 CARRIED, F2 DONE" {
			t.Errorf("the claimed plan holds %s", got)
		}
	})

	// Each plan numbers its new items past the highest it holds, so a step
	// the owner adds to X after the claim and one the claiming host adds
	// to Z can get the same ID.
	t.Run("a step added on each side under one ID stays open in the claimed plan", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		mid := later.Add(time.Minute)
		zs, err := z.AddEntry(EntryOptions{Section: "Steps", Title: "Claimer's own"}, mid)
		if err != nil {
			t.Fatal(err)
		}
		var xs Recorded
		for range 3 {
			if xs, err = x.AddEntry(EntryOptions{Section: "Steps", Title: "Owner's own"}, mid); err != nil {
				t.Fatal(err)
			}
			if xs.ID == zs.ID {
				break
			}
		}
		if xs.ID != zs.ID {
			t.Fatalf("the plans gave %s and %s, not one ID", xs.ID, zs.ID)
		}
		c.applyClaims("", applied)
		if got := itemKeywords(t, x); !strings.Contains(got, "S3 CARRIED") || !strings.Contains(got, xs.ID+" TODO") {
			t.Errorf("the claimed plan holds %s, want S3 CARRIED and %s TODO", got, xs.ID)
		}
	})

	t.Run("a withdrawn claim is not applied", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := z.record(Event{Kind: withdrawnKind, Item: z.Name}, later); err != nil {
			t.Fatal(err)
		}
		before := planFiles(t, x)
		if lines := c.applyClaims("", applied); len(lines) != 0 {
			t.Errorf("report %q", lines)
		}
		if after := planFiles(t, x); after != before {
			t.Errorf("a withdrawn claim changed the plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a half-made plan is not a claim", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		mine := carryFixtureOn(t, c)
		away := Config{Dir: c.Dir, Host: "away"}
		x, err := away.Open(mine.file(""))
		if err != nil {
			t.Fatal(err)
		}
		left, err := x.leftOver()
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := away.takeWork(testCtx(t), x, left, CarryOptions{}, later); err != nil {
			t.Fatal(err)
		}
		before := planFiles(t, mine)
		if lines := c.applyClaims("", applied); len(lines) != 0 {
			t.Errorf("report %q", lines)
		}
		if after := planFiles(t, mine); after != before {
			t.Errorf("a half-made plan changed the plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a claim on a link to another host's plan settles nothing", func(t *testing.T) {
		t.Parallel()
		c, _, z := claimedPlan(t)
		y := carryFixtureOn(t, Config{Dir: c.Dir, Host: "away"})
		linked := "20200101000000-linked." + c.Host
		if err := os.Symlink(filepath.Base(y.file("")), filepath.Join(c.Dir, linked+".org")); err != nil {
			t.Fatal(err)
		}
		yEvents, err := y.Events()
		if err != nil {
			t.Fatal(err)
		}
		replaceIn(t, z.file(""), ":CARRIED_FROM: .*", ":CARRIED_FROM: "+linked)
		replaceIn(t, z.log(), ":WATERMARK: .*", ":WATERMARK: "+yEvents[len(yEvents)-1].ID)
		before := planFiles(t, y)
		lines := c.applyClaims("", applied)
		if len(lines) != 1 || !strings.Contains(lines[0], z.Name) || !strings.Contains(lines[0], linked) {
			t.Errorf("report %q names not the claim and the plan it names", lines)
		}
		if after := planFiles(t, y); after != before {
			t.Errorf("the claim changed another host's plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a plan carried elsewhere is reported, not settled", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		other := newPlan(t, c, "other")
		if err := x.markCarried(other, later); err != nil {
			t.Fatal(err)
		}
		lines := c.applyClaims("", applied)
		if len(lines) != 1 || !strings.Contains(lines[0], z.Name) || !strings.Contains(lines[0], other.Name) {
			t.Errorf("report %q names not both plans", lines)
		}
		if want := "agent-plan withdraw " + z.file(""); len(lines) == 1 && !strings.Contains(lines[0], want) {
			t.Errorf("report %q does not say %q", lines[0], want)
		}
		if x.CarriedTo() != other.Name {
			t.Errorf("CARRIED_TO %q, want %s", x.CarriedTo(), other.Name)
		}
	})

	t.Run("a later carry of the settled plan writes nothing of the claiming plan's", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := x.Log(Event{Kind: "done", Item: "S2"}, later); err != nil {
			t.Fatal(err)
		}
		c.applyClaims("", applied)
		zBefore := planFiles(t, z)
		_, err := c.Carry(testCtx(t), x.file(""), CarryOptions{}, applied)
		if want := "agent-plan pickup " + z.file(""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("carry gave %v, want a refusal saying %q", err, want)
		}
		if after := planFiles(t, z); after != zBefore {
			t.Errorf("the carry changed the claiming plan:\n%s\nwas\n%s", after, zBefore)
		}
	})

	// A /clear hands the next session the plan lastCarriedTo names, and
	// adds the session to it.
	t.Run("a session after /clear stays with this host's plan", func(t *testing.T) {
		t.Parallel()
		c, x, _ := claimedPlan(t)
		c.applyClaims("", applied)
		if got := c.lastCarriedTo(x); got.Name != x.Name {
			t.Errorf("the plan the work was last carried to is %s, want %s", got.Name, x.Name)
		}
	})

	t.Run("a session after /clear follows the work back to this host", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		c.applyClaims("", applied)
		back := applied.Add(time.Hour)
		if _, err := c.Pickup(testCtx(t), z.file(""), PickupOptions{Session: "claude:back"}, back); err != nil {
			t.Fatal(err)
		}
		away := Config{Dir: c.Dir, Host: "away"}
		away.applyClaims("", back.Add(time.Hour))
		w, err := c.Open(z.CarriedTo())
		if err != nil {
			t.Fatalf("%s names no plan it was carried to: %v", z.Name, err)
		}
		if got := c.lastCarriedTo(x); got.Name != w.Name {
			t.Errorf("the plan the work was last carried to is %s, want %s", got.Name, w.Name)
		}
	})

	t.Run("only the plan named", func(t *testing.T) {
		t.Parallel()
		c, x, _ := claimedPlan(t)
		other := newPlan(t, c, "other")
		if lines := c.applyClaims(other.Name, applied); len(lines) != 0 || x.CarriedTo() != "" {
			t.Errorf("applying %s's claims settled %s: %q", other.Name, x.Name, lines)
		}
	})

	t.Run("the owner's pickup applies them", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		_, err := c.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:own"}, applied)
		if err == nil || !strings.Contains(err.Error(), z.Name) {
			t.Errorf("pickup of a settled plan: %v, want a refusal naming %s", err, z.Name)
		}
		if x.CarriedTo() != z.Name {
			t.Errorf("CARRIED_TO %q, want %s", x.CarriedTo(), z.Name)
		}
	})

	t.Run("the owner's carry settles the plan to the claim and refuses", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		before, err := c.ownPlans()
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Carry(testCtx(t), x.file(""), CarryOptions{}, applied)
		if err == nil || !strings.Contains(err.Error(), z.Name) {
			t.Errorf("carry of a claimed plan: %v, want a refusal naming %s", err, z.Name)
		}
		if x.CarriedTo() != z.Name {
			t.Errorf("CARRIED_TO %q, want %s", x.CarriedTo(), z.Name)
		}
		if after, err := c.ownPlans(); err != nil || len(after) != len(before) {
			t.Errorf("carry made a plan here: %d plans, was %d (%v)", len(after), len(before), err)
		}
	})

	// A claim that lost to the owner's own carry leaves that carry to be
	// finished, as a carry stopped before it settled the plan.
	t.Run("the owner's carry of a plan carried elsewhere goes on", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		other := newPlan(t, c, "other")
		if err := x.markCarried(other, later); err != nil {
			t.Fatal(err)
		}
		to, err := c.Carry(testCtx(t), x.file(""), CarryOptions{}, applied)
		if err != nil {
			t.Fatalf("carry: %v", err)
		}
		if to.ID != other.Name || x.CarriedTo() != other.Name {
			t.Errorf("carried to %s, CARRIED_TO %q, want %s, not %s", to.ID, x.CarriedTo(), other.Name, z.Name)
		}
	})

	// Each scan of the other hosts' plans names one it could not open, so
	// the count of those lines is the count of scans.
	t.Run("the owner's pickup reads the other hosts' plans once", func(t *testing.T) {
		t.Parallel()
		c, _, _ := claimedPlan(t)
		other := newPlan(t, c, "other")
		stray := "20261017130500-stray.away"
		if err := os.WriteFile(filepath.Join(c.Dir, stray+".org"), []byte("* Plan\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := c.Pickup(testCtx(t), other.file(""), PickupOptions{Session: "claude:own"}, applied)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(out, stray); n != 1 {
			t.Errorf("pickup named %s %d times, want once:\n%s", stray, n, out)
		}
	})

	// sync answers git in c's repository as a checkout at origin's tip,
	// HEAD holding it unless behind, and fails at the commit after the
	// claims, which is as far as this test follows it.
	sync := func(t *testing.T, c Config, behind bool) (Synced, error) {
		t.Helper()
		ctx := testCtx(t)
		repo := filepath.Dir(c.Dir)
		holds := 0
		if behind {
			holds = 1
		}
		answerIn(ctx, t, repo,
			gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: repo + "\n"},
			gittest.Reply{Args: []string{"symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"}, Stdout: "origin/main\n"},
			gittest.Reply{Args: []string{"fetch"}},
			gittest.Reply{Args: []string{"rev-parse", "-q", "--verify", "refs/remotes/origin/main^{commit}"}, Stdout: tipID + "\n"},
			gittest.Reply{Args: []string{"symbolic-ref", "-q", "--short", "HEAD"}, Stdout: "main\n"},
			gittest.Reply{Args: []string{"rev-parse", "-q", "--verify", "HEAD^{commit}"}, Stdout: tipID + "\n"},
			gittest.Reply{Args: []string{"merge-base", "--is-ancestor", tipID, "HEAD"}, Code: holds},
			gittest.Reply{Args: []string{"ls-tree"}, Stderr: "fatal: stopped here\n", Code: 128})
		return c.Sync(ctx, SyncOptions{})
	}

	t.Run("sync applies them", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		s, err := sync(t, c, false)
		// The stop at the commit's first git call shows X was settled
		// before the commit that sends it was made.
		if err == nil || !strings.Contains(err.Error(), "stopped here") {
			t.Errorf("sync: %v, want it to reach the commit and stop there", err)
		}
		if x.CarriedTo() != z.Name || len(s.Claims) != 1 {
			t.Errorf("CARRIED_TO %q, claims %q; want %s and one line", x.CarriedTo(), s.Claims, z.Name)
		}
	})

	t.Run("sync behind origin leaves them", func(t *testing.T) {
		t.Parallel()
		c, x, _ := claimedPlan(t)
		s, err := sync(t, c, true)
		if err != nil || s.Behind == "" {
			t.Fatalf("sync %+v, %v; want it behind", s, err)
		}
		if x.CarriedTo() != "" || len(s.Claims) != 0 {
			t.Errorf("CARRIED_TO %q, claims %q behind origin", x.CarriedTo(), s.Claims)
		}
	})
}

// Each side of a claim reads its state: the claimed plan names the claim
// its owner has not yet settled, and the claiming plan says whether the
// owner has, as the copy this host has shows. A brief says the same.
func TestClaims(t *testing.T) {
	t.Parallel()
	applied := later.Add(time.Hour)
	brief := func(t *testing.T, p Plan) string {
		t.Helper()
		out, err := p.Brief(applied)
		if err != nil {
			t.Fatal(err)
		}
		resume, err := p.ResumeBrief(applied, ResumeLimit)
		if err != nil {
			t.Fatal(err)
		}
		return out + "\n=== resume brief\n" + resume
	}

	t.Run("the claimed plan names a pending claim", func(t *testing.T) {
		t.Parallel()
		_, x, z := claimedPlan(t)
		states, problems := x.Claims()
		want := []ClaimState{{Plan: z.Name, Host: "away", Claims: x.Name}}
		if !slices.Equal(states, want) || len(problems) != 0 {
			t.Errorf("claims %+v, problems %q, want %+v", states, problems, want)
		}
		if got := brief(t, x); strings.Count(got, "Claimed by "+z.Name) != 2 {
			t.Errorf("brief and resume brief do not each name the claim:\n%s", got)
		}
	})

	t.Run("a plan no one claims names none", func(t *testing.T) {
		t.Parallel()
		_, x := awayPlan(t)
		states, problems := x.Claims()
		if len(states) != 0 || len(problems) != 0 {
			t.Errorf("claims %+v, problems %q", states, problems)
		}
		if got := brief(t, x); strings.Contains(got, "Claimed by") {
			t.Errorf("brief names a claim:\n%s", got)
		}
	})

	t.Run("the claiming plan says whether the owner settled it", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		states, _ := z.Claims()
		want := []ClaimState{{Plan: z.Name, Host: "away", Claims: x.Name}}
		if !slices.Equal(states, want) {
			t.Errorf("before settling, claims %+v, want %+v", states, want)
		}
		if got := brief(t, z); !strings.Contains(got, "not settled") {
			t.Errorf("brief before settling:\n%s", got)
		}
		c.applyClaims("", applied)
		states, _ = z.Claims()
		want[0].SettledTo = z.Name
		if !slices.Equal(states, want) {
			t.Errorf("after settling, claims %+v, want %+v", states, want)
		}
		if got := brief(t, z); !strings.Contains(got, "settled it to this plan") {
			t.Errorf("brief after settling:\n%s", got)
		}
		if states, _ := x.Claims(); len(states) != 0 {
			t.Errorf("the settled plan still names claims %+v", states)
		}
	})

	// The owner carried X to a plan of its own before applying the claim,
	// so the claim will never be applied: Z says so, not that it waits.
	t.Run("the claiming plan says its claimed plan was carried elsewhere", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		other := newPlan(t, c, "other")
		if err := x.markCarried(other, later); err != nil {
			t.Fatal(err)
		}
		states, problems := z.Claims()
		want := []ClaimState{{Plan: z.Name, Host: "away", Claims: x.Name, SettledTo: other.Name}}
		if !slices.Equal(states, want) || len(problems) != 0 {
			t.Errorf("claims %+v, problems %q, want %+v", states, problems, want)
		}
		got := brief(t, z)
		if strings.Contains(got, "not settled") || strings.Count(got, other.Name) < 2 || strings.Count(got, "agent-plan withdraw "+z.Name) != 2 {
			t.Errorf("brief and resume brief:\n%s\nwant each to name %s and how to withdraw %s, not a pending claim", got, other.Name, z.Name)
		}
	})

	t.Run("a withdrawn claim is pending nowhere", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := (Config{Dir: c.Dir, Host: "away"}).Withdraw(z.file(""), applied); err != nil {
			t.Fatal(err)
		}
		if states, _ := x.Claims(); len(states) != 0 {
			t.Errorf("the claimed plan names claims %+v", states)
		}
		states, _ := z.Claims()
		want := []ClaimState{{Plan: z.Name, Host: "away", Claims: x.Name, Withdrawn: true}}
		if !slices.Equal(states, want) {
			t.Errorf("claims %+v, want %+v", states, want)
		}
	})

	// The owner settles X while the claiming host, not yet pulled, logs
	// its withdrawal, as two hosts syncing at once can leave them.
	t.Run("a claim withdrawn after its owner settled it says the work is the claim's", func(t *testing.T) {
		t.Parallel()
		c, _, z := claimedPlan(t)
		c.applyClaims("", applied)
		if _, err := z.record(Event{Kind: withdrawnKind, Item: z.Name}, applied); err != nil {
			t.Fatal(err)
		}
		got := brief(t, z)
		if !strings.Contains(got, "settled it to this plan") {
			t.Errorf("brief:\n%s\nwant it to say the owner settled the plan to it", got)
		}
		if strings.Contains(got, "goes on with it") {
			t.Errorf("brief:\n%s\nsays the owner goes on with a plan it settled", got)
		}
	})

	t.Run("a plan that cannot be read is a problem, not no claim", func(t *testing.T) {
		t.Parallel()
		_, x, z := claimedPlan(t)
		if err := os.Chmod(z.file(""), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(z.file(""), 0o644) })
		states, problems := x.Claims()
		if len(states) != 0 || len(problems) != 1 || !strings.Contains(problems[0], z.Name) {
			t.Errorf("claims %+v, problems %q", states, problems)
		}
		if got := brief(t, x); !strings.Contains(got, "Could not read "+z.Name) {
			t.Errorf("brief does not say what it could not read:\n%s", got)
		}
	})

	t.Run("a claimed plan that cannot be read is a problem, not an unsettled claim", func(t *testing.T) {
		t.Parallel()
		_, x, z := claimedPlan(t)
		if err := os.Chmod(x.file(""), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(x.file(""), 0o644) })
		states, problems := z.Claims()
		if len(states) != 0 || !slices.ContainsFunc(problems, func(l string) bool { return strings.Contains(l, x.Name) }) {
			t.Errorf("claims %+v, problems %q, want no claim and a problem naming %s", states, problems, x.Name)
		}
	})

	t.Run("many claim problems leave the resume brief its goal", func(t *testing.T) {
		t.Parallel()
		_, x := awayPlan(t)
		for i := range 120 {
			name := filepath.Join(filepath.Dir(x.file("")), fmt.Sprintf("20261016%06d-unreadable-plan-with-a-long-name.box.org", i))
			if err := os.WriteFile(name, nil, 0); err != nil {
				t.Fatal(err)
			}
		}
		goal, err := x.Goal("")
		if err != nil {
			t.Fatal(err)
		}
		first, _, _ := strings.Cut(goal, "\n")
		got, err := x.ResumeBrief(later, ResumeLimit)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "Could not") || !strings.Contains(got, "Goal:\n"+first) {
			t.Errorf("resume brief does not name the problems and keep the goal %q:\n%s", first, got)
		}
	})

	t.Run("a claim that cannot be applied is a problem, not a pending claim", func(t *testing.T) {
		t.Parallel()
		_, x, z := claimedPlan(t)
		if _, err := x.AddEntry(EntryOptions{Section: "Distribution", Title: "A part"}, later); err != nil {
			t.Fatal(err)
		}
		states, problems := x.Claims()
		if len(states) != 0 || len(problems) != 1 || !strings.Contains(problems[0], z.Name) || !strings.Contains(problems[0], "P1") {
			t.Errorf("claims %+v, problems %q, want no claim and a problem naming %s and the open part", states, problems, z.Name)
		}
	})

	t.Run("a claimed plan carried elsewhere is a problem, not a pending claim", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		other := newPlan(t, c, "other")
		if err := x.markCarried(other, later); err != nil {
			t.Fatal(err)
		}
		states, problems := x.Claims()
		if len(states) != 0 || len(problems) != 1 || !strings.Contains(problems[0], z.Name) || !strings.Contains(problems[0], other.Name) {
			t.Errorf("claims %+v, problems %q, want no claim and a problem naming %s and %s", states, problems, z.Name, other.Name)
		}
	})

	t.Run("a claimed plan without its log is a problem, not an unsettled claim", func(t *testing.T) {
		t.Parallel()
		_, x, z := claimedPlan(t)
		if err := os.Remove(x.log()); err != nil {
			t.Fatal(err)
		}
		states, problems := z.Claims()
		if len(states) != 0 || !slices.ContainsFunc(problems, func(l string) bool { return strings.Contains(l, x.Name) }) {
			t.Errorf("claims %+v, problems %q, want no claim and a problem naming %s", states, problems, x.Name)
		}
	})

	t.Run("an unreadable plan carried from leaves the claims on this one", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := c.Pickup(testCtx(t), z.file(""), PickupOptions{Session: "claude:back"}, applied); err != nil {
			t.Fatal(err)
		}
		mine, err := c.ownPlans()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(mine, func(p Plan) bool { return p.Name != x.Name })
		if len(mine) != 2 || i < 0 {
			t.Fatalf("this host has plans %v, want %s and the one claiming %s", mine, x.Name, z.Name)
		}
		w := mine[i]
		if err := os.Chmod(x.file(""), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(x.file(""), 0o644) })
		states, problems := z.Claims()
		want := ClaimState{Plan: w.Name, Host: c.Host, Claims: z.Name}
		if !slices.Contains(states, want) || !slices.ContainsFunc(problems, func(l string) bool { return strings.Contains(l, x.Name) }) {
			t.Errorf("claims %+v, problems %q, want %+v and a problem naming %s", states, problems, want, x.Name)
		}
	})
}

// A claim is withdrawn on the host that made it, keeping the claiming
// plan's CARRIED_FROM; its owner then leaves the plan it claimed alone,
// and a later pickup claims it again.
func TestWithdraw(t *testing.T) {
	t.Parallel()
	applied := later.Add(time.Hour)
	away := func(c Config) Config { return Config{Dir: c.Dir, Host: "away"} }
	lastKind := func(t *testing.T, p Plan) string {
		t.Helper()
		events, err := p.Events()
		if err != nil || len(events) == 0 {
			t.Fatalf("%d events: %v", len(events), err)
		}
		return events[len(events)-1].Kind
	}

	t.Run("withdraws a standing claim", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		out, err := away(c).Withdraw(z.file(""), applied)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, x.Name) {
			t.Errorf("output %q does not name %s", out, x.Name)
		}
		if got := lastKind(t, z); got != "withdrawn" {
			t.Errorf("last event %s", got)
		}
		if props, _ := planHeading(z.file("")); props[propCarriedFrom] != x.Name {
			t.Errorf("CARRIED_FROM %q, want %s", props[propCarriedFrom], x.Name)
		}
		before := planFiles(t, x)
		if lines := c.applyClaims("", applied); len(lines) != 0 {
			t.Errorf("report %q", lines)
		}
		if after := planFiles(t, x); after != before {
			t.Errorf("a withdrawn claim changed the plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a second withdraw changes nothing", func(t *testing.T) {
		t.Parallel()
		c, _, z := claimedPlan(t)
		if _, err := away(c).Withdraw(z.file(""), applied); err != nil {
			t.Fatal(err)
		}
		before := planFiles(t, z)
		if _, err := away(c).Withdraw(z.file(""), applied); err != nil {
			t.Fatal(err)
		}
		if after := planFiles(t, z); after != before {
			t.Errorf("a second withdraw changed the plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a re-claim is applied", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if _, err := away(c).Withdraw(z.file(""), applied); err != nil {
			t.Fatal(err)
		}
		if _, err := away(c).Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:fresh"}, applied); err != nil {
			t.Fatal(err)
		}
		if got := lastKind(t, z); got != "claimed" {
			t.Errorf("last event %s after the second pickup", got)
		}
		c.applyClaims("", applied.Add(time.Hour))
		if x.CarriedTo() != z.Name {
			t.Errorf("CARRIED_TO %q, want %s", x.CarriedTo(), z.Name)
		}
	})

	t.Run("refuses once the owner applied the claim", func(t *testing.T) {
		t.Parallel()
		c, _, z := claimedPlan(t)
		c.applyClaims("", applied)
		before := planFiles(t, z)
		_, err := away(c).Withdraw(z.file(""), applied)
		refusedSaying(t, err, "agent-plan pickup "+z.file(""))
		if after := planFiles(t, z); after != before {
			t.Errorf("a refused withdraw changed the plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a plan holding no claim names the plan to pick up by its name", func(t *testing.T) {
		t.Parallel()
		c, x := awayPlan(t)
		// A session of two words stops the pickup after taking the work,
		// before it claims x.
		if _, err := c.Pickup(testCtx(t), x.file(""), PickupOptions{Session: "claude:two words"}, later); err == nil {
			t.Fatal("pickup took a session of two words")
		}
		mine, err := c.ownPlans()
		if err != nil || len(mine) != 1 {
			t.Fatalf("pickup left %d plans of this host: %v", len(mine), err)
		}
		_, err = c.Withdraw(mine[0].file(""), applied)
		if err == nil || !strings.Contains(err.Error(), "holds no claim") || !strings.Contains(err.Error(), "`agent-plan pickup "+x.Name+"`") || strings.Contains(err.Error(), c.Dir) {
			t.Errorf("the refusal does not name %s by its name alone: %v", x.Name, err)
		}
	})

	t.Run("logs nothing when the claimed plan cannot be read", func(t *testing.T) {
		t.Parallel()
		c, x, z := claimedPlan(t)
		if err := os.Chmod(x.file(""), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(x.file(""), 0o644) })
		before := planFiles(t, z)
		if _, err := away(c).Withdraw(z.file(""), applied); err == nil || !strings.Contains(err.Error(), x.Name) {
			t.Errorf("withdraw said %v, want an error naming %s", err, x.Name)
		}
		if after := planFiles(t, z); after != before {
			t.Errorf("withdraw changed the plan:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("refuses a plan with no claim", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		mine := carryFixtureOn(t, c)
		x, err := away(c).Open(mine.file(""))
		if err != nil {
			t.Fatal(err)
		}
		left, err := x.leftOver()
		if err != nil {
			t.Fatal(err)
		}
		z, _, err := away(c).takeWork(testCtx(t), x, left, CarryOptions{}, later)
		if err != nil {
			t.Fatal(err)
		}
		_, err = away(c).Withdraw(z.file(""), applied)
		refusedSaying(t, err, z.Name)
	})

	t.Run("refuses a plan carried from its own host", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		x := carryFixtureOn(t, c)
		got, err := c.Carry(testCtx(t), x.file(""), CarryOptions{}, later)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Withdraw(got.Plan, applied)
		refusedSaying(t, err, x.Name)
	})

	t.Run("refuses another host's plan", func(t *testing.T) {
		t.Parallel()
		c, _, z := claimedPlan(t)
		_, err := c.Withdraw(z.file(""), applied)
		refusedSaying(t, err, "away")
	})
}

// BenchmarkClaims measures the claim scan status, brief, Sync and
// pickup run, over the plans the Goal's budget names: 350 of this host
// and 350 of another, 50 of whose claims the owner already applied and 1
// of which is pending. The plans are made once, for every sub-benchmark,
// and only read by them but sync, which runs last since it applies the
// pending claim. The claims are made by real pickups; the plans no one
// claims are copies of one plan per host. Every plan is at least 6 KB,
// about the median plan's size: the scan reads each plan whole but
// parses only its first heading, status reads and parses its own plan
// whole, and Sync settles each claimed pair by reading both whole.
func BenchmarkClaims(b *testing.B) {
	c := testConfig(b)
	ctx := testCtx(b)
	away := Config{Dir: c.Dir, Host: "away"}
	// A Goal of 6 KB, which the pickup carries into Z with the step.
	goal := strings.Repeat("Run each item of the loop once, and let its flag turn the loop off.\n", 90) +
		"Builds on: the loop.\nQualities: none moves.\nLikely next changes: a second flag."
	claim := func(i int) {
		x := newPlanIn(ctx, b, c, fmt.Sprintf("claimed%d", i))
		if _, err := x.SetSection("", "Goal", goal, day); err != nil {
			b.Fatal(err)
		}
		if _, err := x.AddEntry(EntryOptions{Section: "Steps", Title: "Add the loop", Text: "Done when it runs."}, day); err != nil {
			b.Fatal(err)
		}
		if _, err := away.Pickup(ctx, x.file(""), PickupOptions{Session: "claude:fresh"}, later.Add(time.Duration(i)*time.Minute)); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 50 {
		claim(i)
	}
	if lines := c.applyClaims("", later.AddDate(0, 0, 1)); len(lines) != 50 {
		b.Fatalf("applying the claims said %d lines, not 50: %q", len(lines), lines)
	}
	claim(50)
	for _, host := range []Config{c, away} {
		src := newPlanIn(ctx, b, host, "filler")
		for {
			info, err := os.Stat(src.file(""))
			if err != nil {
				b.Fatal(err)
			}
			if info.Size() >= 6<<10 {
				break
			}
			if _, err := src.AddEntry(EntryOptions{Section: "Steps", Title: "Add the run loop and its flag", Text: "Done when the loop runs each item once, its flag turns it off, and the tests show both."}, day); err != nil {
				b.Fatal(err)
			}
		}
		for i := range 298 {
			name := fmt.Sprintf("%s-filler%d.%s", day.Format("20060102150405"), i, host.Host)
			for _, suffix := range []string{".org", ".log.org", ".log.org.lock"} {
				data, err := os.ReadFile(filepath.Join(c.Dir, src.Name+suffix))
				if err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(c.Dir, name+suffix), data, 0o644); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
	if all, _, err := c.Plans(); err != nil || len(all) != 700 {
		b.Fatalf("made %d plans, not 700: %v", len(all), err)
	}
	b.Run("scan", func(b *testing.B) {
		for b.Loop() {
			if claims, problems := c.claims(""); len(claims) != 51 || len(problems) != 0 {
				b.Fatalf("%d claims, problems %q", len(claims), problems)
			}
		}
	})
	file := filepath.Join(c.Dir, fmt.Sprintf("%s-claimed50.box.org", day.Format("20060102150405")))
	// What reading the claims adds to status and brief.
	b.Run("claims", func(b *testing.B) {
		x, err := c.Open(file)
		if err != nil {
			b.Fatal(err)
		}
		for b.Loop() {
			if states, problems := x.Claims(); len(states) != 1 || len(problems) != 0 {
				b.Fatalf("claims %v, problems %q", states, problems)
			}
		}
	})
	// What agent-plan status does after its Pull, which reaches origin
	// and is left out: open the plan, read its status and claims, and
	// render them.
	b.Run("status", func(b *testing.B) {
		for b.Loop() {
			x, err := c.Open(file)
			if err != nil {
				b.Fatal(err)
			}
			s, err := x.Status()
			if err != nil {
				b.Fatal(err)
			}
			s = x.WithClaims(s)
			if len(s.Claims) != 1 || len(s.ClaimProblems) != 0 || s.Org() == "" {
				b.Fatalf("claims %v, problems %q", s.Claims, s.ClaimProblems)
			}
		}
	})
	// Sync's pass: the scan, then settling each of the 51 claims, the 50
	// already applied ones again, as every Sync does.
	b.Run("sync", func(b *testing.B) {
		for b.Loop() {
			for _, line := range c.applyClaims("", later.AddDate(0, 0, 2)) {
				if strings.HasPrefix(line, "Could not") {
					b.Fatal(line)
				}
			}
		}
	})
}
