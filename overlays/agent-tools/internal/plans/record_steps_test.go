package plans

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

var (
	revA = strings.Repeat("a", 40)
	revB = strings.Repeat("b", 40)
)

// stepPlan makes a repository with two linked worktrees and a plan that
// names the first, with steps S1 "Add the flag", S2 "Test the flag" and S3
// "Document the flag".
func stepPlan(t *testing.T) (ctx context.Context, c Config, linked []string, p Plan) {
	t.Helper()
	ctx, c = testCtx(t), testConfig(t)
	_, linked = checkouts(ctx, t, 2)
	p, err := c.Open(locatePlan(ctx, t, c, "x", day, []string{linked[0]}, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Add the flag", "Test the flag", "Document the flag"} {
		if _, err := p.AddEntry(EntryOptions{Section: "Steps", Title: title}, day); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, c, linked, p
}

// commitOf is the event the commit hook hands RecordCommit for a commit
// with subject and revision in the worktree at top.
func commitOf(top, subject, revision string) Event {
	e := Event{Commit: subject, Summary: subject, Branch: "w0", Worktree: top, Revision: revision}
	if revision != "" {
		e.Repository = "o/r"
	}
	return e
}

// doneOf is the done events p's log holds for item.
func doneOf(t *testing.T, p Plan, item string) []Event {
	t.Helper()
	events, err := p.Events()
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(events, func(e Event) bool { return e.Kind != "done" || e.Item != item })
}

func outcomes(steps []StepOutcome) string {
	var out []string
	for _, s := range steps {
		out = append(out, s.ID+" "+string(s.Result)+" "+s.Title)
	}
	return strings.Join(out, ", ")
}

func setUp(t *testing.T, p Plan, events ...Event) {
	t.Helper()
	for _, e := range events {
		if _, err := p.record(e, day); err != nil {
			t.Fatal(err)
		}
	}
}

func keywordOf(t *testing.T, p Plan, id string) string {
	t.Helper()
	s, err := p.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range s.Steps {
		if step.ID == id {
			return step.Keyword
		}
	}
	t.Fatalf("status has no step %s", id)
	return ""
}

// A commit whose trailers name steps logs done for each, after its
// committed event, with the commit's identity and the hook call's session.
func TestRecordCommitSteps(t *testing.T) {
	t.Parallel()
	t.Run("logs done for each named step", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revA), []string{"S1", "S2"}, day)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := outcomes(r.Steps), "S1 done Add the flag, S2 done Test the flag"; got != want {
			t.Errorf("outcomes %q, want %q", got, want)
		}
		events, _ := p.Events()
		var tail []string
		for _, e := range events[max(0, len(events)-3):] {
			tail = append(tail, e.Kind+" "+e.Item)
		}
		if got, want := strings.Join(tail, ", "), "committed "+p.Name+", done S1, done S2"; got != want {
			t.Errorf("the log ends %q, want %q", got, want)
		}
		done := doneOf(t, p, "S1")
		if len(done) != 1 {
			t.Fatalf("%d done events for S1, want 1", len(done))
		}
		if e := done[0]; e.Revision != revA || e.Repository != "o/r" || e.Commit != "Add the flag" || e.Session != "s1" ||
			e.Worktree != linked[0] || e.Branch != "w0" {
			t.Errorf("done event %+v", e)
		}
		if text, _ := os.ReadFile(p.file("")); !strings.Contains(string(text), "*** DONE Add the flag\n") ||
			!strings.Contains(string(text), "*** TODO Document the flag\n") {
			t.Errorf("the headings do not follow the log:\n%s", text)
		}
	})

	t.Run("a step named twice", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revA), []string{"S1", "S2", "S1"}, day)
		if got, want := outcomes(r.Steps), "S1 done Add the flag, S2 done Test the flag"; err != nil || got != want {
			t.Errorf("outcomes %q, %v; want %q", got, err, want)
		}
		if n := len(doneOf(t, p, "S1")); n != 1 {
			t.Errorf("%d done events for S1, want 1", n)
		}
	})

	t.Run("once per step and revision", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		for i, want := range []string{"S1 done Add the flag", "S1 recorded Add the flag"} {
			r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revA), []string{"S1"}, day)
			if got := outcomes(r.Steps); err != nil || got != want {
				t.Errorf("call %d: outcomes %q, %v; want %q", i+1, got, err, want)
			}
		}
		if n := len(doneOf(t, p, "S1")); n != 1 {
			t.Errorf("%d done events for S1 after the hook ran twice, want 1", n)
		}
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revB), []string{"S1"}, day)
		if got := outcomes(r.Steps); err != nil || got != "S1 done Add the flag" {
			t.Errorf("the amended commit: outcomes %q, %v", got, err)
		}
		if n := len(doneOf(t, p, "S1")); n != 2 {
			t.Errorf("%d done events for S1 after its commit was amended, want 2", n)
		}
	})

	t.Run("a verified step stays verified", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		setUp(t, p, Event{Kind: "done", Item: "S1"}, Event{Kind: "verified", Item: "S1"},
			Event{Kind: "done", Item: "S2"}, Event{Kind: "verified", Item: "S2"})
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revA), []string{"S1"}, day)
		if got := outcomes(r.Steps); err != nil || got != "S1 done Add the flag" {
			t.Errorf("with a session: outcomes %q, %v", got, err)
		}
		if got := keywordOf(t, p, "S1"); got != "VERIFIED" {
			t.Errorf("S1 is %s after the hook's done, want VERIFIED", got)
		}
		if n := len(doneOf(t, p, "S1")); n != 2 {
			t.Errorf("%d done events for S1, want the agent's and the hook's", n)
		}
		r, err = c.RecordCommit(ctx, "", linked[0], commitOf(linked[0], "Test the flag", revB), []string{"S2"}, day)
		if got := outcomes(r.Steps); err != nil || got != "S2 verified Test the flag" {
			t.Errorf("with no session: outcomes %q, %v", got, err)
		}
		if got, n := keywordOf(t, p, "S2"), len(doneOf(t, p, "S2")); got != "VERIFIED" || n != 1 {
			t.Errorf("S2 is %s with %d done events, want VERIFIED with 1", got, n)
		}
	})

	t.Run("an abandoned or carried step gets nothing", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		setUp(t, p, Event{Kind: "abandoned", Item: "S2", Summary: "went upstream"}, Event{Kind: carriedKind, Item: "S3"})
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revA), []string{"S2", "S3"}, day)
		if got, want := outcomes(r.Steps), "S2 abandoned Test the flag, S3 carried Document the flag"; err != nil || got != want {
			t.Errorf("outcomes %q, %v; want %q", got, err, want)
		}
		if n := len(doneOf(t, p, "S2")) + len(doneOf(t, p, "S3")); n != 0 {
			t.Errorf("%d done events for settled steps, want none", n)
		}
		if got := keywordOf(t, p, "S2") + " " + keywordOf(t, p, "S3"); got != "ABANDONED CARRIED" {
			t.Errorf("keywords %s", got)
		}
	})

	t.Run("an ID the plan lacks", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", revA), []string{"S9", "S1"}, day)
		if got, want := outcomes(r.Steps), "S9 unknown , S1 done Add the flag"; err != nil || got != want {
			t.Errorf("outcomes %q, %v; want %q", got, err, want)
		}
		if n := len(doneOf(t, p, "S9")); n != 0 {
			t.Errorf("%d done events for S9, want none", n)
		}
	})

	t.Run("a part's worktree", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		locatePart(ctx, t, c, p.file(""), "P1", []string{linked[1]}, nil)
		if _, err := p.AddEntry(EntryOptions{Section: "Steps", Part: "P1", Title: "Add the part"}, day); err != nil {
			t.Fatal(err)
		}
		r, err := c.RecordCommit(ctx, "s1", linked[1], commitOf(linked[1], "Add the part", revA), []string{"S1", "P1.S1", "P2.S1"}, day)
		if got, want := outcomes(r.Steps), "S1 part , P1.S1 done Add the part, P2.S1 unknown "; err != nil || got != want || r.Part != "P1" {
			t.Errorf("in the part's worktree: outcomes %q, part %q, %v; want %q", got, r.Part, err, want)
		}
		if n := len(doneOf(t, p, "S1")); n != 0 {
			t.Errorf("%d done events for the plan's own S1 from a commit in the part's worktree, want none", n)
		}
		r, err = c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Fix the part", revB), []string{"P1.S1"}, day)
		if got, want := outcomes(r.Steps), "P1.S1 done Add the part"; err != nil || got != want || r.Part != "" {
			t.Errorf("in the plan's worktree: outcomes %q, part %q, %v; want %q", got, r.Part, err, want)
		}
	})

	t.Run("a commit with no revision", func(t *testing.T) {
		t.Parallel()
		ctx, c, linked, p := stepPlan(t)
		r, err := c.RecordCommit(ctx, "s1", linked[0], commitOf(linked[0], "Add the flag", ""), []string{"S1"}, day)
		if got, want := outcomes(r.Steps), "S1 unresolved Add the flag"; err != nil || got != want {
			t.Errorf("outcomes %q, %v; want %q", got, err, want)
		}
		if n := len(doneOf(t, p, "S1")); n != 0 {
			t.Errorf("%d done events for a commit with no revision, want none", n)
		}
	})
}

// A done that carries a session is the commit hook's: it leaves a VERIFIED
// step VERIFIED, and settles any other as an agent's done does.
func TestStepStateHookDone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		events []Event
		want   string
	}{
		"the hook's done after verified": {[]Event{{Kind: "done", Item: "S1"}, {Kind: "verified", Item: "S1"},
			{Kind: "done", Item: "S1", Session: "s1"}}, kwVerified},
		"an agent's done after verified": {[]Event{{Kind: "done", Item: "S1"}, {Kind: "verified", Item: "S1"},
			{Kind: "done", Item: "S1"}}, kwDone},
		"the hook's done on a started step": {[]Event{{Kind: "started", Item: "S1"},
			{Kind: "done", Item: "S1", Session: "s1"}}, kwDone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := stepState(c.events, "S1"); got != c.want {
				t.Errorf("stepState = %s, want %s", got, c.want)
			}
		})
	}
}

// Status lists a step's commits once per revision: the hook logs done
// again for an amended commit, and an agent may log done for the same
// revision the hook did.
func TestStatusCommitsOncePerRevision(t *testing.T) {
	t.Parallel()
	_, _, _, p := stepPlan(t)
	done := func(revision string) Event {
		return Event{Kind: "done", Item: "S1", Commit: "Add the flag", Repository: "o/r", Revision: revision}
	}
	setUp(t, p, done(revA), done(revA), done(revB), Event{Kind: "done", Item: "S1", Commit: "Add the flag"})
	s, err := p.Status()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(s.Steps[0].Commits); got != 3 {
		t.Errorf("S1 lists %d commits %q, want 3: one for each revision and one for the done with none", got, s.Steps[0].Commits)
	}
}

// A part whose worktree has a commit has begun, so status no longer lists
// it as ready to start.
func TestPartBegunByCommit(t *testing.T) {
	t.Parallel()
	ctx, c, linked, p := stepPlan(t)
	locatePart(ctx, t, c, p.file(""), "P1", []string{linked[1]}, nil)
	ready := func() []string {
		t.Helper()
		s, err := p.Status()
		if err != nil {
			t.Fatal(err)
		}
		return s.Ready
	}
	if got := ready(); !slices.Contains(got, "P1") {
		t.Fatalf("before any commit, parts ready %q lack P1", got)
	}
	if _, err := c.RecordCommit(ctx, "s1", linked[1], commitOf(linked[1], "Add the part", revA), nil, day); err != nil {
		t.Fatal(err)
	}
	if got := ready(); slices.Contains(got, "P1") {
		t.Errorf("after a commit in its worktree, parts ready %q still hold P1", got)
	}
}
