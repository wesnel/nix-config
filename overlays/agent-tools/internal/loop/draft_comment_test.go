package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/record"
)

// GitHub is external; this fake permits only writes to a pending review.
type fakePendingReview struct {
	id                                       string
	createRace                               bool
	raceHead                                 string
	replies                                  []string
	anchor                                   map[string]any
	commentBody, commentState, commentReview string
	commentDeleted                           bool
	reviewAuthor, commentReviewAuthor        string
	commentNotViewer                         bool
	creates                                  int
	threadPages                              int
	pagesRead                                int
	head, prState                            string
	failMutation                             bool
	mutations                                []string
	afterThread                              func()
	createdAuthor, createdState              string
	emptyReply                               bool
}

func (p *fakePendingReview) graphQL(query string, vars map[string]any, out any) error {
	var data any
	if strings.Contains(query, "reviews(states: PENDING") {
		p.pagesRead++
		after, _ := vars["after"].(*string)
		head, state := p.head, p.prState
		if head == "" {
			head = strings.Repeat("b", 40)
		}
		if state == "" {
			state = "OPEN"
		}
		nodes := []any{}
		reviewAuthor, commentReviewAuthor := p.reviewAuthor, p.commentReviewAuthor
		if reviewAuthor == "" {
			reviewAuthor = "me"
		}
		if commentReviewAuthor == "" {
			commentReviewAuthor = "me"
		}
		if p.id != "" {
			nodes = append(nodes, map[string]any{"id": p.id, "state": "PENDING", "author": map[string]any{"login": reviewAuthor}})
		}
		var comment any
		if vars["comment"] == "COMMENT1" && !p.commentDeleted {
			comment = map[string]any{"id": "COMMENT1", "body": p.commentBody, "url": "https://x/comment", "viewerDidAuthor": !p.commentNotViewer,
				"pullRequestReview": map[string]any{"id": p.commentReview, "state": p.commentState, "author": map[string]any{"login": commentReviewAuthor}}}
		}
		data = map[string]any{"node": comment, "repository": map[string]any{"pullRequest": map[string]any{
			"id": "PR1", "state": state, "headRefOid": head,
			"reviewThreads": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": p.threadPages > 1 && after == nil, "endCursor": "page2"}},
			"reviews":       map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false}},
		}}}
	} else {
		allowed := []string{
			"mutation($input: AddPullRequestReviewInput!) { addPullRequestReview(input: $input) { pullRequestReview { id state author { login } pullRequest { headRefOid } } } }",
			"mutation($input: AddPullRequestReviewThreadReplyInput!) { addPullRequestReviewThreadReply(input: $input) { comment { id url } } }",
			"mutation($input: AddPullRequestReviewThreadInput!) { addPullRequestReviewThread(input: $input) { thread { id comments(first: 1) { nodes { id url } } } } }",
			"mutation($input: UpdatePullRequestReviewCommentInput!) { updatePullRequestReviewComment(input: $input) { pullRequestReviewComment { id url } } }",
		}
		if !slices.Contains(allowed, strings.Join(strings.Fields(query), " ")) {
			return errors.New("draft allowlist: forbidden mutation shape")
		}
		if p.failMutation {
			return errors.New("GitHub refused the mutation")
		}
		input, ok := vars["input"].(map[string]any)
		if !ok || strings.Contains(query, "event") || input["event"] != nil {
			return errors.New("draft allowlist: event or unrecognised mutation input")
		}
		switch {
		case strings.Contains(query, "addPullRequestReview(input:"):
			head := p.head
			if head == "" {
				head = strings.Repeat("b", 40)
			}
			if len(input) != 2 || input["pullRequestId"] != "PR1" || input["commitOID"] != head {
				return errors.New("draft allowlist: review creation must pin the selected commit and omit event")
			}
			p.id = "REVIEW1"
			if p.raceHead != "" {
				p.head = p.raceHead
			}
			if p.createRace {
				return errors.New("only one pending review per user")
			}
			if p.head != "" {
				head = p.head
			}
			author, state := p.createdAuthor, p.createdState
			if author == "" {
				author = "me"
			}
			if state == "" {
				state = "PENDING"
			}
			data = map[string]any{"addPullRequestReview": map[string]any{"pullRequestReview": map[string]any{"id": p.id, "state": state, "author": map[string]any{"login": author}, "pullRequest": map[string]any{"headRefOid": head}}}}
		case strings.Contains(query, "addPullRequestReviewThreadReply(input:"):
			if len(input) != 3 || p.id == "" || input["pullRequestReviewId"] != p.id || input["pullRequestReviewThreadId"] != "theirs" {
				return errors.New("draft allowlist: reply requires pending review and target thread")
			}
			p.replies = append(p.replies, input["body"].(string))
			data = map[string]any{"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]any{"id": "REPLY1", "url": "https://x/reply"}}}
			if p.emptyReply {
				data = map[string]any{}
			}
		case strings.Contains(query, "addPullRequestReviewThread(input:"):
			if p.id == "" || input["pullRequestReviewId"] != p.id {
				return errors.New("draft allowlist: thread requires pending review")
			}
			for key := range input {
				if !slices.Contains([]string{"pullRequestReviewId", "body", "path", "line", "side", "startLine", "startSide"}, key) {
					return fmt.Errorf("draft allowlist: forbidden thread field %s", key)
				}
			}
			p.anchor = input
			p.creates++
			if p.afterThread != nil {
				p.afterThread()
			}
			p.commentBody, p.commentState, p.commentReview, p.commentDeleted = input["body"].(string), "PENDING", p.id, false
			data = map[string]any{"addPullRequestReviewThread": map[string]any{"thread": map[string]any{"id": "THREAD1", "comments": map[string]any{"nodes": []any{map[string]any{"id": "COMMENT1", "url": "https://x/comment"}}}}}}
		case strings.Contains(query, "updatePullRequestReviewComment(input:"):
			if len(input) != 2 || input["pullRequestReviewCommentId"] != "COMMENT1" || p.commentState != "PENDING" || p.commentReview != p.id || p.commentDeleted {
				return errors.New("draft allowlist: update requires viewer pending comment")
			}
			p.commentBody = input["body"].(string)
			data = map[string]any{"updatePullRequestReviewComment": map[string]any{"pullRequestReviewComment": map[string]any{"id": "COMMENT1", "url": "https://x/comment"}}}
		default:
			return errors.New("draft allowlist: forbidden mutation: " + query)
		}
		p.mutations = append(p.mutations, query)
	}
	encoded, err := json.Marshal(data)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(encoded, out)
}

func pendingRepo(t *testing.T) *fakeGitHub {
	t.Helper()
	f := fakeRepo(t)
	f.draft = &fakePendingReview{}
	noREST := func(_ context.Context, method, path string, _, _ any) error {
		f.requests++
		t.Errorf("draft allowlist: unexpected REST %s %s", method, path)
		return errors.New("draft allowlist: REST forbidden")
	}
	f.ctx = withOutside(f.ctx, outside{graphQL: f.graphQL, objectsREST: noREST, commentsREST: noREST, stacksREST: noREST, mergeREST: noREST})
	return f
}

func TestDraftComment(t *testing.T) {
	t.Parallel()
	t.Run("recreate preserves legacy draft", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		data, err := os.ReadFile("../record/testdata/pr.golden.org")
		if err != nil {
			t.Fatal(err)
		}
		legacy, err := record.ParsePR(data)
		if err != nil {
			t.Fatal(err)
		}
		for i := range legacy.Threads {
			if legacy.Threads[i].ID == "PRRT_kwDOAbc003" {
				legacy.Threads[i].Finding = strings.Repeat("a", 40) + ".." + strings.Repeat("b", 40) + " F1"
				legacy.Threads[i].Comment = "DELETED"
				legacy.Threads[i].Resolved = true
			}
		}
		path, err := record.PRFile(env.From(f.ctx), "o", "r", 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := record.Update(path, func(p *record.PR) error { *p = *legacy; p.Number = 1; return nil }); err != nil {
			t.Fatal(err)
		}
		f.draft.commentDeleted = true
		if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Recreated"); err != nil {
			t.Fatal(err)
		}
		data, err = os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "Nothing calls it:") {
			t.Fatalf("recreation discarded legacy draft: %s (%v)", data, err)
		}
		updated, err := record.ReadPR(path)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, thread := range updated.Threads {
			if thread.ID != "THREAD1" {
				continue
			}
			found = true
			if thread.Comment != "COMMENT1" || thread.Resolved || len(thread.Comments) != 0 {
				t.Fatalf("new thread inherited deleted thread state: %+v", thread)
			}
		}
		if !found {
			t.Fatalf("replacement thread missing: %+v", updated.Threads)
		}
	})
	t.Run("thread does not write local record", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		f.threads["theirs"] = &fakeThread{pr: 1, author: "human", state: "OPEN", comments: []fakeComment{{"human", "Question"}}}
		if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "thread", ID: "theirs"}, "Reply"); err != nil {
			t.Fatal(err)
		}
		path, err := record.PRFile(env.From(f.ctx), "o", "r", 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("reply rewrote local record: %v", err)
		}
	})
	t.Run("reply needs returned identity", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		f.threads["theirs"] = &fakeThread{pr: 1, author: "human", state: "OPEN", comments: []fakeComment{{"human", "Question"}}}
		f.draft.emptyReply = true
		if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "thread", ID: "theirs"}, "Reply"); err == nil {
			t.Fatal("empty reply response reported success")
		}
	})
	for _, c := range []struct{ name, author, state string }{
		{"foreign created review", "other", "PENDING"},
		{"submitted created review", "me", "COMMENTED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := pendingRepo(t)
			findingRange(t, f)
			f.draft.createdAuthor, f.draft.createdState = c.author, c.state
			if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Review"); err == nil || f.draft.creates != 0 {
				t.Fatalf("unsafe created review used: %v, threads %d", err, f.draft.creates)
			}
		})
	}
	t.Run("created comment survives local save failure", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		path, err := record.PRFile(env.From(f.ctx), "o", "r", 1)
		if err != nil {
			t.Fatal(err)
		}
		f.draft.afterThread = func() {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		_, err = DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Check this line")
		if err == nil || f.draft.creates != 1 {
			t.Fatalf("want remote success and local failure: %v, creates %d", err, f.draft.creates)
		}
		for _, text := range []string{"https://x/comment", "COMMENT1", "THREAD1", strings.Repeat("a", 40) + ".." + strings.Repeat("b", 40) + " F1", "delete", "before retrying"} {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("recovery error lacks %q: %v", text, err)
			}
		}
	})
	t.Run("deleted linked node response", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":{"node":null,"repository":{"pullRequest":{"id":"PR1","state":"OPEN","headRefOid":"head","reviews":{"nodes":[]},"reviewThreads":{"nodes":[]}}}},"errors":[{"type":"NOT_FOUND","path":["node"],"message":"No node"}]}`)
		}))
		t.Cleanup(server.Close)
		ctx := gh.WithAPI(env.With(t.Context(), env.New(t.TempDir(), "GH_TOKEN=test-token")), server.URL)
		ctx = withOutside(ctx, outside{graphQL: gh.GraphQL})
		pr, err := readDraftPage(ctx, &Repo{Slug: "o/r", Viewer: "me"}, 1, "DELETED", nil)
		if err != nil || pr == nil || pr.comment != nil || pr.ID != "PR1" {
			t.Fatalf("deleted linked node prevented pending review lookup: %+v, %v", pr, err)
		}
	})
	t.Run("successful create moves head", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		f.draft.raceHead = strings.Repeat("c", 40)
		_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Check this line")
		if !refused(err) || f.draft.id != "REVIEW1" || f.draft.creates != 0 {
			t.Fatalf("stale anchor after successful create: %v, review %q, threads %d", err, f.draft.id, f.draft.creates)
		}
		if f.requests > 5 {
			t.Fatalf("%d requests exceed finding budget 5", f.requests)
		}
	})
	t.Run("foreign pending review owner", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		f.draft.id, f.draft.reviewAuthor = "REVIEW1", "another"
		_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "thread", ID: "theirs"}, "Review text")
		if !refused(err) || f.draft.pagesRead != 1 || len(f.draft.mutations) != 0 {
			t.Fatalf("foreign pending review accepted: %v, reads %d, mutations %v", err, f.draft.pagesRead, f.draft.mutations)
		}
	})
	for _, owner := range []string{"comment", "comment review"} {
		t.Run("foreign owner/"+owner, func(t *testing.T) {
			t.Parallel()
			f := pendingRepo(t)
			findingRange(t, f)
			if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "First"); err != nil {
				t.Fatal(err)
			}
			if owner == "comment" {
				f.draft.commentNotViewer = true
			} else {
				f.draft.commentReviewAuthor = "another"
			}
			f.draft.pagesRead, f.draft.mutations = 0, nil
			_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Second")
			if !refused(err) || f.draft.pagesRead != 1 || len(f.draft.mutations) != 0 || f.draft.commentBody != "First" {
				t.Fatalf("foreign %s accepted: %v, reads %d, mutations %v, body %q", owner, err, f.draft.pagesRead, f.draft.mutations, f.draft.commentBody)
			}
		})
	}
	t.Run("create race moves head", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		f.draft.createRace = true
		f.draft.raceHead = strings.Repeat("c", 40)
		_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Check this line")
		if !refused(err) || f.draft.creates != 0 {
			t.Fatalf("stale anchor after race: %v, creates %d", err, f.draft.creates)
		}
	})
	t.Run("create race pagination budget", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		f.draft.createRace, f.draft.threadPages = true, 2
		_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Check this line")
		if err != nil {
			t.Fatal(err)
		}
		if f.requests > 6 {
			t.Fatalf("%d requests exceed two-page budget 6", f.requests)
		}
	})
	for _, body := range []string{" ", "Changed\r\n", "See -*- mode: org -*-", strings.Repeat("a", record.TextCap+1), "token ghp_" + strings.Repeat("a", 36), "Deferred per D188."} {
		t.Run("body refusal/"+fmt.Sprint(len(body)), func(t *testing.T) {
			t.Parallel()
			f := pendingRepo(t)
			_, err := DraftComment(f.ctx, 3, DraftTarget{Kind: "thread", ID: "theirs"}, body)
			if err == nil || f.draft.id != "" || len(f.draft.mutations) != 0 {
				t.Fatalf("unsafe body accepted: %v", err)
			}
		})
	}
	for _, scenario := range []string{"head moved", "closed", "no path", "missing finding", "wrong thread PR", "mutation failure"} {
		t.Run("refused/"+scenario, func(t *testing.T) {
			t.Parallel()
			f := pendingRepo(t)
			findingRange(t, f)
			target := DraftTarget{Kind: "finding", ID: "F1"}
			switch scenario {
			case "head moved":
				f.draft.head = strings.Repeat("c", 40)
			case "closed":
				f.draft.prState = "CLOSED"
			case "missing finding":
				target.ID = "F9"
			case "wrong thread PR":
				target = DraftTarget{Kind: "thread", ID: "theirs"}
			case "mutation failure":
				f.draft.failMutation = true
			case "no path":
				path, _ := record.RangeFile(env.From(f.ctx), strings.Repeat("a", 40), strings.Repeat("b", 40))
				if err := record.Update(path, func(r *record.Range) error { r.Findings[0].Path = ""; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			_, err := DraftComment(f.ctx, 1, target, "Review text")
			if err == nil || len(f.draft.mutations) != 0 {
				t.Fatalf("unsafe draft accepted: %v", err)
			}
			path, _ := prFile(f.ctx, &Repo{Slug: "o/r"}, 1)
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("failed draft wrote record: %v", err)
			}
		})
	}
	for _, state := range []string{"pending", "deleted", "submitted", "other review"} {
		t.Run("finding rerun/"+state, func(t *testing.T) {
			t.Parallel()
			f := pendingRepo(t)
			findingRange(t, f)
			if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "First"); err != nil {
				t.Fatal(err)
			}
			if state != "deleted" {
				f.threads["THREAD1"] = &fakeThread{pr: 1, author: "me", state: "OPEN", pending: true, comments: []fakeComment{me}}
			}
			if _, err := RefreshThreads(f.ctx, "o/r", 1); err != nil {
				t.Fatal(err)
			}
			switch state {
			case "deleted":
				f.draft.commentDeleted = true
			case "submitted":
				f.draft.commentState = "COMMENTED"
			case "other review":
				f.draft.commentReview = "OTHER"
			}
			f.requests = 0
			_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Second")
			if state == "submitted" || state == "other review" {
				if !refused(err) || f.draft.commentBody != "First" || f.draft.creates != 1 {
					t.Fatalf("unsafe rerun: %+v, %v", f.draft, err)
				}
			} else {
				wantCreates := 1
				if state == "deleted" {
					wantCreates = 2
				}
				if err != nil || f.draft.commentBody != "Second" || f.draft.creates != wantCreates {
					t.Fatalf("rerun: %+v, %v", f.draft, err)
				}
			}
			if f.requests > 5 {
				t.Fatalf("%d requests exceed finding budget 5", f.requests)
			}
		})
	}
	t.Run("finding anchors and records link", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		_, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Check the upper bound.")
		if err != nil {
			t.Fatal(err)
		}
		a := f.draft.anchor
		if a["path"] != "src/check.go" || a["line"] != 12 || a["startLine"] != 10 || a["side"] != "LEFT" || a["startSide"] != "LEFT" {
			t.Fatalf("anchor: %+v", a)
		}
		path, err := prFile(f.ctx, &Repo{Slug: "o/r"}, 1)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), ":FINDING: "+strings.Repeat("a", 40)+".."+strings.Repeat("b", 40)+" F1") || !strings.Contains(string(data), ":COMMENT: COMMENT1") {
			t.Fatalf("missing finding link: %s", data)
		}
		if f.requests > 5 {
			t.Fatalf("%d requests exceed finding budget 5", f.requests)
		}
	})
	t.Run("thread on another author PR appends pending replies", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		for _, body := range []string{"First reply", "Second reply"} {
			f.requests = 0
			_, err := DraftComment(f.ctx, 3, DraftTarget{Kind: "thread", ID: "theirs"}, body)
			if err != nil {
				t.Fatal(err)
			}
			if f.requests > 6 {
				t.Fatalf("%d requests exceed thread budget 6", f.requests)
			}
		}
		if strings.Join(f.draft.replies, ",") != "First reply,Second reply" {
			t.Fatalf("replies: %v", f.draft.replies)
		}
	})
	t.Run("thread page budget", func(t *testing.T) {
		t.Parallel()
		f := pendingRepo(t)
		findingRange(t, f)
		f.draft.threadPages = 2
		if _, err := DraftComment(f.ctx, 1, DraftTarget{Kind: "finding", ID: "F1"}, "Check this line"); err != nil {
			t.Fatal(err)
		}
		if f.requests > 6 {
			t.Fatalf("%d requests exceed two-page budget 6", f.requests)
		}
		if f.draft.pagesRead != 2 {
			t.Fatalf("read %d thread pages, want 2", f.draft.pagesRead)
		}
	})
}

func findingRange(t *testing.T, f *fakeGitHub) {
	t.Helper()
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	path, err := record.RangeFile(env.From(f.ctx), base, head)
	if err != nil {
		t.Fatal(err)
	}
	err = record.Update(path, func(r *record.Range) error {
		*r = record.Range{Repo: "o/r", PR: 1, Base: base, Head: head, Updated: time.Now(), Findings: []record.Finding{
			{ID: "F1", State: record.Open, Path: "src/check.go", Line: 10, EndLine: 12, Side: "old"},
		}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
