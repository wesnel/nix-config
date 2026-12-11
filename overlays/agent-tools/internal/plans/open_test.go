package plans

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// later is two days after day: the time of the items a --since between
// them keeps.
var later = day.AddDate(0, 0, 2)

// openFixture makes this host's plan with an item of every kind, some at
// day and some at later, and items that are not open; a halted plan of
// this host's with a follow-up at later; and another host's plan with a
// follow-up at later, whose name theirs gives. It returns the config and
// the two plans of this host.
func openFixture(t *testing.T) (Config, Plan, Plan) {
	t.Helper()
	c := testConfig(t)
	p := newPlan(t, c, "open")
	insertUnder(t, p.file(""), "** Steps", "*** TODO Write the loop\n:PROPERTIES:\n:CUSTOM_ID: S1\n:END:\n"+
		"*** TODO Test the loop\n:PROPERTIES:\n:CUSTOM_ID: S2\n:AFTER: S1\n:END:\n")
	addItems(t, p.file(""), "** Distribution", "P1")
	if _, err := c.New(testCtx(t), NewOptions{Title: "Part", Parent: p.file(""), Part: "P1"}, day); err != nil {
		t.Fatal(err)
	}
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.Ask(AskOptions{Question: "Keep the flag?", Recommendation: "no"}, day))
	must(p.Ask(AskOptions{Question: "Deny git add -A?", Recommendation: "a guard rule", Kind: "retro"}, later))
	must(p.Ask(AskOptions{Question: "Rename it after the loop?", Recommendation: "no", After: []string{"S1"}}, day))
	must(p.Ask(AskOptions{Question: "Already settled?", Recommendation: "yes", Answer: "yes"}, later))
	must(p.Ask(AskOptions{Part: "P1", Question: "Split the test?", Recommendation: "yes"}, day))
	must(p.Followup(FollowupOptions{Title: "Guard accepts --draft=false", FoundIn: "S1"}, later))
	must(p.Followup(FollowupOptions{Part: "P1", Title: "Cache the parse", FoundIn: "S1"}, day))
	must(p.Followup(FollowupOptions{Title: "Done already", FoundIn: "S1"}, day))
	must(p.Log(Event{Kind: "done", Item: "F2"}, day))
	must(p.Log(Event{Kind: "handed-back", Item: "P1", Summary: "ready to sign", Command: "git sign-pass", Dir: "/w/loop"}, later))
	must(c.RequestSign(testCtx(t), SignRequest{Session: "abc", Branches: []string{"loop"}}, later))
	signed, err := c.RequestSign(testCtx(t), SignRequest{Session: "abc", Branches: []string{"old"}}, day)
	must(nil, err)
	must(c.RecordSign(signed, SignResult{Exit: 0, Summary: "1 signed"}, day))

	made, err := c.New(testCtx(t), NewOptions{Title: "Parked work", Slug: "parked", Status: "halted"}, day)
	must(nil, err)
	halted, err := c.Open(made.Plan)
	must(nil, err)
	addItems(t, halted.file(""), "** Steps", "S1")
	must(halted.Log(Event{Kind: "abandoned", Item: "S1", Summary: "parked"}, day))
	must(halted.Followup(FollowupOptions{Title: "Forgotten idea", FoundIn: "S1"}, later))

	mac := Config{Dir: c.Dir, Host: "mac"}
	made, err = mac.New(testCtx(t), NewOptions{Title: "Their plan", Slug: "theirs"}, day)
	must(nil, err)
	theirs, err := mac.Open(made.Plan)
	must(nil, err)
	addItems(t, theirs.file(""), "** Steps", "S1")
	must(theirs.Followup(FollowupOptions{Title: "Their follow-up", FoundIn: "S1"}, later))
	return c, p, halted
}

// theirs is the name of openFixture's plan of host mac.
func theirs(t *testing.T, c Config) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(c.Dir, "*-theirs.mac.org"))
	if err != nil || len(files) != 1 {
		t.Fatalf("their plan: %v %v", files, err)
	}
	return strings.TrimSuffix(filepath.Base(files[0]), ".org")
}

// shown is each item as "plan kind item", in order.
func shown(items []OpenItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Plan+" "+it.Kind+" "+it.Item)
	}
	return out
}

func TestOpenItems(t *testing.T) {
	t.Parallel()
	// Every open item of every host's plans and their parts is listed
	// under its kind, naming its plan's host; what is settled or waits on
	// another item is not.
	t.Run("every kind", func(t *testing.T) {
		c, p, halted := openFixture(t)
		mac := theirs(t, c)
		items, err := c.OpenItems(OpenFilter{}, later)
		if err != nil {
			t.Fatal(err)
		}
		got := shown(items)
		want := []string{
			p.Name + " waiting P1", p.Name + " waiting " + p.Name,
			p.Name + " question Q1", p.Name + " retro Q2", p.Name + " question P1.Q1",
			p.Name + " step S1",
			p.Name + " follow-up F1", p.Name + " follow-up P1.F1",
			halted.Name + " follow-up F1",
			mac + " step S1", mac + " follow-up F1",
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("listed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, it := range items {
			if it.Halted != (it.Plan == halted.Name) {
				t.Errorf("%s %s: halted %v", it.Plan, it.Item, it.Halted)
			}
			if host := map[bool]string{true: "mac", false: "box"}[it.Plan == mac]; it.Host != host {
				t.Errorf("%s %s: host %q, want %q", it.Plan, it.Item, it.Host, host)
			}
			switch it.Plan + " " + it.Item {
			case p.Name + " F1":
				if it.Title != "Guard accepts --draft=false" || it.Time != "[2026-10-16 Fri 13:05]" || it.PlanTitle != "Add the loop" {
					t.Errorf("follow-up %+v", it)
				}
			case p.Name + " P1.F1":
				if it.Part != "P1" || it.Time != "[2026-10-14 Wed 13:05]" {
					t.Errorf("a part's follow-up %+v", it)
				}
			case p.Name + " P1":
				if it.Command != "git sign-pass" || it.Dir != "/w/loop" || it.Title != "ready to sign" || it.Time != "[2026-10-16 Fri 13:05]" {
					t.Errorf("hand-back %+v", it)
				}
			case p.Name + " " + p.Name:
				if !strings.HasPrefix(it.Sign, p.Name+".") || it.Branch != "loop" || it.Time != "[2026-10-16 Fri 13:05]" {
					t.Errorf("pending sign-pass %+v", it)
				}
			case p.Name + " Q2":
				if it.Title != "Deny git add -A?" || it.Time != "[2026-10-16 Fri 13:05]" {
					t.Errorf("retro %+v", it)
				}
			}
		}
	})

	t.Run("by kind", func(t *testing.T) {
		c, p, halted := openFixture(t)
		items, err := c.OpenItems(OpenFilter{Kind: "follow-up"}, later)
		if err != nil {
			t.Fatal(err)
		}
		got := shown(items)
		slices.Sort(got)
		want := []string{p.Name + " follow-up F1", p.Name + " follow-up P1.F1", halted.Name + " follow-up F1", theirs(t, c) + " follow-up F1"}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("follow-ups %v, want %v", got, want)
		}
		items, _ = c.OpenItems(OpenFilter{Kind: "retro"}, later)
		if got := strings.Join(shown(items), "; "); got != p.Name+" retro Q2" {
			t.Errorf("retro %s", got)
		}
	})

	// A brag item waiting for the operator's approval is open as kind
	// brag, which --kind brag keeps alone; once decided it is not open.
	t.Run("a brag item", func(t *testing.T) {
		c := testConfig(t)
		p := newPlan(t, c, "brag")
		for _, o := range []AskOptions{
			{Question: "Keep the flag?", Recommendation: "no"},
			{Question: "Made the loop twice as fast", Recommendation: "The loop takes half the time.", Kind: "brag"},
			{Question: "Fixed the sync race", Recommendation: "Two hosts no longer lose plans.", Kind: "brag"},
		} {
			if _, err := p.Ask(o, day); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.Decide("Q3", DecideOptions{Answer: "approved"}, day); err != nil {
			t.Fatal(err)
		}
		items, err := c.OpenItems(OpenFilter{}, later)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(shown(items), "; "); got != p.Name+" question Q1; "+p.Name+" brag Q2" {
			t.Errorf("open %s", got)
		}
		items, _ = c.OpenItems(OpenFilter{Kind: "brag"}, later)
		if len(items) != 1 || items[0].Item != "Q2" || items[0].Title != "Made the loop twice as fast" {
			t.Errorf("brag %+v", items)
		}
	})

	// Since keeps the items asked, discovered or handed back at or after
	// it; a step's time is its first event, else its plan's.
	t.Run("since", func(t *testing.T) {
		c, p, halted := openFixture(t)
		items, err := c.OpenItems(OpenFilter{Since: day.Add(24 * time.Hour)}, later)
		if err != nil {
			t.Fatal(err)
		}
		got := shown(items)
		want := []string{p.Name + " waiting P1", p.Name + " waiting " + p.Name, p.Name + " retro Q2",
			p.Name + " follow-up F1", halted.Name + " follow-up F1", theirs(t, c) + " step S1", theirs(t, c) + " follow-up F1"}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("since\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	// Before keeps the items whose time is before it, and with Since
	// those between the two.
	t.Run("before", func(t *testing.T) {
		c, p, _ := openFixture(t)
		for _, f := range []OpenFilter{{Before: day.Add(24 * time.Hour)}, {Since: day, Before: day.Add(time.Minute)}} {
			items, err := c.OpenItems(f, later)
			if err != nil {
				t.Fatal(err)
			}
			got := shown(items)
			want := []string{p.Name + " question Q1", p.Name + " question P1.Q1", p.Name + " step S1", p.Name + " follow-up P1.F1"}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%+v:\n%s\nwant\n%s", f, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		}
		if items, _ := c.OpenItems(OpenFilter{Before: day}, later); len(items) != 0 {
			t.Errorf("before the first item: %v", shown(items))
		}
	})

	// A plan that cannot be read, whether its items cannot be read or
	// Open refuses its file, is listed as an unreadable item, not an
	// error, whatever the kind and time kept, and the others are still
	// listed; one that the plan, workstream or repository filters leave
	// out, such as another host's whose log has not synced yet, is not
	// listed.
	t.Run("a plan that cannot be read", func(t *testing.T) {
		c, p, halted := openFixture(t)
		mac := theirs(t, c)
		if err := os.Chmod(p.file("P1"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(p.file("P1"), 0o644) })
		linked := newPlan(t, Config{Dir: c.Dir, Host: "mac"}, "linked")
		if err := os.Link(linked.File(), filepath.Join(t.TempDir(), "elsewhere.org")); err != nil {
			t.Fatal(err)
		}
		unsynced := newPlan(t, Config{Dir: c.Dir, Host: "mac"}, "unsynced")
		if err := os.Remove(unsynced.log()); err != nil {
			t.Fatal(err)
		}
		unsyncedPart := filepath.Join(c.Dir, unsynced.Name+".P1.org")
		if err := os.WriteFile(unsyncedPart, []byte("#+title: A part\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		unreadable := []string{p.Name + " unreadable " + p.Name, linked.Name + " unreadable " + linked.Name,
			unsynced.Name + " unreadable " + unsynced.Name}
		filters := map[*OpenFilter][]string{
			{}:                                append([]string{mac + " step S1"}, unreadable...),
			{Kind: "follow-up", Since: later}: unreadable,
			{Plans: []string{filepath.Join(c.Dir, mac+".org")}}: {mac + " step S1"},
			// A plan --plan names that Open refuses is listed, by its
			// file or its name, beside the rest.
			{Plans: []string{unsynced.File(), linked.Name, filepath.Join(c.Dir, mac+".org")}}: {mac + " step S1",
				linked.Name + " unreadable " + linked.Name, unsynced.Name + " unreadable " + unsynced.Name},
			// and by one of its parts' files.
			{Plans: []string{unsyncedPart, filepath.Join(c.Dir, mac+".org")}}: {mac + " step S1",
				unsynced.Name + " unreadable " + unsynced.Name},
			// The filter cannot read the linked plan's file to leave it out.
			{Repos: []string{"nobody"}}: {linked.Name + " unreadable " + linked.Name},
		}
		for f, extra := range filters {
			items, err := c.OpenItems(*f, later)
			if err != nil {
				t.Errorf("%+v: error %v", f, err)
			}
			got := shown(items)
			slices.Sort(got)
			want := extra
			if len(f.Plans) > 0 {
				want = append(want, mac+" follow-up F1")
			} else if len(f.Repos) == 0 {
				want = append(want, halted.Name+" follow-up F1", mac+" follow-up F1")
			}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%+v: listed %v, want %v", f, got, want)
			}
			for _, it := range items {
				if it.Kind == "unreadable" && (it.Title == "" || it.Host != map[bool]string{true: "box", false: "mac"}[it.Plan == p.Name]) {
					t.Errorf("unreadable %+v", it)
				}
			}
		}
	})

	// A filter that must read a plan's own file to judge it lists a plan
	// it cannot read as unreadable, as the unfiltered list does, rather
	// than leaving it out.
	t.Run("a plan a filter cannot read", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			filter func(c Config) OpenFilter
		}{
			{"repository", func(Config) OpenFilter { return OpenFilter{Repos: []string{"nix-config"}} }},
			{"workstream", func(c Config) OpenFilter {
				ws, err := c.NewWorkstream(testCtx(t), "Agent tooling", "")
				if err != nil {
					t.Fatal(err)
				}
				return OpenFilter{Workstreams: []string{ws.Name}}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, p, _ := openFixture(t)
				f := tc.filter(c)
				if err := os.Chmod(p.file(""), 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(p.file(""), 0o644) })
				items, err := c.OpenItems(f, later)
				if err != nil || !slices.Contains(shown(items), p.Name+" unreadable "+p.Name) {
					t.Errorf("listed %v, error %v; want %s unreadable", shown(items), err, p.Name)
				}
			})
		}
	})

	// Items are grouped by their plan's workstream, computed from the
	// plans and the workstream's own title each time: the workstreams in
	// the order of their newest plan, plans without one last, under none.
	// A part's items are in its plan's workstream. Nothing is written into
	// a workstream's file.
	t.Run("by workstream", func(t *testing.T) {
		c := testConfig(t)
		tooling, err := c.NewWorkstream(testCtx(t), "Agent tooling", "The agent tools.")
		if err != nil {
			t.Fatal(err)
		}
		mac := Config{Dir: c.Dir, Host: "mac"}
		if _, err := mac.NewWorkstream(testCtx(t), "Codex parity", ""); err != nil {
			t.Fatal(err)
		}
		// Their names order them d, c, b, a, newest first.
		plan := func(slug, ws string) Plan {
			p := planOn(t, c, slug, ws)
			addItems(t, p.file(""), "** Steps", "S1")
			return p
		}
		a, b, cp, d := plan("a", "agent-tooling"), plan("b", ""), plan("c", "codex-parity"), plan("d", "agent-tooling")
		addItems(t, a.file(""), "** Distribution", "P1")
		if _, err := c.New(testCtx(t), NewOptions{Title: "Part", Parent: a.file(""), Part: "P1"}, day); err != nil {
			t.Fatal(err)
		}
		addItems(t, a.file("P1"), "** Steps", "P1.S1")
		// The person renames the workstream in its file.
		os.WriteFile(tooling.File, []byte(strings.Replace(fileText(t, tooling.File), "#+title: Agent tooling", "#+title: Agent tools", 1)), 0o644)
		before := fileText(t, tooling.File)
		items, err := c.OpenItems(OpenFilter{Kind: "step"}, later)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range items {
			got = append(got, it.Workstream+": "+it.Plan+" "+it.Item)
		}
		want := []string{
			"Agent tools: " + d.Name + " S1",
			"Agent tools: " + a.Name + " S1",
			"Agent tools: " + a.Name + " P1.S1",
			"Codex parity: " + cp.Name + " S1",
			": " + b.Name + " S1",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("listed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		org := OpenItemsOrg(items)
		// A workstream assignment supplies the plan's first event time.
		wantOrg := "* Agent tools\n** Plan d (" + d.Name + ") on box\n- step S1 [2026-10-14 Wed 13:05] :: Step S1\n" +
			"** Plan a (" + a.Name + ") on box\n- step S1 [2026-10-14 Wed 13:05] :: Step S1\n- step P1.S1 [2026-10-14 Wed 13:05] :: Step P1.S1\n" +
			"* Codex parity\n** Plan c (" + cp.Name + ") on box\n- step S1 [2026-10-14 Wed 13:05] :: Step S1\n" +
			"* none\n** Plan b (" + b.Name + ") on box\n- step S1  :: Step S1\n"
		if org != wantOrg {
			t.Errorf("org:\n%s\nwant:\n%s", org, wantOrg)
		}
		if after := fileText(t, tooling.File); after != before {
			t.Errorf("listing wrote the workstream:\n%s", after)
		}
	})

	t.Run("refused/an unknown kind", func(t *testing.T) {
		c, _, _ := openFixture(t)
		_, err := c.OpenItems(OpenFilter{Kind: "bug"}, later)
		isRefusal(t, "an unknown kind", err)
	})

	// Plans keeps the items of the plans it names, by file or name, any
	// of them; with Kind and Since, the items all of them keep.
	t.Run("filtered by plan", func(t *testing.T) {
		c, p, halted := openFixture(t)
		for _, tc := range []struct {
			name string
			f    OpenFilter
			want []string
		}{
			{"one plan by its file", OpenFilter{Plans: []string{halted.File()}}, []string{halted.Name + " follow-up F1"}},
			{"two plans, by name", OpenFilter{Plans: []string{p.Name, halted.Name}, Kind: "follow-up"},
				[]string{halted.Name + " follow-up F1", p.Name + " follow-up F1", p.Name + " follow-up P1.F1"}},
			{"with since", OpenFilter{Plans: []string{p.Name}, Since: day.Add(24 * time.Hour), Kind: "follow-up"},
				[]string{p.Name + " follow-up F1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				items, err := c.OpenItems(tc.f, later)
				if err != nil {
					t.Fatal(err)
				}
				got := shown(items)
				slices.Sort(got)
				slices.Sort(tc.want)
				if !slices.Equal(got, tc.want) {
					t.Errorf("listed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
				}
			})
		}
	})

	// Workstreams keeps the items of plans in any workstream it names, by
	// slug or name.
	t.Run("filtered by workstream", func(t *testing.T) {
		c := testConfig(t)
		for _, title := range []string{"Agent tooling", "Codex parity"} {
			if _, err := c.NewWorkstream(testCtx(t), title, ""); err != nil {
				t.Fatal(err)
			}
		}
		plan := func(slug, ws string) Plan {
			p := planOn(t, c, slug, ws)
			addItems(t, p.file(""), "** Steps", "S1")
			return p
		}
		a, _, cp := plan("a", "agent-tooling"), plan("b", ""), plan("c", "codex-parity")
		for _, tc := range []struct {
			workstreams []string
			want        []string
		}{
			{[]string{"agent-tooling"}, []string{a.Name + " step S1"}},
			{[]string{"agent-tooling", "codex-parity"}, []string{a.Name + " step S1", cp.Name + " step S1"}},
		} {
			items, err := c.OpenItems(OpenFilter{Workstreams: tc.workstreams, Kind: "step"}, later)
			if err != nil {
				t.Fatal(err)
			}
			got := shown(items)
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("%v: listed\n%s\nwant\n%s", tc.workstreams, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		}
	})

	// Repos keeps the items of plans whose REPOSITORIES name any of them,
	// as owner/name or by name alone.
	t.Run("filtered by repository", func(t *testing.T) {
		c := testConfig(t)
		plan := func(slug string, repos ...string) Plan {
			made, err := c.New(testCtx(t), NewOptions{Title: "Plan " + slug, Slug: slug, Repos: repos}, day)
			if err != nil {
				t.Fatal(err)
			}
			p, err := c.Open(made.Plan)
			if err != nil {
				t.Fatal(err)
			}
			addItems(t, p.file(""), "** Steps", "S1")
			return p
		}
		x, y, z := plan("x", "o/r"), plan("y", "o/s"), plan("z", "o/r", "o/t")
		for _, tc := range []struct {
			repos []string
			want  []Plan
		}{
			{[]string{"o/r"}, []Plan{x, z}},
			{[]string{"s"}, []Plan{y}},
			{[]string{"o/s", "o/t"}, []Plan{y, z}},
			{[]string{"other/r"}, nil},
		} {
			items, err := c.OpenItems(OpenFilter{Repos: tc.repos, Kind: "step"}, later)
			if err != nil {
				t.Fatal(err)
			}
			got := shown(items)
			slices.Sort(got)
			var want []string
			for _, p := range tc.want {
				want = append(want, p.Name+" step S1")
			}
			if !slices.Equal(got, want) {
				t.Errorf("%v: listed\n%s\nwant\n%s", tc.repos, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		}
	})

	// A plan or workstream that names none of this host's is refused, not
	// read as a filter that keeps nothing.
	t.Run("refused/an unknown plan", func(t *testing.T) {
		c, _, _ := openFixture(t)
		_, err := c.OpenItems(OpenFilter{Plans: []string{"no-such-plan"}}, later)
		isRefusal(t, "an unknown plan", err)
	})
	t.Run("refused/an unknown workstream", func(t *testing.T) {
		c, _, _ := openFixture(t)
		_, err := c.OpenItems(OpenFilter{Workstreams: []string{"no-such-workstream"}}, later)
		isRefusal(t, "an unknown workstream", err)
	})

	// The Org listing puts each plan's items under a line naming it and
	// its host, and marks a halted plan's; an unreadable plan's line names
	// it alone.
	t.Run("org", func(t *testing.T) {
		c, p, halted := openFixture(t)
		mac := theirs(t, c)
		if err := os.Chmod(halted.log(), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(halted.log(), 0o644) })
		items, _ := c.OpenItems(OpenFilter{}, later)
		org := OpenItemsOrg(items)
		for _, s := range []string{
			"** Add the loop (" + p.Name + ") on box\n",
			"** Their plan (" + mac + ") on mac\n",
			"** " + halted.Name + " on box\n- unreadable " + halted.Name + "  :: ",
			"- follow-up F1 [2026-10-16 Fri 13:05] :: Guard accepts --draft=false\n",
			"- retro Q2 [2026-10-16 Fri 13:05] :: Deny git add -A?\n",
			"- waiting P1 [2026-10-16 Fri 13:05] :: ready to sign: `git sign-pass` in /w/loop\n",
		} {
			if !strings.Contains(org, s) {
				t.Errorf("org lacks %q:\n%s", s, org)
			}
		}
		if !strings.HasPrefix(org, "* none\n** ") {
			t.Errorf("plans without a workstream are not under none:\n%s", org)
		}
		if strings.Contains(org, "("+p.Name+") on box halted") {
			t.Errorf("a plan not halted is marked:\n%s", org)
		}
		parked := []OpenItem{{Kind: "step", Plan: "x.box", PlanTitle: "X", Host: "box", Halted: true, Item: "S1", Title: "Step"}}
		if org := OpenItemsOrg(parked); !strings.Contains(org, "** X (x.box) on box halted\n") {
			t.Errorf("a halted plan is not marked:\n%s", org)
		}
		if OpenItemsOrg(nil) != "No open items.\n" {
			t.Errorf("none: %q", OpenItemsOrg(nil))
		}
		data, _ := json.Marshal(items[0])
		if !strings.Contains(string(data), `"kind":`) || !strings.Contains(string(data), `"plan":`) || !strings.Contains(string(data), `"host":`) {
			t.Errorf("JSON %s", data)
		}
	})
}
