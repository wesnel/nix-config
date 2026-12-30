package plans

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// commitRepo is the main checkout of a repository whose origin is GitHub's
// o/r, on main at base, as a session commits in, with git's replies there.
func commitRepo(ctx context.Context, t *testing.T) string {
	t.Helper()
	top := repoDir(t)
	answerIn(ctx, t, top, checkoutReplies(top, filepath.Join(top, ".git"), filepath.Join(top, ".git"), "main")...)
	return top
}

// checkoutReplies are what git says in top, a checkout of commitRepo's
// repository on branch at base, whose git directory is gitDir and the
// repository's common.
func checkoutReplies(top, gitDir, common, branch string) []gittest.Reply {
	return []gittest.Reply{
		{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: top + "\n"},
		{Args: []string{"branch", "--show-current"}, Stdout: branch + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"}, Stdout: gitDir + "\n" + common + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: common + "\n"},
		{Args: []string{"remote", "get-url", "origin"}, Stdout: "https://github.com/o/r.git\n"},
		{Args: []string{"rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: baseID + "\n"},
		{Args: []string{"show", "-s", "--format=%s", baseID}, Stdout: "base\n"},
	}
}

// commitsOf are the summaries of the committed events in p's log, each with
// its session.
func commitsOf(t *testing.T, p Plan) []string {
	t.Helper()
	events, err := p.Events()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Kind == "committed" {
			out = append(out, e.Summary+" by "+e.Session)
		}
	}
	return out
}

// Every session that commits has a plan: a commit no plan takes makes one,
// named for the repository, which names the session and the worktree.
func TestRecordCommit(t *testing.T) {
	t.Parallel()
	t.Run("no plan", func(t *testing.T) {
		t.Parallel()
		ctx, c := testCtx(t), testConfig(t)
		repo := commitRepo(ctx, t)
		r, err := c.RecordCommit(ctx, "s1", repo, Event{Commit: "Add x", Summary: "Add x", Branch: "main"}, nil, day)
		p, created := r.Plan, r.Created
		if err != nil || !created {
			t.Fatalf("created %v, %v", created, err)
		}
		if got := strings.Join(commitsOf(t, p), "\n"); got != "Add x by s1" {
			t.Errorf("commits %q", got)
		}
		items, _ := p.items()
		props := items[p.Name].Props
		for name, want := range map[string]string{"SESSIONS": "s1", "WORKTREES": repo, "REPOSITORIES": "o/r",
			"STATUS": "working", "PIPELINE": "full"} {
			if props[name] != want {
				t.Errorf("%s %q, want %q", name, props[name], want)
			}
		}
		if goal, err := p.Goal(""); err != nil || goal != "Unplanned work in o/r.\n" {
			t.Errorf("goal %q, %v", goal, err)
		}
		r, err = c.RecordCommit(ctx, "s1", repo, Event{Commit: "Add y", Summary: "Add y"}, nil, day)
		again, created := r.Plan, r.Created
		if err != nil || created || again.File() != p.File() {
			t.Errorf("second commit: %s, created %v, %v", again.File(), created, err)
		}
	})

	t.Run("a plan names the linked worktree", func(t *testing.T) {
		t.Parallel()
		ctx, c := testCtx(t), testConfig(t)
		_, linked := checkouts(ctx, t, 1)
		made, err := c.New(ctx, NewOptions{Title: "Add x", Slug: "x", Worktrees: []string{linked[0]}}, day)
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.RecordCommit(ctx, "s1", linked[0], Event{Commit: "Add x", Summary: "Add x"}, nil, day)
		p, created := r.Plan, r.Created
		if err != nil || created || p.File() != made.Plan {
			t.Errorf("recorded in %s, created %v, %v; want %s", p.File(), created, err, made.Plan)
		}
	})

	// The main checkout is named by many plans and is no one plan's: a
	// commit there by a session no plan names is unplanned work.
	t.Run("a plan names only the main checkout", func(t *testing.T) {
		t.Parallel()
		ctx, c := testCtx(t), testConfig(t)
		repo, _ := checkouts(ctx, t, 0)
		made, err := c.New(ctx, NewOptions{Title: "Add x", Slug: "x", Worktrees: []string{repo}, Sessions: []string{"other"}}, day)
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.RecordCommit(ctx, "s1", repo, Event{Commit: "Add x", Summary: "Add x"}, nil, day)
		p, created := r.Plan, r.Created
		if err != nil || !created || p.File() == made.Plan {
			t.Errorf("recorded in %s, created %v, %v; want a new plan, not %s", p.File(), created, err, made.Plan)
		}
		if got := commitsOf(t, p); strings.Join(got, "\n") != "Add x by s1" {
			t.Errorf("commits %q", got)
		}
	})

	// The session's plan takes a commit only in a repository it names, by
	// git common dir, in its WORKTREES: any worktree of it, the main
	// checkout included. A commit elsewhere is unplanned work, in a plan
	// that does not name the session, so it takes none of the session's
	// later work.
	t.Run("the session's plan names another repository", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		main, linked := checkouts(ctx, t, 1)
		made, err := c.New(ctx, NewOptions{Title: "Add x", Slug: "x", Worktrees: []string{linked[0]}, Sessions: []string{"s1"}}, day)
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.RecordCommit(ctx, "s1", main, Event{Commit: "Add x", Summary: "Add x"}, nil, day)
		if err != nil || r.Plan.File() != made.Plan {
			t.Errorf("commit in the plan's repository went to %s, %v; want %s", r.Plan.File(), err, made.Plan)
		}
		other := commitRepo(ctx, t)
		r, err = c.RecordCommit(ctx, "s1", other, Event{Commit: "Probe", Summary: "Probe"}, nil, day)
		p, created := r.Plan, r.Created
		if err != nil || !created || p.File() == made.Plan {
			t.Fatalf("commit in another repository went to %s, created %v, %v", p.File(), created, err)
		}
		items, _ := p.items()
		if props := items[p.Name].Props; props["SESSIONS"] != "" || props["WORKTREES"] != other {
			t.Errorf("unplanned plan names sessions %q, worktrees %q", props["SESSIONS"], props["WORKTREES"])
		}
		r, err = c.RecordCommit(ctx, "s1", other, Event{Commit: "Probe again", Summary: "Probe again"}, nil, day)
		again, created := r.Plan, r.Created
		if err != nil || created || again.File() != p.File() {
			t.Errorf("second commit there: %s, created %v, %v; want %s", again.File(), created, err, p.File())
		}
		if got := strings.Join(commitsOf(t, p), "\n"); got != "Probe by s1\nProbe again by s1" {
			t.Errorf("unplanned commits %q", got)
		}
		planned, _ := c.Open(made.Plan)
		if got := strings.Join(commitsOf(t, planned), "\n"); got != "Add x by s1" {
			t.Errorf("the session's plan's commits %q", got)
		}
	})

	// Hooks of the same session running at once make one plan between them.
	t.Run("concurrent commits", func(t *testing.T) {
		t.Parallel()
		ctx, c := testCtx(t), testConfig(t)
		repo := commitRepo(ctx, t)
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				subject := "Commit " + string(rune('a'+i))
				if _, err := c.RecordCommit(ctx, "s1", repo, Event{Commit: subject, Summary: subject}, nil, day); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		own, err := c.ownPlans()
		if err != nil || len(own) != 1 {
			t.Fatalf("%d plans, %v", len(own), err)
		}
		if got := commitsOf(t, own[0]); len(got) != 8 {
			t.Errorf("commits %q", got)
		}
	})
}

// checkouts makes a repository, as commitRepo does, and n linked worktrees
// of it, each on a branch of its own at base, as `git worktree add -b`
// makes them, and returns its main checkout and the linked worktrees.
func checkouts(ctx context.Context, t *testing.T, n int) (main string, linked []string) {
	t.Helper()
	main = commitRepo(ctx, t)
	common := filepath.Join(main, ".git")
	for i := range n {
		top, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		gitDir := filepath.Join(common, "worktrees", filepath.Base(top))
		answerIn(ctx, t, top, checkoutReplies(top, gitDir, common, "w"+strconv.Itoa(i))...)
		linked = append(linked, top)
	}
	return main, linked
}

// locatePlan makes a plan, made at, whose own file names worktrees and
// sessions, and returns its file.
func locatePlan(ctx context.Context, t *testing.T, c Config, slug string, at time.Time, worktrees, sessions []string) string {
	t.Helper()
	made, err := c.New(ctx, NewOptions{Title: "Add " + slug, Slug: slug, Worktrees: worktrees, Sessions: sessions}, at)
	if err != nil {
		t.Fatal(err)
	}
	return made.Plan
}

// locatePart gives plan a part id whose file names worktrees and sessions.
func locatePart(ctx context.Context, t *testing.T, c Config, plan, id string, worktrees, sessions []string) {
	t.Helper()
	text, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	withPart := strings.Replace(string(text), "** Distribution\n",
		"** Distribution\n*** The part\n:PROPERTIES:\n:ID: "+id+"\n:END:\n", 1)
	if withPart == string(text) {
		t.Fatalf("%s has no Distribution heading to add %s under", plan, id)
	}
	if err := os.WriteFile(plan, []byte(withPart), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.New(ctx, NewOptions{Title: "The part", Parent: plan, Part: id, Worktrees: worktrees,
		Sessions: sessions}, day); err != nil {
		t.Fatal(err)
	}
}

func TestLocate(t *testing.T) {
	t.Parallel()
	later := day.AddDate(0, 0, 1)
	locate := func(ctx context.Context, t *testing.T, c Config, session, worktree, wantPlan, wantPart string) {
		t.Helper()
		p, part, ok := c.Locate(ctx, session, worktree)
		if !ok || p.File() != wantPlan || part != wantPart {
			t.Errorf("Locate(%q, %q) = %s part %q, %v; want %s part %q", session, worktree, p.File(), part, ok,
				wantPlan, wantPart)
		}
	}

	none := func(ctx context.Context, t *testing.T, c Config, session, worktree string) {
		t.Helper()
		if p, part, ok := c.Locate(ctx, session, worktree); ok {
			t.Errorf("Locate(%q, %q) = %s part %q; want none", session, worktree, p.File(), part)
		}
	}

	t.Run("the session's plan over an older plan of the worktree", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 2)
		locatePlan(ctx, t, c, "old", day, []string{w[0]}, []string{"claude:other"})
		mine := locatePlan(ctx, t, c, "mine", later, []string{w[1]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", w[0], mine, "")
	})

	t.Run("the session's older plan that names the worktree", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 2)
		older := locatePlan(ctx, t, c, "older", day, []string{w[0]}, []string{"claude:s1"})
		locatePlan(ctx, t, c, "newer", later, []string{w[1]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", w[0], older, "")
	})

	t.Run("the linked worktree's plan when no plan names the session", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 1)
		plan := locatePlan(ctx, t, c, "x", day, []string{w[0]}, []string{"claude:other"})
		locate(ctx, t, c, "s1", w[0], plan, "")
		locate(ctx, t, c, "", w[0], plan, "")
	})

	// Many plans name the main checkout, and none of them is the plan of a
	// session they do not name.
	t.Run("no plan for the main checkout when no plan names the session", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		main, _ := checkouts(ctx, t, 0)
		locatePlan(ctx, t, c, "older", day, []string{main}, []string{"claude:other"})
		locatePlan(ctx, t, c, "newer", later, []string{main}, []string{"claude:another"})
		none(ctx, t, c, "s1", main)
		none(ctx, t, c, "", main)
	})

	// The session's older plan, such as an unplanned plan made for a
	// commit in the main checkout, is not its plan for naming it too.
	t.Run("the session's newest plan over its older plan of the main checkout", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		main, w := checkouts(ctx, t, 1)
		locatePlan(ctx, t, c, "older", day, []string{main}, []string{"claude:s1"})
		newer := locatePlan(ctx, t, c, "newer", later, []string{w[0]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", main, newer, "")
	})

	t.Run("a part naming the worktree over its own file naming it", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 1)
		plan := locatePlan(ctx, t, c, "x", day, []string{w[0]}, []string{"claude:s1"})
		locatePart(ctx, t, c, plan, "P1", []string{w[0]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", w[0], plan, "P1")
	})

	t.Run("a part naming the worktree but no session", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		main, w := checkouts(ctx, t, 1)
		plan := locatePlan(ctx, t, c, "x", day, []string{main}, []string{"claude:s1"})
		locatePart(ctx, t, c, plan, "P1", []string{w[0]}, nil)
		locate(ctx, t, c, "s1", w[0], plan, "P1")
	})

	// After a /clear only the plan's own file names the new session.
	t.Run("a part naming an earlier session", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 1)
		plan := locatePlan(ctx, t, c, "x", day, nil, []string{"claude:s1", "claude:s2"})
		locatePart(ctx, t, c, plan, "P1", []string{w[0]}, []string{"claude:s1"})
		locate(ctx, t, c, "s2", w[0], plan, "P1")
	})

	t.Run("the own file when no file names the worktree", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 2)
		plan := locatePlan(ctx, t, c, "x", day, nil, []string{"claude:s1"})
		locatePart(ctx, t, c, plan, "P1", []string{w[0]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", w[1], plan, "")
	})

	t.Run("the own file in the main checkout a part names", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		main, _ := checkouts(ctx, t, 0)
		plan := locatePlan(ctx, t, c, "x", day, nil, []string{"claude:s1"})
		locatePart(ctx, t, c, plan, "P1", []string{main}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", main, plan, "")
	})

	t.Run("the first part when only parts name the session", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 3)
		plan := locatePlan(ctx, t, c, "x", day, nil, []string{"claude:lead"})
		locatePart(ctx, t, c, plan, "P1", []string{w[0]}, []string{"claude:s1"})
		locatePart(ctx, t, c, plan, "P2", []string{w[1]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", w[2], plan, "P1")
	})

	t.Run("the newest of equally named plans", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 1)
		locatePlan(ctx, t, c, "older", day, []string{w[0]}, []string{"claude:s1"})
		newer := locatePlan(ctx, t, c, "newer", later, []string{w[0]}, []string{"claude:s1"})
		locate(ctx, t, c, "s1", w[0], newer, "")
	})

	t.Run("one key", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		_, w := checkouts(ctx, t, 2)
		bySession := locatePlan(ctx, t, c, "a", day, []string{w[0]}, []string{"claude:s1"})
		byWorktree := locatePlan(ctx, t, c, "b", later, []string{w[1]}, []string{"claude:other"})
		locate(ctx, t, c, "s1", "", bySession, "")
		locate(ctx, t, c, "", w[1], byWorktree, "")
	})

	// Plans made the same day order by slug alone, so the one handed back
	// may come first; the one under way is the session's.
	t.Run("the plan under way over one handed back the same day", func(t *testing.T) {
		for _, handedBack := range []string{"zzz", "aaa"} {
			t.Run(handedBack+" handed back", func(t *testing.T) {
				ctx, c := testCtx(t), testConfig(t)
				files := map[string]string{}
				for _, slug := range []string{"aaa", "zzz"} {
					status := "working"
					if slug == handedBack {
						status = "handed-back"
					}
					made, err := c.New(ctx, NewOptions{Title: "Add " + slug, Slug: slug, Sessions: []string{"claude:s1"},
						Status: status}, day)
					if err != nil {
						t.Fatal(err)
					}
					files[slug] = made.Plan
				}
				underWay := map[string]string{"zzz": "aaa", "aaa": "zzz"}[handedBack]
				locate(ctx, t, c, "s1", "", files[underWay], "")
			})
		}
	})

	// Between plans the session's rank ties, the one it logged in last is
	// under way; another session's later event in the other says nothing
	// of this one.
	t.Run("the plan of the session's latest event", func(t *testing.T) {
		ctx, c := testCtx(t), testConfig(t)
		files := map[string]Plan{}
		for _, slug := range []string{"aaa", "zzz"} {
			p, err := c.Open(locatePlan(ctx, t, c, slug, day, nil, []string{"claude:s1", "claude:s2"}))
			if err != nil {
				t.Fatal(err)
			}
			files[slug] = p
		}
		for _, e := range []struct {
			plan, session string
			at            time.Duration
		}{{"zzz", "s1", time.Hour}, {"aaa", "s1", 2 * time.Hour}, {"zzz", "s2", 3 * time.Hour}} {
			if _, err := files[e.plan].Record("", Event{Kind: "committed", Session: e.session, Commit: "Add " + e.plan},
				day.Add(e.at)); err != nil {
				t.Fatal(err)
			}
		}
		locate(ctx, t, c, "s1", "", files["aaa"].File(), "")
		locate(ctx, t, c, "claude:s1", "", files["aaa"].File(), "")
		locate(ctx, t, c, "s2", "", files["zzz"].File(), "")
	})
}

// What tools record is theirs alone to log: an agent's `agent-plan log` of
// one of those kinds is refused, saying what logs it.
func TestToolKindsNotLoggable(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"committed", "pushed", "sign-requested", "signed", "sign-refused", "sign-failed", "sign-delivered",
		"loop-began", "round", "replied", "resolved", "ci-waited", "property"} {
		t.Run(kind, func(t *testing.T) {
			p := newPlan(t, testConfig(t), "x")
			_, err := p.Log(Event{Kind: kind, Item: p.Name}, day)
			isRefusal(t, kind, err)
			// Its advice must be one log accepts on a VERIFIED step too.
			if want := "or `verified` with it where the step is already VERIFIED"; kind == "committed" &&
				(err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("the committed refusal lacks %q: %v", want, err)
			}
		})
	}
}

// The guard logged `branch-changed`, with the detached HEAD's commit as
// TIP, until its branch hint was deleted. A log holding one still reads,
// shows a status and takes new events.
func TestBranchChangedStillReads(t *testing.T) {
	t.Parallel()
	p := newPlan(t, testConfig(t), "x")
	addItems(t, p.file(""), "** Steps", "S1")
	data, err := os.ReadFile(p.log())
	if err != nil {
		t.Fatal(err)
	}
	old := "* branch-changed " + p.Name + " — detached at abc123 in /w\n:PROPERTIES:\n" +
		":EVENT: 0b6f1e2a-5c1d-4e8a-9b3c-7d2e4f6a8b0c\n:ITEM: " + p.Name + "\n:KIND: branch-changed\n" +
		":SESSION: claude:s1\n:WORKTREE: /w\n:TIP: abc123\n:END:\n[2026-10-14 Wed 13:00]\n"
	if err := os.WriteFile(p.log(), append(data, old...), 0o644); err != nil {
		t.Fatal(err)
	}
	events, err := p.Events()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e Event) bool {
		return e.Kind == "branch-changed" && e.Session == "claude:s1" && e.Worktree == "/w"
	}) {
		t.Errorf("no branch-changed event read from the log: %+v", events)
	}
	if _, err := p.StatusAt(day); err != nil {
		t.Errorf("status of a log holding branch-changed: %v", err)
	}
	if _, err := p.Log(Event{Kind: "started", Item: "S1"}, day); err != nil {
		t.Errorf("logging after a branch-changed event: %v", err)
	}
}

// Unsettled names the steps still TODO or STARTED: a step blocked before
// its work began is one, as stepState leaves it TODO; a step done,
// verified, abandoned or carried is not.
func TestUnsettled(t *testing.T) {
	t.Parallel()
	var events []Event
	for i, kind := range []string{"started", "blocked", "done", "verified", "abandoned", "carried", ""} {
		id := "S" + strconv.Itoa(i+1)
		events = append(events, Event{Kind: "planned", Item: id})
		if kind != "" {
			events = append(events, Event{Kind: kind, Item: id})
		}
	}
	if got := strings.Join(Unsettled(events, ""), " "); got != "S1 S2 S7" {
		t.Errorf("unsettled %q, want %q", got, "S1 S2 S7")
	}
}
