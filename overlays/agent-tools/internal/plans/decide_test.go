package plans

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// otherHosts opens, as this host, a plan of another host's beside p.
func otherHosts(t *testing.T, p Plan) Plan {
	t.Helper()
	theirs := newPlan(t, Config{Dir: p.Dir, Host: "other"}, "y")
	other, _ := Config{Dir: p.Dir, Host: "box"}.Open(theirs.file(""))
	return other
}

// fromFixture makes a plan whose file is the fixture name, which is
// testdata/open.org or Org's output from it, both of a plan in the old
// form, 2026-10-14-x.box.
func fromFixture(t *testing.T, name string) Plan {
	t.Helper()
	p := newPlan(t, testConfig(t), "x")
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.file(""), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// lines is the file's lines from the heading with ID id: the heading and
// the n lines after it.
func linesAt(t *testing.T, file, id string, n int) string {
	t.Helper()
	data, _ := os.ReadFile(file)
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		if l == ":CUSTOM_ID: "+id || l == ":ID: "+id {
			for i >= 0 && level(lines[i]) == 0 {
				i--
			}
			return strings.Join(lines[i:min(i+1+n, len(lines))], "\n")
		}
	}
	t.Fatalf("no %s in %s", id, file)
	return ""
}

// The time at which Org wrote the emacs-archive fixtures.
var orgArchived = time.Date(2026, 10, 14, 16, 33, 0, 0, time.Local)

func TestDecide(t *testing.T) {
	t.Parallel()
	// A decided question stays where it is, settled as Org settles it, with
	// the operator's answer, and the log records it.
	t.Run("in place", func(t *testing.T) {
		p := fromFixture(t, "open.org")
		got, err := p.Decide("Q1", DecideOptions{Answer: "drop it"}, orgArchived)
		if err != nil {
			t.Fatal(err)
		}
		if got.Question != "Q1" || got.State != "DECIDED" || got.File != p.file("") {
			t.Errorf("decided %+v", got)
		}
		if got, want := linesAt(t, p.file(""), "Q1", 1), linesAt(t, "testdata/emacs-archive-decided.org", "Q1", 1); got != want {
			t.Errorf("heading:\n%s\nwant Org's:\n%s", got, want)
		}
		if entry := linesAt(t, p.file(""), "Q1", 7); !strings.Contains(entry, ":RECOMMENDATION: no, drop it\n:ANSWER: drop it\n:END:\nNothing reads it.") {
			t.Errorf("entry:\n%s", entry)
		}
		events := eventsBut(t, p, "property")
		if len(events) != 1 || events[0].Kind != "decided" || events[0].Item != "Q1" || events[0].Summary != "drop it" {
			t.Errorf("events %+v", events)
		}
		if qs, _ := p.Questions(true); len(qs) != 0 {
			t.Errorf("still open: %+v", qs)
		}
	})

	t.Run("part's question", func(t *testing.T) {
		_, p := openQuestions(t)
		got, err := p.Decide("P1.Q1", DecideOptions{Answer: "yes"}, day)
		if err != nil || got.File != p.file("P1") {
			t.Errorf("a part's question: %+v, %v", got, err)
		}
		if qs, _ := p.Questions(true); ids(qs) != "Q1 Q2" {
			t.Errorf("left open: %s", ids(qs))
		}
	})

	t.Run("dropped", func(t *testing.T) {
		_, p := openQuestions(t)
		got, err := p.Decide("Q2", DecideOptions{Answer: "moot after Q1", Drop: true}, day)
		if err != nil || got.State != "DROPPED" {
			t.Fatalf("dropped %+v, %v", got, err)
		}
		if entry := linesAt(t, p.file(""), "Q2", 1); entry != "*** DROPPED Rename the command? :ARCHIVE:\nCLOSED: [2026-10-14 Wed 13:05]" {
			t.Errorf("entry:\n%s", entry)
		}
		if qs, _ := p.Questions(false); ids(qs) != "Q1" {
			t.Errorf("left open: %s", ids(qs))
		}
	})

	// A new decision replaces a settled one, which Org then shows as
	// SUPERSEDED, keeping when it was closed.
	t.Run("superseding", func(t *testing.T) {
		p := fromFixture(t, "open.org")
		if _, err := p.Decide("Q1", DecideOptions{Answer: "drop it"}, orgArchived); err != nil {
			t.Fatal(err)
		}
		asked, err := p.Ask(AskOptions{Question: "Keep the old flag after all?", Recommendation: "yes"}, day)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Decide(asked.ID, DecideOptions{Answer: "yes", Supersedes: "Q1"}, day); err != nil {
			t.Fatal(err)
		}
		if got, want := linesAt(t, p.file(""), "Q1", 1), linesAt(t, "testdata/emacs-archive.org", "Q1", 1); got != want {
			t.Errorf("superseded:\n%s\nwant Org's:\n%s", got, want)
		}
		if entry := linesAt(t, p.file(""), asked.ID, 7); !strings.Contains(entry, ":ANSWER: yes\n:SUPERSEDES: Q1\n:END:") {
			t.Errorf("the new decision:\n%s", entry)
		}
		if ds, _ := p.Decisions(true); decisionIDs(ds) != asked.ID {
			t.Errorf("decisions %s", decisionIDs(ds))
		}
	})

	t.Run("refused/superseding an open question", func(t *testing.T) {
		_, p := openQuestions(t)
		before, _ := os.ReadFile(p.file(""))
		_, err := p.Decide("Q1", DecideOptions{Answer: "x", Supersedes: "Q2"}, day)
		isRefusal(t, "superseding an open question", err)
		if after, _ := os.ReadFile(p.file("")); string(after) != string(before) {
			t.Errorf("the plan changed:\n%s", after)
		}
	})

	for _, c := range []struct {
		what, id string
		o        DecideOptions
	}{
		{"an unknown question", "Q9", DecideOptions{Answer: "x"}},
		{"a decided one", "Q3", DecideOptions{Answer: "x"}},
		{"a step", "P1", DecideOptions{Answer: "x"}},
		{"an answer with newlines", "Q2", DecideOptions{Answer: "x\n* forged"}},
		{"an empty answer", "Q2", DecideOptions{Answer: " "}},
		{"superseding an unknown question", "Q2", DecideOptions{Answer: "x", Supersedes: "Q9"}},
		{"dropping and superseding", "Q2", DecideOptions{Answer: "x", Drop: true, Supersedes: "Q3"}},
	} {
		t.Run("refused/"+c.what, func(t *testing.T) {
			_, p := openQuestions(t)
			_, err := p.Decide(c.id, c.o, day)
			isRefusal(t, c.what, err)
		})
	}

	t.Run("refused/another host's plan", func(t *testing.T) {
		_, p := openQuestions(t)
		_, err := otherHosts(t, p).Decide("Q1", DecideOptions{Answer: "x"}, day)
		isRefusal(t, "another host's plan", err)
	})
}

func TestDropQuestions(t *testing.T) {
	t.Parallel()
	// Each line "PLAN QID REASON" drops QID of PLAN, a name or a file, with
	// the rest of the line as why; blank lines are skipped.
	t.Run("drops each", func(t *testing.T) {
		t.Parallel()
		c, p := openQuestions(t)
		q := newPlan(t, c, "y")
		insertUnder(t, q.file(""), "** Questions", "*** ASK Keep it?\n:PROPERTIES:\n:ID: Q1\n:RECOMMENDATION: yes\n:END:\n")
		got, err := c.DropQuestions(p.Name+" Q2 moot after Q1\n\n"+q.file("")+" Q1  stale since the merge \n"+p.Name+" P1.Q1 split already", "subagent", day)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 || got[0].File != p.file("") || got[0].Answer != "moot after Q1" || got[1].File != q.file("") ||
			got[1].Answer != "stale since the merge" || got[2].File != p.file("P1") {
			t.Errorf("dropped %+v", got)
		}
		for _, d := range got {
			if d.State != "DROPPED" || d.Event.Role != "subagent" {
				t.Errorf("dropped %+v", d)
			}
		}
		if qs, _ := p.Questions(true); ids(qs) != "Q1" {
			t.Errorf("left open in %s: %s", p.Name, ids(qs))
		}
		if qs, _ := q.Questions(true); len(qs) != 0 {
			t.Errorf("left open in %s: %s", q.Name, ids(qs))
		}
	})

	// One bad line refuses them all, before any plan changes.
	for what, line := range map[string]string{
		"an unknown plan":      "2026-10-14-nothing.box Q1 why",
		"a settled question":   "{p} Q3 why",
		"a step":               "{p} P1 why",
		"no reason":            "{p} Q1",
		"another host's plan":  "{theirs} Q1 why",
		"the same line twice":  "{p} Q2 again",
		"a question twice":     "{file} Q2 by its file",
		"an unknown question":  "{p} Q9 why",
		"a reason too short":   "{p}",
		"a line of whitespace": "{p} Q1 \t",
		// A nonbreaking space and an em space: Go's regexp \S takes them,
		// and TrimSpace drops them.
		"a reason of Unicode whitespace": "{p} Q1 \xc2\xa0\xe2\x80\x83",
	} {
		t.Run("refused/"+what, func(t *testing.T) {
			t.Parallel()
			c, p := openQuestions(t)
			theirs := newPlan(t, Config{Dir: c.Dir, Host: "other"}, "z")
			insertUnder(t, theirs.file(""), "** Questions", "*** ASK Keep it?\n:PROPERTIES:\n:ID: Q1\n:RECOMMENDATION: yes\n:END:\n")
			line = strings.NewReplacer("{p}", p.Name, "{file}", p.file(""), "{theirs}", theirs.Name).Replace(line)
			before, _ := os.ReadFile(p.file(""))
			_, err := c.DropQuestions(p.Name+" Q2 moot\n"+line+"\n", "", day)
			isRefusal(t, what, err)
			if after, _ := os.ReadFile(p.file("")); string(after) != string(before) {
				t.Errorf("the plan changed:\n%s", after)
			}
		})
	}

	t.Run("refused/no lines", func(t *testing.T) {
		t.Parallel()
		c, _ := openQuestions(t)
		_, err := c.DropQuestions("\n \n", "", day)
		isRefusal(t, "no lines", err)
	})
}

// The status line names the session's open questions, and nothing else.
func TestStatusLine(t *testing.T) {
	t.Parallel()
	t.Run("the session's open questions", func(t *testing.T) {
		c, _ := openQuestions(t)
		if got := c.StatusLine(testCtx(t), []byte(`{"session_id":"abc","cwd":"/nowhere","workspace":{"current_dir":"/nowhere"}}`)); got != "3 open questions · /questions" {
			t.Errorf("status line %q", got)
		}
	})

	// Retro proposals are papercuts, counted apart from the questions about
	// the work, which brag items stay among.
	t.Run("papercuts apart from questions", func(t *testing.T) {
		t.Parallel()
		c, p := openQuestions(t)
		in := []byte(`{"session_id":"abc"}`)
		for _, kind := range []string{"retro", "brag"} {
			if _, err := p.Ask(AskOptions{Question: "Q?", Recommendation: "yes", Kind: kind}, day); err != nil {
				t.Fatal(err)
			}
		}
		if got := c.StatusLine(t.Context(), in); got != "4 open questions · /questions · 1 papercut · /retro" {
			t.Errorf("status line %q", got)
		}
		if _, err := p.Ask(AskOptions{Question: "Deny it?", Recommendation: "yes", Kind: "retro"}, day); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"Q1", "Q2", "Q5"} {
			if _, err := p.Decide(id, DecideOptions{Answer: "x"}, day); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.Decide("P1.Q1", DecideOptions{Answer: "x"}, day); err != nil {
			t.Fatal(err)
		}
		if got := c.StatusLine(t.Context(), in); got != "2 papercuts · /retro" {
			t.Errorf("status line with only papercuts %q", got)
		}
	})

	for name, in := range map[string]string{
		"another session": `{"session_id":"zzz","cwd":"/nowhere"}`,
		"not JSON":        `not json`,
		"no input":        ``,
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := openQuestions(t)
			if got := c.StatusLine(testCtx(t), []byte(in)); got != "" {
				t.Errorf("%q: status line %q", in, got)
			}
		})
	}

	// Emacs's mode line sends only the directory of the buffer's file.
	t.Run("a linked worktree's plan, given only a directory in it", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, linked := checkouts(ctx, t, 1)
		top := linked[0]
		sub := filepath.Join(top, "lisp")
		os.MkdirAll(sub, 0o755)
		answerIn(ctx, t, sub,
			gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: top + "\n"},
			gittest.Reply{Args: []string{"branch", "--show-current"}, Stdout: "w0\n"})
		made, err := c.New(ctx, NewOptions{Title: "T", Slug: "x", Worktrees: []string{top}}, day)
		if err != nil {
			t.Fatal(err)
		}
		insertUnder(t, made.File, "** Questions", question("Q1", "Keep it?", ""))
		in, _ := json.Marshal(map[string]string{"cwd": sub})
		if got := c.StatusLine(ctx, in); got != "1 open question · /questions" {
			t.Errorf("status line %q", got)
		}
		elsewhere, _ := json.Marshal(map[string]string{"cwd": t.TempDir()})
		if got := c.StatusLine(ctx, elsewhere); got != "" {
			t.Errorf("status line outside the worktree %q", got)
		}
	})

	// Of two plans naming the session, the one that also names the linked
	// worktree it runs in is where its commits go, though the other is
	// newer.
	t.Run("the plan Locate gives the session in its worktree", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, linked := checkouts(ctx, t, 1)
		here := locatePlan(ctx, t, c, "here", day, []string{linked[0]}, []string{"claude:abc"})
		insertUnder(t, here, "** Questions", question("Q1", "Keep it?", ""))
		locatePlan(ctx, t, c, "newer", day.Add(time.Hour), nil, []string{"claude:abc"})
		in, _ := json.Marshal(map[string]string{"session_id": "abc", "cwd": linked[0]})
		if got := c.StatusLine(ctx, in); got != "1 open question · /questions" {
			t.Errorf("status line %q, want the question of the plan naming the worktree", got)
		}
	})

	t.Run("after", testStatusLineAfter)
}
