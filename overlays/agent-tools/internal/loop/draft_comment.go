package loop

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/record"
	"github.com/wesnel/agent-tools/internal/redact"
)

// DraftTarget selects a finding or an existing thread.
type DraftTarget struct{ Kind, ID string }

// DraftComment writes to the viewer's pending review. Submission belongs
// to the operator in GitHub's UI.
func DraftComment(ctx context.Context, number int, target DraftTarget, body string) (any, error) {
	if number <= 0 {
		return nil, refuse("draft-comment needs a positive PR number")
	}
	if strings.TrimSpace(body) == "" || record.Text(body) != body {
		return nil, refuse("the draft must be nonempty text a review record can preserve")
	}
	if err := redact.Outgoing(body); err != nil {
		return nil, err
	}
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	if target.Kind == "thread" {
		return draftComment(ctx, repo, number, target, body, nil)
	}
	path, err := prFile(ctx, repo, number)
	if err != nil {
		return nil, err
	}
	var result any
	err = record.Update(path, func(p *record.PR) error {
		var writeErr error
		result, writeErr = draftComment(ctx, repo, number, target, body, p)
		if writeErr == nil {
			p.Repo, p.Number, p.Updated = repo.Slug, number, time.Now()
		}
		return writeErr
	})
	if created, ok := result.(draftedFinding); err != nil && ok {
		return nil, fmt.Errorf("GitHub created pending comment %s (comment %s, thread %s, finding %s), but saving its link failed: %w; delete that pending comment in GitHub before retrying draft-comment", created.URL, created.ID, created.thread, created.finding, err)
	}
	return result, err
}

// The private receipt fields survive a failed local save without changing JSON output.
type draftedFinding struct {
	ID, URL         string
	thread, finding string
}

func draftComment(ctx context.Context, repo *Repo, number int, target DraftTarget, body string, p *record.PR) (any, error) {
	var selected *findingDraft
	var err error
	if target.Kind == "finding" {
		selected, err = selectFinding(ctx, repo, number, target.ID, p)
		if err != nil {
			return nil, err
		}
	}
	commentID := ""
	if selected != nil {
		commentID = selected.comment
	}
	pr, err := readDraftPR(ctx, repo, number, commentID)
	if err != nil {
		return nil, err
	}
	if err := checkPublic(ctx, "the draft", body, pr.threads, "run `agent-pr draft-comment` again"); err != nil {
		return nil, err
	}
	if target.Kind == "thread" {
		if err := checkDraftThread(ctx, repo, number, target.ID); err != nil {
			return nil, err
		}
	} else if target.Kind != "finding" {
		return nil, refuse("unsupported draft target")
	}
	if selected != nil {
		return draftFinding(ctx, repo, number, pr, selected, body, p)
	}
	if err := pr.ensureReview(ctx, repo, number); err != nil {
		return nil, err
	}
	var data struct {
		AddPullRequestReviewThreadReply struct{ Comment struct{ ID, URL string } }
	}
	err = graphQL(ctx, `mutation($input: AddPullRequestReviewThreadReplyInput!) {
		addPullRequestReviewThreadReply(input: $input) { comment { id url } } }`,
		map[string]any{"input": map[string]any{"pullRequestReviewThreadId": target.ID, "pullRequestReviewId": pr.review.ID, "body": body}}, &data)
	comment := data.AddPullRequestReviewThreadReply.Comment
	if err == nil && comment.ID == "" {
		return nil, fmt.Errorf("GitHub returned no reply identity; inspect the pending review before retrying")
	}
	return comment, err
}

type findingDraft struct {
	finding            record.Finding
	key, head, comment string
}

func selectFinding(ctx context.Context, repo *Repo, number int, id string, p *record.PR) (*findingDraft, error) {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	r, _, err := record.NewestRange(env.From(ctx), owner, name, number, "")
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, refuse("#%d has no review range", number)
	}
	var finding *record.Finding
	for i := range r.Findings {
		if r.Findings[i].ID == id {
			finding = &r.Findings[i]
			break
		}
	}
	if finding == nil || finding.Path == "" || finding.Line <= 0 {
		return nil, refuse("%s has no inline anchor in the newest review range", id)
	}
	selected := &findingDraft{finding: *finding, key: r.Base + ".." + r.Head + " " + id, head: r.Head}
	for _, thread := range p.Threads {
		if thread.Finding == selected.key {
			selected.comment = thread.Comment
		}
	}
	return selected, nil
}

func draftFinding(ctx context.Context, repo *Repo, number int, pr *draftPR, selected *findingDraft, body string, p *record.PR) (any, error) {
	if selected.head != pr.HeadRefOid {
		return nil, refuse("the newest review range must match #%d's current head", number)
	}
	if pr.comment != nil {
		c := pr.comment
		if c.ID != selected.comment || !c.ViewerDidAuthor || c.PullRequestReview.State != "PENDING" || c.PullRequestReview.ID != pr.review.ID || c.PullRequestReview.Author.Login != repo.Viewer {
			return nil, refuse("the finding's comment is not in the viewer pending review; inspect it in GitHub")
		}
		var data struct {
			UpdatePullRequestReviewComment struct{ PullRequestReviewComment struct{ ID, URL string } }
		}
		err := graphQL(ctx, `mutation($input: UpdatePullRequestReviewCommentInput!) {
			updatePullRequestReviewComment(input: $input) { pullRequestReviewComment { id url } } }`,
			map[string]any{"input": map[string]any{"pullRequestReviewCommentId": c.ID, "body": body}}, &data)
		return data.UpdatePullRequestReviewComment.PullRequestReviewComment, err
	}
	if err := pr.ensureReview(ctx, repo, number); err != nil {
		return nil, err
	}
	finding := selected.finding
	side := "RIGHT"
	if finding.Side == "old" {
		side = "LEFT"
	}
	input := map[string]any{"pullRequestReviewId": pr.review.ID, "body": body, "path": finding.Path, "line": finding.Line, "side": side}
	if finding.EndLine > finding.Line {
		input["line"], input["startLine"], input["startSide"] = finding.EndLine, finding.Line, side
	}
	var data struct {
		AddPullRequestReviewThread struct {
			Thread struct {
				ID       string
				Comments struct{ Nodes []struct{ ID, URL string } }
			}
		}
	}
	err := graphQL(ctx, `mutation($input: AddPullRequestReviewThreadInput!) {
		addPullRequestReviewThread(input: $input) { thread { id comments(first: 1) { nodes { id url } } } } }`, map[string]any{"input": input}, &data)
	if err != nil {
		return nil, err
	}
	thread := data.AddPullRequestReviewThread.Thread
	if thread.ID == "" || len(thread.Comments.Nodes) != 1 || thread.Comments.Nodes[0].ID == "" {
		return nil, fmt.Errorf("GitHub returned no created comment")
	}
	comment := thread.Comments.Nodes[0]
	result := draftedFinding{ID: comment.ID, URL: comment.URL, thread: thread.ID, finding: selected.key}
	linked := record.Thread{ID: thread.ID, Finding: selected.key, Comment: comment.ID, Path: finding.Path, Line: finding.Line}
	p.LinkFinding(linked)
	return result, nil
}

func checkDraftThread(ctx context.Context, repo *Repo, number int, id string) error {
	var data struct {
		Node *struct {
			PullRequest struct {
				Number     int
				State      string
				Repository struct{ NameWithOwner string }
			}
		}
	}
	err := graphQL(ctx, `query($id: ID!) { node(id: $id) { ... on PullRequestReviewThread {
		pullRequest { number state repository { nameWithOwner } }
	} } }`, map[string]any{"id": id}, &data)
	if err != nil {
		return err
	}
	if data.Node == nil || data.Node.PullRequest.Number != number || data.Node.PullRequest.State != "OPEN" || data.Node.PullRequest.Repository.NameWithOwner != repo.Slug {
		return refuse("%s is not a thread on #%d in %s", id, number, repo.Slug)
	}
	return nil
}

type pendingReview struct {
	ID, State string
	Author    login
}

type draftPR struct {
	ID, State, HeadRefOid string
	Reviews               struct {
		Nodes    []pendingReview
		PageInfo struct{ HasNextPage bool }
	}
	ReviewThreads struct {
		Nodes    []struct{ ID string }
		PageInfo struct {
			HasNextPage bool
			EndCursor   string
		}
	}
	threads []string
	review  pendingReview
	comment *reviewComment
}

type reviewComment struct {
	ID, Body, URL     string
	ViewerDidAuthor   bool
	PullRequestReview pendingReview
}

func readDraftPR(ctx context.Context, repo *Repo, number int, commentID string) (*draftPR, error) {
	var after *string
	var threads []string
	for {
		pr, err := readDraftPage(ctx, repo, number, commentID, after)
		if err != nil {
			return nil, err
		}
		for _, t := range pr.ReviewThreads.Nodes {
			threads = append(threads, t.ID)
		}
		if !pr.ReviewThreads.PageInfo.HasNextPage {
			pr.threads = threads
			return pr, nil
		}
		next := pr.ReviewThreads.PageInfo.EndCursor
		if next == "" || (after != nil && *after == next) {
			return nil, fmt.Errorf("GitHub returned a non-advancing thread cursor")
		}
		after = &next
	}
}

func readDraftPage(ctx context.Context, repo *Repo, number int, commentID string, after *string) (*draftPR, error) {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	var data struct {
		Repository struct{ PullRequest *draftPR }
		Node       *reviewComment
	}
	err := graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!, $viewer: String!, $comment: ID!, $linked: Boolean!, $after: String) {
		node(id: $comment) @include(if: $linked) { ... on PullRequestReviewComment {
			id body url viewerDidAuthor pullRequestReview { id state author { login } }
		} }
		repository(owner: $owner, name: $name) { pullRequest(number: $number) {
			reviewThreads(first: 100, after: $after) { nodes { id } pageInfo { hasNextPage endCursor } }
			id state headRefOid reviews(states: PENDING, author: $viewer, first: 2) {
				pageInfo { hasNextPage } nodes { id state author { login } }
			}
		} }
	}`, map[string]any{"owner": owner, "name": name, "number": number, "viewer": repo.Viewer, "comment": commentID, "linked": commentID != "", "after": after}, &data)
	if err = gh.DecodeMissingNodes(err, &data); err != nil {
		return nil, err
	}
	pr := data.Repository.PullRequest
	if pr == nil || pr.ID == "" || pr.State != "OPEN" {
		return nil, refuse("#%d is not an open pull request", number)
	}
	if pr.Reviews.PageInfo.HasNextPage || len(pr.Reviews.Nodes) > 1 {
		return nil, refuse("ambiguous pending review on #%d", number)
	}
	for _, review := range pr.Reviews.Nodes {
		if review.ID == "" || review.State != "PENDING" || review.Author.Login != repo.Viewer {
			return nil, refuse("GitHub did not return the viewer pending review on #%d", number)
		}
		pr.review = review
	}
	pr.comment = data.Node
	return pr, nil
}

func (pr *draftPR) ensureReview(ctx context.Context, repo *Repo, number int) error {
	if pr.review.ID != "" {
		return nil
	}
	var data struct {
		AddPullRequestReview struct {
			PullRequestReview struct {
				pendingReview
				PullRequest struct{ HeadRefOid string }
			}
		}
	}
	err := graphQL(ctx, `mutation($input: AddPullRequestReviewInput!) {
		addPullRequestReview(input: $input) { pullRequestReview { id state author { login } pullRequest { headRefOid } } } }`,
		map[string]any{"input": map[string]any{"pullRequestId": pr.ID, "commitOID": pr.HeadRefOid}}, &data)
	if err != nil {
		fresh, readErr := readDraftPage(ctx, repo, number, "", nil)
		if readErr != nil || fresh.review.ID == "" {
			return err
		}
		if fresh.HeadRefOid != pr.HeadRefOid {
			return refuse("the pull request head moved while creating the pending review; run draft-comment again")
		}
		pr.review = fresh.review
		return nil
	}
	created := data.AddPullRequestReview.PullRequestReview
	if created.ID == "" || created.State != "PENDING" || created.Author.Login != repo.Viewer {
		return refuse("GitHub did not create the viewer pending review")
	}
	if created.PullRequest.HeadRefOid != pr.HeadRefOid {
		return refuse("the pull request head moved while creating the pending review; run draft-comment again")
	}
	pr.review = created.pendingReview
	return nil
}
