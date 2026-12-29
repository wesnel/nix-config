package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
)

// planned makes a repository with a worktree for a plan's part, and a plan
// in a plans directory of the test's own that names the session claude:s1
// and the main worktree, with part P1 in the linked one; ctx answers git
// in the repository. For the test, the only scratch root is the directory
// "scratch" beside main, so the repository is not scratch.
func planned(t *testing.T) (ctx context.Context, main, linked *worktree, p plans.Plan) {
	t.Helper()
	root := madeReal(t, t.TempDir())
	scratch := madeReal(t, filepath.Join(root, "scratch"))
	r := newRepo(t, filepath.Join(root, "main"), "main")
	main, linked = r.main(), r.add(filepath.Join(root, "linked"), "part")
	c := plans.Config{Dir: filepath.Join(root, "agents"), Host: "box"}
	config := filepath.Join(root, "config.json")
	data, _ := json.Marshal(map[string]any{"plans": c})
	os.WriteFile(config, data, 0o644)
	// The scratch directory is the scratch root the guard's TestMain reads
	// from the Env's TMPDIR.
	ctx = withRepos(t, withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config, "TMPDIR="+scratch), []*repo{r})
	made, err := c.New(ctx, plans.NewOptions{Title: "Add the loop", Slug: "loop", Branches: []string{"main..loop"},
		Worktrees: []string{main.top}, Sessions: []string{"claude:s1"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(made.Plan)
	os.WriteFile(made.Plan, []byte(strings.Replace(string(text), "** Distribution\n",
		"** Distribution\n*** The part\n:PROPERTIES:\n:ID: P1\n:END:\n", 1)), 0o644)
	if _, err := c.New(ctx, plans.NewOptions{Title: "The part", Parent: made.Plan, Part: "P1",
		Branches: []string{"main..part"}, Worktrees: []string{linked.top}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p, err = c.Open(made.Plan); err != nil {
		t.Fatal(err)
	}
	return ctx, main, linked, p
}

// claudeEvent is Claude Code's PostToolUse for a Bash call that printed
// stdout, as a live session sent it.
func claudeEvent(session, cwd, command, stdout string) string {
	event, _ := json.Marshal(map[string]any{"session_id": session, "cwd": cwd, "hook_event_name": "PostToolUse",
		"tool_name": "Bash", "tool_input": map[string]string{"command": command},
		"tool_response": map[string]any{"stdout": stdout, "stderr": "", "interrupted": false}})
	return string(event)
}

func postHook(t *testing.T, ctx context.Context, event string) string {
	t.Helper()
	var out bytes.Buffer
	if code := mainIn(ctx, []string{"--post"}, strings.NewReader(event), &out, io.Discard); code != 0 {
		t.Errorf("%s: exit %d", event, code)
	}
	return out.String()
}

func planProperty(t *testing.T, file, name string) string {
	t.Helper()
	data, _ := os.ReadFile(file)
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, ":"+name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// A branch the hook records in a plan that another plan names too links
// the plan to it, with that as the reason. agent-pr open links on a pull
// request itself (loop's TestLoopEvents).
func testPostLinksPlans(t *testing.T) {
	t.Parallel()
	ctx, main, _, p := planned(t)
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.New(ctx, plans.NewOptions{Title: "Other topic", Slug: "topic", Branches: []string{"main..topic"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	main.switchTo("topic", true)
	postHook(t, ctx, claudeEvent("s1", main.top, "git switch -c topic", "Switched to a new branch 'topic'\n"))
	text, _ := os.ReadFile(p.File())
	if want := "][Other topic]]: Both work on branch topic.\n"; !strings.Contains(string(text), want) {
		t.Errorf("the plan lacks %q:\n%s", want, text)
	}
}

// A logged commit names, in one line, every step of its plan's part with
// no progress logged, and asks for their progress, so the agent logs them
// as it works rather than in a batch afterwards; a step started or
// settled is not named, nor one of the plan's own, and once every step
// has progress there is no line. A hook call with no session ID names
// them too, the commit's plan found by its worktree.
func testPostNamesUnstartedSteps(t *testing.T) {
	t.Parallel()
	ctx, _, linked, p := planned(t)
	now := time.Now()
	for _, s := range []struct{ part, title string }{
		{"P1", "Add the flag"}, {"P1", "Test the flag"}, {"P1", "Drop the old flag"}, {"", "Review the plan"},
		{"P1", "Document the flag"},
	} {
		if _, err := p.AddEntry(plans.EntryOptions{Section: "Steps", Part: s.part, Title: s.title}, now); err != nil {
			t.Fatal(err)
		}
	}
	logStep := func(item, kind string) {
		t.Helper()
		if _, err := p.Log(plans.Event{Item: item, Kind: kind, Summary: "for the test"}, now); err != nil {
			t.Fatal(err)
		}
	}
	logStep("P1.S1", "started")
	logStep("P1.S3", "abandoned")
	commit := func(session, subject string) string {
		t.Helper()
		out := postHook(t, ctx, claudeEvent(session, linked.top, "git commit --allow-empty -m '"+subject+"'", linked.commit(subject)))
		var asked struct {
			Specific struct {
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		json.Unmarshal([]byte(out), &asked)
		if !strings.Contains(asked.Specific.Context, "which step") {
			t.Errorf("the commit %q was not logged: %s", subject, out)
		}
		return asked.Specific.Context
	}
	want := "No `started` event is logged for steps P1.S2, P1.S4 of " + p.File() + ". Log each one's progress now, as it stands: " +
		"`started` before its work, `done` with its evidence once it is done, or `abandoned` with the reason."
	if got := commit("s1", "Add the flag"); !slices.Contains(strings.Split(got, "\n"), want) {
		t.Errorf("with P1.S2 and P1.S4 not started, the context lacks the line %q:\n%s", want, got)
	}
	logStep("P1.S2", "started")
	logStep("P1.S4", "started")
	if got := commit("s1", "Test the flag"); strings.Contains(got, "`started` event") {
		t.Errorf("with every step started or settled, the context names steps:\n%s", got)
	}
	if _, err := p.AddEntry(plans.EntryOptions{Section: "Steps", Part: "P1", Title: "Ship the flag"}, now); err != nil {
		t.Fatal(err)
	}
	want = "No `started` event is logged for step P1.S5 of " + p.File() + ". Log each one's progress now, as it stands: " +
		"`started` before its work, `done` with its evidence once it is done, or `abandoned` with the reason."
	if got := commit("", "Ship the flag"); !slices.Contains(strings.Split(got, "\n"), want) {
		t.Errorf("with no session ID and P1.S5 not started, the context lacks the line %q:\n%s", want, got)
	}
}

// A commit the hook cannot log, here because its plan's log was changed by
// hand and refuses appends, is reported to the agent with the commit and
// the refusal, rather than lost; once the log is as agent-plan left it, the
// same commit call is logged and reported as logged.
func testPostReportsUnloggedCommit(t *testing.T) {
	t.Parallel()
	ctx, main, _, p := planned(t)
	logFile := strings.TrimSuffix(p.File(), ".org") + ".log.org"
	text, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logFile, append(text, "a line written by hand\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	commit := "git -c commit.gpgsign=false commit -m 'Add the loop'"
	out := postHook(t, ctx, claudeEvent("s1", main.top, commit, main.commit("Add the loop")))
	var got struct {
		Specific struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("the hook printed no context for a commit it could not log: %q", out)
	}
	for _, want := range []string{`"Add the loop"`, "was not logged", "has changed since agent-plan last appended to it"} {
		if !strings.Contains(got.Specific.Context, want) {
			t.Errorf("the context lacks %q:\n%s", want, got.Specific.Context)
		}
	}
	if got.Specific.Event != "PostToolUse" || got.Decision != "" {
		t.Errorf("event %q, decision %q; want PostToolUse context and no decision", got.Specific.Event, got.Decision)
	}
	if err := os.WriteFile(logFile, text, 0o644); err != nil {
		t.Fatal(err)
	}
	out = postHook(t, ctx, claudeEvent("s1", main.top, commit, main.commit("Add the loop again")))
	if !strings.Contains(out, "is logged in") || strings.Contains(out, "was not logged") {
		t.Errorf("with the log as agent-plan left it, the commit was not reported logged: %s", out)
	}
}

// A commit git made reaches the plan of the worktree it landed in, though
// git printed nothing for it (-q) and the shell ran in another checkout,
// reaching the worktree through git -C or cd, as an agent whose guard
// refuses cd before most commands commits. A quiet commit that made
// nothing logs nothing, nor logs again a commit already logged. The
// repository has no remote: plain git is enough to find the commits.
func testPostRecordsQuietCommits(t *testing.T) {
	ctx, main, w, p := planned(t)
	linked := w.top
	// s2 is a session no plan names, so the worktree alone finds the part.
	post := func(command, stdout string) {
		t.Helper()
		postHook(t, ctx, claudeEvent("s2", main.top, command, stdout))
	}
	loud := w.commit("Loud through -C")
	post("git -C "+linked+" -c commit.gpgsign=false commit --allow-empty -m 'Loud through -C'", loud)
	w.commit("Quiet through -C")
	post("git -C "+linked+" -c commit.gpgsign=false commit -q --allow-empty -m 'Quiet through -C'", "")
	w.commit("Quiet after cd")
	post("cd "+linked+" && git -c commit.gpgsign=false commit --quiet --allow-empty -m 'Quiet after cd'", "")
	// A quiet commit before a printed one in the same call.
	w.commit("Quiet before loud")
	loud = w.commit("Loud after quiet")
	post("git -C "+linked+" commit -q --allow-empty -m 'Quiet before loud' && git -C "+linked+" commit --allow-empty -m 'Loud after quiet'", loud)
	// The same, through two directories of one worktree, which share HEAD.
	sub := filepath.Join(linked, "sub")
	os.Mkdir(sub, 0o755)
	w.commit("Quiet at the top")
	loud = w.commit("Loud in a subdirectory")
	post("git -C "+linked+" commit -q --allow-empty -m 'Quiet at the top' && git -C "+sub+" commit --allow-empty -m 'Loud in a subdirectory'", loud)
	// Nothing to commit: HEAD is still the commit logged above.
	post("git -C "+linked+" commit -q -m 'Nothing' || true", "")
	post("git -C "+linked+" commit -q --dry-run --allow-empty -m 'Dry'", "")

	events, err := p.Events()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		if e.Kind == "committed" {
			got = append(got, e.Item+" "+e.Branch+" "+e.Commit+" "+e.Session)
			if e.Revision == "" || e.Worktree != linked {
				t.Errorf("%q: revision %q, worktree %q; want a revision in %s", e.Commit, e.Revision, e.Worktree, linked)
			}
		}
	}
	want := []string{
		"P1 part Loud through -C s2",
		"P1 part Quiet through -C s2",
		"P1 part Quiet after cd s2",
		"P1 part Loud after quiet s2",
		"P1 part Quiet before loud s2",
		"P1 part Loud in a subdirectory s2",
		"P1 part Quiet at the top s2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// What a tool call did to the work, as git and agent-pr report it, reaches
// the plan the session or worktree belongs to without the agent: commits
// and pushes in its log, new worktrees, branches and pull requests in its
// properties.
func testPostRecordsFacts(t *testing.T) {
	t.Parallel()
	ctx, w, linked, p := planned(t)
	main := w.top
	w.repo.remotes = map[string]string{"origin": "git@github.com:o/r.git"}
	partFile := strings.TrimSuffix(p.File(), ".org") + ".P1.org"
	commit := "git -c commit.gpgsign=false commit -m 'Add the loop'"
	out := postHook(t, ctx, claudeEvent("s1", main, commit, w.commit("Add the loop")+" 1 file changed, 1 insertion(+)\n create mode 100644 a\n"))
	loop := w.head
	var asked struct {
		Specific struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	json.Unmarshal([]byte(out), &asked)
	if c := asked.Specific.Context; asked.Specific.Event != "PostToolUse" || !strings.Contains(c, p.File()) ||
		!strings.Contains(c, "which step") || !strings.Contains(c, "--revision ") {
		t.Errorf("after a commit: %s", out)
	}
	// A session's first commit also hands over the commit rules.
	if !strings.Contains(asked.Specific.Context, "`signing-pass` skill") {
		t.Errorf("the session's first commit: %s", out)
	}

	// Codex hands the output over as one string after its own header. The
	// plan names the main checkout but not this session, and the main
	// checkout is no one plan's, so the commit is unplanned work.
	codex, _ := json.Marshal(map[string]any{"session_id": "s9", "cwd": main, "hook_event_name": "PostToolUse",
		"tool_name": "Bash", "turn_id": "t", "tool_input": map[string]string{"command": "git commit --allow-empty -m 'Test it'"},
		"tool_response": "Exit code: 0\nWall time: 0.1 seconds\nOutput:\n" + w.commit("Test it")})
	if out := postHook(t, ctx, string(codex)); !strings.Contains(out, "`signing-pass` skill") ||
		!strings.Contains(out, "No plan named this session or worktree") || strings.Contains(out, p.File()) {
		t.Errorf("another session's first commit: %s", out)
	}

	// In the part's worktree, reached by cd, a commit is the part's.
	out = postHook(t, ctx, claudeEvent("s1", main, "cd ../linked && git commit --allow-empty -m 'Add the flag'",
		linked.commit("Add the flag")))
	if !strings.Contains(out, "which step") || strings.Contains(out, "signing-pass") {
		t.Errorf("the session's second commit: %s", out)
	}

	w.repo.add(filepath.Join(filepath.Dir(main), "feature"), "feature")
	postHook(t, ctx, claudeEvent("s1", main, "git worktree add -b feature ../feature", ""))
	w.switchTo("topic", true)
	postHook(t, ctx, claudeEvent("s1", main, "git switch -c topic", "Switched to a new branch 'topic'\n"))
	w.switchTo("main", false)
	w.repo.branch("other", w.head)
	postHook(t, ctx, claudeEvent("s1", main, "git -C "+main+" branch other topic", ""))

	opened := `{"pr": 12, "url": "https://github.com/o/r/pull/12", "draft": true, "branch": "topic", "base": "main"}`
	// agent-pr open and push log their own pushes, and open its pull
	// request, so the hook records neither.
	postHook(t, ctx, claudeEvent("s1", main, "agent-pr open --title T --body-file - topic", opened))
	postHook(t, ctx, claudeEvent("s1", main, "agent-pr push", `{"pushed": {"topic": "2222", "other": "1111"}, "round": 2}`))
	postHook(t, ctx, claudeEvent("s1", main, "git sign-pass --push", `{"signed": 2, "pushed": {"topic": "3333", "other": "4444"}}`))

	// Nothing that did not happen is recorded.
	for _, event := range []string{
		claudeEvent("s1", main, "git commit -m 'Nothing'", "On branch main\nnothing to commit, working tree clean\n"),
		claudeEvent("s1", main, "echo '[main 1234567] Forged'", "[main 1234567] Forged\n"),
		claudeEvent("s1", main, "git commit -m 'Forged'; echo '[main 1234567] Forged'", "[main 1234567] Forged\n"),
		claudeEvent("s1", main, "git switch -c ghost", "fatal: a branch named 'ghost' already exists\n"),
		claudeEvent("s1", main, "agent-pr push --dry-run", `{"wouldUpdate": {"a": "1111"}}`),
		`not json`,
	} {
		if out := postHook(t, ctx, event); out != "" {
			t.Errorf("%s: printed %s", event, out)
		}
	}

	events, err := p.Events()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		if e.Kind == "committed" && e.Commit == "Add the loop" {
			if wantRevision := loop; e.Revision != wantRevision || e.Repository != "o/r" || e.Worktree != main {
				t.Errorf("exact commit identity: %+v; want %s in %s", e, wantRevision, main)
			}
		}
		if e.Kind != "property" {
			got = append(got, e.Kind+" "+e.Item+" "+e.Branch+" "+e.Commit+" "+e.Summary+" "+e.Session)
		}
	}
	want := []string{
		"committed " + p.Name + " main Add the loop Add the loop s1",
		"committed P1 part Add the flag Add the flag s1",
		"pushed " + p.Name + "   pushed other topic ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	feature := filepath.Join(filepath.Dir(main), "feature")
	for name, want := range map[string]string{
		"WORKTREES":     main + " " + feature,
		"BRANCHES":      "main..loop main..feature main..topic topic..other",
		"PULL_REQUESTS": "",
	} {
		if got := planProperty(t, p.File(), name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := planProperty(t, partFile, "BRANCHES"); got != "main..part" {
		t.Errorf("the part's BRANCHES: %q", got)
	}
	// The properties are what the log gives them.
	if s, err := p.Status(); err != nil || len(s.PropertyDrift) != 0 {
		t.Errorf("property drift %+v, %v", s.PropertyDrift, err)
	}
}

// A repository made under a scratch root to try something is no plan's
// work: the worktrees and branches made in it stay out of the plan of the
// session that made them.
func testPostSkipsScratchRepos(t *testing.T) {
	ctx, w, _, p := planned(t)
	main := w.top
	r := newRepo(t, filepath.Join(filepath.Dir(main), "scratch", "probe"), "main")
	probe := r.main()
	ctx = withRepos(t, ctx, []*repo{w.repo, r})
	for _, c := range []struct {
		name, command, stdout string
		made                  func()
	}{
		{"worktree add", "git worktree add -b probed ../probed", "",
			func() { r.add(filepath.Join(filepath.Dir(probe.top), "probed"), "probed") }},
		{"switch -c", "git switch -c switched", "Switched to a new branch 'switched'\n", func() { probe.switchTo("switched", true) }},
		{"checkout -b", "git checkout -b checked", "Switched to a new branch 'checked'\n", func() { probe.switchTo("checked", true) }},
		{"branch", "git branch made", "", func() { r.branch("made", probe.head) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.made()
			postHook(t, ctx, claudeEvent("s1", probe.top, c.command, c.stdout))
			if probe.branch != "main" {
				probe.switchTo("main", false)
			}
			for name, want := range map[string]string{"WORKTREES": main, "BRANCHES": "main..loop"} {
				if got := planProperty(t, p.File(), name); got != want {
					t.Errorf("%s: %q, want %q", name, got, want)
				}
			}
		})
	}
	// Nor is a commit there filed anywhere: not in the session's plan, nor
	// in a plan made for it. The same commit outside scratch is logged.
	t.Run("commit", func(t *testing.T) {
		c, err := plans.Load(env.From(ctx))
		if err != nil {
			t.Fatal(err)
		}
		before, _, _ := c.Plans()
		if out := postHook(t, ctx, claudeEvent("s1", probe.top, "git commit --allow-empty -m 'Probe'",
			probe.commit("Probe"))); out != "" {
			t.Errorf("printed %s", out)
		}
		after, _, _ := c.Plans()
		if len(after) != len(before) {
			t.Errorf("%d plans after the commit, %d before", len(after), len(before))
		}
		if out := postHook(t, ctx, claudeEvent("s1", main, "git commit --allow-empty -m 'Kept'",
			w.commit("Kept"))); !strings.Contains(out, "is logged in") {
			t.Errorf("a commit outside scratch: %s", out)
		}
		events, _ := p.Events()
		var got []string
		for _, e := range events {
			if e.Kind == "committed" {
				got = append(got, e.Commit)
			}
		}
		if strings.Join(got, ",") != "Kept" {
			t.Errorf("committed events %q, want only Kept", got)
		}
	})
}

// A worktree made from a task worktree, with its branch, goes in that
// worktree's plan only where the plan names the branch already or is the
// session's only plan in progress: a session starting several plans'
// worktrees from one task worktree would otherwise file each in the first,
// and agent-plan new would then link the two on the branch. The session's
// own plan, found through the session and not the worktree the command ran
// in, takes them as before.
func testPostFilesNewWorktreeInItsPlan(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// otherStatus is the STATUS of the session's second plan.
		otherStatus string
		// otherCarried gives the second plan a CARRIED_TO, as a carried
		// plan has.
		otherCarried bool
		// named is a branch the plan names before the call, "" for none.
		named string
		// fromStranger runs the command in a worktree of a plan that does
		// not name the session, rather than in the part's.
		fromStranger bool
		command      string
		// existing is a branch the command checks out rather than makes.
		existing string
		// headAs is the branch the new worktree has checked out when the
		// hook runs, where the command's chain switched it after making
		// it; "" for next.
		headAs string
		// part and plan are the part's and the plan's own WORKTREES and
		// BRANCHES after the call, with NEXT for the new worktree.
		part, plan [2]string
	}{
		{name: "not in the worktree's plan while the session has another in progress", otherStatus: "working",
			command: "git worktree add -b next ../next",
			part:    [2]string{"LINKED", "main..part"}, plan: [2]string{"MAIN", "main..loop"}},
		{name: "nor its branch where the command spells the worktree's path with a variable", otherStatus: "working",
			command: `dest=../next; git worktree add -b next "$dest"`,
			part:    [2]string{"LINKED", "main..part"}, plan: [2]string{"MAIN", "main..loop"}},
		{name: "nor a task worktree made there", otherStatus: "working",
			command: "git task-worktree next main",
			part:    [2]string{"LINKED", "main..part"}, plan: [2]string{"MAIN", "main..loop"}},
		{name: "in the worktree's plan where it names the branch", otherStatus: "working", named: "main..next",
			command: "git worktree add ../next next", existing: "next",
			part: [2]string{"LINKED NEXT", "main..part"}, plan: [2]string{"MAIN", "main..loop main..next"}},
		{name: "in the worktree's plan where it names a branch the command spells with a variable", otherStatus: "working",
			named: "main..next", command: `topic=next; git worktree add -b "$topic" ../next`,
			part: [2]string{"LINKED NEXT", "main..part part..next"}, plan: [2]string{"MAIN", "main..loop main..next"}},
		{name: "in the worktree's plan where it names the branch the command spells, though the worktree has since switched", otherStatus: "working",
			named: "main..next", command: "git worktree add -b next ../next", headAs: "later",
			part: [2]string{"LINKED NEXT", "main..part part..next"}, plan: [2]string{"MAIN", "main..loop main..next"}},
		{name: "in the worktree's plan where it is the session's only plan in progress", otherStatus: "handed-back",
			command: "git worktree add -b next ../next",
			part:    [2]string{"LINKED NEXT", "main..part part..next"}, plan: [2]string{"MAIN", "main..loop"}},
		{name: "in the worktree's plan where the session's other plan is halted", otherStatus: "halted",
			command: "git worktree add -b next ../next",
			part:    [2]string{"LINKED NEXT", "main..part part..next"}, plan: [2]string{"MAIN", "main..loop"}},
		{name: "in the worktree's plan where the session's other plan is carried", otherStatus: "working", otherCarried: true,
			command: "git worktree add -b next ../next",
			part:    [2]string{"LINKED NEXT", "main..part part..next"}, plan: [2]string{"MAIN", "main..loop"}},
		{name: "in the session's own plan from another plan's worktree", otherStatus: "working", fromStranger: true,
			command: "git worktree add -b next ../next",
			part:    [2]string{"LINKED", "main..part"}, plan: [2]string{"MAIN NEXT", "main..loop stranger..next"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, main, linked, p := planned(t)
			cfg, err := plans.Load(env.From(ctx))
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			other, err := cfg.New(ctx, plans.NewOptions{Title: "Other work", Slug: "other", Sessions: []string{"claude:s1"},
				Status: c.otherStatus}, now)
			if err != nil {
				t.Fatal(err)
			}
			if c.otherCarried {
				carryTo(t, other.Plan)
			}
			if c.named != "" {
				if _, err := p.AddToProperty("", "BRANCHES", c.named, now); err != nil {
					t.Fatal(err)
				}
			}
			// The session's latest event is in the loop plan, so Locate takes
			// it over the other plan, as it does the plan a session works on.
			if _, err := p.Record("", plans.Event{Kind: "committed", Session: "claude:s1", Commit: "Start the loop"}, now); err != nil {
				t.Fatal(err)
			}
			dir := linked.top
			var stranger string
			if c.fromStranger {
				w := main.repo.add(filepath.Join(filepath.Dir(main.top), "stranger"), "stranger")
				made, err := cfg.New(ctx, plans.NewOptions{Title: "A stranger's work", Slug: "stranger",
					Branches: []string{"main..stranger"}, Worktrees: []string{w.top}}, now)
				if err != nil {
					t.Fatal(err)
				}
				dir, stranger = w.top, made.Plan
			}
			next := filepath.Join(filepath.Dir(main.top), "next")
			if c.existing != "" {
				main.repo.branch(c.existing, main.head)
			}
			if c.headAs != "" {
				main.repo.branch("next", main.head)
				main.repo.add(next, c.headAs)
			} else {
				main.repo.add(next, "next")
			}
			postHook(t, ctx, claudeEvent("s1", dir, c.command, ""))

			names := strings.NewReplacer("MAIN", main.top, "LINKED", linked.top, "NEXT", next)
			partFile := strings.TrimSuffix(p.File(), ".org") + ".P1.org"
			for _, f := range []struct {
				file string
				want [2]string
			}{{partFile, c.part}, {p.File(), c.plan}, {other.Plan, [2]string{"", ""}}} {
				for i, name := range []string{"WORKTREES", "BRANCHES"} {
					if got, want := planProperty(t, f.file, name), names.Replace(f.want[i]); got != want {
						t.Errorf("%s of %s: %q, want %q", name, filepath.Base(f.file), got, want)
					}
				}
			}
			if stranger != "" {
				if got := planProperty(t, stranger, "BRANCHES"); got != "main..stranger" {
					t.Errorf("the stranger's BRANCHES: %q", got)
				}
			}
		})
	}
}

// carryTo gives the plan whose own file is file the CARRIED_TO a carried
// plan has, beside its STATUS.
func carryTo(t *testing.T, file string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^(\s*):STATUS:.*$`)
	if !re.Match(data) {
		t.Fatalf("no STATUS in %s", file)
	}
	data = re.ReplaceAll(data, []byte("$0\n${1}:CARRIED_TO: 20261214000000-next.test.org"))
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A worktree of a repository outside scratch is the plan's wherever it
// lies, a scratch root included, and so is its new branch.
func testPostFilesWorktreeInScratch(t *testing.T) {
	ctx, w, _, p := planned(t)
	worktree := w.repo.add(filepath.Join(filepath.Dir(w.top), "scratch", "feature"), "feature").top
	postHook(t, ctx, claudeEvent("s1", w.top, "git worktree add -b feature "+worktree, ""))
	for name, want := range map[string]string{"WORKTREES": w.top + " " + worktree, "BRANCHES": "main..loop main..feature"} {
		if got := planProperty(t, p.File(), name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
