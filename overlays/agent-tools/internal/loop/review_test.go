package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"text/scanner"
)

type fakeReviewThread struct {
	resolved    bool
	pending     bool
	first, last string // the authors of its first and last comments
}

// fakeSubmitted is a review submitted on PR 1.
type fakeSubmitted struct{ login, commit, at string }

// fakeIssueComment is a top-level comment on PR 1.
type fakeIssueComment struct {
	id          int64
	login, body string
	at          string
}

// fakeReview adds to fakeCI the GraphQL that status and request make: the
// open PRs' search, PR 1's reviews and top-level comments, and its review
// threads two to a page; and the REST calls that post and delete top-level
// comments.
type fakeReview struct {
	*fakeCI
	threads   []fakeReviewThread
	reviews   []fakeSubmitted
	comments  []fakeIssueComment
	requested []string
	posted    []string
	deleted   []int64
	// ctx carries the Env request runs in: a review loop with the
	// test's bots configured.
	ctx context.Context
}

func (f *fakeReview) graphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	var data any
	switch {
	case strings.Contains(query, "search(query"):
		nodes := []any{}
		for n, pr := range f.prs {
			if pr.state == "OPEN" {
				nodes = append(nodes, map[string]any{"id": "PR" + strconv.Itoa(n), "number": n, "isCrossRepository": pr.cross,
					"author": map[string]any{"login": pr.author}, "headRefName": pr.head, "headRefOid": pr.headOid, "baseRefName": "main"})
			}
		}
		data = map[string]any{"search": map[string]any{"nodes": nodes}}
	case strings.Contains(query, "reviewThreads"):
		start := 0
		if after, ok := vars["after"].(*string); ok && after != nil {
			start, _ = strconv.Atoi(*after)
		}
		end := min(start+2, len(f.threads))
		nodes := []any{}
		for _, t := range f.threads[start:end] {
			author := func(alias, login string, pending bool) any {
				comment := map[string]any{"author": map[string]any{"login": login}}
				if reviewStateSelected(query, alias) {
					comment["state"] = "SUBMITTED"
					if pending {
						comment["state"] = "PENDING"
					}
				}
				return map[string]any{"nodes": []any{comment}}
			}
			nodes = append(nodes, map[string]any{"isResolved": t.resolved, "first": author("first", t.first, false), "last": author("last", t.last, t.pending)})
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"reviewThreads": map[string]any{"nodes": nodes,
				"pageInfo": map[string]any{"hasNextPage": end < len(f.threads), "endCursor": strconv.Itoa(end)}}}}}
	case strings.Contains(query, "comments(first: 100, after: $after)"):
		nodes := []any{}
		for _, c := range f.comments {
			nodes = append(nodes, map[string]any{"databaseId": c.id, "body": c.body, "createdAt": c.at,
				"author": map[string]any{"login": c.login}})
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"comments": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false}}}}}
	case strings.Contains(query, "reviewRequests"):
		pr := f.prs[vars["number"].(int)]
		reviews := []any{}
		for _, r := range f.reviews {
			reviews = append(reviews, map[string]any{"author": map[string]any{"login": r.login},
				"commit": map[string]any{"oid": r.commit}, "body": "", "submittedAt": r.at})
		}
		requested := []any{}
		for _, login := range f.requested {
			requested = append(requested, map[string]any{"requestedReviewer": map[string]any{"login": strings.TrimPrefix(login, "@")}})
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"isDraft": true, "headRefName": pr.head, "headRefOid": pr.headOid,
			"reviews": map[string]any{"nodes": reviews}, "reviewRequests": map[string]any{"nodes": requested}}}}
	default:
		return f.fakeCI.graphQL(ctx, query, vars, out)
	}
	encoded, _ := json.Marshal(data)
	return json.Unmarshal(encoded, out)
}

// reviewStateSelected reads the fake's comments alias and nodes selection;
// nested author fields cannot supply a comment's state.
func reviewStateSelected(query, alias string) bool {
	var s scanner.Scanner
	s.Init(strings.NewReader(query))
	next := func() rune {
		for token := s.Scan(); ; token = s.Scan() {
			if token != '#' {
				return token
			}
			for char := s.Next(); char != '\n' && char != scanner.EOF; char = s.Next() {
			}
		}
	}
	for next() != scanner.EOF {
		if s.TokenText() != alias || next() != ':' || next() != scanner.Ident || s.TokenText() != "comments" {
			continue
		}
		for token := next(); token != scanner.EOF; token = next() {
			if token != '{' {
				continue
			}
			depth := 1
			for token = next(); token != scanner.EOF && depth > 0; token = next() {
				switch token {
				case '{':
					depth++
				case '}':
					depth--
				case scanner.Ident:
					if depth == 2 && s.TokenText() == "state" {
						return true
					}
				}
			}
			return false
		}
	}
	return false
}

func TestFakeReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields, want string
		pending            bool
	}{
		{"pending", "author { login } state", "PENDING", true},
		{"reordered", "state author { login }", "PENDING", true},
		{"submitted", "author { login } state", "SUBMITTED", false},
		{"unrequested", "author { login }", "", true},
		{"commented", "author { login } # state\n", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeReview{threads: []fakeReviewThread{{first: "bot", last: "me", pending: tc.pending}}}
			query := "{ repository { pullRequest { reviewThreads { nodes { first: comments(first: 1) { nodes { author { login } state } } last: comments(last: 1) { nodes { " + tc.fields + " } } } } } } }"
			var data struct {
				Repository struct {
					PullRequest struct {
						ReviewThreads struct {
							Nodes []struct {
								Last struct{ Nodes []map[string]any }
							}
						}
					}
				}
			}
			if err := f.graphQL(t.Context(), query, nil, &data); err != nil {
				t.Fatal(err)
			}
			comment := data.Repository.PullRequest.ReviewThreads.Nodes[0].Last.Nodes[0]
			state, present := comment["state"]
			if tc.want == "" {
				if present {
					t.Fatalf("unrequested state returned: %v", state)
				}
			} else if state != tc.want {
				t.Fatalf("state = %v, want %s", state, tc.want)
			}
		})
	}
}

func (f *fakeReview) rest(_ context.Context, method, path string, body, out any) error {
	switch {
	case method == "POST" && path == "repos/o/r/issues/1/comments":
		text := body.(map[string]string)["body"]
		f.posted = append(f.posted, text)
		f.comments = append(f.comments, fakeIssueComment{id: int64(100 + len(f.posted)), login: "me", body: text, at: "2026-10-20T12:00:00Z"})
	case method == "DELETE" && strings.HasPrefix(path, "repos/o/r/issues/comments/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "repos/o/r/issues/comments/"), 10, 64)
		f.deleted = append(f.deleted, id)
		for i, c := range f.comments {
			if c.id == id {
				f.comments = append(f.comments[:i], f.comments[i+1:]...)
				break
			}
		}
	default:
		return errors.New("unexpected call: " + method + " " + path)
	}
	return nil
}

// reviewRepo is ciRepo in a review loop, with bots configured as config
// gives them, and CI passing on PR 1's head, a1.
func reviewRepo(t *testing.T, config string, threads ...fakeReviewThread) *fakeReview {
	t.Helper()
	f := &fakeReview{fakeCI: ciRepo(t), threads: threads}
	f.checks["a1"] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "SUCCESS"}}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ctx = alsoOutside(withEnv(f.fakeCI.ctx, SessionEnv+"=1", "PR_LOOP_CONFIG="+path), func(o *outside) {
		o.graphQL = f.graphQL
		o.requestReviewer = func(_ context.Context, slug string, number int, reviewer string) error {
			f.requested = append(f.requested, reviewer)
			return nil
		}
		o.commentsREST = f.rest
	})
	return f
}

const (
	copilotLogin = "copilot-pull-request-reviewer"
	qodoLogin    = "qodo-code-review"
)

func TestReviewStatusThreads(t *testing.T) {
	t.Parallel()
	// pilot's login pattern also matches Copilot's: a thread is counted
	// once, for the first bot by name that matches its author, as `agent-pr
	// threads` labels it.
	f := reviewRepo(t, `{"bots": {
		"copilot": {"login": "^copilot", "request": {"reviewer": "@copilot"}},
		"pilot": {"login": "pilot", "request": {"comment": "/pilot"}},
		"qodo": {"login": "^qodo-code-review", "request": {"comment": "/agentic_review"}, "resolvesOwnThreads": true}}}`,
		fakeReviewThread{first: copilotLogin, last: copilotLogin},
		fakeReviewThread{first: copilotLogin, last: "me"},
		fakeReviewThread{first: copilotLogin, last: "me", resolved: true},
		fakeReviewThread{first: "josh", last: "josh"},
		fakeReviewThread{first: qodoLogin, last: qodoLogin},
	)
	review, err := reviewStatus(f.ctx, "o/r", 1, "me")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][2]int{"copilot": {2, 1}, "pilot": {0, 0}, "qodo": {1, 1}} {
		got := review.Bots[name]
		if got.OpenThreads != want[0] || got.UnansweredThreads != want[1] {
			t.Errorf("%s has %d open threads, %d unanswered, want %d and %d",
				name, got.OpenThreads, got.UnansweredThreads, want[0], want[1])
		}
	}
	if review.OpenHumanThreads != 1 {
		t.Errorf("%d open human threads, want 1", review.OpenHumanThreads)
	}
}

func TestRequest(t *testing.T) {
	t.Parallel()
	const config = `{"bots": {"copilot": {"login": "^copilot", "request": {"reviewer": "@copilot"}}}}`
	const qodo = `{"bots": {"qodo": {"login": "^qodo-code-review", "request": {"comment": "/agentic_review"}, "resolvesOwnThreads": true}}}`

	t.Run("outside a review loop", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"", "0"} {
			f := reviewRepo(t, config)
			if _, err := Request(withEnv(f.ctx, SessionEnv+"="+mode), nil, nil, nil); !refusedWell(err) || len(f.requested) != 0 {
				t.Errorf("mode %q: %v, requested %v", mode, err, f.requested)
			}
		}
	})

	t.Run("copilot as a reviewer", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, config)
		if _, err := Request(f.ctx, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(f.requested) != "[@copilot]" || len(f.posted) != 0 {
			t.Errorf("requested %v, posted %v", f.requested, f.posted)
		}
	})

	// A draft, where qodo does not review on its own, gets the trigger
	// comment, and the earlier identical one is deleted first.
	t.Run("qodo on a draft", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, qodo)
		f.comments = []fakeIssueComment{{id: 7, login: "me", body: "/agentic_review", at: "2026-10-19T09:00:00Z"},
			{id: 8, login: "josh", body: "/agentic_review", at: "2026-10-19T09:00:00Z"}}
		f.reviews = []fakeSubmitted{{login: qodoLogin, commit: "a0", at: "2026-10-19T10:00:00Z"}}
		if _, err := Request(f.ctx, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(f.posted) != "[/agentic_review]" || fmt.Sprint(f.deleted) != "[7]" {
			t.Errorf("posted %v, deleted %v", f.posted, f.deleted)
		}
	})

	// Someone else's trigger is not the loop's request: qodo is asked.
	t.Run("qodo after someone else's trigger", func(t *testing.T) {
		f := reviewRepo(t, qodo)
		f.comments = []fakeIssueComment{{id: 8, login: "josh", body: "/agentic_review", at: "2026-10-19T09:00:00Z"}}
		if _, err := Request(f.ctx, nil, nil, nil); err != nil || fmt.Sprint(f.posted) != "[/agentic_review]" {
			t.Errorf("not asked: %v, posted %v", err, f.posted)
		}
	})

	t.Run("qodo has reviewed this head", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, qodo)
		f.reviews = []fakeSubmitted{{login: qodoLogin, commit: "a1", at: "2026-10-19T10:00:00Z"}}
		if _, err := Request(f.ctx, nil, nil, nil); err != nil || len(f.posted) != 0 {
			t.Errorf("asked again for a reviewed head: %v, posted %v", err, f.posted)
		}
	})

	// After a push, qodo, which never reviews on push, is asked again: its
	// last review is of the earlier head, after the earlier trigger.
	t.Run("qodo after a push", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, qodo)
		f.comments = []fakeIssueComment{{id: 7, login: "me", body: "/agentic_review", at: "2026-10-19T09:00:00Z"}}
		f.reviews = []fakeSubmitted{{login: qodoLogin, commit: "a0", at: "2026-10-19T10:00:00Z"}}
		if _, err := Request(f.ctx, nil, nil, nil); err != nil || len(f.posted) != 1 {
			t.Fatalf("not asked again after a push: %v, posted %v", err, f.posted)
		}
		// Asked, and not yet answered: pending, so not asked twice.
		if _, err := Request(f.ctx, nil, nil, nil); err != nil || len(f.posted) != 1 {
			t.Errorf("asked twice: %v, posted %v", err, f.posted)
		}
	})

	// A thread nobody has answered must be triaged before the bot is asked
	// again, or its findings go unread while it adds more.
	t.Run("unanswered bot thread", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, config,
			fakeReviewThread{first: copilotLogin, last: "me"},
			fakeReviewThread{first: copilotLogin, last: copilotLogin})
		_, err := Request(f.ctx, nil, nil, nil)
		if !refused(err) || !strings.Contains(err.Error(), "agent-pr threads 1") {
			t.Errorf("an unanswered thread: %v", err)
		}
		if len(f.requested) > 0 {
			t.Errorf("requested %v", f.requested)
		}
	})

	t.Run("pending reply is not an answer", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, config, fakeReviewThread{first: copilotLogin, last: "me", pending: true})
		_, err := Request(f.ctx, nil, nil, nil)
		if !refused(err) || len(f.requested) != 0 {
			t.Fatalf("pending reply allowed review request: %v, %v", err, f.requested)
		}
		if !strings.Contains(err.Error(), "--all") || !strings.Contains(err.Error(), "GitHub") {
			t.Fatalf("pending reply recovery hides its thread or omits UI submission: %v", err)
		}
	})

	// Answered threads left open (deferred, awaiting the operator, or left
	// for a bot that resolves its own) and people's threads do not hold the
	// bot back: people's are the operator's.
	t.Run("answered and people's threads", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, config,
			fakeReviewThread{first: copilotLogin, last: "me"},
			fakeReviewThread{first: copilotLogin, last: copilotLogin, resolved: true},
			fakeReviewThread{first: "josh", last: "josh"})
		if _, err := Request(f.ctx, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(f.requested) != 1 || f.requested[0] != "@copilot" {
			t.Errorf("requested %v, want [@copilot]", f.requested)
		}
	})

	t.Run("CI failing", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, config)
		f.checks["a1"] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "FAILURE"}}
		if _, err := Request(f.ctx, nil, nil, nil); !refused(err) || len(f.requested) != 0 {
			t.Errorf("CI failing: %v", err)
		}
		if _, err := Request(f.ctx, nil, nil, []string{"build"}); err != nil || len(f.requested) != 1 {
			t.Errorf("an accepted failure: %v, %v", err, f.requested)
		}
	})

	// A check whose latest run was cancelled did not finish, so the head
	// has not passed; waiving it is the operator's call, as for a failure.
	t.Run("CI cancelled", func(t *testing.T) {
		t.Parallel()
		f := reviewRepo(t, config)
		f.checks["a1"] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "CANCELLED", job: 3}}
		_, err := Request(f.ctx, nil, nil, nil)
		if !refused(err) || !strings.Contains(err.Error(), "cancelled") || len(f.requested) != 0 {
			t.Errorf("CI cancelled: %v, requested %v", err, f.requested)
		}
		if _, err := Request(f.ctx, nil, nil, []string{"build"}); err != nil || len(f.requested) != 1 {
			t.Errorf("an accepted cancelled check: %v, %v", err, f.requested)
		}
	})
}

// Qodo can answer the trigger with a top-level comment and no review: its
// summary comment when its first review finds nothing, and a short comment
// saying its review was updated up to the latest commit when it reviews again.
// The fixtures are such comments as Qodo posted them, with their links
// pointing at o/r and the commit they name at head.
func TestQodoResultComment(t *testing.T) {
	const (
		config = `{"bots": {"qodo": {"login": "^qodo-code-review", "request": {"comment": "/agentic_review"},
			"resultComments": ["Great, no issues found!", "was updated up to the latest commit"],
			"verdicts": {"approval": "Great, no issues found!"}}}}`
		head    = "0fd032cfabad4fc7f2a8358556a192dcb00b1c5d" // the commit the fixtures link
		trigger = "2026-11-06T23:19:23Z"
		answer  = "2026-11-06T23:20:24Z"
	)
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	clean, updated := read("qodo-no-issues.html"), read("qodo-updated.md")
	// repo is PR 1 at headOid, with CI passing, the operator's trigger, and
	// Qodo's comment with body at answer.
	repo := func(t *testing.T, headOid, body, at string) *fakeReview {
		t.Helper()
		f := reviewRepo(t, config)
		f.prs[1].headOid, f.prs[1].branchOid = headOid, headOid
		f.checks[headOid] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "SUCCESS"}}
		f.comments = []fakeIssueComment{{id: 7, login: "me", body: "/agentic_review", at: trigger},
			{id: 8, login: qodoLogin, body: body, at: at}}
		return f
	}
	// standing is qodo's standing on PR 1 as status and wait reviews report
	// it, after checking that both agree.
	standing := func(t *testing.T, f *fakeReview) *BotReview {
		t.Helper()
		statuses, err := Status(f.ctx, []string{"1"})
		if err != nil {
			t.Fatal(err)
		}
		fromStatus := statuses.([]map[string]any)[0]["bots"].(map[string]*BotReview)["qodo"]
		waited, settled, err := WaitReviews(f.ctx, []string{"1"}, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		fromWait := waited.([]any)[0].(*Review).Bots["qodo"]
		if *fromStatus != *fromWait {
			t.Errorf("status says %+v, wait reviews %+v", *fromStatus, *fromWait)
		}
		if settled == fromWait.Pending {
			t.Errorf("wait reviews settled %v with qodo pending %v", settled, fromWait.Pending)
		}
		return fromWait
	}

	t.Run("no issues on the head", func(t *testing.T) {
		f := repo(t, head, clean, answer)
		got := standing(t, f)
		if !got.ReviewedHead || got.Pending || got.Verdict != "approval" || got.At != answer {
			t.Errorf("qodo %+v, want the head reviewed at %s, approval, not pending", *got, answer)
		}
	})

	// After a push, the comment on the earlier head says nothing of the new one.
	t.Run("no issues on an earlier head", func(t *testing.T) {
		f := repo(t, "b2", clean, answer)
		if got := standing(t, f); got.ReviewedHead || !got.Pending {
			t.Errorf("qodo %+v, want the new head pending", *got)
		}
	})

	// A comment older than the trigger answers an earlier request.
	t.Run("no issues before the trigger", func(t *testing.T) {
		f := repo(t, head, clean, "2026-11-06T23:18:00Z")
		if got := standing(t, f); got.ReviewedHead || !got.Pending {
			t.Errorf("qodo %+v, want pending", *got)
		}
	})

	// A review submitted after the comment is the newer standing.
	t.Run("a later review", func(t *testing.T) {
		f := repo(t, head, clean, answer)
		f.reviews = []fakeSubmitted{{login: qodoLogin, commit: head, at: "2026-11-06T23:25:00Z"}}
		if got := standing(t, f); !got.ReviewedHead || got.Pending || got.At != "2026-11-06T23:25:00Z" {
			t.Errorf("qodo %+v, want the review's standing", *got)
		}
	})

	// Someone else quoting Qodo's comment has not reviewed anything.
	t.Run("not from qodo", func(t *testing.T) {
		f := repo(t, head, clean, answer)
		f.comments[1].login = "josh"
		if got := standing(t, f); got.ReviewedHead || !got.Pending {
			t.Errorf("qodo %+v, want pending", *got)
		}
	})

	// A comment on the head without a result's text, such as a chat reply,
	// is not a review.
	t.Run("no result", func(t *testing.T) {
		f := repo(t, head, strings.Replace(clean, "Great, no issues found!", "Looking into it", 1), answer)
		if got := standing(t, f); got.ReviewedHead || !got.Pending {
			t.Errorf("qodo %+v, want pending", *got)
		}
	})

	// A review again, which edits the summary comment in place, ends with
	// the link comment; it names no verdict.
	t.Run("updated on the head", func(t *testing.T) {
		f := repo(t, head, updated, answer)
		got := standing(t, f)
		if !got.ReviewedHead || got.Pending || got.Verdict != "unknown" || got.At != answer {
			t.Errorf("qodo %+v, want the head reviewed at %s, verdict unknown, not pending", *got, answer)
		}
	})

	t.Run("updated on an earlier head", func(t *testing.T) {
		f := repo(t, "b2", updated, answer)
		if got := standing(t, f); got.ReviewedHead || !got.Pending {
			t.Errorf("qodo %+v, want the new head pending", *got)
		}
	})
}

// end deletes the viewer's trigger comments alone.
func TestEnd(t *testing.T) {
	t.Parallel()
	f := reviewRepo(t, `{"bots": {"qodo": {"login": "^qodo-code-review", "request": {"comment": "/agentic_review"}}}}`)
	f.comments = []fakeIssueComment{{id: 7, login: "me", body: "/agentic_review"}, {id: 8, login: "josh", body: "/agentic_review"},
		{id: 9, login: "me", body: "Thanks"}, {id: 10, login: "me", body: "/agentic_review"}}
	got, err := End(withEnv(f.ctx, SessionEnv+"="), nil)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.deleted) != "[7 10]" || fmt.Sprint(got) != "map[deletedTriggers:map[#1:2]]" {
		t.Errorf("deleted %v, got %v", f.deleted, got)
	}
}
