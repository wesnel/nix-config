package export

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/record"
)

var day = time.Date(2026, 10, 14, 13, 5, 0, 0, time.Local)

// fakeToken has a GitHub token's shape, which redaction knows.
const fakeToken = "ghp_SENTINELaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// demoDigest is the fixture's demo digest, in the digest's format, with
// every field the export parses set, a secret in a step's command, and a
// link it drops.
const demoDigest = `The week of the loop.

* Ship the loop
:PROPERTIES:
:PLAN: [[id:00000000-0000-0000-0000-000000000000][The loop]]
:PR: o/r#7
:END:
The loop runs.

Run it:
#+begin_src sh
loop ` + fakeToken + `
#+end_src
#+begin_example
done
#+end_example
#+caption: The loop
#+begin_src mermaid
flowchart LR
    N1["loop"]
    N2["done"]
    N1 -->|"ends"| N2
#+end_src
[[https://github.com/user-attachments/assets/1][recording]] and [[http://example.com/][the old page]].
`

const (
	head  = "0123456789abcdef0123456789abcdef01234567"
	head2 = "89abcdef0123456789abcdef0123456789abcdef"
)

// theirsCommitted is when mac's plan reached the notes repository, in
// mac's zone.
const theirsCommitted = "2026-10-14T20:05:00+02:00"

// reply is GitHub's answer: two pull requests of the operator's and two
// reviews asked of them, the second of each stacked on the first, with
// fields the export must drop, branch names among them.
const reply = `{"data": {
  "viewer": {"login": "SENTINEL-login"},
  "mine": {"issueCount": 2, "nodes": [
    {"number": 7, "title": "Add the loop ` + fakeToken + `", "isDraft": true, "reviewDecision": "APPROVED",
     "body": "SENTINEL-body", "headRefName": "SENTINEL-branch", "baseRefName": "SENTINEL-base",
     "headRepository": {"nameWithOwner": "o/r"}, "author": {"login": "SENTINEL-author"},
     "repository": {"nameWithOwner": "o/r"},
     "commits": {"nodes": [{"commit": {"statusCheckRollup": {"state": "SUCCESS"}}}]},
     "reviewThreads": {"nodes": [{"isResolved": false, "comments": {"nodes": [{"body": "SENTINEL-thread"}]}}]}},
    {"number": 8, "title": "Test the loop", "isDraft": false, "reviewDecision": null,
     "headRefName": "SENTINEL-branch-2", "baseRefName": "SENTINEL-branch",
     "headRepository": {"nameWithOwner": "o/r"}, "repository": {"nameWithOwner": "o/r"},
     "commits": {"nodes": []}, "reviewThreads": {"nodes": []}}
  ]},
  "requested": {"issueCount": 2, "nodes": [
    {"number": 3, "title": "Fix the parser\u202e\u200b", "isDraft": true, "headRefOid": "` + head + `",
     "body": "SENTINEL-request-body", "repository": {"nameWithOwner": "p/q"},
     "headRefName": "SENTINEL-parser", "baseRefName": "SENTINEL-main", "headRepository": {"nameWithOwner": "p/q"},
     "commits": {"nodes": [{"commit": {"statusCheckRollup": {"state": "FAILURE"}}}]},
     "reviewRequests": {"nodes": [{"requestedReviewer": {"__typename": "Team", "name": "SENTINEL-team"}}]},
     "timelineItems": {"nodes": [
       {"createdAt": "2026-10-13T09:00:00Z", "requestedReviewer": {"__typename": "Team", "name": "SENTINEL-team"}}]}},
    {"number": 4, "title": "Test the parser", "isDraft": false, "headRefOid": "` + head2 + `",
     "repository": {"nameWithOwner": "p/q"},
     "headRefName": "SENTINEL-parser-tests", "baseRefName": "SENTINEL-parser", "headRepository": {"nameWithOwner": "p/q"},
     "commits": {"nodes": []},
     "reviewRequests": {"nodes": [{"requestedReviewer": {"__typename": "Team", "name": "SENTINEL-team"}}]},
     "timelineItems": {"nodes": [
       {"createdAt": "2026-10-09T09:00:00Z", "requestedReviewer": {"__typename": "Team", "name": "SENTINEL-team"}}]}}
  ]}
}}`

// fakeGitHub is t's context with an Env whose PATH has a gh that answers
// `gh api graphql` with reply, or fails where $FAKE_GH_FAIL is set, and
// whose new $XDG_STATE_HOME holds review records of p/q#3 and o/r#7.
func fakeGitHub(t *testing.T) context.Context {
	t.Helper()
	bin := t.TempDir()
	answer := filepath.Join(t.TempDir(), "reply.json")
	os.WriteFile(answer, []byte(reply), 0o644)
	script := "#!/bin/sh\nif [ \"$1 $2\" != \"api graphql\" ]; then exit 64; fi\n" +
		"if [ -n \"$FAKE_GH_FAIL\" ]; then echo 'fake gh: down' >&2; exit 1; fi\ncat " + answer + "\n"
	os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755)
	e := env.Process()
	e = e.Set("PATH="+bin+string(os.PathListSeparator)+e.Get("PATH"), "FAKE_GH_FAIL=", "XDG_STATE_HOME="+t.TempDir())
	writeRecords(t, e)
	return env.With(t.Context(), e)
}

// failingGitHub is ctx with its fake gh failing.
func failingGitHub(ctx context.Context) context.Context {
	return env.With(ctx, env.From(ctx).Set("FAKE_GH_FAIL=1"))
}

// reviewDiagram is a diagram's JSON at head, one label holding a token.
func reviewDiagram() string {
	cite := `{"path": "x.go", "line": 1, "endLine": null, "symbol": "Load"}`
	return `{"kind": "component", "title": "SENTINEL-diagram-title", "at": "` + head + `", "nodes": [` +
		`{"id": "N1", "label": "Load", "cite": ` + cite + `, "planned": null},` +
		`{"id": "N2", "label": "Use ` + fakeToken + `", "cite": ` + cite + `, "planned": null}], "edges": [` +
		`{"id": "E1", "from": "N1", "to": "N2", "label": "calls", "cite": ` + cite + `, "planned": null}]}`
}

// writeRecords writes agent-review's and agent-pr's records of p/q#3, a
// review request, and o/r#7, one of the operator's, every text in them a
// sentinel's, in e's record directory.
func writeRecords(t *testing.T, e env.Env) {
	t.Helper()
	finding := func(id string, s record.State) record.Finding {
		return record.Finding{ID: id, State: s, Title: "SENTINEL-finding-title", Reviewer: "codex", Round: 1, Kind: "bug",
			Evidence: "SENTINEL-evidence"}
	}
	for _, r := range []struct {
		owner, repo string
		pr          int
		rec         record.Range
	}{
		{"p", "q", 3, record.Range{Title: "SENTINEL-range-title",
			Walkthrough: []record.Chunk{{ID: "C1", Title: "SENTINEL-chunk", Summary: "SENTINEL-summary"}},
			// D3's critique did not pass it, so the page leaves it out.
			Diagrams: []record.Diagram{{ID: "D1", Title: "SENTINEL-diagram", Verdict: "holds", JSON: reviewDiagram()},
				{ID: "D3", Title: "SENTINEL-diagram", Verdict: "unresolved", JSON: reviewDiagram()}},
			Findings: []record.Finding{finding("F1", record.Open), finding("F2", record.Rebut)}}},
		{"o", "r", 7, record.Range{Title: "SENTINEL-mine", Findings: []record.Finding{finding("F1", record.Fix)},
			Diagrams: []record.Diagram{{ID: "D2", Title: "SENTINEL-diagram", Verdict: "corrected", JSON: reviewDiagram()}}}},
	} {
		// Both ranges are 0..head, so each is kept under its GitHub name,
		// where records were kept before ranges/.
		path := filepath.Join(record.Dir(e), r.owner, r.repo, strings.Repeat("0", 40)+".."+head+".org")
		rec := r.rec
		rec.Repo, rec.Base, rec.Head, rec.PR, rec.Updated = r.owner+"/"+r.repo, strings.Repeat("0", 40), head, r.pr, day
		if err := record.Update(path, func(got *record.Range) error { *got = rec; return nil }); err != nil {
			t.Fatal(err)
		}
		path, err := record.PRFile(e, r.owner, r.repo, r.pr)
		if err != nil {
			t.Fatal(err)
		}
		comment := []record.Comment{{Author: "alice", Type: "User", Body: "SENTINEL-comment"}}
		if err := record.Update(path, func(p *record.PR) error {
			*p = record.PR{Repo: r.owner + "/" + r.repo, Number: r.pr, Updated: day, Threads: []record.Thread{
				{ID: "T1", Comments: comment},
				{ID: "T2", Comments: comment, Draft: &record.Draft{Outcome: "fix", Body: "SENTINEL-draft"}},
			}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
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

func write(t *testing.T, file, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(file), 0o755)
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// git runs git in dir with env added.
func git(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// fixture is a notes repository, with a remote, holding a plans directory,
// box's, with a plan of box's with every section filled, synced and then
// changed, one of mac's, committed in mac's zone, and a halted one; beside
// it notes and org files, and outside it a plan linked into the directory.
// Every text the export must leave out holds SENTINEL. Its context's Env
// is fakeGitHub's.
func fixture(t *testing.T) (ctx context.Context, c plans.Config, own, theirs plans.Plan) {
	t.Helper()
	operator := []string{"GIT_AUTHOR_NAME=Operator", "GIT_AUTHOR_EMAIL=operator@example.com",
		"GIT_COMMITTER_NAME=Operator", "GIT_COMMITTER_EMAIL=operator@example.com"}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	origin, notes := filepath.Join(root, "origin.git"), filepath.Join(root, "notes")
	git(t, root, nil, "init", "-q", "--bare", "-b", "main", origin)
	git(t, root, nil, "init", "-q", "-b", "main", notes)
	git(t, notes, operator, "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "Start")
	git(t, notes, nil, "remote", "add", "origin", origin)
	git(t, notes, nil, "push", "-q", "origin", "main")

	c = plans.Config{Dir: filepath.Join(notes, "agents"), Host: "box"}
	// The workstream's title is exported; its summary never is.
	ws, err := c.NewWorkstream(t.Context(), "Agent tooling "+fakeToken, "SENTINEL-workstream-summary")
	if err != nil {
		t.Fatal(err)
	}
	made, err := c.New(t.Context(), plans.NewOptions{Title: "Rotate " + fakeToken + "\u202e", Slug: "loop", Repos: []string{"o/SENTINEL-repo"},
		Branches: []string{"main..SENTINEL-branch"}, Worktrees: []string{"/w/SENTINEL-worktree"},
		Sessions: []string{"claude:SENTINEL-session"}, Harness: "claude",
		Goal: "Run the loop. password=SENTINEL-goal-password", Workstream: ws.Name}, day)
	if err != nil {
		t.Fatal(err)
	}
	file := made.Plan
	under(t, file, "** Steps", "*** TODO Write the loop\n:PROPERTIES:\n:ID: S1\n:END:\nSENTINEL-step-body\n"+
		"*** TODO Test the loop\n:PROPERTIES:\n:ID: S2\n:AFTER: S1\n:END:\n")
	under(t, file, "** Distribution", "*** TODO SENTINEL-distribution\n:PROPERTIES:\n:ID: P1\n:END:\n")
	under(t, file, "** Follow-ups", "*** TODO Cache the parse\n:PROPERTIES:\n:ID: F1\n:FOUND_IN: SENTINEL-found-in\n:END:\n"+
		"SENTINEL-followup-body\n*** TODO SENTINEL-followup-done\n:PROPERTIES:\n:ID: F2\n:END:\n")
	under(t, file, "** References", "- [[file:/SENTINEL-reference.org]]\n"+
		"*** TODO SENTINEL-reference-step\n:PROPERTIES:\n:ID: S8\n:END:\n")
	under(t, file, "** Verification", "SENTINEL-verification\n")
	part, err := c.New(t.Context(), plans.NewOptions{Title: "SENTINEL-part-title", Parent: file, Part: "P1",
		Goal: "SENTINEL-part-goal"}, day)
	if err != nil {
		t.Fatal(err)
	}
	under(t, part.File, "** Steps", "*** TODO Part step\n:PROPERTIES:\n:ID: P1.S1\n:END:\n")

	outside := filepath.Join(root, "outside")
	linked := "*** TODO SENTINEL-outside-part\n:PROPERTIES:\n:ID: P2.S1\n:END:\n"
	write(t, filepath.Join(outside, "part.org"), linked)
	os.Symlink(filepath.Join(outside, "part.org"), strings.TrimSuffix(file, ".org")+".P2.org")
	for _, name := range []string{"2026-10-14-outside.box.org", "2026-10-14-outside.box.log.org"} {
		write(t, filepath.Join(outside, name), "#+title: SENTINEL-outside-plan\n* Plan\n:PROPERTIES:\n:ID: 2026-10-14-outside.box\n:STATUS: planning\n:END:\n")
		os.Symlink(filepath.Join(outside, name), filepath.Join(c.Dir, name))
	}

	if own, err = c.Open(file); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Ask(plans.AskOptions{Question: "Keep the flag?", Recommendation: "no, drop it", Priority: "A",
		Context: "Nothing reads it.", Alternatives: []string{"keep it :: costs a flag", "rename it"}}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Ask(plans.AskOptions{Question: "Which name?", Recommendation: "loop"}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Decide("Q2", plans.DecideOptions{Answer: "loop, as recommended"}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Ask(plans.AskOptions{Question: "SENTINEL-waiting-question", Recommendation: "SENTINEL-waiting",
		After: []string{"S1"}}, day); err != nil {
		t.Fatal(err)
	}
	// Settled in Emacs: no ANSWER, a drawer of the operator's own, then
	// the LOGBOOK note Org writes.
	under(t, file, "** Questions", "*** DECIDED Settled in Emacs?\n:PROPERTIES:\n:ID: Q9\n:END:\n"+
		":PRIVATE:\n  SENTINEL-private-drawer\n:END:\n"+
		":LOGBOOK:\n- State \"DECIDED\"    from \"ASK\"        [2026-10-14 Tue 13:05] \\\\\n  yes, in Emacs\n:END:\n")
	if _, err := own.Log(plans.Event{Kind: "started", Item: "S1", Summary: "SENTINEL-log-summary"}, day); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Log(plans.Event{Kind: "done", Item: "F2"}, day); err != nil {
		t.Fatal(err)
	}

	mac := plans.Config{Dir: c.Dir, Host: "mac"}
	made, err = mac.New(t.Context(), plans.NewOptions{Title: "Their plan", Slug: "theirs", Goal: "Their goal."}, day)
	if err != nil {
		t.Fatal(err)
	}
	if theirs, err = c.Open(made.Plan); err != nil {
		t.Fatal(err)
	}
	if _, err := c.New(t.Context(), plans.NewOptions{Title: "SENTINEL-halted", Slug: "halted", Status: "halted"}, day); err != nil {
		t.Fatal(err)
	}

	// The newest day's demo digest is read; a newer one that is a link is
	// refused, and older digests and other files are never read.
	digests := filepath.Join(notes, "digests", "2026")
	write(t, filepath.Join(digests, "10-13-demo.org"), demoDigest)
	write(t, filepath.Join(outside, "demo.org"), "* SENTINEL-linked-demo\n")
	os.Symlink(filepath.Join(outside, "demo.org"), filepath.Join(digests, "10-14-demo.org"))
	write(t, filepath.Join(digests, "10-12-demo.org"), "* SENTINEL-older\n")
	write(t, filepath.Join(digests, "10-15-demo.org"), "* SENTINEL-tomorrow\n")
	write(t, filepath.Join(digests, "notes.org"), "* SENTINEL-digest-notes\n")
	write(t, filepath.Join(c.Dir, "notes.org"), "* SENTINEL-plans-dir-note\n")
	write(t, filepath.Join(notes, "notes", "meeting.org"), "* SENTINEL-notes\n")
	for _, name := range []string{"inbox.org", "diary.org", "refile.org"} {
		write(t, filepath.Join(notes, "org", name), "* TODO SENTINEL-org-"+name+"\n")
		write(t, filepath.Join(root, "org", name), "* TODO SENTINEL-org-"+name+"\n")
	}

	// mac's sync, on origin, then box's, then a change of box's not yet
	// synced.
	rel := func(p plans.Plan) []string {
		return []string{filepath.Join("agents", filepath.Base(p.File())), filepath.Join("agents", p.Name+".log.org")}
	}
	git(t, notes, nil, append([]string{"add", "--"}, rel(theirs)...)...)
	git(t, notes, append(operator, "GIT_COMMITTER_DATE="+theirsCommitted), "-c", "commit.gpgsign=false", "commit", "-q", "-m", "Sync plans from mac")
	git(t, notes, nil, "push", "-q", "origin", "main")
	if _, err := c.Sync(t.Context(), plans.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	under(t, file, "** Verification", "SENTINEL-after-sync\n")
	// Staged, so the next sync is blocked until it is committed or unstaged.
	git(t, notes, nil, "add", "--", file)
	return fakeGitHub(t), c, own, theirs
}

// The keys each document may hold, an array's elements' as "name[].key".
var allowed = map[string][]string{
	"plans": {"schema", "id", "title", "goal", "status", "host", "updated", "workstream",
		"steps", "steps[].id", "steps[].order", "steps[].title", "steps[].keyword", "steps[].ready",
		"decisions", "decisions[].id", "decisions[].question", "decisions[].answer",
		"questions", "questions[].id", "questions[].text", "questions[].priority", "questions[].context",
		"questions[].options", "questions[].options[].key", "questions[].options[].label",
		"questions[].options[].why", "questions[].options[].recommended",
		"followups", "followups[].id", "followups[].title"},
	"github": {"schema", "at", "stale", "mineTotal", "requestsTotal",
		"mine", "mine[].repo", "mine[].number", "mine[].title", "mine[].draft", "mine[].ci", "mine[].review",
		"mine[].unresolved", "mine[].parent", "mine[].recordExists", "mine[].recordFindings",
		"mine[].recordFindings[].state", "mine[].recordFindings[].count", "mine[].recordThreads", "mine[].recordUnanswered",
		"mine[].recordDrafted", "mine[].recordDiagrams", "mine[].recordDiagrams[].id", "mine[].recordDiagrams[].kind",
		"mine[].recordDiagrams[].source",
		"requests", "requests[].repo", "requests[].number", "requests[].title", "requests[].draft",
		"requests[].team", "requests[].requested", "requests[].head", "requests[].ci", "requests[].record",
		"requests[].parent", "requests[].recordExists", "requests[].recordFindings", "requests[].recordFindings[].state",
		"requests[].recordFindings[].count", "requests[].recordThreads", "requests[].recordUnanswered",
		"requests[].recordDrafted", "requests[].recordDiagrams", "requests[].recordDiagrams[].id",
		"requests[].recordDiagrams[].kind", "requests[].recordDiagrams[].source"},
	"meta": {"schema", "updated", "host", "repo", "pushed", "unsynced", "fetched", "failed", "staged"},
	"today": {"schema", "date", "digests", "digests[].kind", "digests[].text", "digests[].summary",
		"digests[].changes", "digests[].changes[].title", "digests[].changes[].repo", "digests[].changes[].number",
		"digests[].changes[].summary", "digests[].changes[].steps", "digests[].changes[].steps[].text",
		"digests[].changes[].steps[].command", "digests[].changes[].steps[].result", "digests[].changes[].diagrams",
		"digests[].changes[].diagrams[].caption", "digests[].changes[].diagrams[].source", "digests[].changes[].links",
		"digests[].changes[].links[].url", "digests[].changes[].links[].caption",
		"digests[].dropped", "digests[].dropped[].line", "digests[].dropped[].what", "digests[].dropped[].why"},
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// keys adds the path of every key of v under path to all, and to nonZero
// where its value is not the zero of its JSON type.
func keys(v any, path string, all, nonZero map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			p := join(path, k)
			all[p] = true
			switch c := child.(type) {
			case string:
				nonZero[p] = nonZero[p] || c != ""
			case float64:
				nonZero[p] = nonZero[p] || c != 0
			case bool:
				nonZero[p] = nonZero[p] || c
			case []any:
				nonZero[p] = nonZero[p] || len(c) > 0
			case map[string]any:
				nonZero[p] = nonZero[p] || len(c) > 0
			}
			keys(child, p, all, nonZero)
		}
	case []any:
		for _, child := range v {
			keys(child, path+"[]", all, nonZero)
		}
	}
}

// tagKeys adds the JSON key paths of type t under path, failing on a key
// that could be left out of a document, so that a field only a fixture
// leaves empty cannot hide from the sentinel test.
func tagKeys(t *testing.T, typ reflect.Type, path string, out map[string]bool) {
	t.Helper()
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || opts != "" {
			t.Errorf("%s.%s: JSON tag %q, want a plain name", typ, f.Name, f.Tag.Get("json"))
			continue
		}
		p := join(path, name)
		out[p] = true
		switch ft := f.Type; ft.Kind() {
		case reflect.Slice:
			if ft.Elem().Kind() == reflect.Struct {
				tagKeys(t, ft.Elem(), p+"[]", out)
			} else {
				t.Errorf("%s.%s: a slice of %s", typ, f.Name, ft.Elem())
			}
		case reflect.Struct, reflect.Map, reflect.Interface, reflect.Pointer:
			t.Errorf("%s.%s: %s, which the allowlist cannot pin", typ, f.Name, ft)
		}
	}
}

// Every document type's JSON keys are the allowlist, each always written.
func TestDocumentTypes(t *testing.T) {
	t.Parallel()
	for collection, typ := range map[string]reflect.Type{"plans": reflect.TypeFor[Plan](),
		"github": reflect.TypeFor[GitHub](), "meta": reflect.TypeFor[Sync](), "today": reflect.TypeFor[Today]()} {
		got := map[string]bool{}
		tagKeys(t, typ, "", got)
		if want := allowed[collection]; !reflect.DeepEqual(slices.Sorted(maps.Keys(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: keys %v, want %v", collection, slices.Sorted(maps.Keys(got)), want)
		}
	}
}

// What leaves the host is the allowlist and nothing else: every document's
// keys are exactly the allowed ones, each set somewhere in the fixture,
// and no text outside the exported plan fields, nor a secret or a
// formatting character within them, reaches any document.
func TestSentinel(t *testing.T) {
	t.Parallel()
	ctx, c, own, theirs := fixture(t)
	out := filepath.Join(t.TempDir(), "out")
	cache := filepath.Join(t.TempDir(), "github.json")
	if _, err := Collect(ctx, c, cache, day); err != nil {
		t.Fatal(err)
	}
	// A plan whose log is gone is counted, never exported.
	broken, err := c.New(t.Context(), plans.NewOptions{Title: "SENTINEL-broken", Slug: "broken"}, day)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(strings.TrimSuffix(broken.Plan, ".org")+".log.org", filepath.Join(t.TempDir(), "log.org"))
	// The fetch fails after the cache's minute, so GitHub's part is stale.
	e, err := Collect(failingGitHub(ctx), c, cache, day.Add(2*time.Minute))
	if err == nil || !strings.Contains(err.Error(), "fake gh: down") {
		t.Fatalf("a failed fetch: %v", err)
	}
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	var files []string
	got, nonZero := map[string]map[string]bool{}, map[string]map[string]bool{}
	filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(out, path)
		files = append(files, rel)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"sentinel", "ghp_", "\u202e", "\u200b"} {
			if strings.Contains(strings.ToLower(string(data)), s) {
				t.Errorf("%s holds %q:\n%s", rel, s, data)
			}
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		collection := strings.Split(rel, string(filepath.Separator))[0]
		if got[collection] == nil {
			got[collection], nonZero[collection] = map[string]bool{}, map[string]bool{}
		}
		keys(doc, "", got[collection], nonZero[collection])
		return nil
	})
	for collection, list := range allowed {
		want := slices.Sorted(slices.Values(list))
		if g := slices.Sorted(maps.Keys(got[collection])); !slices.Equal(g, want) {
			t.Errorf("%s: keys %v, want %v", collection, g, want)
		}
		var zero []string
		for _, k := range want {
			if !nonZero[collection][k] {
				zero = append(zero, k)
			}
		}
		if len(zero) > 0 {
			t.Errorf("%s: the fixture never sets %v", collection, zero)
		}
	}
	wantFiles := []string{"github/status.json", "meta/sync.json", "today/digest.json", "plans/" + own.Name + ".json", "plans/" + theirs.Name + ".json"}
	slices.Sort(files)
	slices.Sort(wantFiles)
	if !slices.Equal(files, wantFiles) {
		t.Errorf("files %q, want %q", files, wantFiles)
	}
}

// The exported values: plan text redacted and stripped of formatting
// characters, steps only from Steps sections with their log's keyword and
// readiness, questions as options with the recommendation first, answers
// from ANSWER or the LOGBOOK alone, times with their zone, and GitHub's
// keys, titles and states.
func TestExport(t *testing.T) {
	t.Parallel()
	ctx, c, own, theirs := fixture(t)
	ws, err := c.Workstreams()
	if err != nil || len(ws) != 1 {
		t.Fatalf("workstreams %+v, %v", ws, err)
	}
	before, _ := os.ReadFile(ws[0].File)
	e, err := Collect(ctx, c, filepath.Join(t.TempDir(), "github.json"), day)
	if err != nil {
		t.Fatal(err)
	}
	// The export computes each plan's workstream and writes nothing into it.
	if after, _ := os.ReadFile(ws[0].File); string(after) != string(before) {
		t.Errorf("the export wrote the workstream:\n%s", after)
	}
	if len(e.Plans) != 2 || e.Plans[0].ID != theirs.Name || e.Plans[1].ID != own.Name {
		t.Fatalf("plans %+v", e.Plans)
	}
	got := e.Plans[1]
	want := Plan{Schema: agentplans.Schema, ID: own.Name, Title: "Rotate [REDACTED GitHub token]", Goal: "Run the loop. password=[REDACTED]",
		Status: "planning", Host: "box", Updated: day.Format(time.RFC3339), Workstream: "Agent tooling [REDACTED GitHub token]",
		Steps: []Step{{ID: "S1", Order: 0, Title: "Write the loop", Keyword: "STARTED", Ready: true},
			{ID: "S2", Order: 1, Title: "Test the loop", Keyword: "TODO"},
			{ID: "P1.S1", Order: 2, Title: "Part step", Keyword: "TODO", Ready: true}},
		Decisions: []Decision{{ID: "Q9", Question: "Settled in Emacs?", Answer: "yes, in Emacs"},
			{ID: "Q2", Question: "Which name?", Answer: "loop, as recommended"}},
		Questions: []Question{{ID: "Q1", Text: "Keep the flag?", Priority: "A", Context: "Nothing reads it.",
			Options: []Option{{Key: "A", Label: "no, drop it", Recommended: true}, {Key: "B", Label: "keep it", Why: "costs a flag"},
				{Key: "C", Label: "rename it"}}}},
		Followups: []Followup{{ID: "F1", Title: "Cache the parse"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("own plan\n%+v, want\n%+v", got, want)
	}
	if p := e.Plans[0]; p.Host != "mac" || p.Title != "Their plan" || p.Goal != "Their goal." || p.Workstream != "" || len(p.Steps) != 0 ||
		p.Updated != theirsCommitted || p.Followups == nil || len(p.Followups) != 0 {
		t.Errorf("their plan %+v", p)
	}
	if s := e.Sync; s.Host != "box" || !s.Repo || !s.Unsynced || !s.Staged || s.Pushed == "" || s.Fetched == "" ||
		s.Updated != day.Format(time.RFC3339) {
		t.Errorf("sync %+v", s)
	}
	g := e.GitHub
	// A diagram's labels redacted and cleaned, its title left out.
	source := "flowchart LR\n    N1[\"Load\"]\n    N2[\"Use REDACTED GitHub token\"]\n    N1 -->|\"calls\"| N2\n"
	none := func(p *PR) { p.RecordFindings, p.RecordDiagrams = []FindingCount{}, []ReviewDiagram{} }
	noneReq := func(r *Request) { r.RecordFindings, r.RecordDiagrams = []FindingCount{}, []ReviewDiagram{} }
	wantMine := []PR{{Repo: "o/r", Number: 7, Title: "Add the loop [REDACTED GitHub token]", Draft: true, CI: "success",
		Review: "approved", Unresolved: 1, RecordExists: true, RecordFindings: []FindingCount{{State: "FIX", Count: 1}},
		RecordThreads: 2, RecordUnanswered: 1, RecordDrafted: 1,
		RecordDiagrams: []ReviewDiagram{{ID: "D2", Kind: "component", Source: source}}},
		{Repo: "o/r", Number: 8, Title: "Test the loop", CI: "none", Review: "none", Parent: 7}}
	none(&wantMine[1])
	wantRequests := []Request{{Repo: "p/q", Number: 3, Title: "Fix the parser", Draft: true, Team: true,
		Requested: "2026-10-13T09:00:00Z", Head: head, CI: "failure", Record: "yes", RecordExists: true,
		RecordFindings: []FindingCount{{State: "OPEN", Count: 1}, {State: "REBUT", Count: 1}},
		RecordThreads:  2, RecordUnanswered: 1, RecordDrafted: 1,
		RecordDiagrams: []ReviewDiagram{{ID: "D1", Kind: "component", Source: source}}},
		{Repo: "p/q", Number: 4, Title: "Test the parser", Team: true, Requested: "2026-10-09T09:00:00Z", Head: head2,
			CI: "none", Record: "no", Parent: 3}}
	noneReq(&wantRequests[1])
	if g.Schema != agentplans.Schema || g.At != day.Format(time.RFC3339) || g.Stale || !reflect.DeepEqual(g.Mine, wantMine) ||
		!reflect.DeepEqual(g.Requests, wantRequests) || g.MineTotal != 2 || g.RequestsTotal != 2 {
		t.Errorf("github %+v", g)
	}
	loop := Change{Title: "Ship the loop", Repo: "o/r", Number: 7, Summary: "The loop runs.\n\nrecording and the old page.",
		Steps:    []DemoStep{{Text: "Run it:", Command: "loop [REDACTED GitHub token]", Result: "done"}},
		Diagrams: []DigestDiagram{{Caption: "The loop", Source: "flowchart LR\n    N1[\"loop\"]\n    N2[\"done\"]\n    N1 -->|\"ends\"| N2\n"}},
		Links:    []DigestLink{{URL: "https://github.com/user-attachments/assets/1", Caption: "recording"}}}
	wantToday := Today{Schema: agentplans.Schema, Date: "2026-10-13", Digests: []Digest{{Kind: "demo",
		Text:    strings.TrimSpace(strings.Replace(demoDigest, fakeToken, "[REDACTED GitHub token]", 1)),
		Summary: "The week of the loop.", Changes: []Change{loop}, Dropped: []Dropped{{24, "link", "not an https URL"}}}}}
	if !reflect.DeepEqual(e.Today, wantToday) {
		t.Errorf("today %+v, want %+v", e.Today, wantToday)
	}
}

// Today holds the newest day's demo digest of the last week, and nothing
// where none is that recent or the directory is a link.
func TestToday(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	c := plans.Config{Dir: filepath.Join(repo, "agents"), Host: "box"}
	digests := filepath.Join(repo, "digests", "2026")
	for name, body := range map[string]string{"10-09-demo.org": "demo", "10-02-demo.org": "too old"} {
		write(t, filepath.Join(digests, name), body)
	}
	got, err := TodayOf(c, day)
	want := Today{Schema: agentplans.Schema, Date: "2026-10-09", Digests: []Digest{{Kind: "demo", Text: "demo",
		Changes: []Change{}, Dropped: []Dropped{}}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("today %+v (%v), want %+v", got, err, want)
	}
	if got, err := TodayOf(c, day.AddDate(0, 0, 8)); err != nil || got.Date != "" || len(got.Digests) != 0 {
		t.Errorf("a week later: %+v (%v)", got, err)
	}
	moved := filepath.Join(t.TempDir(), "digests")
	os.Rename(filepath.Join(repo, "digests"), moved)
	os.Symlink(moved, filepath.Join(repo, "digests"))
	if got, err := TodayOf(c, day); err != nil || len(got.Digests) != 0 {
		t.Errorf("through a link: %+v (%v)", got, err)
	}
}

// A digest that cannot be read is an error, and Write keeps the last good
// today/digest rather than putting an empty one over it.
func TestTodayKept(t *testing.T) {
	t.Parallel()
	ctx := fakeGitHub(t)
	repo := t.TempDir()
	c := plans.Config{Dir: filepath.Join(repo, "agents"), Host: "box"}
	digest := filepath.Join(repo, "digests", "2026", "10-14-demo.org")
	write(t, digest, "* Yesterday\n- Shipped.\n")
	out := t.TempDir()
	e, _ := Collect(ctx, c, filepath.Join(t.TempDir(), "github.json"), day)
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(out, "today", "digest.json")
	good, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(good), "Shipped") {
		t.Fatalf("the first digest: %s (%v)", good, err)
	}
	os.Chmod(digest, 0)
	defer os.Chmod(digest, 0o644)
	e, err = Collect(ctx, c, filepath.Join(t.TempDir(), "github.json"), day)
	if err == nil || !e.TodayFailed {
		t.Fatalf("an unreadable digest: failed %v, %v", e.TodayFailed, err)
	}
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	if kept, _ := os.ReadFile(file); string(kept) != string(good) {
		t.Errorf("today/digest replaced: %s", kept)
	}
}

// A plan that cannot be read, or whose ID is longer than a document ID may
// be, is named in the error and never exported, and its document is kept;
// one that is gone, or halted now, loses its document. Where the plans
// directory cannot be listed, no document is removed.
func TestFailures(t *testing.T) {
	t.Parallel()
	ctx := fakeGitHub(t)
	c := plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
	newPlan := func(slug, status string) plans.Plan {
		t.Helper()
		made, err := c.New(t.Context(), plans.NewOptions{Title: "Plan " + slug, Slug: slug, Status: status}, day)
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	kept, gone, halting := newPlan("kept", ""), newPlan("gone", ""), newPlan("halting", "")
	out := t.TempDir()
	e, err := Collect(ctx, c, filepath.Join(t.TempDir(), "github.json"), day)
	if err != nil || len(e.Plans) != 3 {
		t.Fatalf("first export: %d plans, %v", len(e.Plans), err)
	}
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	doc := func(p plans.Plan) string { return filepath.Join(out, "plans", p.Name+".json") }

	os.Rename(filepath.Join(c.Dir, kept.Name+".log.org"), filepath.Join(c.Dir, "elsewhere"))
	for _, f := range []string{gone.File(), filepath.Join(c.Dir, gone.Name+".log.org")} {
		os.Remove(f)
	}
	data, _ := os.ReadFile(halting.File())
	os.WriteFile(halting.File(), []byte(strings.Replace(string(data), ":STATUS: planning", ":STATUS: halted", 1)), 0o644)
	long := newPlan(strings.Repeat("a", 200), "")
	e, err = Collect(ctx, c, filepath.Join(t.TempDir(), "github.json"), day)
	if err == nil || !strings.Contains(err.Error(), kept.Name) || !strings.Contains(err.Error(), long.Name) {
		t.Errorf("the error does not name the failed plans: %v", err)
	}
	if len(e.Plans) != 0 || e.Sync.Failed != 2 {
		t.Errorf("exported %+v, %d failed", e.Plans, e.Sync.Failed)
	}
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[plans.Plan]bool{kept: true, gone: false, halting: false, long: false} {
		if _, err := os.Stat(doc(p)); (err == nil) != want {
			t.Errorf("%s's document: kept %v, want %v", p.Name, err == nil, want)
		}
	}

	// A plans directory that cannot be listed removes nothing.
	os.WriteFile(doc(gone), []byte("{}"), 0o600)
	os.Chmod(c.Dir, 0)
	defer os.Chmod(c.Dir, 0o755)
	e, err = Collect(ctx, c, filepath.Join(t.TempDir(), "github.json"), day)
	if err == nil {
		t.Error("an unreadable plans directory is no error")
	}
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	for _, p := range []plans.Plan{kept, gone} {
		if _, err := os.Stat(doc(p)); err != nil {
			t.Errorf("%s's document was removed: %v", p.Name, err)
		}
	}
}

// A plan whose work was carried on leaves the page as a halted one does,
// and the plan it went to is there in its place.
func TestCarried(t *testing.T) {
	c := plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
	made, err := c.New(t.Context(), plans.NewOptions{Title: "Add the loop", Slug: "loop"}, day)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Open(made.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.AddEntry(plans.EntryOptions{Section: "Steps", Title: "Write the loop"}, day); err != nil {
		t.Fatal(err)
	}
	carried, err := c.Carry(t.Context(), p.File(), plans.CarryOptions{}, day.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ps, _, err := Plans(t.Context(), c, day)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, plan := range ps {
		ids = append(ids, plan.ID)
	}
	if strings.Join(ids, " ") != carried.ID {
		t.Errorf("exported %v, want %s alone", ids, carried.ID)
	}
}

// Long text is cut to its cap in runes, lists to theirs, and a plan
// filled past every cap with the widest characters stays within maxDoc.
func TestCaps(t *testing.T) {
	t.Parallel()
	c := plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
	wide := func(n int) string { return strings.Repeat("😀", n) }
	made, err := c.New(t.Context(), plans.NewOptions{Title: wide(300), Slug: "long", Goal: wide(2500)}, day)
	if err != nil {
		t.Fatal(err)
	}
	var steps strings.Builder
	for i := 1; i <= maxSteps+20; i++ {
		fmt.Fprintf(&steps, "*** TODO %s\n:PROPERTIES:\n:ID: S%d\n:END:\n", wide(300), i)
	}
	under(t, made.Plan, "** Steps", steps.String())
	p, _ := c.Open(made.Plan)
	var alternatives []string
	for range maxOptions + 4 {
		alternatives = append(alternatives, wide(300)+" :: "+wide(700))
	}
	for i := range maxQuestions + 5 {
		if _, err := p.Ask(plans.AskOptions{Question: wide(700), Recommendation: wide(300), Context: wide(2500),
			Alternatives: alternatives}, day); err != nil {
			t.Fatal(err)
		}
		if i < maxDecisions+5 {
			if _, err := p.Ask(plans.AskOptions{Question: wide(700), Recommendation: "x", Answer: wide(1500)}, day); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range maxDecisions + 5 - (maxQuestions + 5) {
		if _, err := p.Ask(plans.AskOptions{Question: wide(700), Recommendation: "x", Answer: wide(1500)}, day); err != nil {
			t.Fatal(err)
		}
	}
	for range maxFollowups + 5 {
		if _, err := p.Followup(plans.FollowupOptions{Title: wide(300), FoundIn: "S1"}, day); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := Plans(t.Context(), c, day)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	plan := got[0]
	if len(plan.Followups) != maxFollowups || len([]rune(plan.Followups[0].Title)) != 200 {
		t.Errorf("follow-ups not capped: %+v", plan.Followups)
	}
	q := plan.Questions[0]
	runes := func(s string) int { return len([]rune(s)) }
	if runes(plan.Title) != 200 || runes(plan.Goal) != 2000 || runes(plan.Steps[0].Title) != 200 ||
		runes(q.Text) != 500 || runes(q.Context) != 2000 || runes(q.Options[0].Label) != 200 ||
		runes(q.Options[1].Why) != 500 || runes(plan.Decisions[0].Question) != 500 || runes(plan.Decisions[0].Answer) != 1000 {
		t.Errorf("not capped: title %d, goal %d, step %d, question %d, context %d, label %d, why %d, decision %d, answer %d",
			runes(plan.Title), runes(plan.Goal), runes(plan.Steps[0].Title), runes(q.Text), runes(q.Context),
			runes(q.Options[0].Label), runes(q.Options[1].Why), runes(plan.Decisions[0].Question), runes(plan.Decisions[0].Answer))
	}
	if len(plan.Steps) != maxSteps || len(plan.Questions) != maxQuestions || len(q.Options) != maxOptions ||
		len(plan.Decisions) != maxDecisions {
		t.Errorf("lists not capped: %d steps, %d questions, %d options, %d decisions",
			len(plan.Steps), len(plan.Questions), len(q.Options), len(plan.Decisions))
	}
	out := t.TempDir()
	if err := Write(out, Export{Plans: got, Listed: true}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(out, "plans", plan.ID+".json"))
	if err != nil || info.Size() > maxDoc {
		t.Errorf("document of %v bytes, over %d (%v)", info.Size(), maxDoc, err)
	}
}

// Write replaces the plans it wrote before with the ones exported now, and
// leaves every other file in the directory alone; it writes into no
// collection directory that is a link.
func TestWrite(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	write(t, filepath.Join(out, "plans", "2026-01-01-old.box.json"), "{}")
	write(t, filepath.Join(out, "answers", "x.json"), `{"choice": "A"}`)
	e := Export{Plans: []Plan{{ID: "2026-10-14-new.box", Steps: []Step{}, Decisions: []Decision{}, Questions: []Question{}}},
		Listed: true}
	if err := Write(out, e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "plans", "2026-01-01-old.box.json")); err == nil {
		t.Error("the old plan's document is still there")
	}
	for _, f := range []string{"plans/2026-10-14-new.box.json", "answers/x.json", "github/status.json", "meta/sync.json"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	var doc map[string]any
	data, _ := os.ReadFile(filepath.Join(out, "plans", "2026-10-14-new.box.json"))
	if err := json.Unmarshal(data, &doc); err != nil || doc["id"] != "2026-10-14-new.box" {
		t.Errorf("document %s: %v", data, err)
	}

	// With no plans, into a new directory.
	if err := Write(filepath.Join(t.TempDir(), "out"), Export{Listed: true}); err != nil {
		t.Errorf("with no plans: %v", err)
	}

	for _, collection := range []string{"plans", "github", "meta"} {
		linked, elsewhere := t.TempDir(), t.TempDir()
		os.Symlink(elsewhere, filepath.Join(linked, collection))
		if err := Write(linked, e); err == nil {
			t.Errorf("wrote through %s, a link", collection)
		}
		if entries, _ := os.ReadDir(elsewhere); len(entries) > 0 {
			t.Errorf("wrote %d files through %s, a link", len(entries), collection)
		}
	}
}
