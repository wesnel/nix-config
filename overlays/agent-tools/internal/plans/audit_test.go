package plans

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// TestShellWord runs each word shellWord makes through every shell the
// operator's commands are read by that is installed here, without its
// startup files, and checks that each reads it back as the original.
func TestShellWord(t *testing.T) {
	t.Parallel()
	shells := map[string][]string{
		"bash": {"--noprofile", "--norc", "-c"},
		"zsh":  {"-f", "-c"},
		"fish": {"--no-config", "-c"},
	}
	words := []string{"plain/path.org", "the operator's plans", `a\b`, `a\\b`, `a\'b`, `x\`, "$HOME `x` \"q\" *?"}
	for shell, args := range shells {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s is not installed here", shell)
			}
			for _, w := range words {
				out, err := exec.CommandContext(t.Context(), path, append(args, "printf %s "+shellWord(w))...).Output()
				if err != nil || string(out) != w {
					t.Errorf("%s read %s as %q (%v), want %q", shell, shellWord(w), out, err, w)
				}
			}
		})
	}
}

// auditClone is a repository directory whose git, under ctx, answers the
// commands audit runs: with refs/remotes/origin/HEAD if origin; with each
// of merged in origin/HEAD, each of unmerged not, and each of broken a
// branch merge-base cannot read, as when its parent commit is gone; and
// with no other branch. Each answer is git 2.56.0's.
func auditClone(ctx context.Context, t *testing.T, origin bool, merged, unmerged, broken []string) string {
	t.Helper()
	dir := repoDir(t)
	verify := func(ref string) []string { return []string{"rev-parse", "--verify", "-q", ref + "^{commit}"} }
	isAncestor := func(b string) []string {
		return []string{"merge-base", "--is-ancestor", "refs/heads/" + b, "refs/remotes/origin/HEAD"}
	}
	originReply := gittest.Reply{Args: verify("refs/remotes/origin/HEAD"), Stdout: tipID + "\n"}
	if !origin {
		originReply = gittest.Reply{Args: verify("refs/remotes/origin/HEAD"), Code: 1}
	}
	gitDir := filepath.Join(dir, ".git")
	replies := []gittest.Reply{originReply,
		// new asks where the worktree's repository is, to record it.
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"}, Stdout: gitDir + "\n" + gitDir + "\n"}}
	for _, b := range slices.Concat(merged, unmerged, broken) {
		replies = append(replies, gittest.Reply{Args: verify("refs/heads/" + b), Stdout: tipID + "\n"})
	}
	for _, b := range merged {
		replies = append(replies, gittest.Reply{Args: isAncestor(b)})
	}
	for _, b := range unmerged {
		replies = append(replies, gittest.Reply{Args: isAncestor(b), Code: 1})
	}
	for _, b := range broken {
		replies = append(replies, gittest.Reply{Args: isAncestor(b), Code: 128,
			Stderr: "error: Could not read " + baseID + "\nfatal: Failed to traverse parents of commit " + tipID + "\n"})
	}
	// Any other branch is not there: rev-parse --verify -q prints nothing.
	replies = append(replies, gittest.Reply{Args: []string{"rev-parse", "--verify", "-q"}, Code: 1})
	answerIn(ctx, t, dir, replies...)
	return dir
}

// auditPlan is a plan of c's titled slug on branches in worktrees, with a
// pull request if pr, a hand-back if back, and STATUS status unless empty.
func auditPlan(ctx context.Context, t *testing.T, c Config, slug string, branches, worktrees []string, pr, back bool, status string) Plan {
	t.Helper()
	made, err := c.New(ctx, NewOptions{Title: slug, Slug: slug, Branches: branches, Worktrees: worktrees,
		Status: status}, day)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Open(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if pr {
		if err := p.SetProperty("", "PULL_REQUESTS", []string{"https://github.com/o/r/pull/1"}, day); err != nil {
			t.Fatal(err)
		}
	}
	if back {
		if _, err := p.Log(Event{Kind: "handed-back", Item: p.Name}, day); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// auditOf is the diagnostics of c's audit of the kinds given, each as
// "KIND PLAN-NAME ITEM: MESSAGE".
func auditOf(ctx context.Context, t *testing.T, c Config, kinds ...DiagnosticKind) []string {
	t.Helper()
	a, err := c.Audit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range a.Diagnostics {
		if slices.Contains(kinds, d.Kind) {
			name := strings.TrimSuffix(filepath.Base(d.Plan), ".org")
			out = append(out, string(d.Kind)+" "+d.Severity+" "+name+" "+d.Item+": "+d.Message)
		}
	}
	return out
}

func TestAudit(t *testing.T) {
	t.Parallel()
	t.Run("finished but open", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		// The commands audit prints name the plan's file, quoted for a shell.
		c.Dir = filepath.Join(filepath.Dir(c.Dir), "the operator's plans")
		ctx := testCtx(t)
		// clone has origin/HEAD, with branches merged and fresh in it and
		// unmerged not; noOrigin has the same branches and no origin/HEAD.
		clone := auditClone(ctx, t, true, []string{"merged", "fresh"}, []string{"unmerged"}, nil)
		noOrigin := auditClone(ctx, t, false, []string{"merged", "fresh"}, []string{"unmerged"}, nil)
		at := []string{clone}
		// clone2 has a branch only2 in its origin/HEAD that clone lacks,
		// and a branch broken whose parent commit is gone, so git cannot
		// tell whether it is merged.
		clone2 := auditClone(ctx, t, true, []string{"merged", "fresh", "only2"}, []string{"unmerged"}, []string{"broken"})
		// part gives p a part P1 on branch, with a pull request if pr.
		part := func(p Plan, branch string, pr bool) {
			t.Helper()
			addItems(t, p.file(""), "** Distribution", "P1")
			if _, err := c.New(ctx, NewOptions{Title: "Part", Parent: p.file(""), Part: "P1",
				Branches: []string{branch}, Worktrees: at}, day); err != nil {
				t.Fatal(err)
			}
			if pr {
				if err := p.SetProperty("P1", "PULL_REQUESTS", []string{"https://github.com/o/r/pull/3"}, day); err != nil {
					t.Fatal(err)
				}
			}
		}
		// opened files each branch's pull request in PULL_REQUESTS and logs
		// the push that opened it, as agent-pr open does: the evidence a
		// plan of several branches has.
		const openedURL = "https://github.com/o/r/pull/2"
		opened := func(p Plan, branches ...string) {
			t.Helper()
			for _, b := range branches {
				if _, err := p.AddToProperty("", "PULL_REQUESTS", openedURL, day); err != nil {
					t.Fatal(err)
				}
				if _, err := p.Record("", OpenedPullRequest(b, openedURL), day); err != nil {
					t.Fatal(err)
				}
			}
		}
		finished := auditPlan(ctx, t, c, "finished", []string{"main..merged"}, at, true, false, "working")
		handed := auditPlan(ctx, t, c, "handed", []string{"merged"}, at, false, true, "")
		parted := auditPlan(ctx, t, c, "parted", nil, nil, true, false, "working")
		part(parted, "merged", true)
		partBack := auditPlan(ctx, t, c, "part-back", nil, nil, false, false, "working")
		part(partBack, "merged", false)
		if _, err := partBack.Log(Event{Kind: "handed-back", Item: "P1"}, day); err != nil {
			t.Fatal(err)
		}
		both := auditPlan(ctx, t, c, "both", []string{"merged", "fresh"}, at, false, false, "working")
		opened(both, "merged", "fresh")
		// None of these is flagged: a fresh branch, an unmerged one, a
		// plan already handed back or halted, another host's plan, a
		// plan with no branch, and plans with a branch that has no pull
		// request or hand-back of its own, which may be freshly cut: a
		// part's beside its parent's, or one of several a single pull
		// request names.
		auditPlan(ctx, t, c, "fresh", []string{"fresh"}, at, false, false, "working")
		opened(auditPlan(ctx, t, c, "unmerged", []string{"merged", "unmerged"}, at, false, false, "working"), "merged", "unmerged")
		auditPlan(ctx, t, c, "back", []string{"merged"}, at, true, true, "handed-back")
		auditPlan(ctx, t, c, "halted", []string{"merged"}, at, true, false, "halted")
		auditPlan(ctx, t, c, "branchless", nil, at, true, false, "working")
		auditPlan(ctx, t, Config{Dir: c.Dir, Host: "mac"}, "theirs", []string{"merged"}, at, true, false, "working")
		part(auditPlan(ctx, t, c, "parent-pr", []string{"merged"}, at, true, false, "working"), "fresh", false)
		part(auditPlan(ctx, t, c, "parent-back", []string{"merged"}, at, false, true, "working"), "fresh", false)
		auditPlan(ctx, t, c, "mixed", []string{"merged", "fresh"}, at, true, false, "working")
		opened(auditPlan(ctx, t, c, "one-opened", []string{"merged", "fresh"}, at, false, false, "working"), "merged")
		// A hand-back naming another branch is not this branch's own.
		backOther := auditPlan(ctx, t, c, "back-other", []string{"merged"}, at, false, false, "working")
		if _, err := backOther.Log(Event{Kind: "handed-back", Item: backOther.Name, Branch: "elsewhere"}, day); err != nil {
			t.Fatal(err)
		}
		// A pull request unfiled from PULL_REQUESTS no longer counts.
		unfiled := auditPlan(ctx, t, c, "unfiled", []string{"merged", "fresh"}, at, false, false, "working")
		opened(unfiled, "merged", "fresh")
		if err := unfiled.RemoveFromProperty("", "PULL_REQUESTS", openedURL, "filed in error", day); err != nil {
			t.Fatal(err)
		}
		// Each branch is judged in a worktree that has it.
		twoClones := auditPlan(ctx, t, c, "two-clones", []string{"merged", "only2"}, []string{clone, clone2}, false, false, "working")
		opened(twoClones, "merged", "only2")
		// These cannot be judged, so each is undetermined, even beside an
		// unmerged branch.
		noClone := auditPlan(ctx, t, c, "no-clone", []string{"merged"}, []string{filepath.Join(clone, "gone")}, true, false, "working")
		noRef := auditPlan(ctx, t, c, "no-ref", []string{"merged"}, []string{noOrigin}, true, false, "working")
		noBranch := auditPlan(ctx, t, c, "no-branch", []string{"merged", "deleted"}, at, false, false, "working")
		opened(noBranch, "merged", "deleted")
		missingUnmerged := auditPlan(ctx, t, c, "missing-unmerged", []string{"unmerged", "deleted"}, at, false, false, "working")
		opened(missingUnmerged, "unmerged", "deleted")
		broken := auditPlan(ctx, t, c, "broken", []string{"broken", "merged"}, []string{clone2}, false, false, "working")
		opened(broken, "broken", "merged")
		// A branch whose own worktree is no clone with origin/HEAD is not
		// judged in another file's clone that happens to have a branch of
		// that name.
		ownNoRef := auditPlan(ctx, t, c, "own-no-ref", nil, at, true, false, "working")
		addItems(t, ownNoRef.file(""), "** Distribution", "P1")
		if _, err := c.New(ctx, NewOptions{Title: "Part", Parent: ownNoRef.file(""), Part: "P1",
			Branches: []string{"merged"}, Worktrees: []string{noOrigin}}, day); err != nil {
			t.Fatal(err)
		}
		if err := ownNoRef.SetProperty("P1", "PULL_REQUESTS", []string{"https://github.com/o/r/pull/3"}, day); err != nil {
			t.Fatal(err)
		}

		quoted := "'" + strings.ReplaceAll(c.Dir, "'", `'\''`)
		finishedOpen := func(p Plan, clones string) string {
			return "finished-open warning " + p.Name + " : every branch is in origin/HEAD of " + clones +
				"; set its status with `agent-plan set " + quoted + "/" + p.Name + ".org' STATUS handed-back`"
		}
		// git's own words for why it could not tell follow this.
		brokenPrefix := "merge-undetermined info " + broken.Name + " : could not tell whether branch broken is in origin/HEAD of " + clone2 + ": "
		got := auditOf(ctx, t, c, FinishedOpen, MergeUndetermined)
		for i, d := range got {
			if strings.HasPrefix(d, brokenPrefix) && len(d) > len(brokenPrefix) {
				got[i] = brokenPrefix
			}
		}
		want := []string{
			finishedOpen(finished, clone),
			finishedOpen(handed, clone),
			finishedOpen(parted, clone),
			finishedOpen(partBack, clone),
			finishedOpen(both, clone),
			finishedOpen(twoClones, clone+", "+clone2),
			brokenPrefix,
			"merge-undetermined info " + missingUnmerged.Name + " : branch deleted is not in " + clone,
			"merge-undetermined info " + noBranch.Name + " : branch deleted is not in " + clone,
			"merge-undetermined info " + noClone.Name + " : no worktree of WORKTREES is a clone with refs/remotes/origin/HEAD",
			"merge-undetermined info " + noRef.Name + " : no worktree of WORKTREES is a clone with refs/remotes/origin/HEAD",
			"merge-undetermined info " + ownNoRef.Name + " : no worktree of branch merged's WORKTREES is a clone with refs/remotes/origin/HEAD",
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("unmarked retro", func(t *testing.T) {
		t.Parallel()
		ctx := testCtx(t)
		c := testConfig(t)
		c.Dir = filepath.Join(filepath.Dir(c.Dir), "the operator's plans")
		p := newPlan(t, c, "retro")
		addItems(t, p.file(""), "** Distribution", "P1")
		if _, err := c.New(ctx, NewOptions{Title: "Part", Parent: p.file(""), Part: "P1"}, day); err != nil {
			t.Fatal(err)
		}
		insertUnder(t, p.file(""), "** Questions",
			"*** ASK Retro: deny git add -A?\n:PROPERTIES:\n:ID: Q1\n:RECOMMENDATION: a guard rule\n:END:\n"+
				"*** ASK Retro: marked already?\n:PROPERTIES:\n:ID: Q2\n:KIND: retro\n:RECOMMENDATION: yes\n:END:\n"+
				"*** ASK Keep the flag?\n:PROPERTIES:\n:ID: Q3\n:RECOMMENDATION: no\n:END:\n"+
				"*** DECIDED Add a review check for stale help? :ARCHIVE:\nCLOSED: [2026-10-13 Tue 10:00]\n:PROPERTIES:\n:ID: Q4\n:RECOMMENDATION: yes\n:ANSWER: yes\n:END:\n")
		insertUnder(t, p.file("P1"), "** Questions", "*** ASK Add a review check for flags?\n:PROPERTIES:\n:ID: P1.Q1\n:RECOMMENDATION: yes\n:END:\n")
		theirs := newPlan(t, Config{Dir: c.Dir, Host: "mac"}, "theirs")
		insertUnder(t, theirs.file(""), "** Questions", "*** ASK Retro: theirs?\n:PROPERTIES:\n:ID: Q1\n:RECOMMENDATION: yes\n:END:\n")

		mark := func(qid string) string {
			return "; mark it a retro with `agent-plan edit '" + strings.ReplaceAll(p.File(), "'", `'\''`) + "' " + qid + " --kind retro`"
		}
		got := auditOf(ctx, t, c, UnmarkedRetro)
		want := []string{
			"unmarked-retro warning " + p.Name + " P1.Q1: \"Add a review check for flags?\" has no KIND" + mark("P1.Q1"),
			"unmarked-retro warning " + p.Name + " Q1: \"Retro: deny git add -A?\" has no KIND" + mark("Q1"),
			"unmarked-retro warning " + p.Name + " Q4: \"Add a review check for stale help?\" has no KIND" + mark("Q4"),
		}
		if !slices.Equal(got, want) {
			t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, qid := range []string{"Q1", "Q4", "P1.Q1"} {
			if _, err := p.EditEntry(qid, EditOptions{Kind: "retro"}, later); err != nil {
				t.Fatalf("mark %s: %v", qid, err)
			}
		}
		if got := auditOf(ctx, t, c, UnmarkedRetro); len(got) != 0 {
			t.Errorf("after marking: %s", strings.Join(got, "\n"))
		}
		qs, err := p.Questions(true)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range qs {
			if q.ID == "Q1" && q.Kind != "retro" {
				t.Errorf("Q1 kind %q", q.Kind)
			}
		}
	})
	// Logs written before log refused them still hold a done after verified
	// and a hand-back of a TODO step. Each is a warning, with the command
	// that settles it, while the step is still in that state, and
	// information once a later event settled it.
	t.Run("log history", func(t *testing.T) {
		t.Parallel()
		ctx := testCtx(t)
		c := testConfig(t)
		c.Dir = filepath.Join(filepath.Dir(c.Dir), "the operator's plans")
		p := newPlan(t, c, "history")
		addItems(t, p.file(""), "** Steps", "S1", "S2", "S3", "S4", "S5")
		ids := map[string]string{}
		// record is the tool path, which writes what Log now refuses, as
		// an older agent-plan did.
		for i, e := range []Event{
			{Kind: "verified", Item: "S1"}, {Kind: "done", Item: "S1"},
			{Kind: "verified", Item: "S2"}, {Kind: "done", Item: "S2"}, {Kind: "verified", Item: "S2"},
			{Kind: "handed-back", Item: "S3"},
			{Kind: "handed-back", Item: "S4"}, {Kind: "done", Item: "S4"},
			{Kind: "done", Item: "S5"}, {Kind: "started", Item: "S5"}, {Kind: "handed-back", Item: "S5"},
		} {
			got, err := p.record(e, day)
			if err != nil {
				t.Fatal(err)
			}
			ids[fmt.Sprint(i)] = got.ID
		}
		// Another host's plan is named with no command, which log would
		// refuse here.
		theirs := newPlan(t, Config{Dir: c.Dir, Host: "mac"}, "theirs")
		addItems(t, theirs.file(""), "** Steps", "S1")
		for _, kind := range []string{"verified", "done"} {
			if _, err := theirs.record(Event{Kind: kind, Item: "S1"}, day); err != nil {
				t.Fatal(err)
			}
		}
		file := shellWord(p.File())
		got := auditOf(ctx, t, c, DoneAfterVerified, EarlyHandBack)
		want := []string{
			"done-after-verified warning " + theirs.Name + " S1: done follows verified, which put S1 back to DONE",
			"done-after-verified warning " + p.Name + " S1: done follows verified, which put S1 back to DONE; " +
				"verify the new commit with `agent-plan log " + file + " --item S1 --kind verified --evidence TEXT --revision REF`",
			"done-after-verified info " + p.Name + " S2: done follows verified, which put S2 back to DONE; S2 is VERIFIED now",
			"early-hand-back warning " + p.Name + " S3: handed-back while S3 was TODO; " +
				"log its work with `agent-plan log " + file + " --item S3 --kind done --summary TEXT`",
			"early-hand-back info " + p.Name + " S4: handed-back while S4 was TODO; S4 is DONE now",
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		a, err := c.Audit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range a.Diagnostics {
			if d.Kind == DoneAfterVerified && d.Plan == p.File() && d.Item == "S1" && d.Event != ids["1"] {
				t.Errorf("S1's diagnostic names event %q, want the done %q", d.Event, ids["1"])
			}
		}
	})
	// A carried plan refuses edit, so its proposals are not flagged; the
	// open one it carried is flagged in the plan that now holds it, with
	// an edit that works there. The two plans are written as a carry left
	// them.
	t.Run("unmarked retro in a carried plan", func(t *testing.T) {
		t.Parallel()
		ctx := testCtx(t)
		c := testConfig(t)
		p, n := newPlan(t, c, "retro"), newPlan(t, c, "next")
		open := "*** ASK Retro: deny git add -A?\n:PROPERTIES:\n:ID: Q1\n:RECOMMENDATION: a guard rule\n:END:\n"
		insertUnder(t, p.file(""), "** Questions", open+
			"*** DECIDED Add a review check for stale help? :ARCHIVE:\nCLOSED: [2026-10-13 Tue 10:00]\n:PROPERTIES:\n:ID: Q2\n:RECOMMENDATION: yes\n:ANSWER: yes\n:END:\n")
		insertUnder(t, n.file(""), "** Questions", open)
		insertUnder(t, p.file(""), ":HOST: box", ":CARRIED_TO: "+n.Name+"\n")
		insertUnder(t, n.file(""), ":HOST: box", ":CARRIED_FROM: "+p.Name+"\n")
		var ids []string
		for _, d := range auditOf(ctx, t, c, UnmarkedRetro) {
			if !strings.HasPrefix(d, "unmarked-retro warning "+n.Name+" ") {
				t.Errorf("flagged in the carried plan or elsewhere: %s", d)
				continue
			}
			id := strings.TrimSuffix(strings.Fields(d)[3], ":")
			ids = append(ids, id)
			if _, err := n.EditEntry(id, EditOptions{Kind: "retro"}, later); err != nil {
				t.Errorf("the edit %s names is refused: %v", d, err)
			}
		}
		if len(ids) != 1 {
			t.Errorf("flagged in %s: %v, want the one question carried", n.Name, ids)
		}
	})
}

func TestEditKind(t *testing.T) {
	t.Parallel()
	t.Run("logs it", func(t *testing.T) {
		t.Parallel()
		_, p := openQuestions(t)
		r, err := p.EditEntry("Q1", EditOptions{Kind: "retro"}, later)
		if err != nil {
			t.Fatal(err)
		}
		if r.Event.Kind != "planned" || r.Event.Item != "Q1" || r.Event.Summary != "kind set to retro" {
			t.Errorf("event %+v", r.Event)
		}
	})
	for name, test := range map[string]struct {
		id string
		o  EditOptions
	}{
		"brag":             {"Q1", EditOptions{Kind: "brag"}},
		"unknown kind":     {"Q1", EditOptions{Kind: "papercut"}},
		"a step":           {"P1", EditOptions{Kind: "retro"}},
		"kind and title":   {"Q1", EditOptions{Kind: "retro", Title: new("Retro: x")}},
		"unknown":          {"Q9", EditOptions{Kind: "retro"}},
		"kind already set": {"Q2", EditOptions{Kind: "retro"}},
	} {
		t.Run("refused/"+name, func(t *testing.T) {
			t.Parallel()
			_, p := openQuestions(t)
			if name == "kind already set" {
				if _, err := p.EditEntry("Q2", EditOptions{Kind: "retro"}, day); err != nil {
					t.Fatal(err)
				}
			}
			before, err := readPlan(p.file(""))
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.EditEntry(test.id, test.o, later)
			isRefusal(t, name, err)
			if after, _ := readPlan(p.file("")); string(after) != string(before) {
				t.Errorf("%s changed the plan", name)
			}
		})
	}
	t.Run("refused/a question's title", func(t *testing.T) {
		t.Parallel()
		_, p := openQuestions(t)
		_, err := p.EditEntry("Q1", EditOptions{Title: new("Retro: x")}, later)
		isRefusal(t, "title", err)
	})
}
