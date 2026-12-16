package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/plans"
)

// loopReplies are what git says of HEAD in a checkout whose HEAD is loop.
func loopReplies() []gittest.Reply {
	return []gittest.Reply{
		{Args: []string{"rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: loopID + "\n"},
		{Args: []string{"show", "-s", "--format=%s", loopID}, Stdout: "Add the loop\n"},
	}
}

func TestResolveCommit(t *testing.T) {
	t.Parallel()
	ctx, c := setup(t)
	plan := newPlan(ctx, t)
	p, err := c.Open(plan)
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if _, err := p.Record("", plans.Event{Kind: "commit-rewritten", Repository: "o/r", OldRevision: a, Revision: b}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The rewrite is of the object ID; --repo is a label, echoed back.
	for _, test := range []struct{ repo, from, to string }{{"o/r", a, b}, {"o/r", b, b}, {"other/r", a, b}, {"", a, b}} {
		args := []string{"resolve-commit", "--revision", test.from}
		if test.repo != "" {
			args = append(args, "--repo", test.repo)
		}
		code, out, errs := agentPlan(ctx, t, "", args...)
		if code != 0 {
			t.Fatalf("resolve: %d %s %s", code, out, errs)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if got["repository"] != test.repo || got["original_revision"] != test.from || got["revision"] != test.to {
			t.Fatalf("resolution: %s", out)
		}
	}
}

func TestCommits(t *testing.T) {
	t.Parallel()
	t.Run("a live Claude session's name comes from its record under HOME", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		home := t.TempDir()
		ctx = withVars(ctx, "HOME="+home)
		p, err := c.Open(newPlan(ctx, t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.AddToProperty("", "SESSIONS", "claude:abc", time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Record("", plans.Event{Kind: "committed", Commit: "Add the loop", Repository: "o/r", Revision: strings.Repeat("a", 40), Session: "abc"}, time.Now()); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(home, ".claude", "sessions"), 0o700)
		os.WriteFile(filepath.Join(home, ".claude", "sessions", "4242.json"), []byte(`{"sessionId":"abc","name":"probe"}`), 0o600)
		code, out, errs := agentPlan(ctx, t, "", "commits", "--repo", "o/r")
		if code != 0 {
			t.Fatalf("commits: %d %s %s", code, out, errs)
		}
		var got []struct{ Session map[string]string }
		if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 1 || got[0].Session["name"] != "probe" || got[0].Session["id"] != "abc" {
			t.Fatalf("associations: %s, %v", out, err)
		}
	})
	t.Run("legacy subjects are unresolved", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		plan := newPlan(ctx, t)
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "done", "--commit", "Add the loop"); code != 0 {
			t.Fatal(errs)
		}
		code, out, errs := agentPlan(ctx, t, "", "commits", plan)
		if code != 0 || strings.TrimSpace(out) != "[]" {
			t.Fatalf("legacy lookup: %d %s %s", code, out, errs)
		}
		if code, _, _ := agentPlan(ctx, t, "", "commits", "--item", "S1"); code == 0 {
			t.Fatal("item without a plan accepted")
		}
		if code, _, _ := agentPlan(ctx, t, "", "commits", "--revision", "HEAD"); code == 0 {
			t.Fatal("non-exact lookup accepted")
		}
	})
	t.Run("exact revision", func(t *testing.T) {
		t.Parallel()
		ctx, _ := setup(t)
		plan := newPlan(ctx, t)
		repo := newCheckout(ctx, t, "main", append(loopReplies(), originReply("git@github.com:o/r.git"))...)
		revision := loopID
		ctx = inDir(ctx, repo)
		code, out, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S1", "--kind", "done", "--revision", "HEAD")
		if code != 0 {
			t.Fatalf("log revision: code %d, %s %s", code, out, errs)
		}
		code, out, errs = agentPlan(ctx, t, "", "commits", plan, "--repo", "o/r", "--revision", revision, "--item", "S1")
		if code != 0 {
			t.Fatalf("commits: code %d, %s %s", code, out, errs)
		}
		var got []map[string]string
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0]["revision"] != revision || got[0]["original_revision"] != revision || got[0]["subject"] != "Add the loop" || got[0]["item"] != "S1" || got[0]["file"] != plan || got[0]["plan"] != strings.TrimSuffix(filepath.Base(plan), ".org") {
			t.Fatalf("associations: %s", out)
		}
		if code, _, _ := agentPlan(ctx, t, "", "log", plan, "--item", "S2", "--kind", "done", "--commit", "Wrong subject", "--revision", "HEAD"); code == 0 {
			t.Fatal("mismatched subject accepted")
		}
		if code, _, errs := agentPlan(ctx, t, "", "log", plan, "--item", "S2", "--kind", "verified", "--revision", "HEAD"); code != 0 {
			t.Fatal(errs)
		}
		code, out, errs = agentPlan(ctx, t, "", "commits", "--repo", "o/r")
		if code != 0 {
			t.Fatal(errs)
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 {
			t.Fatalf("both steps: %s, %v", out, err)
		}
	})
	// A line of --events-file naming a revision records the commit as
	// --revision does: its repository, object ID, subject and worktree.
	t.Run("exact revision in an events file", func(t *testing.T) {
		t.Parallel()
		ctx, c := setup(t)
		plan := newPlan(ctx, t)
		repo := newCheckout(ctx, t, "main", append(loopReplies(), originReply("git@github.com:o/r.git"))...)
		scratch, _ := filepath.EvalSymlinks(t.TempDir())
		file := filepath.Join(scratch, "events.jsonl")
		os.WriteFile(file, []byte(`{"item": "S1", "kind": "done", "revision": "HEAD"}`+"\n"), 0o600)
		ctx = withVars(inDir(ctx, repo), "TMPDIR="+scratch)
		if code, out, errs := agentPlan(ctx, t, "", "log", plan, "--events-file", file); code != 0 {
			t.Fatalf("log --events-file: code %d, %s %s", code, out, errs)
		}
		p, err := c.Open(plan)
		if err != nil {
			t.Fatal(err)
		}
		events, err := p.Events()
		if err != nil {
			t.Fatal(err)
		}
		var done []plans.Event
		for _, e := range events {
			if e.Item == "S1" {
				done = append(done, e)
			}
		}
		if len(done) != 1 || done[0].Repository != "o/r" || done[0].Revision != loopID || done[0].Worktree != repo || done[0].Commit != "Add the loop" {
			t.Fatalf("logged %+v", done)
		}
	})
	// A commit's identity is its object ID: plain git names it, whatever
	// the repository's remotes are.
	for name, origin := range map[string]string{"no remote": "", "an origin off GitHub": "https://git.sr.ht/~o/r"} {
		t.Run("exact revision with "+name, func(t *testing.T) {
			t.Parallel()
			ctx, _ := setup(t)
			repo := newCheckout(ctx, t, "main", append(loopReplies(), originReply(origin))...)
			revision := loopID
			run := func(dir string, args ...string) (int, string, string) {
				t.Helper()
				return agentPlan(inDir(ctx, dir), t, "", args...)
			}
			code, out, errs := run(repo, "new", "--title", "Add the loop", "--slug", "add-loop")
			var made plans.Created
			if code != 0 || json.Unmarshal([]byte(out), &made) != nil {
				t.Fatalf("new: code %d, %s %s", code, out, errs)
			}
			if code, out, errs := run(repo, "log", made.Plan, "--item", made.ID, "--kind", "done", "--revision", "HEAD"); code != 0 {
				t.Fatalf("log revision: code %d, %s %s", code, out, errs)
			}
			code, out, errs = run(repo, "commits", made.Plan, "--revision", revision)
			if code != 0 {
				t.Fatalf("commits: code %d, %s %s", code, out, errs)
			}
			var got []map[string]string
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0]["revision"] != revision || got[0]["repository"] != "local/"+filepath.Base(repo) || got[0]["subject"] != "Add the loop" {
				t.Fatalf("associations in %s: %s", repo, out)
			}
		})
	}
}
