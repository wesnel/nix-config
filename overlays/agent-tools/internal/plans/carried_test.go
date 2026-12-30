package plans

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
)

// replaceStored replaces the one occurrence of was in file with now.
func replaceStored(t *testing.T, file, was, now string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), was) != 1 {
		t.Fatalf("%s holds %q %d times, want once", file, was, strings.Count(string(data), was))
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(data), was, now, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// appendStored adds text to the end of file.
func appendStored(t *testing.T, file, text string) {
	t.Helper()
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// carriedPair is two plans of one host named as a carry named them: old,
// whose S1 is done, whose S2 is open and whose Q1 is decided, with next's
// name in its CARRIED_TO, and next, which holds S2 and names old in its
// CARRIED_FROM. S2 is not yet carried in old.
func carriedPair(t *testing.T) (old, next Plan) {
	t.Helper()
	c := testConfig(t)
	old = newPlan(t, c, "loop")
	addItems(t, old.file(""), "** Steps", "S1", "S2")
	if _, err := old.Ask(AskOptions{Question: "Rename it?", Recommendation: "yes"}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Decide("Q1", DecideOptions{Answer: "yes"}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Log(Event{Kind: "done", Item: "S1"}, day); err != nil {
		t.Fatal(err)
	}
	next = newPlan(t, c, "take")
	addItems(t, next.file(""), "** Steps", "S2")
	insertUnder(t, old.file(""), ":HOST: box", ":CARRIED_TO: "+next.Name+"\n")
	insertUnder(t, next.file(""), ":HOST: box", ":CARRIED_FROM: "+old.Name+"\n")
	return old, next
}

// Plans carried before a plan covered its change across sessions keep
// what the carry stored. Every line of it here is written out as it is on
// disk, not by the code that reads it: the old plan's CARRIED heading and
// carried event, and the claimed and withdrawn events a pickup across
// hosts and its withdrawal left in the plan that took the work.
func TestStoredCarry(t *testing.T) {
	t.Parallel()
	stored := func(t *testing.T) (old, next Plan) {
		t.Helper()
		old, next = carriedPair(t)
		replaceStored(t, old.file(""), "*** TODO Step S2\n", "*** CARRIED Step S2\nCLOSED: [2026-10-14 Wed 14:05]\n")
		appendStored(t, old.log(), "* carried S2 — to "+next.Name+"\n:PROPERTIES:\n"+
			":EVENT: 671efba1-1390-448a-828d-4fbeb7af4e67\n:ITEM: S2\n:KIND: carried\n:END:\n[2026-10-14 Wed 14:05]\n")
		appendStored(t, next.log(), "* claimed "+next.Name+" — claims "+old.Name+"\n:PROPERTIES:\n"+
			":EVENT: 4f4503ea-83aa-421b-99f4-7904534f275d\n:ITEM: "+next.Name+"\n:KIND: claimed\n"+
			":WATERMARK: 129d3f9a-62c8-417a-a56e-9d1942810e72\n:END:\n[2026-10-14 Wed 14:06]\n"+
			"* withdrawn "+next.Name+" — withdraws the claim of "+old.Name+"\n:PROPERTIES:\n"+
			":EVENT: 0b0a7c53-5f0e-4d4e-9d0b-0a3c4e1f2a6b\n:ITEM: "+next.Name+"\n:KIND: withdrawn\n:END:\n[2026-10-14 Wed 14:07]\n")
		return old, next
	}
	// kinds are the events of p's log of the three stored kinds, each as
	// "kind item".
	kinds := func(t *testing.T, p Plan) string {
		t.Helper()
		events, err := p.Events()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range events {
			switch e.Kind {
			case "carried", "claimed", "withdrawn":
				out = append(out, e.Kind+" "+e.Item)
			}
		}
		return strings.Join(out, ", ")
	}

	t.Run("the log's events are read", func(t *testing.T) {
		t.Parallel()
		old, next := stored(t)
		if got := kinds(t, old); got != "carried S2" {
			t.Errorf("the old plan's log reads as %q, want its carried event", got)
		}
		if got, want := kinds(t, next), "claimed "+next.Name+", withdrawn "+next.Name; got != want {
			t.Errorf("the next plan's log reads as %q, want %q", got, want)
		}
	})

	t.Run("status shows the carried step settled", func(t *testing.T) {
		t.Parallel()
		old, next := stored(t)
		s, err := old.StatusAt(day)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(s.Carried, " ") != "S2" || len(s.Unsettled) != 0 || len(s.KeywordDrift) != 0 {
			t.Errorf("the old plan: carried %v, unsettled %v, keyword drift %v; want S2 carried and nothing else",
				s.Carried, s.Unsettled, s.KeywordDrift)
		}
		if org := s.Org(); !strings.Contains(org, "- Carried: S2\n") || !strings.Contains(org, "| S2 | Step S2 | carried |") {
			t.Errorf("the old plan's status does not show S2 carried:\n%s", org)
		}
		s, err = next.StatusAt(day)
		if err != nil {
			t.Fatalf("status of the plan holding claimed and withdrawn events: %v", err)
		}
		if strings.Join(s.Unsettled, " ") != "S2" || len(s.Carried) != 0 {
			t.Errorf("the next plan: unsettled %v, carried %v; want S2 open", s.Unsettled, s.Carried)
		}
	})

	t.Run("each brief names the other plan", func(t *testing.T) {
		t.Parallel()
		old, next := stored(t)
		briefs := map[string]func(Plan) (string, error){
			"brief":        func(p Plan) (string, error) { return p.Brief(day) },
			"resume brief": func(p Plan) (string, error) { return p.ResumeBrief(day, ResumeLimit) },
		}
		for name, brief := range briefs {
			got, err := brief(old)
			if err != nil {
				t.Fatal(err)
			}
			if want := "Carried to: " + next.Name; !strings.Contains(got, want) {
				t.Errorf("the old plan's %s lacks %q:\n%s", name, want, got)
			}
			if got, err = brief(next); err != nil {
				t.Fatal(err)
			}
			if want := "Carried from: " + old.Name + "\n"; !strings.Contains(got, want) {
				t.Errorf("the next plan's %s lacks %q:\n%s", name, want, got)
			}
		}
		got, err := next.Brief(day)
		if err != nil {
			t.Fatal(err)
		}
		if want := "Decided in " + old.Name + ":\n- Q1 :: Rename it? yes\n"; !strings.Contains(got, want) {
			t.Errorf("the next plan's brief lacks the old plan's decision %q:\n%s", want, got)
		}
	})

	t.Run("a /clear hands the new session the plan the work went to", func(t *testing.T) {
		t.Parallel()
		ctx := env.With(testCtx(t), env.Process().Set("XDG_STATE_HOME="+t.TempDir()))
		// The hand-over appends to the next plan's log, so nothing is
		// written into that log here but by the package.
		old, next := carriedPair(t)
		c := Config{Dir: old.Dir, Host: old.Host}
		// Only the old plan names the session that ends.
		replaceStored(t, next.file(""), ":SESSIONS: claude:abc\n", ":SESSIONS: claude:xyz\n")
		end := `{"session_id":"abc","hook_event_name":"SessionEnd","reason":"clear","cwd":"/nowhere"}`
		if err := c.SessionEndHook(ctx, []byte(end), time.Now()); err != nil {
			t.Fatal(err)
		}
		out, err := c.SessionHook(ctx, []byte(`{"session_id":"def","source":"clear","cwd":"/nowhere"}`), "claude")
		if err != nil {
			t.Fatal(err)
		}
		if context := hookContext(t, out, "SessionStart"); !strings.Contains(context, "plan "+next.File()) {
			t.Errorf("after /clear the new session is not given the plan the work went to: %q", context)
		}
		if found, err := c.Find(FindOptions{Session: "claude:def"}); err != nil || len(found) != 1 || found[0].Plan != next.File() {
			t.Errorf("the new session's plans: %+v %v", found, err)
		}
	})

	// The carried event is logged by the package here, so the old plan's
	// log still takes the event the last check appends.
	t.Run("the old plan takes no new work", func(t *testing.T) {
		t.Parallel()
		old, next := carriedPair(t)
		if _, err := old.record(Event{Kind: "carried", Item: "S2", Summary: "to " + next.Name}, day); err != nil {
			t.Fatal(err)
		}
		for what, write := range map[string]func() error{
			"a step": func() error {
				_, err := old.AddEntry(EntryOptions{Section: "Steps", Title: "More"}, later)
				return err
			},
			"a follow-up": func() error {
				_, err := old.Followup(FollowupOptions{Title: "More", FoundIn: "S1"}, later)
				return err
			},
			"a question": func() error {
				_, err := old.Ask(AskOptions{Question: "More?", Recommendation: "no"}, later)
				return err
			},
			"a carried step's event": func() error {
				_, err := old.Log(Event{Kind: "done", Item: "S2"}, later)
				return err
			},
		} {
			err := write()
			isRefusal(t, what, err)
			if err != nil && !strings.Contains(err.Error(), next.File()) {
				t.Errorf("%s: the refusal does not name the next plan's file: %v", what, err)
			}
		}
		if _, err := old.Log(Event{Kind: "verified", Item: "S1"}, later); err != nil {
			t.Errorf("verifying a step the old plan kept: %v", err)
		}
	})
}

// The plans a plan's work was carried from are read back along
// CARRIED_FROM, another host's among them.
func TestStoredCarryChain(t *testing.T) {
	t.Parallel()
	t.Run("another host's plan", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		away := newPlan(t, Config{Dir: c.Dir, Host: "away"}, "loop")
		here := newPlan(t, c, "take")
		insertUnder(t, here.file(""), ":HOST: box", ":CARRIED_FROM: "+away.Name+"\n")
		chain, err := here.carriedChain()
		if err != nil {
			t.Fatal(err)
		}
		if len(chain) != 1 || chain[0].Name != away.Name || chain[0].Host != "away" || chain[0].Own {
			t.Errorf("the chain of a plan carried from away's %s: %+v", away.Name, chain)
		}
	})
	t.Run("a missing plan ends it", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		here := newPlan(t, c, "take")
		insertUnder(t, here.file(""), ":HOST: box", ":CARRIED_FROM: 20261001000000-gone.away\n")
		chain, err := here.carriedChain()
		if err != nil || len(chain) != 0 {
			t.Errorf("the chain of a plan carried from a missing one: %+v, %v", chain, err)
		}
	})
}
