package plans

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// status points at work that went quiet and at commits no step accounts
// for.
func TestStaleAndUnrecorded(t *testing.T) {
	t.Parallel()
	// worked makes a plan whose S1 was started at day, and S2 started and
	// done then, with these commits logged.
	worked := func(t *testing.T, commits ...string) Plan {
		t.Helper()
		p := newPlan(t, testConfig(t), "x")
		addItems(t, p.file(""), "** Steps", "S1", "S2")
		events := []Event{{Kind: "started", Item: "S1"}, {Kind: "started", Item: "S2"},
			{Kind: "done", Item: "S2", Commit: "Add the run loop"}}
		for _, c := range commits {
			events = append(events, Event{Kind: "committed", Item: p.Name, Commit: c, Summary: c})
		}
		for _, e := range events {
			if _, err := p.Record(e.Item, e, day); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	t.Run("a step started a day ago", func(t *testing.T) {
		p := worked(t)
		s, err := p.StatusAt(day.Add(24*time.Hour + time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(s.Stale, " ") != "S1" || !strings.Contains(s.Org(), "- Stale, started with nothing logged for a day: S1\n") {
			t.Errorf("stale %v:\n%s", s.Stale, s.Org())
		}
	})

	t.Run("a step started today", func(t *testing.T) {
		p := worked(t)
		if s, _ := p.StatusAt(day.Add(23 * time.Hour)); len(s.Stale) != 0 {
			t.Errorf("stale %v", s.Stale)
		}
	})

	// A fixup, amend or squash commit belongs to the commit it names.
	t.Run("commits no step records", func(t *testing.T) {
		p := worked(t, "Add the run loop", "fixup! Add the run loop", "amend! fixup! Add the run loop",
			"Rename the flag", "squash! Rename the flag")
		s, err := p.StatusAt(day)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(s.Unrecorded, "; "); got != "Rename the flag; squash! Rename the flag" {
			t.Errorf("unrecorded %q", got)
		}
		if !strings.Contains(s.Org(), "- Commits no step records: Rename the flag; squash! Rename the flag\n") {
			t.Errorf("org:\n%s", s.Org())
		}
	})

	// A fixup a done event names is recorded itself, whether or not its
	// target is.
	t.Run("a fixup done by its own revision", func(t *testing.T) {
		p := worked(t, "Rename the flag", "fixup! Rename the flag")
		done := Event{Kind: "done", Item: "S1", Commit: "fixup! Rename the flag", Repository: "o/r",
			Revision: strings.Repeat("a", 40)}
		if _, err := p.Record("S1", done, day); err != nil {
			t.Fatal(err)
		}
		s, err := p.StatusAt(day)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(s.Unrecorded, "; "); got != "Rename the flag" {
			t.Errorf("unrecorded %q", got)
		}
	})

	// A done event that carries a revision names only the commit of that
	// revision, so a second fixup with the same subject stays listed.
	t.Run("two fixups with one subject, one done by its revision", func(t *testing.T) {
		p := worked(t)
		at := func(kind, item, digit string) Event {
			return Event{Kind: kind, Item: item, Commit: "fixup! Rename the flag", Summary: "fixup! Rename the flag",
				Repository: "o/r", Revision: strings.Repeat(digit, 40)}
		}
		for _, e := range []Event{at("committed", p.Name, "a"), at("committed", p.Name, "b"), at("done", "S1", "a")} {
			if _, err := p.Record(e.Item, e, day); err != nil {
				t.Fatal(err)
			}
		}
		s, err := p.StatusAt(day)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(s.Unrecorded, "; "); got != "fixup! Rename the flag" {
			t.Errorf("unrecorded %q", got)
		}
	})

	// A commit that completes a step already verified is recorded by
	// verifying the step again, since done is refused there.
	t.Run("a commit verified on a verified step", func(t *testing.T) {
		p := newPlan(t, testConfig(t), "x")
		addItems(t, p.file(""), "** Steps", "S1")
		for _, e := range []Event{{Kind: "started", Item: "S1"}, {Kind: "done", Item: "S1", Commit: "Add the loop"},
			{Kind: "verified", Item: "S1", Commit: "Add the loop"}} {
			if _, err := p.Log(e, day); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []string{"Add the loop", "Handle the empty loop"} {
			if _, err := p.Record(p.Name, Event{Kind: "committed", Item: p.Name, Commit: c, Summary: c}, day); err != nil {
				t.Fatal(err)
			}
		}
		before, _ := p.StatusAt(day)
		if strings.Join(before.Unrecorded, "; ") != "Handle the empty loop" {
			t.Fatalf("before verifying it, unrecorded %q", before.Unrecorded)
		}
		// The advice the hooks give must be one log accepts here.
		if want := "or `verified` with it where the step is already VERIFIED"; !strings.Contains(before.GapsText(), want) {
			t.Errorf("gaps text lacks %q:\n%s", want, before.GapsText())
		}
		if _, err := p.Log(Event{Kind: "verified", Item: "S1", Commit: "Handle the empty loop"}, day); err != nil {
			t.Fatal(err)
		}
		s, err := p.StatusAt(day)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Unrecorded) != 0 {
			t.Errorf("after verifying it, unrecorded %q", s.Unrecorded)
		}
		if got := strings.Join(s.Steps[0].Commits, "; "); got != "Add the loop; Handle the empty loop" {
			t.Errorf("S1 commits %q", got)
		}
	})

	// The hand-back is the checkpoint: it is refused while a step is
	// unsettled, and the refusal names what the log lacks; once every step
	// is settled, logging it still names the rest, where any other event
	// does not.
	t.Run("a hand-back names them", func(t *testing.T) {
		p := worked(t, "Rename the flag")
		later := day.Add(25 * time.Hour)
		_, err := p.Log(Event{Kind: "handed-back", Item: p.Name, Summary: "Draft PR open"}, later)
		if err == nil {
			t.Fatal("a hand-back with S1 unsettled was logged")
		}
		for _, want := range []string{"while S1 is unsettled", p.file(""), "Commits no step records: Rename the flag\n",
			"Stale, started with nothing logged for a day: S1\n"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q lacks %q", err, want)
			}
		}
		if e, err := p.Log(Event{Kind: "blocked", Item: "S1", Summary: "Waits on the operator"}, later); err != nil || e.Note != "" {
			t.Errorf("blocked: note %q, %v", e.Note, err)
		}
		if _, err := p.Log(Event{Kind: "abandoned", Item: "S1", Summary: "The flag went upstream"}, later); err != nil {
			t.Fatal(err)
		}
		e, err := p.Log(Event{Kind: "handed-back", Item: p.Name, Summary: "Draft PR open"}, later)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(e.Note, "Commits no step records: Rename the flag\n") {
			t.Errorf("note %q lacks the unrecorded commit", e.Note)
		}
		clean := newPlan(t, testConfig(t), "y")
		if e, err := clean.Log(Event{Kind: "handed-back", Item: clean.Name}, later); err != nil || e.Note != "" {
			t.Errorf("a hand-back with nothing missing: note %q, %v", e.Note, err)
		}
	})
}

// A fixup's target may be recorded in an earlier plan of the same work,
// one this plan links under Related or was carried from; one recorded in
// a plan this one does not link, or nowhere, is still unrecorded.
func TestUnrecordedFixupsOfLinkedPlans(t *testing.T) {
	t.Parallel()
	record := func(t *testing.T, p Plan, events ...Event) {
		t.Helper()
		for _, e := range events {
			if _, err := p.Record(e.Item, e, day); err != nil {
				t.Fatal(err)
			}
		}
	}
	// earlier makes a plan in c, with no branch to link it by, whose S1 is
	// done by the commit subject.
	earlier := func(t *testing.T, c Config, slug, subject string) Plan {
		t.Helper()
		made, err := c.New(testCtx(t), NewOptions{Title: "Earlier " + slug, Slug: slug}, day)
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		addItems(t, p.file(""), "** Steps", "S1")
		record(t, p, Event{Kind: "done", Item: "S1", Commit: subject})
		return p
	}
	committed := func(p Plan, subjects ...string) []Event {
		var out []Event
		for _, s := range subjects {
			out = append(out, Event{Kind: "committed", Item: p.Name, Commit: s, Summary: s})
		}
		return out
	}
	unrecordedOf := func(t *testing.T, p Plan) string {
		t.Helper()
		s, err := p.StatusAt(day)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(s.Unrecorded, "; ")
	}
	// carried is a plan carried from one whose S4 is done by "Add the
	// queue", and that plan. Carry also links the plan it carried from
	// under Related; carried takes that link out, so the plan reaches it
	// only through CARRIED_FROM.
	carried := func(t *testing.T) (Plan, Plan) {
		t.Helper()
		c, old := carryFixture(t)
		record(t, old, Event{Kind: "done", Item: "S4", Commit: "Add the queue"})
		made, err := c.Carry(testCtx(t), old.File(), CarryOptions{}, day.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p.file(""))
		if err != nil {
			t.Fatal(err)
		}
		lines := slices.DeleteFunc(strings.Split(string(data), "\n"), func(l string) bool {
			return strings.Contains(l, "[[id:")
		})
		if err := os.WriteFile(p.file(""), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		return old, p
	}

	t.Run("a target a Related plan records", func(t *testing.T) {
		c := testConfig(t)
		linked := earlier(t, c, "linked", "Add the queue")
		unlinked := earlier(t, c, "unlinked", "Add the flag")
		p := newPlan(t, c, "x")
		addItems(t, p.file(""), "** Steps", "S1")
		if _, err := c.Link(p.file(""), linked.file(""), "It began this work.", day); err != nil {
			t.Fatal(err)
		}
		// The plain commit is this plan's own, which the linked plan's
		// done event does not account for.
		record(t, p, committed(p, "fixup! Add the queue", "amend! fixup! Add the queue",
			"fixup! Add the flag", "fixup! Add the gate", "Add the queue")...)
		got := unrecordedOf(t, p)
		if want := "fixup! Add the flag; fixup! Add the gate; Add the queue"; got != want {
			t.Errorf("unrecorded %q, want %q (%s unlinked)", got, want, unlinked.Name)
		}
	})

	// Plans repeat subjects such as "Update flake.lock" across
	// repositories: a done event names a commit only in its own
	// repository, where both events name one.
	t.Run("a target a Related plan records in another repository", func(t *testing.T) {
		c := testConfig(t)
		linked := earlier(t, c, "linked", "Add the queue")
		p := newPlan(t, c, "x")
		if _, err := c.Link(p.file(""), linked.file(""), "It began this work.", day); err != nil {
			t.Fatal(err)
		}
		in := func(e Event, repository, digit string) Event {
			e.Repository, e.Revision = repository, strings.Repeat(digit, 40)
			return e
		}
		record(t, linked,
			in(Event{Kind: "done", Item: "S1", Commit: "Update flake.lock"}, "o/other", "a"),
			in(Event{Kind: "done", Item: "S1", Commit: "Bump the pin"}, "o/r", "b"))
		fixups := committed(p, "fixup! Update flake.lock", "fixup! Bump the pin", "fixup! Add the queue", "squash! Update flake.lock")
		record(t, p, in(fixups[0], "o/r", "c"), in(fixups[1], "o/r", "d"), in(fixups[2], "o/r", "e"), fixups[3])
		if got := unrecordedOf(t, p); got != "fixup! Update flake.lock" {
			t.Errorf("unrecorded %q", got)
		}
	})

	t.Run("a target the plan carried from records", func(t *testing.T) {
		_, p := carried(t)
		record(t, p, committed(p, "fixup! Add the queue", "fixup! Add the gate")...)
		if got := unrecordedOf(t, p); got != "fixup! Add the gate" {
			t.Errorf("unrecorded %q", got)
		}
	})

	// Linked plans are read once a fixup's target is named nowhere in the
	// plan's own log, and not at all where that log settles every fixup.
	// No status result tells the two apart, so the read is counted where
	// unrecorded calls it.
	t.Run("linked plans read only for a fixup the log leaves", func(t *testing.T) {
		commit := func(subject string) Event { return Event{Kind: "committed", Commit: subject} }
		done := func(subject string) Event { return Event{Kind: "done", Item: "S1", Commit: subject} }
		for _, tc := range []struct {
			name         string
			events       []Event
			reads        int
			unrecordedTo string
		}{
			{"every fixup settled", []Event{commit("Add the queue"), commit("fixup! Add the queue"), commit("squash! Add the gate"),
				done("Add the queue"), done("squash! Add the gate")}, 0, ""},
			{"two fixups left", []Event{commit("fixup! Add the queue"), commit("squash! Add the gate"), commit("Add the flag")},
				1, "fixup! Add the queue; squash! Add the gate; Add the flag"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reads := 0
				got := strings.Join(unrecorded(tc.events, func() []Event { reads++; return nil }), "; ")
				if reads != tc.reads || got != tc.unrecordedTo {
					t.Errorf("linked plans read %d times, unrecorded %q; want %d, %q", reads, got, tc.reads, tc.unrecordedTo)
				}
			})
		}
	})

	// A plan carried from whose file cannot be read, though its log can,
	// adds none of its log's events.
	t.Run("a target only an unreadable plan carried from records", func(t *testing.T) {
		old, p := carried(t)
		if err := os.Chmod(old.file(""), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(old.file(""), 0o600) })
		record(t, p, committed(p, "fixup! Add the queue")...)
		if got := unrecordedOf(t, p); got != "fixup! Add the queue" {
			t.Errorf("unrecorded %q", got)
		}
	})

	// A plan carried from records the target though the plan it was
	// carried from in turn cannot be looked up: the nearest plan's events
	// still count.
	t.Run("a target a plan carried from records, past an unresolvable one", func(t *testing.T) {
		old, p := carried(t)
		data, err := os.ReadFile(old.file(""))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Replace(string(data), "* Plan\n:PROPERTIES:\n", "* Plan\n:PROPERTIES:\n:CARRIED_FROM: looped\n", 1)
		if text == string(data) {
			t.Fatal("no Plan properties drawer to add CARRIED_FROM to")
		}
		if err := os.WriteFile(old.file(""), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		looped := Plan{Dir: old.Dir, Name: "looped", Host: old.Host}
		if err := os.Symlink(looped.file(""), looped.file("")); err != nil {
			t.Fatal(err)
		}
		record(t, p, committed(p, "fixup! Add the queue")...)
		if got := unrecordedOf(t, p); got != "" {
			t.Errorf("unrecorded %q", got)
		}
	})

	// Each fixup logged done by its own revision is recorded, though its
	// target is recorded only in the linked plan.
	t.Run("fixups done by their own revisions", func(t *testing.T) {
		c := testConfig(t)
		linked := earlier(t, c, "linked", "Add the queue")
		p := newPlan(t, c, "x")
		addItems(t, p.file(""), "** Steps", "S1", "S2")
		if _, err := c.Link(p.file(""), linked.file(""), "It began this work.", day); err != nil {
			t.Fatal(err)
		}
		record(t, p, committed(p, "fixup! Add the queue", "squash! Add the queue")...)
		record(t, p,
			Event{Kind: "done", Item: "S1", Commit: "fixup! Add the queue", Repository: "o/r", Revision: strings.Repeat("a", 40)},
			Event{Kind: "done", Item: "S2", Commit: "squash! Add the queue", Repository: "o/r", Revision: strings.Repeat("b", 40)})
		if got := unrecordedOf(t, p); got != "" {
			t.Errorf("unrecorded %q", got)
		}
	})
}
