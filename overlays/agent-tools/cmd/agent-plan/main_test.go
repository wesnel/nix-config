package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestAudit(t *testing.T) {
	ctx, c := setup(t)
	makePlan := func(slug string) string {
		t.Helper()
		made, err := c.New(ctx, plans.NewOptions{Title: slug, Slug: slug, Goal: "Audit fixture"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return made.Plan
	}
	healthy := makePlan("healthy")
	drifting := newPlan(ctx, t)
	driftData, err := os.ReadFile(drifting)
	if err != nil {
		t.Fatal(err)
	}
	driftText := strings.Replace(string(driftData), "*** TODO Add the loop", "*** DONE Add the loop", 1)
	driftText = strings.Replace(driftText, "** Related\n", "** Related\n[[id:unknown-plan][Missing]]\n", 1) + "\n* Unexpected\n"
	if err := os.WriteFile(drifting, []byte(driftText), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy := makePlan("legacy")
	data, _ := os.ReadFile(legacy)
	if err := os.WriteFile(legacy, []byte(strings.Replace(string(data), ":CUSTOM_ID:", ":ID:", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := makePlan("broken-reference")
	p, _ := c.Open(broken)
	if _, err := p.Reference("https://example.test/valid", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(broken)
	text := strings.Replace(string(data), "*** https://example.test/valid\n:PROPERTIES:\n:URL: https://example.test/valid\n:END:\n", "", 1)
	if err := os.WriteFile(broken, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	log := strings.TrimSuffix(broken, ".org") + ".log.org"
	data, _ = os.ReadFile(log)
	data = append(data, []byte("* Historical note — prose rather than a URL\n:PROPERTIES:\n:EVENT: invalid-reference\n:KIND: referenced\n:ITEM: "+p.Name+"\n:END:\n[2026-11-12 Thu 12:00]\n")...)
	if err := os.WriteFile(log, data, 0o644); err != nil {
		t.Fatal(err)
	}
	unreadable := makePlan("unreadable")
	if err := os.Rename(strings.TrimSuffix(unreadable, ".org")+".log.org", filepath.Join(c.Dir, "saved-log")); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		t.Helper()
		entries, err := os.ReadDir(c.Dir)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, e := range entries {
			if e.Type().IsRegular() {
				b, err := os.ReadFile(filepath.Join(c.Dir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				out[e.Name()] = string(b)
			}
		}
		return out
	}
	before := snapshot()
	code, out, errs := agentPlan(ctx, t, "", "audit", "--json")
	if code != 0 {
		t.Fatalf("read-only audit: exit %d: %.160s", code, errs)
	}
	var got struct {
		Diagnostics []struct{ Kind, Severity, Plan, Event, Property, Message string }
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	missingReference := false
	for _, d := range got.Diagnostics {
		seen[d.Kind] = true
		if d.Plan == healthy {
			t.Errorf("healthy plan diagnosed: %+v", d)
		}
		if d.Kind == "legacy-form" && (d.Plan != legacy || d.Severity != "info") {
			t.Errorf("legacy %+v", d)
		}
		if d.Kind == "invalid-reference" && d.Event != "invalid-reference" {
			t.Errorf("reference %+v", d)
		}
		if d.Kind == "unreadable-plan" && (d.Plan != unreadable || d.Message == "") {
			t.Errorf("unreadable %+v", d)
		}
		if d.Kind == "property-drift" && d.Plan == broken && (d.Property != "References" || strings.Contains(d.Message, "prose rather")) {
			t.Errorf("real drift polluted by invalid history: %+v", d)
		}
		if d.Kind == "property-drift" && d.Plan == broken && d.Property == "References" && strings.Contains(d.Message, "https://example.test/valid") {
			missingReference = true
		}
	}
	if !missingReference {
		t.Errorf("missing valid-reference drift for broken plan in %s", out)
	}
	for _, kind := range []string{"legacy-form", "invalid-reference", "property-drift", "keyword-drift", "structure-drift", "dangling-link", "unreadable-plan"} {
		if !seen[kind] {
			t.Errorf("missing %s in %s", kind, out)
		}
	}
	code, second, errs := agentPlan(ctx, t, "", "audit", "--json")
	if code != 0 || second != out {
		t.Fatalf("audit not deterministic: %d %s %s", code, second, errs)
	}
	after := snapshot()
	if len(before) != len(after) {
		t.Fatal("audit created files")
	}
	for name, value := range before {
		if after[name] != value {
			t.Errorf("audit changed %s", name)
		}
	}
	t.Run("enumeration failure", func(t *testing.T) {
		ctx, config := setup(t)
		if err := os.WriteFile(config.Dir, []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := agentPlan(ctx, t, "", "audit", "--json"); code == 0 || !strings.Contains(errs, "not a directory") {
			t.Fatalf("enumeration: %d %s", code, errs)
		}
	})
}

func TestAcknowledge(t *testing.T) {
	ctx, c := setup(t)
	file := newPlan(ctx, t)
	p, err := c.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	// A step is handed back once started.
	for _, id := range []string{"S1", "S2"} {
		if _, err := p.Log(plans.Event{Kind: "started", Item: id}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(t.TempDir(), "never-run")
	back, err := p.Log(plans.Event{Kind: "handed-back", Item: "S1", Command: "touch " + marker}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(file)
	code, out, errs := agentPlan(ctx, t, "", "acknowledge", file, back.ID, "--evidence", "Operator reports success")
	if code != 0 {
		t.Fatalf("acknowledge handoff: exit %d: %s", code, errs)
	}
	var ack map[string]any
	if err := json.Unmarshal([]byte(out), &ack); err != nil {
		t.Fatal(err)
	}
	if ack["kind"] != "acknowledged" || ack["item"] != "S1" || ack["acknowledges"] != back.ID || ack["evidence"] != "Operator reports success" {
		t.Fatalf("acknowledgement %s", out)
	}
	if got, err := p.Waiting(); err != nil || len(got) != 0 {
		t.Fatalf("waiting %+v %v", got, err)
	}
	after, _ := os.ReadFile(file)
	if !bytes.Equal(before, after) {
		t.Fatal("acknowledgement changed plan keywords")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command ran: %v", err)
	}
	next, err := p.Log(plans.Event{Kind: "handed-back", Item: "S1", Command: "echo next"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	code, retried, errs := agentPlan(ctx, t, "", "acknowledge", file, back.ID, "--evidence", "Operator reports success")
	if code != 0 || retried != out {
		t.Fatalf("retry: %d %s %s", code, retried, errs)
	}
	if got, err := p.Waiting(); err != nil || len(got) != 1 || got[0].Event != next.ID {
		t.Fatalf("retry cleared newer handoff: %+v %v", got, err)
	}
	obsolete := next
	next, err = p.Log(plans.Event{Kind: "handed-back", Item: "S1", Command: "echo newest"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	log := strings.TrimSuffix(file, ".org") + ".log.org"
	logBefore, _ := os.ReadFile(log)
	for _, args := range [][]string{
		{file, obsolete.ID, "--evidence", "Late result"}, {file, "missing", "--evidence", "Unknown"}, {file, next.ID},
		{file, next.ID, "--evidence", "two\nlines"}, {file, next.ID, "--evidence", "yes", "--item", "S2"},
	} {
		if code, _, _ := agentPlan(ctx, t, "", append([]string{"acknowledge"}, args...)...); code == 0 {
			t.Fatalf("accepted %v", args)
		}
	}
	logAfter, _ := os.ReadFile(log)
	if !bytes.Equal(logBefore, logAfter) {
		t.Fatal("refused acknowledgement changed log")
	}
	if code, _, _ := agentPlan(ctx, t, "", "log", file, "--item", "S1", "--kind", "acknowledged", "--evidence", "yes"); code == 0 {
		t.Fatal("agent forged acknowledgement")
	}
	t.Run("concurrent retries", func(t *testing.T) {
		type reply struct {
			code      int
			out, errs string
		}
		start := make(chan struct{})
		results := make(chan reply, 2)
		for range 2 {
			go func() {
				<-start
				var stdout, stderr bytes.Buffer
				code := Main(ctx, []string{"acknowledge", file, next.ID, "--evidence", "Completed"}, strings.NewReader(""), &stdout, &stderr)
				results <- reply{code, stdout.String(), stderr.String()}
			}()
		}
		close(start)
		a, b := <-results, <-results
		if a.code != 0 || b.code != 0 || a.out != b.out {
			t.Fatalf("concurrent retries differ: %+v %+v", a, b)
		}
		events, err := p.Events()
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, e := range events {
			if e.Kind == "acknowledged" && e.Evidence == "Completed" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("concurrent acknowledgement appended %d events", count)
		}
	})
	t.Run("foreign host and noncommand", func(t *testing.T) {
		foreign, err := (plans.Config{Dir: c.Dir, Host: "other"}).New(ctx, plans.NewOptions{Title: "Foreign", Slug: "foreign"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if code, _, errs := agentPlan(ctx, t, "", "acknowledge", foreign.Plan, "event", "--evidence", "yes"); code == 0 || !strings.Contains(errs, "only agent-plan on other") {
			t.Fatalf("foreign host: %d %s", code, errs)
		}
		e, err := p.Log(plans.Event{Kind: "handed-back", Item: "S2"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if code, _, errs := agentPlan(ctx, t, "", "acknowledge", file, e.ID, "--evidence", "yes"); code == 0 || !strings.Contains(errs, "not a command-bearing handoff") {
			t.Fatalf("noncommand: %d %s", code, errs)
		}
	})
}

// With AGENT_PLAN_TEST_MAIN set, the test binary is agent-plan itself, for
// tests that run it as separate processes.
func TestMain(m *testing.M) {
	gitenv.Isolate()
	if os.Getenv("AGENT_PLAN_TEST_MAIN") == "1" {
		ctx := git.Fake(env.With(context.Background(), env.Process()), outsideRepos)
		os.Exit(Main(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	// Run as codex by fakeCodexOnPath.
	if os.Getenv("AGENT_PLAN_FAKE_CODEX") == "1" {
		os.Exit(fakeCodexAppServer())
	}
	os.Exit(m.Run())
}

// setup points agent-plan at a plans directory of the test's own, in the
// Env of the context it returns, with no harness session, and answers git
// there as faked does.
func setup(t *testing.T) (context.Context, plans.Config) {
	t.Helper()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	config := filepath.Join(dir, "config.json")
	c := plans.Config{Dir: filepath.Join(dir, "agents"), Host: "box"}
	data, _ := json.Marshal(map[string]any{"plans": c})
	os.WriteFile(config, data, 0o644)
	e := env.Process().Set("AGENT_TOOLS_CONFIG="+config, "XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=")
	return faked(t, env.With(t.Context(), e)), c
}

// withVars is ctx with each "NAME=value" of vars set in its Env.
func withVars(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

// inDir is ctx with its Env's working directory dir.
func inDir(ctx context.Context, dir string) context.Context {
	return env.With(ctx, env.From(ctx).In(dir))
}

// agentPlan runs agent-plan with args and stdin in the Env of ctx.
func agentPlan(ctx context.Context, t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(ctx, args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// newPlan makes a plan with steps S1 and S2.
func newPlan(ctx context.Context, t *testing.T) string {
	t.Helper()
	code, out, errs := agentPlan(ctx, t, "", "new", "--title", "Add the loop", "--slug", "add-loop", "--branch", "main..loop")
	if code != 0 {
		t.Fatalf("new: %d %s", code, errs)
	}
	var made plans.Created
	json.Unmarshal([]byte(out), &made)
	data, _ := os.ReadFile(made.File)
	text := strings.Replace(string(data), "** Steps\n",
		"** Steps\n*** TODO Add the loop\n:PROPERTIES:\n:CUSTOM_ID: S1\n:END:\n*** TODO Test it\n:PROPERTIES:\n:CUSTOM_ID: S2\n:END:\n", 1)
	os.WriteFile(made.File, []byte(text), 0o644)
	return made.Plan
}

// sessionPlan makes a plan, as newPlan does, in session s-1 of Claude Code,
// which the Env of the context it returns names.
func sessionPlan(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx, _ := setup(t)
	ctx = withVars(ctx, "CLAUDE_CODE_SESSION_ID=s-1")
	return ctx, newPlan(ctx, t)
}

// mainCheckoutPlans makes a repository with its main checkout on main and a
// linked worktree on loop, and two plans of session s-9 naming the main
// checkout, each with an open question; newer names the branch main too.
func mainCheckoutPlans(ctx context.Context, t *testing.T) (main, linked string) {
	t.Helper()
	main, linked = checkouts(ctx, t)
	for _, args := range [][]string{{"--slug", "older"}, {"--slug", "newer", "--branch", "origin/main..main"}} {
		code, out, errs := agentPlan(ctx, t, "", append([]string{"new", "--title", "Add it", "--session", "claude:s-9",
			"--worktree", main}, args...)...)
		var made plans.Created
		if code != 0 || json.Unmarshal([]byte(out), &made) != nil {
			t.Fatalf("new %v: %d %s", args, code, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "ask", made.Plan, "--question", "Keep it?", "--recommendation", "yes"); code != 0 {
			t.Fatalf("ask: %d %s", code, errs)
		}
	}
	return main, linked
}

// withQuestions makes a plan, as sessionPlan does, with two open questions:
// Q1, and Q2, which waits for Q1.
func withQuestions(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx, plan := sessionPlan(t)
	data, _ := os.ReadFile(plan)
	os.WriteFile(plan, []byte(strings.Replace(string(data), "** Questions\n",
		"** Questions\n*** ASK Rename it?\n:PROPERTIES:\n:CUSTOM_ID: Q1\n:RECOMMENDATION: no\n:END:\n- yes\n"+
			"*** ASK Rename its flag too?\n:PROPERTIES:\n:CUSTOM_ID: Q2\n:RECOMMENDATION: no\n:AFTER: Q1\n:END:\n", 1)), 0o644)
	return ctx, plan
}

func TestCommands(t *testing.T) {
	t.Run("new", func(t *testing.T) {
		t.Parallel()
		_, plan := sessionPlan(t)
		if !regexp.MustCompile(`^` + time.Now().Format("20060102") + `[0-9]{6}-add-loop\.box\.org$`).MatchString(filepath.Base(plan)) {
			t.Errorf("new printed the plan %s", plan)
		}
		data, _ := os.ReadFile(plan)
		if !strings.Contains(string(data), ":SESSIONS: claude:s-1\n") || !strings.Contains(string(data), ":HARNESS: claude\n") {
			t.Errorf("the session is not recorded:\n%s", data)
		}
	})

	// Without the notes repository's deploy key, new still writes the
	// plan, and warns on stderr that it is not synced.
	t.Run("new without the deploy key", func(t *testing.T) {
		t.Parallel()
		dir, _ := filepath.EvalSymlinks(t.TempDir())
		key := filepath.Join(dir, "missing-key")
		c := plans.Config{Dir: filepath.Join(dir, "notes", "agents"), Host: "box", Remote: filepath.Join(dir, "origin"), Key: key}
		data, _ := json.Marshal(map[string]any{"plans": c})
		config := filepath.Join(dir, "config.json")
		os.WriteFile(config, data, 0o644)
		ctx := faked(t, env.With(t.Context(), env.Process().Set("AGENT_TOOLS_CONFIG="+config,
			"XDG_STATE_HOME="+filepath.Join(dir, "state"), "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=")))
		code, out, errs := agentPlan(ctx, t, "", "new", "--title", "Check", "--slug", "check")
		if code != 0 {
			t.Fatalf("new without the key: %d %s", code, errs)
		}
		var made plans.Created
		if err := json.Unmarshal([]byte(out), &made); err != nil || filepath.Dir(made.Plan) != c.Dir {
			t.Errorf("new printed %s, %v", out, err)
		}
		if _, err := os.Stat(made.Plan); err != nil {
			t.Errorf("plan not written: %v", err)
		}
		if !strings.Contains(errs, "agent-plan: ") || !strings.Contains(errs, key) {
			t.Errorf("no warning naming the key on stderr: %q", errs)
		}
	})

	t.Run("Codex new and find retain harness identity", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		ctx = withVars(inDir(ctx, t.TempDir()), "CODEX_THREAD_ID=same-id")
		other, err := c.New(ctx, plans.NewOptions{Title: "Claude work", Slug: "claude-work",
			Sessions: []string{"claude:same-id"}, Harness: "claude"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		plan := newPlan(ctx, t)
		data, err := os.ReadFile(plan)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), ":SESSIONS: codex:same-id\n") || !strings.Contains(string(data), ":HARNESS: codex\n") {
			t.Errorf("Codex identity missing from new plan:\n%s", data)
		}
		code, out, errs := agentPlan(ctx, t, "", "find")
		var found []plans.Found
		if code != 0 || json.Unmarshal([]byte(out), &found) != nil || len(found) != 1 || found[0].Plan != plan {
			t.Errorf("find must select Codex plan %s, not Claude plan %s: code %d, output %s, stderr %s", plan, other.Plan, code, out, errs)
		}
	})

	// find lists every plan naming the session; --chosen only the one
	// Locate chooses, here the one under way over one handed back the
	// same day, which find lists first.
	t.Run("find --chosen", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		ctx = withVars(inDir(ctx, t.TempDir()), "CLAUDE_CODE_SESSION_ID=s-1")
		at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.Local)
		made := map[string]string{}
		for slug, status := range map[string]string{"aaa": "working", "zzz": "handed-back"} {
			p, err := c.New(ctx, plans.NewOptions{Title: "Add " + slug, Slug: slug, Sessions: []string{"claude:s-1"},
				Harness: "claude", Status: status}, at)
			if err != nil {
				t.Fatal(err)
			}
			made[slug] = p.Plan
		}
		for _, args := range [][]string{{"find", "--chosen"}, {"find", "--chosen", "--session", "claude:s-1"}} {
			code, out, errs := agentPlan(ctx, t, "", args...)
			var found []plans.Found
			if code != 0 || json.Unmarshal([]byte(out), &found) != nil || len(found) != 1 || found[0].Plan != made["aaa"] {
				t.Errorf("%v: code %d, output %s, stderr %s; want only %s", args, code, out, errs, made["aaa"])
			}
		}
		code, out, _ := agentPlan(ctx, t, "", "find")
		var all []plans.Found
		if code != 0 || json.Unmarshal([]byte(out), &all) != nil || len(all) != 2 || all[0].Plan != made["zzz"] {
			t.Errorf("find: code %d, output %s; want both plans, %s first", code, out, made["zzz"])
		}
		// A session no plan names chooses none.
		code, out, _ = agentPlan(ctx, t, "", "find", "--chosen", "--session", "claude:s-2")
		if code != 0 || strings.TrimSpace(out) != "[]" {
			t.Errorf("find --chosen for another session: code %d, output %s; want []", code, out)
		}
	})

	t.Run("log and report", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "done", "--summary", "Add the loop",
			"--commit", "Add the loop"); code != 0 {
			t.Fatalf("log: %d %s", code, errs)
		}
		code, out, _ := agentPlan(ctx, t, "", "status", plan)
		if code != 0 || !strings.Contains(out, "| S1 | Add the loop | yes | no | Add the loop |") {
			t.Errorf("status: %d\n%s", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "status", plan, "--format", "json")
		var s plans.Status
		if code != 0 || json.Unmarshal([]byte(out), &s) != nil || s.Implemented != "0/2" {
			t.Errorf("status as JSON: %d\n%s", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "find", "--session", "s-1")
		if code != 0 || !strings.Contains(out, plan) {
			t.Errorf("find: %d\n%s", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "init")
		if code != 0 || !strings.Contains(out, `"dir"`) {
			t.Errorf("init: %d\n%s", code, out)
		}
	})

	t.Run("empty goal", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, _, errs := agentPlan(ctx, t, "", "goal", plan)
		if code != 2 || !refusal.SaysInstead(strings.TrimPrefix(strings.TrimSpace(errs), "agent-plan: refused: ")) {
			t.Errorf("an empty goal: %d %s", code, errs)
		}
	})

	// A link to a related plan is an org-roam link to its file-level ID,
	// with the plan's title and why it is related, under Related.
	t.Run("link", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, out, errs := agentPlan(ctx, t, "", "new", "--title", "Other plan", "--slug", "other")
		if code != 0 {
			t.Fatalf("new: %d %s", code, errs)
		}
		var other plans.Created
		json.Unmarshal([]byte(out), &other)
		// The file-level ID org-roam knows the plan by, set here so the
		// link written can be spelled out.
		const id = "0f1e2d3c-4b5a-4968-8776-655443322110"
		data, _ := os.ReadFile(other.File)
		text := regexp.MustCompile(`\A:PROPERTIES:\n:ID: \S+\n:END:\n`).ReplaceAllString(string(data), "")
		os.WriteFile(other.File, []byte(":PROPERTIES:\n:ID: "+id+"\n:END:\n"+text), 0o644)

		code, _, errs = agentPlan(ctx, t, "", "link", plan, other.Plan, "--why", "It splits work out of this one")
		if code != 0 {
			t.Fatalf("link: %d %s", code, errs)
		}
		data, _ = os.ReadFile(plan)
		if want := "** Related\n- [[id:" + id + "][Other plan]]: It splits work out of this one\n"; !strings.Contains(string(data), want) {
			t.Errorf("the plan lacks %q:\n%s", want, data)
		}
	})

	t.Run("carry", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, out, errs := agentPlan(ctx, t, "", "carry", plan)
		if code != 0 {
			t.Fatalf("carry: %d %s", code, errs)
		}
		var carried plans.Carried
		if err := json.Unmarshal([]byte(out), &carried); err != nil {
			t.Fatalf("carry's output %q: %v", out, err)
		}
		if carried.Plan == plan || strings.Join(carried.Steps, " ") != "S1 S2" {
			t.Errorf("carried %+v", carried)
		}
		code, out, errs = agentPlan(ctx, t, "", "carry", plan)
		var again plans.Carried
		json.Unmarshal([]byte(out), &again)
		if code != 0 || again.Plan != carried.Plan {
			t.Errorf("carry again: %d %s %s", code, out, errs)
		}
		// The line carry prints is what a fresh session runs, naming the
		// plan by its name.
		name := strings.TrimSuffix(filepath.Base(carried.Plan), ".org")
		if !strings.Contains(carried.Prompt, "`agent-plan pickup "+name+"`") {
			t.Errorf("carry's prompt %q", carried.Prompt)
		}
		code, out, errs = agentPlan(ctx, t, "", "pickup", name, "--session", "claude:fresh")
		if code != 0 || !strings.HasPrefix(out, "Picked up plan "+carried.Plan+" in session claude:fresh.\n") {
			t.Errorf("pickup: %d %q %s", code, out, errs)
		}
	})

	t.Run("withdraw", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		x, err := (plans.Config{Dir: c.Dir, Host: "other"}).New(ctx, plans.NewOptions{Title: "Foreign", Slug: "foreign"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if code, _, errs := agentPlan(ctx, t, "", "pickup", x.Plan, "--session", "claude:fresh"); code != 0 {
			t.Fatalf("pickup: %d %s", code, errs)
		}
		all, _, err := c.Plans()
		if err != nil {
			t.Fatal(err)
		}
		z := slices.IndexFunc(all, func(p plans.Plan) bool { return p.Host == "box" })
		if z < 0 {
			t.Fatal("pickup made no plan of this host")
		}
		code, out, errs := agentPlan(ctx, t, "", "withdraw", all[z].File())
		if code != 0 || !strings.Contains(out, "Withdrew "+all[z].Name+"'s claim on "+strings.TrimSuffix(filepath.Base(x.Plan), ".org")) {
			t.Errorf("withdraw: %d %q %s", code, out, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "withdraw"); code != 2 || !strings.Contains(errs, "withdraw PLAN") {
			t.Errorf("withdraw without a plan: %d %s", code, errs)
		}
	})

	t.Run("pickup of a claimed plan says it settled it before refusing", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		x, err := c.New(ctx, plans.NewOptions{Title: "Mine", Slug: "mine"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		other := plans.Config{Dir: c.Dir, Host: "other"}
		if _, err := other.Pickup(ctx, x.Plan, plans.PickupOptions{Session: "claude:away"}, time.Now()); err != nil {
			t.Fatal(err)
		}
		code, out, errs := agentPlan(ctx, t, "", "pickup", x.Plan, "--session", "claude:fresh")
		if code == 0 || !strings.Contains(out, "Settled "+strings.TrimSuffix(filepath.Base(x.Plan), ".org")) {
			t.Errorf("pickup: %d %q %s", code, out, errs)
		}
	})

	t.Run("status names a claim on both sides", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		x, err := (plans.Config{Dir: c.Dir, Host: "other"}).New(ctx, plans.NewOptions{Title: "Foreign", Slug: "foreign"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if code, _, errs := agentPlan(ctx, t, "", "pickup", x.Plan, "--session", "claude:fresh"); code != 0 {
			t.Fatalf("pickup: %d %s", code, errs)
		}
		all, _, err := c.Plans()
		if err != nil {
			t.Fatal(err)
		}
		z := slices.IndexFunc(all, func(p plans.Plan) bool { return p.Host == "box" })
		if z < 0 {
			t.Fatal("pickup made no plan of this host")
		}
		xName := strings.TrimSuffix(filepath.Base(x.Plan), ".org")
		if code, out, errs := agentPlan(ctx, t, "", "status", all[z].File()); code != 0 || !strings.Contains(out, "Claims "+xName+": other has not settled it") {
			t.Errorf("status of the claiming plan: %d %s %s", code, out, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "status", x.Plan); code != 0 || !strings.Contains(out, "Claimed by "+all[z].Name+" on box") {
			t.Errorf("status of the claimed plan: %d %s %s", code, out, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "status", "--format", "json", x.Plan); code != 0 || !strings.Contains(out, `"plan": "`+all[z].Name+`"`) {
			t.Errorf("status --json of the claimed plan: %d %s %s", code, out, errs)
		}
	})

	t.Run("summary with a newline", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "done", "--summary", "x\n* forged")
		if code != 2 {
			t.Errorf("a summary with a newline: %d %s", code, errs)
		}
	})

	for args, want := range map[string]string{
		"questions PLAN":                   "- Q1 :: Rename it? Recommended: no. Or: yes.\n",
		"questions PLAN --all":             "- Q1 :: Rename it? Recommended: no. Or: yes.\n",
		"questions PLAN --count":           "1\n",
		"questions --json PLAN":            `"recommendation": "no"`,
		"questions PLAN --format":          "",
		"questions PLAN --waiting":         "- Q2 :: Rename its flag too? Recommended: no. Waits for: Q1.\n",
		"questions PLAN --waiting --count": "2\n",
	} {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			ctx, plan := withQuestions(t)
			words := strings.Fields(strings.Replace(args, "PLAN", plan, 1))
			code, out, errs := agentPlan(ctx, t, "", words...)
			if (want == "") != (code != 0) || !strings.Contains(out, want) {
				t.Errorf("%s: %d %q %s", args, code, out, errs)
			}
			if !strings.Contains(args, "--waiting") && strings.Contains(out, "Q2") {
				t.Errorf("%s lists Q2, which waits for Q1: %q", args, out)
			}
		})
	}

	// --kind keeps one kind of question, in agent-plan open's words: the
	// questions skill presents plain questions and brag items, the retro
	// skill retro proposals.
	t.Run("questions --kind", func(t *testing.T) {
		t.Parallel()
		ctx, plan := withQuestions(t)
		for _, kind := range []string{"retro", "brag"} {
			if code, out, errs := agentPlan(ctx, t, "", "ask", plan, "--question", "A "+kind+"?", "--recommendation", "yes",
				"--kind", kind); code != 0 {
				t.Fatalf("ask --kind %s: %d %s %s", kind, code, out, errs)
			}
		}
		for kind, want := range map[string]string{
			"question": "- Q1 :: Rename it? Recommended: no. Or: yes.\n",
			"retro":    "- Q3 retro :: A retro? Recommended: yes.\n",
			"brag":     "- Q4 brag :: A brag? Recommended: yes.\n",
		} {
			if code, out, errs := agentPlan(ctx, t, "", "questions", plan, "--kind", kind); code != 0 || out != want {
				t.Errorf("questions --kind %s: %d %q %s", kind, code, out, errs)
			}
		}
		if code, out, errs := agentPlan(ctx, t, "", "questions", plan, "--all", "--kind", "retro", "--json"); code != 0 ||
			strings.Count(out, `"id": `) != 1 || !strings.Contains(out, `"id": "Q3"`) {
			t.Errorf("questions --kind retro --json: %d %s %s", code, out, errs)
		}
		if code, out, _ := agentPlan(ctx, t, "", "questions", plan, "--count"); code != 0 || out != "3\n" {
			t.Errorf("questions without --kind: %d %q", code, out)
		}
		if code, out, errs := agentPlan(ctx, t, "", "questions", plan, "--kind", "step"); code != 2 || !strings.Contains(errs, "one of question, retro, brag") {
			t.Errorf("questions --kind step: %d %q %s", code, out, errs)
		}
	})

	// Context and quota come before the questions.
	t.Run("statusline with usage", func(t *testing.T) {
		t.Parallel()
		ctx, _ := withQuestions(t)
		input := fmt.Sprintf(`{"session_id":"s-1","cwd":"/nowhere","context_window":{"used_percentage":4},`+
			`"rate_limits":{"five_hour":{"used_percentage":20,"resets_at":%d}}}`, time.Now().Add(time.Hour).Unix())
		code, out, _ := agentPlan(ctx, t, input, "statusline")
		if code != 0 || out != "ctx 4% · 5h 20% · 1 open question · /questions\n" {
			t.Errorf("statusline: %d %q", code, out)
		}
	})

	// At a checkpoint, a large context or a cold cache suggests /clear on
	// the status line while it lasts.
	t.Run("checkpoint hint", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		c, err := plans.Load(env.From(ctx))
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Open(plan)
		if err != nil {
			t.Fatal(err)
		}
		status := func(tokens int, expires time.Time) string {
			return fmt.Sprintf(`{"session_id":"s-1","cwd":"/nowhere","context_window":{"used_percentage":25,`+
				`"context_window_size":1000000,"current_usage":{"input_tokens":1,"cache_creation_input_tokens":0,`+
				`"cache_read_input_tokens":%d}},"prompt_cache":{"warm":true,"expires_at":%d}}`, tokens, expires.Unix())
		}
		large, small := status(250000, time.Now().Add(time.Hour)), status(30000, time.Now().Add(time.Hour))
		if _, out, _ := agentPlan(ctx, t, large, "statusline"); strings.Contains(out, "/clear") {
			t.Errorf("a hint before any checkpoint: %q", out)
		}
		for _, step := range []string{"S1", "S2"} {
			if _, err := p.Log(plans.Event{Kind: "done", Item: step}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.Log(plans.Event{Kind: "handed-back", Item: p.Name}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, out, _ := agentPlan(ctx, t, small, "statusline"); strings.Contains(out, "/clear") {
			t.Errorf("a hint for a small warm context: %q", out)
		}
		if _, out, _ := agentPlan(ctx, t, status(30000, time.Now().Add(-time.Minute)), "statusline"); !strings.HasSuffix(out, "checkpoint · /clear\n") {
			t.Errorf("no hint for a cold cache: %q", out)
		}
		if _, out, _ := agentPlan(ctx, t, large, "statusline"); !strings.HasSuffix(out, "checkpoint · /clear\n") {
			t.Errorf("no hint for a large context: %q", out)
		}
	})

	t.Run("edit marks a retro", func(t *testing.T) {
		t.Parallel()
		ctx, plan := withQuestions(t)
		for _, args := range [][]string{
			{"edit", plan, "Q1", "--kind", "brag"},
			{"edit", plan, "Q1", "--kind", "retro", "--title", "x"},
		} {
			if code, _, errs := agentPlan(ctx, t, "", args...); code == 0 {
				t.Errorf("%v: exit 0 %s", args, errs)
			}
		}
		if code, out, errs := agentPlan(ctx, t, "", "edit", plan, "Q1", "--kind", "retro"); code != 0 || !strings.Contains(out, `"id": "Q1"`) {
			t.Fatalf("edit --kind: %d %s %s", code, out, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "questions", plan); code != 0 || !strings.Contains(out, " retro") {
			t.Errorf("questions after marking: %d %s %s", code, out, errs)
		}
	})

	// decide --drop --text-file drops each "PLAN QID REASON" line of the
	// file, and takes no PLAN, QID or --answer of its own.
	t.Run("decide drop from a file", func(t *testing.T) {
		t.Parallel()
		ctx, plan := withQuestions(t)
		name := strings.TrimSuffix(filepath.Base(plan), ".org")
		file := filepath.Join(t.TempDir(), "drop.txt")
		if err := os.WriteFile(file, []byte(name+" Q1 stale since the merge\n"+plan+" Q2 moot\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"decide", "--text-file", file},
			{"decide", "--drop=false", "--text-file", file},
			{"decide", plan, "Q1", "--drop", "--text-file", file},
			{"decide", "--drop", "--answer", "x", "--text-file", file},
			{"decide", "--drop", "--supersedes", "Q1", "--text-file", file},
		} {
			if code, out, errs := agentPlan(ctx, t, "", args...); code != 2 {
				t.Errorf("%v: %d %s %s", args, code, out, errs)
			}
		}
		code, out, errs := agentPlan(ctx, t, "", "decide", "--drop", "--text-file", file, "--role", "subagent")
		if code != 0 || strings.Count(out, `"state": "DROPPED"`) != 2 || !strings.Contains(out, `"answer": "stale since the merge"`) {
			t.Errorf("decide --drop --text-file: %d %s %s", code, out, errs)
		}
		if code, out, _ = agentPlan(ctx, t, "", "questions", plan, "--all"); code != 0 || out != "No open questions.\n" {
			t.Errorf("questions left: %d %q", code, out)
		}
	})

	// A drop that fails after the check, here on a log it cannot write,
	// names on stderr the questions dropped before it.
	t.Run("decide drop from a file fails midway", func(t *testing.T) {
		t.Parallel()
		ctx, plan := withQuestions(t)
		code, out, errs := agentPlan(ctx, t, "", "new", "--title", "Other", "--slug", "other")
		if code != 0 {
			t.Fatalf("new: %s", errs)
		}
		var made plans.Created
		json.Unmarshal([]byte(out), &made)
		other := made.File
		if code, _, errs := agentPlan(ctx, t, "", "ask", other, "--question", "Keep it?", "--recommendation", "no"); code != 0 {
			t.Fatalf("ask: %s", errs)
		}
		log := strings.TrimSuffix(other, ".org") + ".log.org"
		if err := os.Chmod(log, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(log, 0o644) })
		file := filepath.Join(t.TempDir(), "drop.txt")
		if err := os.WriteFile(file, []byte(plan+" Q1 stale\n"+other+" Q1 moot\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, errs = agentPlan(ctx, t, "", "decide", "--drop", "--text-file", file)
		if code == 0 || !strings.Contains(errs, "Q1 of "+plan+" was dropped") || strings.Contains(errs, "of "+other+" was dropped") {
			t.Errorf("decide --drop --text-file: %d %s %s", code, out, errs)
		}
	})

	t.Run("decide and ask", func(t *testing.T) {
		t.Parallel()
		ctx, plan := withQuestions(t)
		code, out, _ := agentPlan(ctx, t, `{"session_id":"s-1","cwd":"/nowhere"}`, "statusline")
		if code != 0 || out != "1 open question · /questions\n" {
			t.Errorf("statusline: %d %q", code, out)
		}
		code, out, errs := agentPlan(ctx, t, "", "decide", plan, "Q1", "--answer", "yes")
		if code != 0 || !strings.Contains(out, `"state": "DECIDED"`) {
			t.Errorf("decide: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "questions", plan)
		if code != 0 || !strings.HasPrefix(out, "- Q2 ::") {
			t.Errorf("questions once Q1 is decided: %d %q", code, out)
		}
		if code, out, errs = agentPlan(ctx, t, "", "decide", plan, "Q2", "--drop", "--answer", "moot"); code != 0 ||
			!strings.Contains(out, `"state": "DROPPED"`) {
			t.Errorf("drop Q2: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "decisions", plan)
		if code != 0 || out != "- Q1 :: Rename it? yes\n" {
			t.Errorf("decisions: %d %q", code, out)
		}
		for _, stdin := range []string{`{"session_id":"s-1"}`, `{`, ``} {
			code, out, errs = agentPlan(ctx, t, stdin, "statusline")
			if code != 0 || out != "" || errs != "" {
				t.Errorf("statusline with %q: %d %q %q", stdin, code, out, errs)
			}
		}
		code, out, errs = agentPlan(ctx, t, "", "ask", plan, "--question", "Keep the alias?", "--recommendation", "yes",
			"--alternative", "drop it", "--alternative", "rename it", "--after", "Q1", "--context", "Two scripts call it.",
			"--priority", "A")
		if code != 0 || !strings.Contains(out, `"id": "Q3"`) {
			t.Errorf("ask: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "questions", plan)
		if code != 0 || out != "- Q3 [#A] :: Keep the alias? Recommended: yes. Or: drop it; rename it.\n" {
			t.Errorf("questions after ask: %d %q", code, out)
		}
		if code, _, errs = agentPlan(ctx, t, "", "ask", plan, "--question", "Why?"); code != 2 {
			t.Errorf("ask without a recommendation: %d %s", code, errs)
		}
		code, out, errs = agentPlan(ctx, t, "", "ask", plan, "--question", "Keep tests offline?", "--recommendation", "yes",
			"--answer", "yes: CI has no network", "--role", "single")
		if code != 0 || !strings.Contains(out, `"id": "Q4"`) {
			t.Errorf("ask --answer: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "decisions", plan, "--json")
		if code != 0 || !strings.Contains(out, `"decidedBy": "agent"`) || !strings.Contains(out, `"id": "Q4"`) {
			t.Errorf("decisions after ask --answer: %d %s", code, out)
		}
		if code, out, errs = agentPlan(ctx, t, "", "decide", plan, "Q5", "--answer", "x", "--supersedes", "Q4"); code != 2 {
			t.Errorf("decide an unknown question: %d %s %s", code, out, errs)
		}
		// A retro proposal is asked with its kind, which questions --json
		// shows, and an unknown kind is refused.
		code, out, errs = agentPlan(ctx, t, "", "ask", plan, "--question", "Deny git add -A?", "--recommendation", "a guard rule",
			"--kind", "retro")
		if code != 0 || !strings.Contains(out, `"id": "Q5"`) {
			t.Errorf("ask --kind retro: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "questions", plan, "--json")
		if code != 0 || strings.Count(out, `"kind": "retro"`) != 1 || !strings.Contains(out, `"id": "Q5"`) {
			t.Errorf("questions --json after ask --kind: %d %s", code, out)
		}
		if code, out, errs = agentPlan(ctx, t, "", "ask", plan, "--question", "Why?", "--recommendation", "yes",
			"--kind", "bug"); code != 2 {
			t.Errorf("ask --kind bug: %d %s %s", code, out, errs)
		}
	})

	t.Run("followup", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, out, errs := agentPlan(ctx, t, "", "followup", plan, "--title", "Guard accepts --draft=false", "--found-in", "S1",
			"--context", "Found while adding the loop.")
		if code != 0 || !strings.Contains(out, `"id": "F1"`) || !strings.Contains(out, `"kind": "discovered"`) {
			t.Errorf("followup: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "status", plan)
		if code != 0 || !strings.Contains(out, "- Follow-ups open: F1\n") {
			t.Errorf("status: %d\n%s", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "brief", plan)
		if code != 0 || !strings.HasPrefix(out, "Brief of plan "+plan) || !strings.Contains(out, "Follow-ups open: 1\n") {
			t.Errorf("brief: %d\n%s", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "brief", plan, "--resume")
		if code != 0 || !strings.HasPrefix(out, "Resume brief of plan "+plan) || !strings.Contains(out, "Follow-ups open: 1\n") {
			t.Errorf("brief --resume: %d\n%s", code, out)
		}
	})

	// open lists the open items of every host's plans, by kind and since a
	// time.
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		if code, _, errs := agentPlan(ctx, t, "", "followup", plan, "--title", "Cache the parse", "--found-in", "S1"); code != 0 {
			t.Fatalf("followup: %s", errs)
		}
		name := strings.TrimSuffix(filepath.Base(plan), ".org")
		code, out, errs := agentPlan(ctx, t, "", "open", "--kind", "follow-up")
		if code != 0 || !strings.HasPrefix(out, "* none\n** Add the loop ("+name+") on box\n- follow-up F1 [") ||
			!strings.HasSuffix(out, "] :: Cache the parse\n") || strings.Count(out, "\n") != 3 {
			t.Errorf("open --kind follow-up: %d %q %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "open", "--json")
		if code != 0 || !strings.Contains(out, `"kind": "follow-up"`) || !strings.Contains(out, `"kind": "step"`) || !strings.Contains(out, `"host": "box"`) {
			t.Errorf("open --json: %d %s", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "open", "--since", "2099-01-01 09:00")
		if code != 0 || out != "No open items.\n" {
			t.Errorf("open --since a later time: %d %q", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "open", "--before", "2000-01-01")
		if code != 0 || out != "No open items.\n" {
			t.Errorf("open --before an earlier day: %d %q", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "open", "--kind", "follow-up", "--before", "2099-01-01 09:00")
		if code != 0 || !strings.HasSuffix(out, "] :: Cache the parse\n") {
			t.Errorf("open --before a later time: %d %q", code, out)
		}
		code, _, errs = agentPlan(ctx, t, "", "open", "--before", "yesterday")
		if code != 2 || !strings.Contains(errs, "--before") {
			t.Errorf("open --before yesterday: %d %s", code, errs)
		}
		for _, args := range [][]string{{"open", "--kind", "bug"}, {"open", "--since", "yesterday"}, {"open", plan}} {
			if code, out, errs := agentPlan(ctx, t, "", args...); code != 2 {
				t.Errorf("%v: %d %s %s", args, code, out, errs)
			}
		}
		// A plan Open refuses, here another host's whose log has not
		// synced, is listed and named on stderr, and open still exits 0.
		data, err := os.ReadFile(plan)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(plan), "20200101000000-unsynced.mac.org"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, errs = agentPlan(ctx, t, "", "open", "--json")
		if code != 0 || !strings.Contains(out, `"plan": "20200101000000-unsynced.mac"`) || !strings.Contains(errs, "20200101000000-unsynced.mac") {
			t.Errorf("open --json with an unsynced plan: %d %s %s", code, out, errs)
		}
	})

	// open's --plan, --workstream and --repo each repeat, keep the plans
	// any of their values names, and combine with --kind and --since.
	t.Run("open filtered", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		if code, _, errs := agentPlan(ctx, t, "", "workstream", "new", "--title", "Agent tooling"); code != 0 {
			t.Fatalf("workstream new: %s", errs)
		}
		code, out, errs := agentPlan(ctx, t, "", "new", "--title", "Other", "--slug", "other", "--repo", "o/r",
			"--workstream", "agent-tooling")
		var other plans.Created
		if code != 0 || json.Unmarshal([]byte(out), &other) != nil {
			t.Fatalf("new: %d %s", code, errs)
		}
		for p, title := range map[string]string{plan: "Cache the parse", other.Plan: "Ship the other"} {
			name := strings.TrimSuffix(filepath.Base(p), ".org")
			if code, _, errs := agentPlan(ctx, t, "", "followup", p, "--title", title, "--found-in", name); code != 0 {
				t.Fatalf("followup: %s", errs)
			}
		}
		for _, tc := range []struct {
			args []string
			want []string
		}{
			{[]string{"--plan", plan}, []string{"Cache the parse"}},
			{[]string{"--plan", plan, "--plan", other.Plan}, []string{"Cache the parse", "Ship the other"}},
			{[]string{"--workstream", "agent-tooling"}, []string{"Ship the other"}},
			{[]string{"--repo", "o/x", "--repo", "o/r"}, []string{"Ship the other"}},
			{[]string{"--plan", plan, "--since", "2099-01-01"}, nil},
		} {
			code, out, errs := agentPlan(ctx, t, "", append([]string{"open", "--kind", "follow-up"}, tc.args...)...)
			if code != 0 {
				t.Errorf("open %v: %d %s", tc.args, code, errs)
			}
			for _, title := range []string{"Cache the parse", "Ship the other"} {
				if strings.Contains(out, title) != slices.Contains(tc.want, title) {
					t.Errorf("open %v lists %q: %v; want %v\n%s", tc.args, title, !slices.Contains(tc.want, title),
						slices.Contains(tc.want, title), out)
				}
			}
		}
		for _, args := range [][]string{{"open", "--plan", "no-such-plan"}, {"open", "--workstream", "no-such"}} {
			if code, out, errs := agentPlan(ctx, t, "", args...); code != 2 {
				t.Errorf("%v: %d %s %s; want refused", args, code, out, errs)
			}
		}
	})

	// workstream new writes a workstream's file, and list lists them.
	t.Run("workstream", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		code, out, errs := agentPlan(ctx, t, "", "workstream", "new", "--title", "Agent tooling", "--summary", "The agent tools.")
		var w plans.Workstream
		json.Unmarshal([]byte(out), &w)
		if code != 0 || w.File != filepath.Join(c.Dir, "workstream-agent-tooling.box.org") || w.ID == "" {
			t.Fatalf("workstream new: %d %s %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "workstream", "list")
		if code != 0 || out != "- Agent tooling (workstream-agent-tooling.box)\n" {
			t.Errorf("workstream list: %d %q", code, out)
		}
		code, out, _ = agentPlan(ctx, t, "", "workstream", "list", "--json")
		if code != 0 || !strings.Contains(out, `"id": "`+w.ID+`"`) {
			t.Errorf("workstream list --json: %d %s", code, out)
		}
		code, out, errs = agentPlan(ctx, t, "", "new", "--title", "Add the loop", "--slug", "add-loop", "--workstream", "agent-tooling")
		var made plans.Created
		json.Unmarshal([]byte(out), &made)
		if data, _ := os.ReadFile(made.Plan); code != 0 || !strings.Contains(string(data), ":WORKSTREAM: [[id:"+w.ID+"][Agent tooling]]\n") {
			t.Errorf("new --workstream: %d %s %s\n%s", code, out, errs, data)
		}
		for _, args := range [][]string{{"workstream"}, {"workstream", "remove"}, {"workstream", "new"}, {"workstream", "list", "x"},
			{"new", "--title", "X", "--slug", "x", "--workstream", "nope"}, {"status", made.Plan, "--workstream", "agent-tooling"}} {
			if code, out, errs := agentPlan(ctx, t, "", args...); code == 0 {
				t.Errorf("%v: %d %s %s", args, code, out, errs)
			}
		}
	})

	// Hard evidence links a plan as it gains it; related lists every
	// related plan, linked or not, and writes nothing.
	t.Run("related", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		first := newPlan(ctx, t)
		name := strings.TrimSuffix(filepath.Base(first), ".org")
		second := newPlan(ctx, t)
		if code, _, errs := agentPlan(ctx, t, "", "followup", first, "--title", "Cache the parse", "--found-in", "S1"); code != 0 {
			t.Fatalf("followup: %s", errs)
		}
		code, out, errs := agentPlan(ctx, t, "", "new", "--title", "Cache it", "--slug", "cache")
		var made plans.Created
		json.Unmarshal([]byte(out), &made)
		if code != 0 || len(made.Linked) != 0 {
			t.Fatalf("new: %d %s %s", code, out, errs)
		}
		short := strings.TrimSuffix(name, ".box")
		code, _, errs = agentPlan(ctx, t, "", "section", made.Plan, "Goal", "--text", "Take F1 of plan "+short+".\nBuilds on: its follow-up.\nQualities: none moved.\nLikely next changes: none.")
		if code != 0 || errs != "agent-plan: linked "+made.ID+" to "+name+": Takes over its F1.\n" {
			t.Errorf("section: %d %q", code, errs)
		}
		before, _ := os.ReadFile(second)
		code, out, errs = agentPlan(ctx, t, "", "related", second)
		// The plans may share the worktree the test runs in, a softer sign.
		if code != 0 || !strings.HasPrefix(out, "- hard linked "+name+" (Add the loop): Both work on branch loop.\n") ||
			strings.Count(out, "- hard") != 1 {
			t.Errorf("related: %d %q %s", code, out, errs)
		}
		code, out, _ = agentPlan(ctx, t, "", "related", made.Plan, "--json")
		if code != 0 || !strings.Contains(out, `"linked": true`) || !strings.Contains(out, `"hard": true`) {
			t.Errorf("related --json: %d %s", code, out)
		}
		if after, _ := os.ReadFile(second); string(after) != string(before) {
			t.Errorf("related wrote the plan:\n%s", after)
		}
		if code, out, errs := agentPlan(ctx, t, "", "related"); code != 2 {
			t.Errorf("related without a plan: %d %s %s", code, out, errs)
		}
	})

	t.Run("reference", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, out, errs := agentPlan(ctx, t, "", "reference", plan, "https://example.com/guide", "--note", "Used for the review; fed Q1.")
		if code != 0 || !strings.Contains(out, `"kind": "referenced"`) {
			t.Errorf("reference: %d %s %s", code, out, errs)
		}
		data, _ := os.ReadFile(plan)
		if !strings.Contains(string(data), ":URL: https://example.com/guide\n:END:\nUsed for the review; fed Q1.\n") {
			t.Errorf("plan:\n%s", data)
		}
		if code, _, _ := agentPlan(ctx, t, "", "reference", plan); code != 2 {
			t.Errorf("reference without a URL: %d", code)
		}
		// Status reads a referenced event's summary as a References URL,
		// so only reference, which checks the URL, logs one.
		code, _, errs = agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "referenced", "--summary", "see the other plan")
		if code != 2 || !strings.Contains(errs, "agent-plan reference") {
			t.Errorf("log --kind referenced: %d %s", code, errs)
		}
		if log, _ := os.ReadFile(strings.TrimSuffix(plan, ".org") + ".log.org"); strings.Contains(string(log), "see the other plan") {
			t.Errorf("the log holds the refused event:\n%s", log)
		}
	})

	t.Run("new from a missing template", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		code, _, errs := agentPlan(ctx, t, "", "new", "--title", "T", "--slug", "t", "--template", "nowhere")
		if code != 2 || !strings.Contains(errs, "templates") {
			t.Errorf("new --template nowhere: %d %s", code, errs)
		}
	})

	t.Run("postpone", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		readySteps := func() []string {
			t.Helper()
			code, out, _ := agentPlan(ctx, t, "", "status", plan, "--format", "json")
			var s plans.Status
			if code != 0 || json.Unmarshal([]byte(out), &s) != nil {
				t.Fatalf("status: %d %s", code, out)
			}
			return s.ReadySteps
		}
		if code, out, errs := agentPlan(ctx, t, "", "postpone", plan, "S1", "--until", "2099-01-01 09:00"); code != 0 ||
			!strings.Contains(out, `"kind": "postponed"`) {
			t.Errorf("postpone: %d %s %s", code, out, errs)
		}
		if got := strings.Join(readySteps(), " "); got != "S2" {
			t.Errorf("ready steps once S1 is postponed: %q", got)
		}
		if code, _, errs := agentPlan(ctx, t, "", "postpone", plan, "S1", "--clear"); code != 0 {
			t.Errorf("postpone --clear: %d %s", code, errs)
		}
		if got := strings.Join(readySteps(), " "); got != "S1 S2" {
			t.Errorf("ready steps once cleared: %q", got)
		}
		for _, args := range [][]string{{"S1"}, {"S1", "--until", "2099-01-01", "--clear"}} {
			if code, _, _ := agentPlan(ctx, t, "", append([]string{"postpone", plan}, args...)...); code != 2 {
				t.Errorf("postpone %v: %d", args, code)
			}
		}
	})

	t.Run("step, part, edit, after and section", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		code, out, errs := agentPlan(ctx, t, "", "step", plan, "--title", "Tag it", "--text", "Done when the tag is pushed.", "--after", "S1")
		if code != 0 || !strings.Contains(out, `"id": "S3"`) {
			t.Fatalf("step: %d %s %s", code, out, errs)
		}
		code, out, errs = agentPlan(ctx, t, "", "part", plan, "--title", "plan-write-path", "--repo", "nix-config",
			"--branch", "main..plan-write-path", "--worktree", "/w/p")
		if code != 0 || !strings.Contains(out, `"id": "P1"`) {
			t.Fatalf("part: %d %s %s", code, out, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "edit", plan, "S3", "--title", "Tag the release", "--text", ""); code != 0 {
			t.Errorf("edit: %d %s", code, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "after", plan, "S2", "S1", "P1"); code != 0 {
			t.Errorf("after: %d %s", code, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "after", plan, "S3", "--clear"); code != 0 {
			t.Errorf("after --clear: %d %s", code, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "section", plan, "Goal", "--text", "Add the loop.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default."); code != 0 {
			t.Errorf("section: %d %s", code, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "set", plan, "STATUS", "halted"); code != 0 {
			t.Errorf("set STATUS: %d %s", code, errs)
		}
		data, _ := os.ReadFile(plan)
		for _, want := range []string{
			"** Goal\nAdd the loop.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n** Steps\n",
			"*** TODO Test it\n:PROPERTIES:\n:CUSTOM_ID: S2\n:AFTER: S1 P1\n:END:\n*** TODO Tag the release\n:PROPERTIES:\n:CUSTOM_ID: S3\n:END:\n** Distribution\n",
			"*** TODO plan-write-path\n:PROPERTIES:\n:CUSTOM_ID: P1\n:END:\nnix-config: plan-write-path on main, worktree /w/p.\n** Questions\n",
			":STATUS: halted\n",
		} {
			if !strings.Contains(string(data), want) {
				t.Errorf("plan lacks %q:\n%s", want, data)
			}
		}
		code, out, _ = agentPlan(ctx, t, "", "status", plan, "--format", "json")
		var s plans.Status
		if code != 0 || json.Unmarshal([]byte(out), &s) != nil || len(s.StructureDrift) != 0 {
			t.Errorf("status: %d %s", code, out)
		}
		for _, args := range [][]string{
			{"step", plan, "--title", "x", "--repo", "nix-config"},
			{"part", plan, "--title", "x", "--part", "P1"},
			{"edit", plan},
			{"after", plan, "S2"},
			{"after", plan, "S2", "S1", "--clear"},
			{"section", plan, "Goal"},
			{"log", plan, "--item", "S1", "--kind", "started", "--text", "x"},
			{"step", plan, "--title", "x", "--text", "*** TODO forged"},
		} {
			if code, _, errs := agentPlan(ctx, t, "", args...); code != 2 {
				t.Errorf("%v: %d %s", args, code, errs)
			}
		}
	})

	t.Run("unfile", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		if code, _, errs := agentPlan(ctx, t, "", "set", plan, "BRANCHES", "main..loop", "main..other"); code != 0 {
			t.Fatalf("set: %d %s", code, errs)
		}
		code, out, errs := agentPlan(ctx, t, "", "unfile", plan, "BRANCHES", "main..other", "--reason", "It is plan y's work.")
		if code != 0 || !strings.Contains(out, `"removed": "main..other"`) {
			t.Fatalf("unfile: %d %s %s", code, out, errs)
		}
		if data, _ := os.ReadFile(plan); !strings.Contains(string(data), ":BRANCHES: main..loop\n") {
			t.Errorf("plan:\n%s", data)
		}
		code, out, _ = agentPlan(ctx, t, "", "status", plan, "--format", "json")
		var s plans.Status
		if code != 0 || json.Unmarshal([]byte(out), &s) != nil || len(s.PropertyDrift) != 0 {
			t.Errorf("status: %d %s", code, out)
		}
		for _, args := range [][]string{
			{"unfile", plan, "BRANCHES"},
			{"unfile", plan, "BRANCHES", "main..loop", "main..x", "--reason", "x"},
		} {
			if code, _, errs := agentPlan(ctx, t, "", args...); code != 2 {
				t.Errorf("%v: %d %s", args, code, errs)
			}
		}
		if code, _, errs := agentPlan(ctx, t, "", "unfile", plan, "BRANCHES", "main..other", "--reason", "x"); code != 2 || !strings.Contains(errs, "refused") {
			t.Errorf("unfile of a value not held: %d %s", code, errs)
		}
	})

	t.Run("text-file", func(t *testing.T) {
		// textFile makes a plan whose scratch root is a directory of the
		// test's own, with a credential directory inside it, and writes
		// text holding a backtick there; it returns the plan, the scratch
		// directory, the credential directory and the file, and the
		// context to run agent-plan in. These tests run alone: the guard's
		// credential check reads the config this process's environment
		// names, and they replace scratchRoots.
		textFile := func(t *testing.T) (ctx context.Context, plan, scratch, secrets, file string) {
			t.Helper()
			ctx, c := setup(t)
			scratch, _ = filepath.EvalSymlinks(t.TempDir())
			secrets = filepath.Join(scratch, "secrets")
			os.MkdirAll(secrets, 0o700)
			data, _ := json.Marshal(map[string]any{"plans": c, "guard": map[string]any{"credentialPaths": []string{secrets}}})
			config := env.From(ctx).Get("AGENT_TOOLS_CONFIG")
			os.WriteFile(config, data, 0o644)
			t.Setenv("AGENT_TOOLS_CONFIG", config)
			old := scratchRoots
			scratchRoots = func(context.Context) []string { return []string{scratch} }
			t.Cleanup(func() { scratchRoots = old })
			ctx = withVars(ctx, "CLAUDE_CODE_SESSION_ID=s-1")
			plan = newPlan(ctx, t)
			file = filepath.Join(scratch, "text.md")
			os.WriteFile(file, []byte("Add the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n"), 0o644)
			return ctx, plan, scratch, secrets, file
		}

		for _, c := range []struct {
			name string
			args []string
			want string
		}{
			{"section", []string{"section", "PLAN", "Goal"}, "** Goal\nAdd the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n** Steps\n"},
			{"step", []string{"step", "PLAN", "--title", "Tag it"}, ":CUSTOM_ID: S3\n:END:\nAdd the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n"},
			{"ask", []string{"ask", "PLAN", "--question", "Tag it?", "--recommendation", "yes"}, "Add the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n"},
			{"part", []string{"part", "PLAN", "--title", "loop-flag"}, ":CUSTOM_ID: P1\n:END:\nAdd the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n"},
			{"edit", []string{"edit", "PLAN", "S1"}, ":CUSTOM_ID: S1\n:END:\nAdd the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n*** TODO Test it\n"},
			{"followup", []string{"followup", "PLAN", "--title", "Tag it", "--found-in", "S1"}, "Add the `loop`.\nNot its flag.\nBuilds on: the run command.\nQualities: none moved.\nLikely next changes: its default.\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				ctx, plan, _, _, file := textFile(t)
				args := append(slices.Clone(c.args), "--text-file", file)
				args[slices.Index(args, "PLAN")] = plan
				if code, _, errs := agentPlan(ctx, t, "", args...); code != 0 {
					t.Fatalf("%v: %d %s", args, code, errs)
				}
				if data, _ := os.ReadFile(plan); !strings.Contains(string(data), c.want) {
					t.Errorf("plan lacks %q:\n%s", c.want, data)
				}
			})
		}

		// Each refused file sits beside one the same command takes, so
		// the refusal is the file check's, not an earlier failure's.
		for _, c := range []struct {
			name, says string
			place      func(t *testing.T, scratch, secrets string) string
		}{
			{"a credential", "credential", func(t *testing.T, _, secrets string) string {
				t.Helper()
				q := filepath.Join(secrets, "token")
				if err := os.WriteFile(q, []byte("hunter2\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return q
			}},
			{"outside the roots", "outside", func(t *testing.T, _, _ string) string {
				t.Helper()
				q := filepath.Join(t.TempDir(), "text.md")
				if err := os.WriteFile(q, []byte("Add the loop.\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return q
			}},
		} {
			t.Run("refused/"+c.name, func(t *testing.T) {
				ctx, plan, scratch, secrets, file := textFile(t)
				before, _ := os.ReadFile(plan)
				code, _, errs := agentPlan(ctx, t, "", "section", plan, "Goal", "--text-file", c.place(t, scratch, secrets))
				reason, _, _ := strings.Cut(errs, "\n")
				if after, _ := os.ReadFile(plan); code != 2 || !strings.HasPrefix(reason, "agent-plan: refused: ") ||
					!strings.Contains(reason, c.says) || !refusal.SaysInstead(reason) || !bytes.Equal(before, after) {
					t.Errorf("exit %d, plan changed: %v, %q", code, !bytes.Equal(before, after), errs)
				}
				if code, _, errs := agentPlan(ctx, t, "", "section", plan, "Goal", "--text-file", file); code != 0 {
					t.Errorf("the file in the scratch root: %d %s", code, errs)
				}
				// log --events-file reads its file as --text-file does.
				before, _ = os.ReadFile(plan)
				code, _, errs = agentPlan(ctx, t, "", "log", plan, "--events-file", c.place(t, scratch, secrets))
				reason, _, _ = strings.Cut(errs, "\n")
				if after, _ := os.ReadFile(plan); code != 2 || !strings.Contains(reason, c.says) || !strings.Contains(reason, "--events-file") ||
					!bytes.Equal(before, after) {
					t.Errorf("log --events-file: exit %d, plan changed: %v, %q", code, !bytes.Equal(before, after), errs)
				}
			})
		}

		t.Run("refused/beside --text or --context, or on another command", func(t *testing.T) {
			ctx, plan, _, _, file := textFile(t)
			for _, args := range [][]string{
				{"section", plan, "Goal", "--text", "x", "--text-file", file},
				{"ask", plan, "--question", "Tag it?", "--recommendation", "yes", "--context", "x", "--text-file", file},
				{"log", plan, "--item", "S1", "--kind", "started", "--text-file", file},
			} {
				// The first line, not the usage text after it.
				code, _, errs := agentPlan(ctx, t, "", args...)
				if reason, _, _ := strings.Cut(errs, "\n"); code != 2 || !strings.Contains(reason, "--text-file") {
					t.Errorf("%v: %d %s", args, code, errs)
				}
			}
		})
	})

	t.Run("waiting", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "started"); code != 0 {
			t.Fatalf("log started: %d %s", code, errs)
		}
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "handed-back", "--summary", "ready to sign",
			"--command", "git sign-pass --push", "--dir", "/w/loop"); code != 0 {
			t.Fatalf("log: %d %s", code, errs)
		}
		code, out, _ := agentPlan(ctx, t, "", "waiting", plan, "--json")
		var ws []plans.Wait
		if code != 0 || json.Unmarshal([]byte(out), &ws) != nil || len(ws) != 1 || ws[0].Command != "git sign-pass --push" ||
			ws[0].Dir != "/w/loop" || ws[0].Item != "S1" {
			t.Errorf("waiting --json: %d %s", code, out)
		}
		if code, out, _ := agentPlan(ctx, t, "", "waiting", plan); code != 0 || out != "- S1: `git sign-pass --push` in /w/loop (ready to sign)\n" {
			t.Errorf("waiting: %d %q", code, out)
		}
		if code, _, _ := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "done", "--command", "x"); code != 2 {
			t.Errorf("a command on done: %d", code)
		}
	})

	t.Run("sync outside a repository", func(t *testing.T) {
		t.Parallel()
		ctx, _ := sessionPlan(t)
		code, out, errs := agentPlan(ctx, t, "", "sync", "--settle", "0s")
		if code != 0 || !strings.Contains(out, `"skipped"`) {
			t.Errorf("sync outside a repository: %d %s %s", code, out, errs)
		}
	})

	t.Run("reseal", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		// An intact log with events in it, as agent-plan left it.
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "done", "--summary", "Add the loop"); code != 0 {
			t.Fatalf("log: %d %s", code, errs)
		}
		code, _, errs := agentPlan(ctx, t, "", "reseal", plan)
		if code != 2 || !strings.Contains(errs, "nothing to reseal") {
			t.Errorf("reseal of an intact log: %d %s", code, errs)
		}
		log := strings.TrimSuffix(plan, ".org") + ".log.org"
		data, _ := os.ReadFile(log)
		os.WriteFile(log, append(data, "by hand\n"...), 0o644)
		code, out, errs := agentPlan(ctx, t, "", "reseal", plan)
		if code != 0 || !strings.Contains(out, `"kind": "resealed"`) {
			t.Errorf("reseal: %d %s %s", code, out, errs)
		}
	})
}

func TestLog(t *testing.T) {
	t.Parallel()
	// Writers in separate processes never interleave or lose an event.
	t.Run("concurrent processes", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		plan := newPlan(ctx, t)
		var wg sync.WaitGroup
		for w := 0; w < 6; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < 5; i++ {
					cmd := exec.Command(os.Args[0], "log", plan, "--item", "S2", "--kind", "started",
						"--summary", fmt.Sprintf("writer %d event %d %s", w, i, strings.Repeat("y", 4000)))
					cmd.Env = append(env.From(ctx).Environ(), "AGENT_PLAN_TEST_MAIN=1")
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Errorf("writer %d: %v\n%s", w, err, out)
					}
				}
			}(w)
		}
		wg.Wait()
		c, _ := plans.Load(env.From(ctx))
		p, _ := c.Open(plan)
		all, err := p.Events()
		var events []plans.Event
		for _, e := range all {
			if e.Kind == "started" {
				events = append(events, e)
			}
		}
		if err != nil || len(events) != 30 {
			t.Fatalf("%d events, %v", len(events), err)
		}
		seen := map[string]bool{}
		for _, e := range events {
			if !strings.HasPrefix(e.Summary, "writer ") || !strings.HasSuffix(e.Summary, strings.Repeat("y", 4000)) {
				t.Errorf("garbled: %.60q", e.Summary)
			}
			seen[e.Summary[:20]] = true
		}
		if len(seen) != 30 {
			t.Errorf("%d distinct events", len(seen))
		}
	})

	// eventsFile writes lines to a file in a scratch root of ctx's Env and
	// returns that context and the file.
	eventsFile := func(ctx context.Context, t *testing.T, lines ...string) (context.Context, string) {
		t.Helper()
		dir, _ := filepath.EvalSymlinks(t.TempDir())
		file := filepath.Join(dir, "events.jsonl")
		if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return withVars(ctx, "TMPDIR="+dir), file
	}
	// logged is the events about plan's steps, without their IDs and
	// times, and the steps' heading keywords.
	logged := func(ctx context.Context, t *testing.T, plan string) ([]plans.Event, []string) {
		t.Helper()
		c, _ := plans.Load(env.From(ctx))
		p, err := c.Open(plan)
		if err != nil {
			t.Fatal(err)
		}
		all, err := p.Events()
		if err != nil {
			t.Fatal(err)
		}
		var events []plans.Event
		for _, e := range all {
			if e.Item == "S1" || e.Item == "S2" {
				e.ID, e.Time = "", ""
				events = append(events, e)
			}
		}
		data, _ := os.ReadFile(plan)
		return events, regexp.MustCompile(`(?m)^\*\*\* \w+ (Add the loop|Test it)$`).FindAllString(string(data), -1)
	}
	// singly logs each line of lines as its own agent-plan log, with the
	// line's keys as flags.
	singly := func(ctx context.Context, t *testing.T, plan, line string) (int, string) {
		t.Helper()
		var flags map[string]string
		if err := json.Unmarshal([]byte(line), &flags); err != nil {
			t.Fatal(err)
		}
		args := []string{"log", plan}
		for _, k := range slices.Sorted(maps.Keys(flags)) {
			args = append(args, "--"+k, flags[k])
		}
		code, _, errs := agentPlan(ctx, t, "", args...)
		return code, errs
	}
	events := []string{
		`{"item": "S1", "kind": "started", "role": "subagent", "branch": "loop"}`,
		`{"item": "S1", "kind": "done", "summary": "Add the loop", "commit": "Add the loop"}`,
		``,
		`{"item": "S2", "kind": "observed", "evidence": "go test passes"}`,
		`{"item": "S2", "kind": "abandoned", "summary": "the loop tests itself", "agent": "builder"}`,
	}

	// A file of events logs what the same calls one at a time log, and
	// leaves the steps' keywords as they leave them.
	t.Run("events file", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		for _, line := range events {
			if line == "" {
				continue
			}
			if code, errs := singly(ctx, t, plan, line); code != 0 {
				t.Fatalf("log %s: %d %s", line, code, errs)
			}
		}
		wantEvents, wantKeywords := logged(ctx, t, plan)

		ctx, plan = sessionPlan(t)
		ctx, file := eventsFile(ctx, t, events...)
		code, out, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", file)
		var printed []plans.Event
		if code != 0 || json.Unmarshal([]byte(out), &printed) != nil || len(printed) != 4 {
			t.Fatalf("log --events-file: %d %s %s", code, out, errs)
		}
		gotEvents, gotKeywords := logged(ctx, t, plan)
		if !slices.Equal(gotKeywords, wantKeywords) || len(wantKeywords) != 2 {
			t.Errorf("keywords %q, one call at a time %q", gotKeywords, wantKeywords)
		}
		if len(gotEvents) != len(wantEvents) || len(wantEvents) != 4 {
			t.Fatalf("%d events, one call at a time %d", len(gotEvents), len(wantEvents))
		}
		for i := range gotEvents {
			if gotEvents[i] != wantEvents[i] {
				t.Errorf("event %d: %+v, one call at a time %+v", i, gotEvents[i], wantEvents[i])
			}
		}
	})

	// --reopens reaches the log from a flag and from a file, where a second
	// fix of the finding it names waits on the premise check.
	t.Run("reopens", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		for _, line := range []string{
			`{"item": "S1", "kind": "finding-settled", "review": "1.F1", "outcome": "fix"}`,
			`{"item": "S1", "kind": "finding-settled", "review": "2.F2", "reopens": "1.F1", "outcome": "needs-operator"}`,
		} {
			if code, errs := singly(ctx, t, plan, line); code != 0 {
				t.Fatalf("log %s: %d %s", line, code, errs)
			}
		}
		refix := `{"item": "S1", "kind": "finding-settled", "review": "2.F2", "reopens": "1.F1", "outcome": "fix"}`
		if code, errs := singly(ctx, t, plan, refix); code != 2 || !strings.Contains(errs, "attack-the-premise") {
			t.Errorf("a refix with no premise check: %d %s", code, errs)
		}
		ctx, file := eventsFile(ctx, t,
			`{"item": "S1", "kind": "observed", "review": "2.F2", "summary": "Premise: x", "evidence": "Probe: y. Result: z"}`, refix)
		if code, out, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", file); code != 0 {
			t.Fatalf("log --events-file: %d %s %s", code, out, errs)
		}
		events, _ := logged(ctx, t, plan)
		if n := len(events); n != 4 || events[1].Reopens != "1.F1" || events[3].Reopens != "1.F1" || events[3].Outcome != "fix" {
			t.Errorf("logged %+v", events)
		}
	})

	// One line the single call refuses, after one it takes, logs neither
	// and changes no plan file; the refusal is the single call's, naming
	// the line.
	t.Run("events file refused whole", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{
			`{"item": "S9", "kind": "started"}`,
			`{"item": "S1", "kind": "finished"}`,
			`{"item": "S1", "kind": "committed"}`,
			`{"item": "S1", "kind": "observed"}`,
			`{"item": "S1", "kind": "done", "review": "F3"}`,
		} {
			t.Run(bad, func(t *testing.T) {
				t.Parallel()
				ctx, plan := sessionPlan(t)
				code, single := singly(ctx, t, plan, bad)
				single, _, _ = strings.Cut(strings.TrimPrefix(single, "agent-plan: refused: "), "\n")
				if code != 2 || single == "" {
					t.Fatalf("the single call is not refused: %d %q", code, single)
				}
				ctx, file := eventsFile(ctx, t, events[0], bad)
				log := strings.TrimSuffix(plan, ".org") + ".log.org"
				beforeLog, _ := os.ReadFile(log)
				beforePlan, _ := os.ReadFile(plan)
				code, out, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", file)
				afterLog, _ := os.ReadFile(log)
				afterPlan, _ := os.ReadFile(plan)
				if code != 2 || out != "" || !strings.Contains(errs, "line 2: "+single) {
					t.Errorf("exit %d, %q, want line 2's refusal %q", code, errs, single)
				}
				if !bytes.Equal(beforeLog, afterLog) || !bytes.Equal(beforePlan, afterPlan) {
					t.Errorf("a refused file changed the log (%v) or the plan (%v)", !bytes.Equal(beforeLog, afterLog), !bytes.Equal(beforePlan, afterPlan))
				}
			})
		}
	})

	// What only a file can hold is refused too, beside a file that is
	// taken.
	t.Run("events file refused/lines", func(t *testing.T) {
		t.Parallel()
		ctx, plan := sessionPlan(t)
		name := strings.TrimSuffix(filepath.Base(plan), ".org")
		for _, c := range []struct{ line, says string }{
			{`{"item": "S1", "kind": "started", "session": "s-2"}`, `unknown field "session"`},
			{`{"item": "S1", "kind": "started"} {"item": "S2", "kind": "started"}`, "one JSON object"},
			{`item=S1 kind=started`, "one JSON object"},
			{`{"item": "S1", "kind": 1}`, "kind"},
			{`{"item": "` + name + `", "kind": "handed-back"}`, "alone"},
		} {
			ctx, file := eventsFile(ctx, t, events[0], c.line)
			code, _, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", file)
			if code != 2 || !strings.Contains(errs, "line 2: ") || !strings.Contains(errs, c.says) {
				t.Errorf("%s: %d %q", c.line, code, errs)
			}
		}
		ctx, empty := eventsFile(ctx, t, "")
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", empty); code != 2 || !strings.Contains(errs, "no event") {
			t.Errorf("an empty file: %d %q", code, errs)
		}
		ctx, file := eventsFile(ctx, t, events[0])
		for _, flag := range [][]string{{"--item", "S1"}, {"--kind", "started"}, {"--summary", "x"}, {"--revision", "HEAD"}} {
			args := append([]string{"log", plan, "--events-file", file}, flag...)
			if code, _, errs := agentPlan(ctx, t, "", args...); code != 2 || !strings.Contains(errs, "--events-file") {
				t.Errorf("%v: %d %q", flag, code, errs)
			}
		}
		if code, _, errs := agentPlan(ctx, t, "", "status", plan, "--events-file", file); code != 2 || !strings.Contains(errs, "--events-file") {
			t.Errorf("status --events-file: %d %q", code, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", file); code != 0 {
			t.Errorf("the file taken: %d %s %s", code, out, errs)
		}
	})
}

// worktrees prints the worktrees this host's plans give a session, read
// from the plan files as they are: trash-scratch reads the same before
// every delete, which must not wait on the plans' remote, as find does.
func TestWorktrees(t *testing.T) {
	t.Run("one path per line", func(t *testing.T) {
		ctx, _ := setup(t)
		tree, _ := filepath.EvalSymlinks(t.TempDir())
		if code, _, errs := agentPlan(ctx, t, "", "new", "--title", "Add it", "--slug", "add-it", "--session", "claude:s-1",
			"--worktree", tree); code != 0 {
			t.Fatalf("new: %d %s", code, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "worktrees", "--session", "claude:s-1"); code != 0 || out != tree+"\n" {
			t.Errorf("worktrees: %d %q %s", code, out, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "worktrees", "--session", "claude:s-2"); code != 0 || out != "" {
			t.Errorf("worktrees of a session no plan names: %d %q %s", code, out, errs)
		}
		for _, args := range [][]string{
			{},
			{"--session", "s-1"},
			{"--session", "claude:s-1", "--worktree", tree},
			{"--session", "claude:s-1", "--branch", "loop"},
		} {
			if code, out, _ := agentPlan(ctx, t, "", append([]string{"worktrees"}, args...)...); code == 0 || out != "" {
				t.Errorf("worktrees %v: %d %q", args, code, out)
			}
		}
	})

	// The plans are in a clone with an origin. worktrees reports from the
	// plans directory as it is and never pulls, so it runs no fetch, which
	// git here has no reply for.
	t.Run("never pulls", func(t *testing.T) {
		t.Parallel()
		dir, _ := filepath.EvalSymlinks(t.TempDir())
		notes := filepath.Join(dir, "notes")
		c := plans.Config{Dir: filepath.Join(notes, "agents"), Repo: notes, Host: "box"}
		data, _ := json.Marshal(map[string]any{"plans": c})
		config := filepath.Join(dir, "config.json")
		os.WriteFile(config, data, 0o644)
		ctx := faked(t, env.With(t.Context(), env.Process().Set("AGENT_TOOLS_CONFIG="+config,
			"XDG_STATE_HOME="+filepath.Join(dir, "state"), "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=")))
		local := filepath.Join(dir, "local-tree")
		if err := os.MkdirAll(filepath.Join(notes, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		answerIn(ctx, t, notes, append([]gittest.Reply{
			{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: filepath.Join(notes, ".git") + "\n"},
			{Args: []string{"config", "--local", "commit.gpgsign", "false"}},
			originReply(filepath.Join(dir, "origin.git")),
		}, checkoutReplies(notes, filepath.Join(notes, ".git"), filepath.Join(notes, ".git"), "main")...)...)
		if code, _, errs := agentPlan(ctx, t, "", "new", "--title", "Add it", "--slug", "add-it", "--session", "claude:s-1",
			"--worktree", local); code != 0 {
			t.Fatalf("new: %d %s", code, errs)
		}
		if code, out, errs := agentPlan(ctx, t, "", "worktrees", "--session", "claude:s-1"); code != 0 || out != local+"\n" {
			t.Errorf("worktrees: %d %q %s", code, out, errs)
		}
	})
}

func TestHooks(t *testing.T) {
	t.Parallel()
	// planned makes a plan, as newPlan does, in session s-9 of Claude Code.
	planned := func(t *testing.T) (context.Context, string) {
		t.Helper()
		ctx, _ := setup(t)
		ctx = withVars(ctx, "CLAUDE_CODE_SESSION_ID=s-9")
		return ctx, newPlan(ctx, t)
	}

	t.Run("Claude Code names the session's plans when it resumes", func(t *testing.T) {
		t.Parallel()
		ctx, plan := planned(t)
		code, out, _ := agentPlan(ctx, t, `{"session_id":"s-9","source":"compact","cwd":"/nowhere"}`, "find", "--hook")
		if code != 0 || !strings.Contains(out, plan) || !strings.Contains(out, `"hookEventName":"SessionStart"`) {
			t.Errorf("find --hook: %d %s", code, out)
		}
	})

	t.Run("Claude Code hands the plan over across /clear", func(t *testing.T) {
		t.Parallel()
		ctx, plan := planned(t)
		ctx = withVars(ctx, "XDG_STATE_HOME="+t.TempDir())
		code, out, _ := agentPlan(ctx, t, `{"session_id":"s-9","hook_event_name":"SessionEnd","reason":"clear","cwd":"/nowhere"}`, "find", "--hook")
		if code != 0 || out != "" {
			t.Errorf("find --hook on SessionEnd: %d %q", code, out)
		}
		code, out, _ = agentPlan(ctx, t, `{"session_id":"s-10","hook_event_name":"SessionStart","source":"clear","cwd":"/nowhere"}`, "find", "--hook")
		if code != 0 || !strings.Contains(out, "Resume brief of plan "+plan) {
			t.Errorf("find --hook after /clear: %d %s", code, out)
		}
	})

	// Many plans name a repository's main checkout; a session started
	// there that none of them names is given none of them, while one
	// started in a linked worktree a plan names is given that plan.
	t.Run("Claude Code session in a checkout another session's plan names", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		main, linked := mainCheckoutPlans(ctx, t)
		code, out, _ := agentPlan(ctx, t, `{"session_id":"other","source":"resume","cwd":"`+main+`"}`, "find", "--hook")
		if code != 0 || out != "" {
			t.Errorf("find --hook in the main checkout: %d %q", code, out)
		}
		code, made, errs := agentPlan(ctx, t, "", "new", "--title", "Add the loop", "--slug", "loop", "--session", "claude:s-9",
			"--worktree", linked)
		if code != 0 {
			t.Fatalf("new loop: %d %s", code, errs)
		}
		var plan plans.Created
		json.Unmarshal([]byte(made), &plan)
		code, out, _ = agentPlan(ctx, t, `{"session_id":"other","source":"resume","cwd":"`+linked+`"}`, "find", "--hook")
		if code != 0 || !strings.Contains(out, plan.Plan) || strings.Contains(out, "older") || strings.Contains(out, "newer") {
			t.Errorf("find --hook in the linked worktree: %d %s", code, out)
		}
	})

	// The questions skill takes the plan from the first result of a bare
	// `agent-plan find`, so a fresh session in the main checkout must find
	// none of the plans that name it, or it offers their questions.
	t.Run("find in a checkout another session's plan names", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		main, linked := mainCheckoutPlans(ctx, t)
		ctx = withVars(ctx, "CLAUDE_CODE_SESSION_ID=fresh")
		find := func(dir string, args ...string) []plans.Found {
			t.Helper()
			code, out, errs := agentPlan(inDir(ctx, dir), t, "", append([]string{"find"}, args...)...)
			var found []plans.Found
			if code != 0 || json.Unmarshal([]byte(out), &found) != nil {
				t.Fatalf("find %v in %s: %d %s %s", args, dir, code, out, errs)
			}
			return found
		}
		if found := find(main); len(found) != 0 {
			t.Errorf("find in the main checkout: %+v", found)
		}
		if found := find(main, "--worktree", main); len(found) != 2 {
			t.Errorf("find --worktree MAIN: %+v", found)
		}
		code, made, errs := agentPlan(ctx, t, "", "new", "--title", "Add the loop", "--slug", "loop", "--session", "claude:s-9",
			"--worktree", linked)
		if code != 0 {
			t.Fatalf("new loop: %d %s", code, errs)
		}
		var plan plans.Created
		json.Unmarshal([]byte(made), &plan)
		if found := find(linked); len(found) != 1 || found[0].Plan != plan.Plan {
			t.Errorf("find in the linked worktree: %+v", found)
		}
	})

	t.Run("Claude Code session without a plan", func(t *testing.T) {
		t.Parallel()
		ctx, _ := planned(t)
		code, out, _ := agentPlan(ctx, t, `{"session_id":"other","source":"resume","cwd":"/nowhere"}`, "find", "--hook")
		if code != 0 || out != "" {
			t.Errorf("find --hook for a session without a plan: %d %q", code, out)
		}
	})

	t.Run("Claude Code reminder before a compaction", func(t *testing.T) {
		t.Parallel()
		ctx, plan := planned(t)
		code, out, errs := agentPlan(ctx, t, `{"session_id":"s-9","hook_event_name":"PreCompact","trigger":"auto"}`, "remind")
		if code != 0 || !strings.Contains(out, plan) || errs != "" {
			t.Errorf("remind before a compaction: %d %q %q", code, out, errs)
		}
	})

	t.Run("Claude Code reminder with nothing to remind", func(t *testing.T) {
		t.Parallel()
		ctx, _ := planned(t)
		for _, stdin := range []string{`{"session_id":"other","hook_event_name":"PreCompact"}`, `{`, ``} {
			if code, out, errs := agentPlan(ctx, t, stdin, "remind"); code != 0 || out != "" || errs != "" {
				t.Errorf("remind with %q: %d %q %q", stdin, code, out, errs)
			}
		}
	})

	// Codex's hooks name their harness, and only Codex's rollout is read
	// for a failed ! line; a hook given a flag it does not know must not
	// exit 2, which a hook takes as blocking the event.
	t.Run("reminder in the harness its flag names", func(t *testing.T) {
		t.Parallel()
		ctx, _ := planned(t)
		rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
		shell, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user",
			"content": []any{map[string]any{"type": "input_text",
				"text": "<user_shell_command>\n<command>\ntrash /w/a\n</command>\n<result>\nExit code: 1\nOutput:\n\n</result>\n</user_shell_command>"}}}})
		if err := os.WriteFile(rollout, append(shell, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		stdin := fmt.Sprintf(`{"session_id":"other","cwd":"/nowhere","hook_event_name":"UserPromptSubmit","prompt":"ok","transcript_path":%q}`, rollout)
		if code, out, _ := agentPlan(ctx, t, stdin, "remind", "--harness", "codex"); code != 0 || !strings.Contains(out, "trash /w/a") {
			t.Errorf("remind --harness codex: %d %q, want the failed line", code, out)
		}
		if code, out, _ := agentPlan(ctx, t, stdin, "remind"); code != 0 || strings.Contains(out, "trash /w/a") {
			t.Errorf("remind in Claude Code: %d %q, want nothing of a Codex rollout", code, out)
		}
		if code, out, errs := agentPlan(ctx, t, stdin, "remind", "--harness", "bogus"); code != 1 || out != "" || !strings.Contains(errs, "--harness claude|codex") {
			t.Errorf("remind --harness bogus: %d %q %q, want exit 1 and the usage", code, out, errs)
		}
	})
}
