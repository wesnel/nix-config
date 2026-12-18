package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/record"
)

type fakeComment struct{ login, typ string }

type fakeThread struct {
	pr          int
	author      string // the PR's
	state       string
	resolved    bool
	pending     bool
	pendingLast bool
	path        string
	comments    []fakeComment
	// failPage makes every page of comments after the first fail.
	failPage bool
}

func (t *fakeThread) last() string { return t.comments[len(t.comments)-1].login }

// fakeGitHub answers the GraphQL that listing, replying to and resolving
// review threads make, for the viewer "me" in o/r, giving each thread's
// comments 100 to a page as GitHub does.
type fakeGitHub struct {
	draft     *fakePendingReview
	requests  int
	threads   map[string]*fakeThread
	replies   map[string]string
	resolved  []string
	failReply string
	// ctx carries the Env the loop runs in: its config, its review
	// records' directory, and no loop mode; and git aimed at repo, the
	// checkout.
	ctx  context.Context
	repo *checkout
}

// in is f's context in loop mode mode.
func (f *fakeGitHub) in(mode string) context.Context { return withEnv(f.ctx, SessionEnv+"="+mode) }

// withEnv is ctx with vars set on its Env.
func withEnv(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

// commentPage is the page of t's comments from start.
func commentPageOf(id string, t *fakeThread, start int) any {
	end := min(start+100, len(t.comments))
	nodes := []any{}
	for i, c := range t.comments[start:end] {
		nodes = append(nodes, map[string]any{"author": map[string]any{"login": c.login, "__typename": c.typ},
			"body": fmt.Sprintf("comment %d", start+i), "url": "https://x/" + id, "createdAt": "2026-10-20T10:00:00Z",
			"state": map[bool]string{true: "PENDING", false: "SUBMITTED"}[t.pending || (t.pendingLast && start+i == len(t.comments)-1)]})
	}
	return map[string]any{"totalCount": len(t.comments), "nodes": nodes,
		"pageInfo": map[string]any{"hasNextPage": end < len(t.comments), "endCursor": strconv.Itoa(end)}}
}

func (f *fakeGitHub) graphQL(_ context.Context, query string, vars map[string]any, out any) error {
	f.requests++
	if f.draft != nil && (strings.Contains(query, "mutation") || strings.Contains(query, "reviews(states: PENDING")) {
		return f.draft.graphQL(query, vars, out)
	}
	var data any
	switch {
	case strings.Contains(query, "reviewThreads(first: 100"):
		nodes := []any{}
		for id, t := range f.threads {
			if t.pr == vars["number"] {
				nodes = append(nodes, map[string]any{"id": id})
			}
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviewThreads": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}}}
	case strings.Contains(query, "viewer { login }"):
		data = map[string]any{"viewer": map[string]any{"login": "me"},
			"repository": map[string]any{"id": "R", "nameWithOwner": "o/r", "defaultBranchRef": map[string]any{"name": "main"}}}
	case strings.Contains(query, "addPullRequestReviewThreadReply"):
		input := vars["input"].(map[string]any)
		id := input["pullRequestReviewThreadId"].(string)
		if id == f.failReply {
			return errors.New("GraphQL: something broke")
		}
		f.replies[id] = input["body"].(string)
		f.threads[id].comments = append(f.threads[id].comments, fakeComment{"me", "User"})
		data = map[string]any{"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]any{"url": "https://x/" + id}}}
	case strings.Contains(query, "resolveReviewThread"):
		id := vars["id"].(string)
		f.resolved = append(f.resolved, id)
		f.threads[id].resolved = true
	case strings.Contains(query, "reviewThreads(first: 50"):
		var ids []string
		for id, t := range f.threads {
			if t.pr == vars["number"].(int) {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		nodes := []any{}
		for _, id := range ids {
			t := f.threads[id]
			nodes = append(nodes, map[string]any{"id": id, "isResolved": t.resolved, "path": t.path, "line": 3,
				"comments": commentPageOf(id, t, 0)})
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviewThreads": map[string]any{
			"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false}}}}}
	case strings.Contains(query, "node(id: $id)"):
		id := vars["id"].(string)
		t := f.threads[id]
		if t == nil {
			return errors.New("GraphQL: Could not resolve to a node with the global id of '" + id + "'")
		}
		if after, ok := vars["after"].(string); ok {
			if t.failPage {
				return errors.New("GraphQL: something broke")
			}
			start, _ := strconv.Atoi(after)
			data = map[string]any{"node": map[string]any{"comments": commentPageOf(id, t, start)}}
			break
		}
		data = map[string]any{"node": map[string]any{
			"isResolved": t.resolved,
			"pullRequest": map[string]any{"number": t.pr, "state": t.state,
				"author": map[string]any{"login": t.author}, "repository": map[string]any{"nameWithOwner": "o/r"}},
			"comments": commentPageOf(id, t, 0)}}
	default:
		return errors.New("unexpected query: " + query)
	}
	if out == nil {
		return nil
	}
	encoded, _ := json.Marshal(data)
	return json.Unmarshal(encoded, out)
}

var (
	copilot = fakeComment{"copilot-pull-request-reviewer", "Bot"}
	me      = fakeComment{"me", "User"}
	josh    = fakeComment{"josh", "User"}
)

// fakeRepo makes a repository for o/r with one configured bot, copilot, and
// threads on PR 1 and PR 2, both by "me", and a context in no loop mode,
// with review records kept in a directory of the test's own, and git aimed
// at the repository.
func fakeRepo(t *testing.T) *fakeGitHub {
	t.Helper()
	repo := newCheckout(t, "main")
	repo.remote("origin", "https://github.com/o/r.git")

	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, []byte(`{"bots": {"copilot": {"login": "^copilot", "request": {"reviewer": "@copilot"}}}}`), 0o644)
	ctx := withEnv(inRepo(t, repo), SessionEnv+"=", "XDG_STATE_HOME="+t.TempDir(), "PR_LOOP_CONFIG="+config)

	long := []fakeComment{copilot}
	for i := 1; i < 150; i++ {
		long = append(long, []fakeComment{copilot, me}[i%2])
	}
	mixed := append([]fakeComment{}, long...)
	mixed[120] = josh
	f := &fakeGitHub{repo: repo, replies: map[string]string{}, threads: map[string]*fakeThread{
		"bot1":      {pr: 1, author: "me", state: "OPEN", path: "a.go", comments: []fakeComment{copilot}},
		"answered1": {pr: 1, author: "me", state: "OPEN", path: "a.go", comments: []fakeComment{copilot, me}},
		"human1":    {pr: 1, author: "me", state: "OPEN", path: "b.go", comments: []fakeComment{josh}},
		"joined1":   {pr: 1, author: "me", state: "OPEN", path: "a.go", comments: []fakeComment{copilot, me, josh}},
		"posed1":    {pr: 1, author: "me", state: "OPEN", path: "a.go", comments: []fakeComment{{"copilot-impostor", "User"}}},
		"long1":     {pr: 1, author: "me", state: "OPEN", path: "c.go", comments: long},
		"longmix1":  {pr: 1, author: "me", state: "OPEN", path: "c.go", comments: mixed},
		"broken5":   {pr: 5, author: "me", state: "OPEN", path: "c.go", comments: long, failPage: true},
		"bot2":      {pr: 2, author: "me", state: "OPEN", path: "d.go", comments: []fakeComment{copilot}},
		"done2":     {pr: 2, author: "me", state: "OPEN", path: "d.go", comments: []fakeComment{copilot, me}, resolved: true},
		"human2":    {pr: 2, author: "me", state: "OPEN", path: "d.go", comments: []fakeComment{josh}},
		"theirs":    {pr: 3, author: "josh", state: "OPEN", comments: []fakeComment{copilot}},
		"closed":    {pr: 4, author: "me", state: "MERGED", comments: []fakeComment{copilot}},
	}}
	f.ctx = withOutside(ctx, outside{graphQL: f.graphQL})
	return f
}

func refused(err error) bool {
	var r Refusal
	return errors.As(err, &r)
}

func TestReply(t *testing.T) {
	t.Parallel()
	for _, pendingOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("pending target/%t", pendingOnly), func(t *testing.T) {
			t.Parallel()
			f := fakeRepo(t)
			thread := f.threads["bot1"]
			if pendingOnly {
				thread.comments = []fakeComment{{"me", "User"}}
				thread.pending = true
			} else {
				thread.comments = append(thread.comments, fakeComment{"me", "User"})
				thread.pendingLast = true
			}
			if _, err := Reply(f.in("1"), "bot1", "Immediate reply"); !refused(err) {
				t.Errorf("Reply accepted pending target: %v", err)
			}
			if _, err := ReplyAll(f.in("1"), []PlannedReply{{Thread: "bot1", Outcome: "fix", Body: "Immediate reply", Resolve: true}}, 1); !refused(err) {
				t.Errorf("ReplyAll accepted pending target: %v", err)
			}
			if len(f.replies)+len(f.resolved) != 0 {
				t.Errorf("mutated pending thread: %v %v", f.replies, f.resolved)
			}
		})
	}
	t.Run("loop session without push permission", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		_, err := Reply(withEnv(f.ctx, "PR_LOOP_SESSION=1", "PR_LOOP_PUSH=0"), "bot1", "Checked.")
		if err != nil || f.replies["bot1"] != "Checked." {
			t.Fatalf("reply in loop: %v, %v", err, f.replies)
		}
	})
	t.Run("outside a review loop", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"", "0"} {
			f := fakeRepo(t)
			if _, err := Reply(f.in(mode), "bot1", "x"); !refused(err) || !strings.Contains(err.Error(), "review-loop --harness claude|codex [--push]") {
				t.Errorf("mode %q: %v", mode, err)
			}
			if len(f.replies) != 0 {
				t.Errorf("mode %q posted %v", mode, f.replies)
			}
		}
	})

	for _, id := range []string{"bot1", "answered1", "long1", "bot2"} {
		t.Run("reply/"+id, func(t *testing.T) {
			t.Parallel()
			f := fakeRepo(t)
			if _, err := Reply(f.in("1"), id, "done"); err != nil || f.replies[id] != "done" {
				t.Errorf("reply to %s: %v", id, err)
			}
		})
	}

	// A person's comment anywhere in a thread, the 121st of 150 included,
	// makes it the operator's; so does a login that only looks like a bot's.
	for _, id := range []string{"human1", "joined1", "posed1", "longmix1", "theirs", "closed"} {
		t.Run("refused/"+id, func(t *testing.T) {
			t.Parallel()
			f := fakeRepo(t)
			ctx := f.in("1")
			if _, err := Reply(ctx, id, "x"); !refused(err) {
				t.Errorf("reply to %s: %v", id, err)
			}
			if _, err := Resolve(ctx, id); !refused(err) {
				t.Errorf("resolve %s: %v", id, err)
			}
			if len(f.replies)+len(f.resolved) != 0 {
				t.Errorf("wrote %v %v", f.replies, f.resolved)
			}
		})
	}

	t.Run("a page that fails", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		ctx := f.in("1")
		if _, err := Reply(ctx, "broken5", "x"); err == nil || len(f.replies) != 0 {
			t.Errorf("a thread read in part was answered: %v", err)
		}
		if _, err := Threads(ctx, 5, false); err == nil {
			t.Error("a thread read in part was listed")
		}
	})

	t.Run("resolve", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		ctx := f.in("1")
		if _, err := Resolve(ctx, "bot1"); !refused(err) {
			t.Errorf("resolved a thread whose last comment is the bot's: %v", err)
		}
		if _, err := Reply(ctx, "bot1", "done"); err != nil {
			t.Fatal(err)
		}
		if _, err := Resolve(ctx, "bot1"); err != nil || strings.Join(f.resolved, ",") != "bot1" {
			t.Errorf("resolving after a reply: %v, %v", err, f.resolved)
		}
	})

	t.Run("missing thread", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		if _, err := Reply(f.in("1"), "missing", "x"); err == nil {
			t.Error("replied to a thread that does not exist")
		}
	})

	t.Run("empty reply", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		if _, err := Reply(f.in("1"), "bot1", " \n"); !refused(err) {
			t.Errorf("empty reply: %v", err)
		}
	})
}

func TestThreads(t *testing.T) {
	t.Run("pending reply is not published", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		f.threads["bot1"].comments = append(f.threads["bot1"].comments, me)
		f.threads["bot1"].pendingLast = true
		if _, err := Resolve(f.ctx, "bot1"); !refused(err) || len(f.resolved) != 0 {
			t.Fatalf("pending reply resolved: %v", err)
		}
		f.threads["human2"].comments = append(f.threads["human2"].comments, me)
		f.threads["human2"].pendingLast = true
		out, err := Threads(f.ctx, 2, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, thread := range out.([]Thread) {
			if thread.ID == "human2" {
				t.Fatal("pending reply offered for another answer")
			}
		}
	})
	t.Run("refresh preserves legacy draft", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		path, err := record.PRFile(env.From(f.ctx), "o", "r", 12)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile("../record/testdata/pr.golden.org")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		f.threads["PRRT_kwDOAbc003"] = &fakeThread{pr: 12, author: "me", state: "OPEN", comments: []fakeComment{josh}}
		if _, err := RefreshThreads(f.ctx, "o/r", 12); err != nil {
			t.Fatal(err)
		}
		data, err = os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "Nothing calls it:") || !strings.Contains(string(data), "Describe the cache") {
			t.Fatalf("legacy draft lost: %s (%v)", data, err)
		}
	})
	t.Run("pending review is labelled and excluded", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		f.threads["pending"] = &fakeThread{pr: 9, author: "me", state: "OPEN", pending: true, comments: []fakeComment{me}}
		listed, err := Threads(f.ctx, 9, true)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(listed)
		if err != nil || !strings.Contains(string(data), `"pending":true`) {
			t.Fatalf("pending review not labelled: %s (%v)", data, err)
		}
		listed, err = Threads(f.ctx, 9, false)
		if err != nil || len(listed.([]Thread)) != 0 {
			t.Fatalf("pending review offered for answering: %+v (%v)", listed, err)
		}
	})
	t.Parallel()
	f := fakeRepo(t)
	got, err := Threads(f.ctx, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	listed := got.([]Thread)
	if len(listed) != 2 || listed[0].ID != "bot2" || listed[0].Reviewer != "copilot" || listed[1].Reviewer != "human" ||
		listed[0].Comments[0].Type != "Bot" {
		t.Errorf("listed %+v", listed)
	}
	path, _ := record.PRFile(env.From(f.ctx), "o", "r", 2)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspection created a review record: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	const untouched = "not a review record\n"
	if err := os.WriteFile(path, []byte(untouched), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Threads(f.ctx, 2, true); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != untouched {
		t.Fatalf("inspection changed an existing record: %q, %v", body, err)
	}
}

func TestRefreshThreads(t *testing.T) {
	f := fakeRepo(t)
	if _, err := RefreshThreads(f.ctx, "o/r", 2); err != nil {
		t.Fatal(err)
	}
	path, _ := record.PRFile(env.From(f.ctx), "o", "r", 2)
	if _, err := RefreshThreads(f.ctx, "o/r", 2); err != nil {
		t.Fatal(err)
	}
	p, err := record.ReadPR(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Threads) != 3 || p.Threads[1].ID != "done2" || !p.Threads[1].Resolved || p.Threads[1].Comments[1].Author != "me" ||
		p.Threads[0].Comments[0].Type != "Bot" || p.Threads[0].Line != 3 || p.Threads[0].Path != "d.go" {
		t.Errorf("record %+v", p.Threads)
	}

	t.Run("every comment of a long thread", func(t *testing.T) {
		t.Parallel()
		f := fakeRepo(t)
		listed, err := Threads(f.ctx, 1, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, th := range listed.([]Thread) {
			if th.ID == "long1" && len(th.Comments) != 150 {
				t.Errorf("long1 has %d comments, want 150", len(th.Comments))
			}
		}
	})
}
