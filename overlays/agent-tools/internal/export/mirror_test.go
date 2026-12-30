package export

import (
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/plans"
)

func TestMirror(t *testing.T) {
	t.Run("aggregate leaves out parts and where they work", func(t *testing.T) {
		c, p := mirrorFixture(t)
		if _, err := p.AddEntry(plans.EntryOptions{Section: "Distribution", Title: "Ready part", Text: "PRIVATE-part-body", Repo: "private/repository", Branch: "main..private-branch", Worktree: "/PRIVATE-worktree"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Followup(plans.FollowupOptions{Title: "Open followup", FoundIn: "P1"}, day); err != nil {
			t.Fatal(err)
		}
		data, err := Mirror(outside(t), c, "", day)
		if err != nil {
			t.Fatal(err)
		}
		html := string(data)
		if !strings.Contains(html, "Open followup") {
			t.Error("the plan is not shown")
		}
		for _, hidden := range []string{"Ready part", "PRIVATE", "private/repository", "private-branch"} {
			if strings.Contains(html, hidden) {
				t.Errorf("leaked %q", hidden)
			}
		}
	})
	t.Run("aggregate links the pull requests of a plan and its parts once each", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		if _, err := p.AddEntry(plans.EntryOptions{Section: "Distribution", Title: "Ready part"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := c.New(outside(t), plans.NewOptions{Title: "Part", Parent: p.File(), Part: "P1"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Followup(plans.FollowupOptions{Title: "Open followup", FoundIn: "P1"}, day); err != nil {
			t.Fatal(err)
		}
		pullRequests(t, p, "", "https://github.com/o/r/pull/7", "https://example.com/o/r/pull/8", "https://github.com/o/"+fakeToken+"/pull/10")
		pullRequests(t, p, "P1", "https://github.com/O/R/pull/7/", "o/part#9")
		data, err := Mirror(outside(t), c, "", day)
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{`<a href="https://github.com/o/r/pull/7">o/r#7</a>`, `<a href="https://github.com/o/part/pull/9">o/part#9</a>`} {
			if n := strings.Count(got, want); n != 1 {
				t.Errorf("%s is shown %d times, want once", want, n)
			}
		}
		if n := strings.Count(got, "<a "); n != 2 {
			t.Errorf("the page has %d links, want 2", n)
		}
		for _, absent := range []string{"example.com", "SENTINEL"} {
			if strings.Contains(got, absent) {
				t.Errorf("exposed %q", absent)
			}
		}
	})
	t.Run("aggregate revision tracks open items rather than collection", func(t *testing.T) {
		c, p := mirrorFixture(t)
		if _, err := p.AddEntry(plans.EntryOptions{Section: "Steps", Title: "Later work"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Postpone("S1", "2026-12-01", day); err != nil {
			t.Fatal(err)
		}
		first, err := Mirror(outside(t), c, "", day)
		if err != nil {
			t.Fatal(err)
		}
		later, err := Mirror(outside(t), c, "", day.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if MirrorRevision(first) == "" || MirrorRevision(first) != MirrorRevision(later) {
			t.Error("collection-only change changed revision")
		}
		ready, err := Mirror(outside(t), c, "", day.AddDate(0, 2, 0))
		if err != nil {
			t.Fatal(err)
		}
		if MirrorRevision(first) == MirrorRevision(ready) {
			t.Error("readiness change did not change revision")
		}
		if MirrorRevision(first) == MirrorRevision(append(append([]byte{}, first...), '\n')) {
			t.Error("template change did not change revision")
		}
	})
	t.Run("scheduled question remains visible", func(t *testing.T) {
		c, p := mirrorFixture(t)
		under(t, p.File(), "** Questions", "*** ASK Later question\nSCHEDULED: <2026-12-01 Tue>\n:PROPERTIES:\n:CUSTOM_ID: Q1\n:END:\n")
		data, err := Mirror(outside(t), c, "", day)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Later question", "Scheduled: 2026-12-01"} {
			if !strings.Contains(string(data), want) {
				t.Errorf("missing %q", want)
			}
		}
	})
	t.Run("aggregate escapes hostile text and redacts secrets", func(t *testing.T) {
		c, p := mirrorFixture(t)
		under(t, p.File(), "** Follow-ups", "*** TODO Text </script><img src=x onerror=alert(1)> "+fakeToken+"\u202e\n:PROPERTIES:\n:CUSTOM_ID: F1\n:END:\nPRIVATE-body\n")
		data, err := Mirror(outside(t), c, "", day)
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		if want := "[REDACTED GitHub token]"; !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
		for _, bad := range []string{"<img", "</script>", fakeToken, "\u202e", "PRIVATE-body"} {
			if strings.Contains(got, bad) {
				t.Errorf("unsafe text %q", bad)
			}
		}
		if !strings.Contains(html.UnescapeString(got), `Text </script><img src=x onerror=alert(1)>`) {
			t.Error("hostile text was lost rather than escaped")
		}
	})
	t.Run("oversize aggregate collapses the oldest plans to counts", func(t *testing.T) {
		t.Parallel()
		c := plans.Config{Dir: filepath.Join(t.TempDir(), "plans"), Host: "box"}
		for i := range 3 {
			made, err := c.New(outside(t), plans.NewOptions{Title: fmt.Sprintf("Plan %d work", i), Slug: fmt.Sprintf("plan-%d", i), Goal: "Goal"}, day.Add(time.Duration(i)*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			p, err := c.Open(made.Plan)
			if err != nil {
				t.Fatal(err)
			}
			var followups strings.Builder
			for j := 1; j <= 400; j++ {
				fmt.Fprintf(&followups, "*** TODO Plan %d followup %d %s\n:PROPERTIES:\n:CUSTOM_ID: F%d\n:END:\n", i, j, strings.Repeat("x", 250), j)
			}
			under(t, p.File(), "** Follow-ups", followups.String())
			pullRequests(t, p, "", fmt.Sprintf("https://github.com/o/r/pull/%d", i+1))
		}
		data, err := Mirror(outside(t), c, "", day.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		if len(data) > 262144 {
			t.Errorf("aggregate is %d bytes, over 256 KiB", len(data))
		}
		for _, want := range []string{"Plan 0 work", ">o/r#1</a>", "400 open items", "Plan 1 followup 1 ", "Plan 2 followup 400 ", "400 more: agent-plan open"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Contains(got, "Plan 0 followup") {
			t.Error("the oldest plan's items are listed")
		}
	})
	t.Run("aggregate over the limit with every plan collapsed leaves out the oldest", func(t *testing.T) {
		t.Parallel()
		// 60 plans of one item each, whose titles alone are over 256 KiB.
		const n, pad = 60, 5000
		c := plans.Config{Dir: filepath.Join(t.TempDir(), "plans"), Host: "box"}
		for i := range n {
			made, err := c.New(outside(t), plans.NewOptions{Title: fmt.Sprintf("Plan %03d %s", i, strings.Repeat("x", pad)), Slug: fmt.Sprintf("plan-%03d", i), Goal: "Goal"}, day.Add(time.Duration(i)*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			under(t, made.Plan, "** Follow-ups", fmt.Sprintf("*** TODO Plan %03d followup\n:PROPERTIES:\n:CUSTOM_ID: F1\n:END:\n", i))
		}
		data, err := Mirror(outside(t), c, "", day.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		if len(data) > 262144 {
			t.Errorf("aggregate is %d bytes, over 256 KiB", len(data))
		}
		// Each plan shown adds its title, so room for another means one
		// more plan could have been shown.
		if room := 262144 - len(data); room >= pad {
			t.Errorf("aggregate leaves %d bytes, room for another plan", room)
		}
		shown := strings.Count(got, "<article>")
		if shown == 0 || shown == n {
			t.Fatalf("%d of %d plans shown, want some left out", shown, n)
		}
		for i := range n {
			if want := i >= n-shown; strings.Contains(got, fmt.Sprintf("Plan %03d x", i)) != want {
				t.Errorf("plan %03d shown is %v, want the newest %d shown", i, !want, shown)
			}
		}
		for _, want := range []string{"1 open item (follow-up 1)", fmt.Sprintf("60 more: agent-plan open; the oldest %d plans are not shown", n-shown)} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Contains(got, "followup") {
			t.Error("a plan's items are listed")
		}
		if strings.Contains(got, "Complete for") {
			t.Error("the aggregate calls itself complete with plans left out")
		}
	})
	t.Run("aggregate that fits whole collapses nothing", func(t *testing.T) {
		t.Parallel()
		// Collapsing a one-item plan adds the "N more" line, so a page at the
		// limit fits whole and not with its oldest plan collapsed.
		aggregate := func(pad int) string {
			t.Helper()
			c := plans.Config{Dir: filepath.Join(t.TempDir(), "plans"), Host: "box"}
			for i, items := range []string{
				"*** TODO Old followup\n:PROPERTIES:\n:CUSTOM_ID: F1\n:END:\n",
				newFollowups(700, pad),
			} {
				made, err := c.New(outside(t), plans.NewOptions{Title: fmt.Sprintf("Plan %d work", i), Slug: fmt.Sprintf("plan-%d", i), Goal: "Goal"}, day.Add(time.Duration(i)*time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				under(t, made.Plan, "** Follow-ups", items)
			}
			data, err := Mirror(outside(t), c, "", day.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		base := len(aggregate(1))
		if per := len(aggregate(1001)) - base; per != 1000 {
			t.Fatalf("a padding byte adds %d/1000 bytes to the page", per)
		}
		got := aggregate(1 + 262144 - base)
		if !strings.Contains(got, "Old followup") || strings.Contains(got, "more: agent-plan open") {
			t.Errorf("a %d-byte aggregate that fits whole was collapsed to %d bytes", 262144, len(got))
		}
	})
	t.Run("aggregate lists an unreadable plan by name beside the rest", func(t *testing.T) {
		c := plans.Config{Dir: filepath.Join(t.TempDir(), "plans"), Host: "box"}
		for i, slug := range []string{"broken", "readable"} {
			made, err := c.New(outside(t), plans.NewOptions{Title: "Plan " + slug, Slug: slug, Goal: "Goal"}, day.Add(time.Duration(i)*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			under(t, made.Plan, "** Follow-ups", "*** TODO Readable followup\n:PROPERTIES:\n:CUSTOM_ID: F1\n:END:\n")
			if slug == "broken" {
				if err := os.Rename(strings.TrimSuffix(made.Plan, ".org")+".log.org", filepath.Join(t.TempDir(), "log")); err != nil {
					t.Fatal(err)
				}
			}
		}
		data, err := Mirror(outside(t), c, "", day.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{"Plan readable", "Readable followup", "Not read: 20261014130500-broken.box"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Contains(got, "Plan broken") {
			t.Error("the unreadable plan's title is shown")
		}
	})
	t.Run("aggregate shows every open item and no more", func(t *testing.T) {
		c := plans.Config{Dir: filepath.Join(t.TempDir(), "plans"), Host: "box"}
		made, err := c.New(outside(t), plans.NewOptions{Title: "Current work", Slug: "mirror", Goal: "The complete goal"}, day)
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		for _, title := range []string{"Finished step", "Dependent step", "Scheduled step"} {
			if _, err := p.AddEntry(plans.EntryOptions{Section: "Steps", Title: title}, day); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.Log(plans.Event{Kind: "done", Item: "S1", Summary: "complete"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Log(plans.Event{Kind: "verified", Item: "S1", Summary: "checked"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.SetAfter("S2", []string{"S3"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Postpone("S3", "2026-12-01", day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Ask(plans.AskOptions{Question: "Blocked question", Recommendation: "Wait", After: []string{"S2"}}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Ask(plans.AskOptions{Question: "Settled question", Recommendation: "Yes", Answer: "Settled answer"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Followup(plans.FollowupOptions{Title: "Open followup", FoundIn: "S2"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Log(plans.Event{Kind: "started", Item: "S2"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Log(plans.Event{Kind: "handed-back", Item: "S2", Summary: "SENTINEL-summary", Command: "SENTINEL-command", Dir: "/SENTINEL-dir"}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := c.RequestSign(outside(t), plans.SignRequest{Plan: p.File(), Session: "session", Worktree: "/SENTINEL-worktree", Branches: []string{"SENTINEL-branch"}}, day); err != nil {
			t.Fatal(err)
		}
		other := c
		other.Host = "remote"
		foreign, err := other.New(outside(t), plans.NewOptions{Title: "Halted foreign plan", Slug: "foreign", Status: "halted", Goal: "Foreign goal"}, day)
		if err != nil {
			t.Fatal(err)
		}
		fp, err := other.Open(foreign.Plan)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fp.AddEntry(plans.EntryOptions{Section: "Steps", Title: "Foreign open step"}, day); err != nil {
			t.Fatal(err)
		}
		data, err := Mirror(outside(t), c, "", day)
		if err != nil {
			t.Fatal(err)
		}
		html := string(data)
		for _, want := range []string{"Current work", "Open followup", "Hand-back pending", "Signing pending", "Collected", "box", "Read from", "Foreign open step", "halted", "Source freshness unknown"} {
			if !strings.Contains(html, want) {
				t.Errorf("missing %q", want)
			}
		}
		for _, absent := range []string{
			"Dependent step", "Scheduled step", "2026-12-01", "Blocked question",
			"Finished step", "Settled question", "Settled answer", "The complete goal",
			"SENTINEL", c.Dir, "<script", "https://", "GitHub",
		} {
			if strings.Contains(html, absent) {
				t.Errorf("exposed %q", absent)
			}
		}
	})
}

var day = time.Date(2026, 10, 14, 13, 5, 0, 0, time.Local)

// fakeToken has a GitHub token's shape, which redaction knows.
const fakeToken = "ghp_SENTINELaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// outside is t's context with git answered as outside any repository,
// where plans asks only for the top level, as git 2.56.0 answered.
func outside(t *testing.T) context.Context {
	return git.Fake(t.Context(), func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		if !slices.Equal(args[len(args)-2:], []string{"rev-parse", "--show-toplevel"}) {
			t.Errorf("git %q: not answered", args)
		}
		return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
	})
}

// under puts text after the line heading in file.
func under(t *testing.T, file, heading, text string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), heading+"\n", heading+"\n"+text, 1)
	if edited == string(data) {
		t.Fatalf("%s has no %q", file, heading)
	}
	os.WriteFile(file, []byte(edited), 0o644)
}

func pullRequests(t *testing.T, p plans.Plan, part string, values ...string) {
	t.Helper()
	if err := p.SetProperty(part, "PULL_REQUESTS", values, day); err != nil {
		t.Fatal(err)
	}
}

func mirrorFixture(t *testing.T) (plans.Config, plans.Plan) {
	t.Helper()
	c := plans.Config{Dir: filepath.Join(t.TempDir(), "plans"), Host: "box"}
	made, err := c.New(outside(t), plans.NewOptions{Title: "Mirror fixture", Slug: "mirror", Goal: "Fixture goal"}, day)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Open(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	return c, p
}

// newFollowups is n open follow-ups of a fixed size, then one whose title
// holds pad more bytes.
func newFollowups(n, pad int) string {
	var b strings.Builder
	for j := 1; j <= n; j++ {
		fmt.Fprintf(&b, "*** TODO New followup %03d %s\n:PROPERTIES:\n:CUSTOM_ID: F%d\n:END:\n", j, strings.Repeat("x", 250), j)
	}
	fmt.Fprintf(&b, "*** TODO Padding %s\n:PROPERTIES:\n:CUSTOM_ID: F%d\n:END:\n", strings.Repeat("x", pad), n+1)
	return b.String()
}
