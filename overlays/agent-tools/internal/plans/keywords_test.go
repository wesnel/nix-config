package plans

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The time at which Org wrote emacs-closed.org.
var orgClosed = time.Date(2026, 10, 14, 16, 29, 0, 0, time.Local)

// A step's or part's heading keyword follows its log, as log writes it, in
// the form Org itself writes.
func TestStepKeywords(t *testing.T) {
	t.Parallel()
	// logged makes a plan from open.org and logs what Org's fixture shows:
	// S1, P1 and F1 done, S2 verified, S3 abandoned.
	logged := func(t *testing.T) Plan {
		t.Helper()
		p := fromFixture(t, "open.org")
		for _, e := range []Event{{Kind: "done", Item: "S1"}, {Kind: "done", Item: "S2"}, {Kind: "verified", Item: "S2"},
			{Kind: "abandoned", Item: "S3", Summary: "not needed"}, {Kind: "done", Item: "P1"}, {Kind: "done", Item: "F1"}} {
			if _, err := p.Log(e, orgClosed); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	t.Run("as Org writes them", func(t *testing.T) {
		p := logged(t)
		got, _ := os.ReadFile(p.file(""))
		want, _ := os.ReadFile("testdata/emacs-closed.org")
		if string(got) != string(want) {
			t.Errorf("differs from Org's own output:\n%s\nwant:\n%s", got, want)
		}
	})

	// A keyword already right is not written again.
	t.Run("already right", func(t *testing.T) {
		p := logged(t)
		old := time.Now().Add(-time.Hour).Truncate(time.Second)
		os.Chtimes(p.file(""), old, old)
		if _, err := p.Log(Event{Kind: "reviewed", Item: "S1"}, day); err != nil {
			t.Fatal(err)
		}
		if info, _ := os.Stat(p.file("")); !info.ModTime().Equal(old) {
			t.Errorf("the plan was rewritten")
		}
	})

	t.Run("reopened", func(t *testing.T) {
		p := logged(t)
		if _, err := p.Log(Event{Kind: "started", Item: "S1"}, day); err != nil {
			t.Fatal(err)
		}
		if got := linesAt(t, p.file(""), "S1", 1); got != "*** STARTED Add the flag\nSCHEDULED: <2026-10-20 Tue>" {
			t.Errorf("reopened:\n%s", got)
		}
		data, _ := os.ReadFile(p.file(""))
		if !strings.Contains(string(data), "** Steps [2/4]\n") {
			t.Errorf("cookie:\n%s", data)
		}
	})

	// A batch writes each event's keyword in turn, as the same calls one at
	// a time do: reopened and closed again, a step takes the batch's time.
	t.Run("reopened and closed in a batch", func(t *testing.T) {
		t.Parallel()
		p := logged(t)
		if _, err := p.LogBatch([]Event{{Kind: "started", Item: "S1"}, {Kind: "done", Item: "S1"}}, day); err != nil {
			t.Fatal(err)
		}
		if got := linesAt(t, p.file(""), "S1", 1); got != "*** DONE Add the flag\nCLOSED: [2026-10-14 Wed 13:05] SCHEDULED: <2026-10-20 Tue>" {
			t.Errorf("closed again:\n%s", got)
		}
	})

	// A log read again after a batch's append fails: the batch is logged
	// all the same, so its events come back, saying their keyword is not
	// written, and a retry would log them twice.
	t.Run("a batch's log unreadable after its append", func(t *testing.T) {
		t.Parallel()
		p := logged(t)
		// A second name for the log: append writes through it, but a read
		// refuses a log that is not its plan's own file.
		link := filepath.Join(t.TempDir(), "log.org")
		if err := os.Link(p.log(), link); err != nil {
			t.Fatal(err)
		}
		out, err := p.LogBatch([]Event{{Kind: "started", Item: "S1"}}, day)
		if err != nil {
			t.Fatalf("a batch whose append succeeded: %v", err)
		}
		if len(out) != 1 || !strings.Contains(out[0].Note, "the event is logged, but not S1's heading keyword") {
			t.Errorf("logged %+v", out)
		}
		os.Remove(link)
		if events := eventsBut(t, p, "property"); len(events) != 7 || events[6].Kind != "started" {
			t.Errorf("events %+v", events)
		}
	})

	// A keyword a batch cannot write is noted only on the events that ask
	// for it: an observation of the same step asked for none.
	t.Run("a batch's observation beside a keyword unwritten", func(t *testing.T) {
		t.Parallel()
		p := fromFixture(t, "open.org")
		os.Symlink("wgn@box.1:1", filepath.Join(p.Dir, ".#"+filepath.Base(p.file(""))))
		out, err := p.LogBatch([]Event{{Kind: "observed", Item: "S1", Summary: "seen"}, {Kind: "done", Item: "S1"}}, day)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 2 || out[0].Note != "" || !strings.Contains(out[1].Note, "Emacs") {
			t.Errorf("logged %+v", out)
		}
	})

	// A part's step is in the part's file, and a heading written without a
	// keyword gets one.
	t.Run("a part's step without a keyword", func(t *testing.T) {
		c := testConfig(t)
		p := newPlan(t, c, "x")
		addItems(t, p.file(""), "** Distribution", "P1")
		made, err := c.New(testCtx(t), NewOptions{Title: "Part", Parent: p.file(""), Part: "P1"}, day)
		if err != nil {
			t.Fatal(err)
		}
		insertUnder(t, made.File, "** Steps", "*** Bare step\n:PROPERTIES:\n:ID: P1.S1\n:END:\n")
		if _, err := p.Log(Event{Kind: "started", Item: "P1.S1"}, day); err != nil {
			t.Fatal(err)
		}
		if got := linesAt(t, made.File, "P1.S1", 0); got != "*** STARTED Bare step" {
			t.Errorf("heading %q", got)
		}
	})

	// Emacs has unsaved changes to the file: the event is still logged, and
	// status shows the keyword the file lacks.
	t.Run("a file Emacs is editing", func(t *testing.T) {
		p := fromFixture(t, "open.org")
		os.Symlink("wgn@box.1:1", filepath.Join(p.Dir, ".#"+filepath.Base(p.file(""))))
		e, err := p.Log(Event{Kind: "done", Item: "S1"}, day)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(e.Note, "Emacs") {
			t.Errorf("note %q", e.Note)
		}
		if events := eventsBut(t, p, "property"); len(events) != 1 {
			t.Errorf("events %+v", events)
		}
		s, err := p.Status()
		if err != nil {
			t.Fatal(err)
		}
		var s1 *Drift
		for i := range s.KeywordDrift {
			if s.KeywordDrift[i].ID == "S1" {
				s1 = &s.KeywordDrift[i]
			}
		}
		if s1 == nil || s1.File != "TODO" || s1.Log != "DONE" {
			t.Errorf("drift %+v", s.KeywordDrift)
		}
		if !strings.Contains(s.Org(), "- Keyword drift: S1 (file TODO, log DONE)") {
			t.Errorf("org:\n%s", s.Org())
		}
	})
}
