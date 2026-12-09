package plans

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A workstream is an org-roam node file beside the plans, holding only a
// title and the summary a person writes.
func TestSetWorkstream(t *testing.T) {
	c := testConfig(t)
	p := newPlan(t, c, "x")
	w, err := c.NewWorkstream(testCtx(t), "Agent tooling", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetProperty("", "WORKSTREAM", []string{w.Slug}, day); err != nil {
		t.Fatalf("assign existing plan: %v", err)
	}
	got, err := p.Workstream()
	if err != nil || got.ID != w.ID || got.Title != "Agent tooling" {
		t.Fatalf("workstream %+v: %v", got, err)
	}
	before := fileText(t, p.log())
	if err := p.SetProperty("", "WORKSTREAM", []string{w.File}, day); err != nil {
		t.Fatal(err)
	}
	if got := fileText(t, p.log()); got != before {
		t.Fatal("retry appended a duplicate event")
	}
	w2, err := c.NewWorkstream(testCtx(t), "Other work", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetProperty("", "WORKSTREAM", []string{w2.Name}, day); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.Workstream(); got.ID != w2.ID {
		t.Fatalf("reassigned %+v", got)
	}
	if err := p.SetProperty("", "WORKSTREAM", nil, day); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.Workstream(); got.ID != "" {
		t.Fatalf("cleared %+v", got)
	}
	expectList(t, "drift", drift(t, p))
	for _, tc := range []struct {
		part   string
		values []string
	}{
		{"P1", []string{w.Slug}}, {"", []string{w.Slug, w2.Slug}}, {"", []string{"missing"}},
	} {
		isRefusal(t, "invalid workstream assignment", p.SetProperty(tc.part, "WORKSTREAM", tc.values, day))
	}
	isRefusal(t, "foreign plan", otherHosts(t, p).SetProperty("", "WORKSTREAM", []string{w.Slug}, day))
	t.Run("legacy tracking and label", func(t *testing.T) {
		old := newPlan(t, c, "old")
		data := fileText(t, old.File())
		data = strings.Replace(data, "\n* Plan\n:PROPERTIES:\n", "\n* Plan\n:PROPERTIES:\n:WORKSTREAM: [[id:"+w.ID+"][Original label]]\n", 1)
		if err := os.WriteFile(old.File(), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		expectList(t, "untracked legacy workstream", drift(t, old))
		if err := old.SetProperty("", "WORKSTREAM", []string{w.Name}, day); err != nil {
			t.Fatal(err)
		}
		if got, _ := old.Workstream(); got.Title != "Original label" {
			t.Fatalf("changed existing label: %+v", got)
		}
		first := fileText(t, old.log())
		if !strings.Contains(first, ":PROPERTY: WORKSTREAM\n") {
			t.Fatal("did not establish workstream tracking")
		}
		if err := old.SetProperty("", "WORKSTREAM", []string{w.Slug}, day); err != nil {
			t.Fatal(err)
		}
		if second := fileText(t, old.log()); second != first {
			t.Fatal("repeated tracking event")
		}
		setProp(t, old.File(), "WORKSTREAM", "")
		if ds := drift(t, old); len(ds) != 1 || !strings.Contains(ds[0], "WORKSTREAM") {
			t.Fatalf("tracked drift missing: %v", ds)
		}
	})
	t.Run("legacy unrelated properties stay untracked", func(t *testing.T) {
		made, err := c.New(testCtx(t), NewOptions{Title: "Untracked", Slug: "untracked"}, day)
		if err != nil {
			t.Fatal(err)
		}
		old, err := c.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		setProp(t, old.File(), "WORKTREES", "/legacy/worktree")
		expectList(t, "before assignment", drift(t, old))
		if err := old.SetProperty("", "WORKSTREAM", []string{w.Name}, day); err != nil {
			t.Fatal(err)
		}
		expectList(t, "after assignment", drift(t, old))
	})
	t.Run("ambiguous slug", func(t *testing.T) {
		data := fileText(t, w.File)
		file := filepath.Join(c.Dir, "workstream-agent-tooling.other.org")
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		before := fileText(t, p.log())
		isRefusal(t, "ambiguous workstream", p.SetProperty("", "WORKSTREAM", []string{w.Slug}, day))
		if got := fileText(t, p.log()); got != before {
			t.Fatal("ambiguity changed log")
		}
		if err := p.SetProperty("", "WORKSTREAM", []string{w.Name}, day); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNewWorkstream(t *testing.T) {
	t.Parallel()
	t.Run("written", func(t *testing.T) {
		c := testConfig(t)
		w, err := c.NewWorkstream(testCtx(t), "Agent tooling", "The agent-tools overlay and the skills.\nNot Codex parity.")
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(c.Dir, "workstream-agent-tooling.box.org")
		if w.File != file || w.Title != "Agent tooling" || w.Existed {
			t.Errorf("workstream %+v", w)
		}
		text := fileText(t, file)
		want := ":PROPERTIES:\n:ID: " + w.ID + "\n:END:\n#+title: Agent tooling\n\nThe agent-tools overlay and the skills.\nNot Codex parity.\n"
		if text != want || len(w.ID) != 36 {
			t.Errorf("file:\n%s", text)
		}
	})

	// A second run, whatever its summary, gives the same workstream and
	// leaves its file as the person last wrote it.
	t.Run("again", func(t *testing.T) {
		c := testConfig(t)
		first, err := c.NewWorkstream(testCtx(t), "Agent tooling", "")
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(first.File, []byte(fileText(t, first.File)+"Edited by hand.\n"), 0o644)
		before := fileText(t, first.File)
		again, err := c.NewWorkstream(testCtx(t), "Agent tooling!", "Another summary.")
		if err != nil {
			t.Fatal(err)
		}
		if again.ID != first.ID || !again.Existed || fileText(t, first.File) != before {
			t.Errorf("again %+v; file:\n%s", again, fileText(t, first.File))
		}
	})

	// A workstream another host made is the same line of work: this host
	// makes no copy of it.
	t.Run("another host's", func(t *testing.T) {
		c := testConfig(t)
		mac := Config{Dir: c.Dir, Host: "mac"}
		theirs, err := mac.NewWorkstream(testCtx(t), "Codex parity", "")
		if err != nil {
			t.Fatal(err)
		}
		mine, err := c.NewWorkstream(testCtx(t), "Codex parity", "")
		if err != nil || mine.ID != theirs.ID || mine.Host != "mac" || !mine.Existed {
			t.Errorf("box's %+v, %v", mine, err)
		}
		if _, err := os.Stat(filepath.Join(c.Dir, "workstream-codex-parity.box.org")); err == nil {
			t.Error("box wrote a copy of mac's workstream")
		}
	})

	t.Run("refused", func(t *testing.T) {
		c := testConfig(t)
		for name, args := range map[string][2]string{
			"no title":           {"", ""},
			"no slug":            {"!!", ""},
			"title on two lines": {"Agent\ntooling", ""},
			"summary heading":    {"Agent tooling", "* Not a summary"},
			"summary drawer":     {"Agent tooling", ":PROPERTIES:"},
		} {
			_, err := c.NewWorkstream(testCtx(t), args[0], args[1])
			isRefusal(t, name, err)
		}
		if entries, _ := os.ReadDir(c.Dir); len(entries) > 1 {
			t.Errorf("refused workstreams left files: %v", entries)
		}
	})
}

// planOn makes host's plan titled title on branches, in workstream ws, or
// none for "".
func planOn(t *testing.T, c Config, slug, ws string, branches ...string) Plan {
	t.Helper()
	return planOnIn(testCtx(t), t, c, slug, ws, branches...)
}

// planOnIn is planOn made with ctx's git, as in a test that lays out
// checkouts.
func planOnIn(ctx context.Context, t *testing.T, c Config, slug, ws string, branches ...string) Plan {
	t.Helper()
	made, err := c.New(ctx, NewOptions{Title: "Plan " + slug, Slug: slug, Repos: []string{"o/r"}, Branches: branches,
		Workstream: ws}, day)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Open(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// workstreamOf is the ID of p's workstream, or "".
func workstreamOf(t *testing.T, p Plan) string {
	t.Helper()
	ref, err := p.Workstream()
	if err != nil {
		t.Fatal(err)
	}
	return ref.ID
}

// A plan names its workstream by an id: link in WORKSTREAM, which new
// writes from --workstream or else takes from the plan whose branch the new
// plan continues; a part is in its plan's.
func TestPlanWorkstream(t *testing.T) {
	t.Parallel()
	t.Run("named", func(t *testing.T) {
		c := testConfig(t)
		w, err := c.NewWorkstream(testCtx(t), "Agent [tooling]", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"agent-tooling", "workstream-agent-tooling.box", w.File} {
			p := planOn(t, c, "x", name, "main..loop")
			if !strings.Contains(fileText(t, p.file("")), "\n:WORKSTREAM: [[id:"+w.ID+"][Agent (tooling)]]\n") {
				t.Errorf("%s: plan:\n%s", name, fileText(t, p.file("")))
			}
			ref, err := p.Workstream()
			if err != nil || ref.ID != w.ID || ref.Title != "Agent (tooling)" {
				t.Errorf("%s: workstream %+v, %v", name, ref, err)
			}
			s, err := p.StatusAt(day)
			if err != nil || len(s.PropertyDrift) != 0 || len(s.StructureDrift) != 0 || len(s.DanglingLinks) != 0 {
				t.Errorf("%s: status %v: %+v %+v %v", name, err, s.PropertyDrift, s.StructureDrift, s.DanglingLinks)
			}
		}
	})

	t.Run("unknown", func(t *testing.T) {
		c := testConfig(t)
		_, err := c.New(testCtx(t), NewOptions{Title: "X", Slug: "x", Workstream: "agent-tooling"}, day)
		isRefusal(t, "unknown workstream", err)
		if ps, _ := c.ownPlans(); len(ps) != 0 {
			t.Errorf("a plan was made: %v", ps)
		}
	})

	// Without --workstream, a plan that works on another plan's branch, or
	// stacks on it, is in that plan's workstream, whichever host's it is;
	// a default branch such as main says nothing.
	t.Run("continues a branch", func(t *testing.T) {
		c := testConfig(t)
		mac := Config{Dir: c.Dir, Host: "mac"}
		w, err := mac.NewWorkstream(testCtx(t), "Agent tooling", "")
		if err != nil {
			t.Fatal(err)
		}
		planOn(t, mac, "loop", "agent-tooling", "main..loop")
		planOn(t, c, "unrelated", "", "main..other")
		for slug, branches := range map[string][]string{
			"stacked":     {"loop..loop-flag"},
			"same branch": {"main..loop"},
			"bare branch": {"loop"},
		} {
			if got := workstreamOf(t, planOn(t, c, strings.ReplaceAll(slug, " ", "-"), "", branches...)); got != w.ID {
				t.Errorf("%s: workstream %q, want %q", slug, got, w.ID)
			}
		}
		for slug, branches := range map[string][]string{
			"on main":   {"main..fresh"},
			"no branch": nil,
		} {
			if got := workstreamOf(t, planOn(t, c, strings.ReplaceAll(slug, " ", "-"), "", branches...)); got != "" {
				t.Errorf("%s: workstream %q, want none", slug, got)
			}
		}
	})

	// A part is in its plan's workstream: its file names none, and a part
	// cannot name another.
	t.Run("part", func(t *testing.T) {
		c := testConfig(t)
		if _, err := c.NewWorkstream(testCtx(t), "Agent tooling", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := c.NewWorkstream(testCtx(t), "Codex parity", ""); err != nil {
			t.Fatal(err)
		}
		p := planOn(t, c, "x", "agent-tooling", "main..loop")
		addItems(t, p.file(""), "** Distribution", "P1", "P2")
		_, err := c.New(testCtx(t), NewOptions{Title: "Part", Parent: p.file(""), Part: "P1", Workstream: "codex-parity"}, day)
		isRefusal(t, "another workstream", err)
		if _, err := c.New(testCtx(t), NewOptions{Title: "Part", Parent: p.file(""), Part: "P2", Branches: []string{"loop..flag"}}, day); err != nil {
			t.Fatal(err)
		}
		if text := fileText(t, p.file("P2")); strings.Contains(text, "WORKSTREAM") {
			t.Errorf("part:\n%s", text)
		}
	})
}

// new, set and open --workstream all resolve through workstreamNamed, so
// each form workstream list prints is checked here once.
func TestWorkstreamNamed(t *testing.T) {
	t.Parallel()
	c := testConfig(t)
	w, err := c.NewWorkstream(testCtx(t), "Agent tooling", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.NewWorkstream(testCtx(t), "Other work", ""); err != nil {
		t.Fatal(err)
	}
	// The subtests run one at a time: several add a workstream file to
	// c.Dir for their duration, which would change what a sibling resolves.
	for _, tc := range []struct{ form, name string }{
		{"title", "Agent tooling"}, {"slug", w.Slug}, {"name", w.Name}, {"file", w.File},
	} {
		t.Run(tc.form, func(t *testing.T) {
			got, err := c.workstreamNamed(tc.name)
			if err != nil || got.ID != w.ID {
				t.Fatalf("%q resolved to %+v: %v", tc.name, got, err)
			}
		})
	}
	t.Run("title with a slash", func(t *testing.T) {
		cicd, err := c.NewWorkstream(testCtx(t), "CI/CD", "")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := c.workstreamNamed("CI/CD"); err != nil || got.ID != cicd.ID {
			t.Fatalf("resolved to %+v: %v", got, err)
		}
		_, err = c.workstreamNamed(filepath.Join(t.TempDir(), filepath.Base(w.File)))
		isRefusal(t, "file outside the plans directory", err)
	})
	t.Run("title in another case", func(t *testing.T) {
		_, err := c.workstreamNamed("agent tooling")
		isRefusal(t, "title in another case", err)
	})
	t.Run("title of several hosts", func(t *testing.T) {
		file := filepath.Join(c.Dir, "workstream-agent-tooling.mac.org")
		if err := os.WriteFile(file, []byte(fileText(t, w.File)), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(file) })
		_, err := c.workstreamNamed("Agent tooling")
		isRefusal(t, "ambiguous title", err)
		if !strings.Contains(err.Error(), "several workstreams") {
			t.Fatalf("not refused as ambiguous: %v", err)
		}
	})
	// One host's workstream titled as another's slug is no clash of hosts.
	t.Run("title of one slug on one host", func(t *testing.T) {
		file := filepath.Join(c.Dir, "workstream-infra."+c.Host+".org")
		if err := os.WriteFile(file, []byte(":PROPERTIES:\n:ID: 0a6c4a8e-6f0e-4b8a-9d55-3e2a1c7b9f10\n:END:\n#+title: "+w.Slug+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(file) })
		_, err := c.workstreamNamed(w.Slug)
		isRefusal(t, "title of a slug", err)
		if !strings.Contains(err.Error(), "several workstreams") || strings.Contains(err.Error(), "hosts") {
			t.Fatalf("not refused as naming several workstreams: %v", err)
		}
	})
	// A name is one file's, so a workstream titled as another's name does
	// not make that name ambiguous.
	t.Run("title of a name", func(t *testing.T) {
		file := filepath.Join(c.Dir, "workstream-named."+c.Host+".org")
		if err := os.WriteFile(file, []byte(":PROPERTIES:\n:ID: 5f2b7c1e-3d4a-4e8b-a1c9-7e6d5b4a3c21\n:END:\n#+title: "+w.Name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(file) })
		if got, err := c.workstreamNamed(w.Name); err != nil || got.ID != w.ID {
			t.Fatalf("resolved to %+v: %v", got, err)
		}
	})
}

// Workstreams lists every host's workstreams, and nothing else in the
// plans directory.
func TestWorkstreams(t *testing.T) {
	t.Parallel()
	c := testConfig(t)
	newPlan(t, c, "x")
	mac := Config{Dir: c.Dir, Host: "mac"}
	if _, err := mac.NewWorkstream(testCtx(t), "Codex parity", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.NewWorkstream(testCtx(t), "Agent tooling", ""); err != nil {
		t.Fatal(err)
	}
	ws, err := c.Workstreams()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range ws {
		got = append(got, w.Title+"@"+w.Host+"="+w.Name)
	}
	if strings.Join(got, " ") != "Agent tooling@box=workstream-agent-tooling.box Codex parity@mac=workstream-codex-parity.mac" {
		t.Errorf("workstreams %v", got)
	}
}
