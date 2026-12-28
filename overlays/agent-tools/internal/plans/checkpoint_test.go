package plans

import (
	"testing"
	"time"
)

// A checkpoint is a natural stopping point the plan's log shows: a
// hand-back, a sign-pass handed over or signed, or a decision that left no
// question to ask.
func TestCheckpoint(t *testing.T) {
	t.Parallel()
	ctx, c := testCtx(t), testConfig(t)
	p := newPlan(t, c, "x")
	insertUnder(t, p.file(""), "** Questions", question("Q1", "Keep the flag?", "")+question("Q2", "Rename it?", ""))
	addItems(t, p.file(""), "** Steps", "S1")
	at := func() (Checkpoint, bool) { return c.Checkpoint(ctx, "abc", "") }
	if _, ok := at(); ok {
		t.Error("a new plan is at a checkpoint")
	}
	if _, err := p.Decide("Q1", DecideOptions{Answer: "no"}, day); err != nil {
		t.Fatal(err)
	}
	if _, ok := at(); ok {
		t.Error("a decision with Q2 still open is a checkpoint")
	}
	d, err := p.Decide("Q2", DecideOptions{Answer: "yes"}, day)
	if err != nil {
		t.Fatal(err)
	}
	if cp, ok := at(); !ok || cp.Kind != "decided" || cp.Key != d.Event.ID || cp.Plan != p.File() {
		t.Errorf("questions settled: %+v %v (want key %s)", cp, ok, d.Event.ID)
	}
	if _, err := p.Log(Event{Kind: "started", Item: "S1"}, day); err != nil {
		t.Fatal(err)
	}
	if _, ok := at(); ok {
		t.Error("a step started after the checkpoint is still at it")
	}
	if _, err := p.Log(Event{Kind: "done", Item: "S1"}, day); err != nil {
		t.Fatal(err)
	}
	back, err := p.Log(Event{Kind: "handed-back", Item: p.Name}, day.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if cp, ok := at(); !ok || cp.Kind != "handed-back" || cp.Key != back.ID {
		t.Errorf("hand-back: %+v %v", cp, ok)
	}
}

// The plan a session answers for is the one Locate gives it, where its
// commits go. In a main checkout, which many plans name, a plan that holds
// a commit of the session's but does not name it is not the session's: its
// next commit there makes a plan of unplanned work, and that is its plan.
func TestSessionPlanInMainCheckout(t *testing.T) {
	t.Parallel()
	ctx, c := testCtx(t), testConfig(t)
	repo, _ := checkouts(ctx, t, 0)
	old, err := c.Open(locatePlan(ctx, t, c, "old", day, []string{repo}, []string{"other"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Record("", Event{Kind: "committed", Session: "s1", Commit: "Add x"}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Log(Event{Kind: "handed-back", Item: old.Name}, day.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if p, ok := c.sessionPlan(ctx, "s1", repo); ok {
		t.Errorf("a plan naming only the main checkout: %s", p.File())
	}
	if cp, ok := c.Checkpoint(ctx, "s1", repo); ok {
		t.Errorf("checkpoint of another session's plan: %+v", cp)
	}
	r, err := c.RecordCommit(ctx, "s1", repo, Event{Commit: "Add y", Summary: "Add y"}, nil, day.Add(2*time.Minute))
	made, created := r.Plan, r.Created
	if err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	if p, ok := c.sessionPlan(ctx, "s1", repo); !ok || p.File() != made.File() {
		t.Errorf("after the session's commit: %s %v, want %s", p.File(), ok, made.File())
	}
}
