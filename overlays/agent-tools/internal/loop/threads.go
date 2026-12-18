package loop

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/record"
)

type login struct {
	Login string `json:"login"`
}

// author is a comment's author as GraphQL gives it: a login and its type,
// Bot for an app's account.
type author struct {
	Login    string
	Typename string `json:"__typename"`
}

// ThreadComment is one comment in a review thread.
type ThreadComment struct {
	Pending bool   `json:"pending"`
	Author  string `json:"author"`
	Type    string `json:"type"`
	Body    string `json:"body"`
	URL     string `json:"url"`
	At      string `json:"at"`
}

// Thread is a review thread, labelled with the bot that started it.
type Thread struct {
	Pending  bool            `json:"pending"`
	ID       string          `json:"id"`
	Path     string          `json:"path"`
	Line     *int            `json:"line"`
	Outdated bool            `json:"outdated"`
	Resolved bool            `json:"resolved"`
	Reviewer string          `json:"reviewer"`
	Comments []ThreadComment `json:"comments"`
}

// commentPage is one page of a thread's comments.
type commentPage struct {
	TotalCount int
	PageInfo   struct {
		HasNextPage bool
		EndCursor   string
	}
	Nodes []struct {
		Author    *author
		Body      string
		URL       string
		CreatedAt string
		State     string
	}
}

const commentFields = `totalCount pageInfo { hasNextPage endCursor } nodes { author { login __typename } body url createdAt state }`

// comments reads every comment of thread id, from first, its first page,
// on: a thread read in part could hide a person's comment, so a page that
// fails, or a count that differs from GitHub's total, is an error.
func comments(ctx context.Context, id string, first commentPage) ([]ThreadComment, error) {
	var out []ThreadComment
	page := first
	for {
		for _, c := range page.Nodes {
			tc := ThreadComment{Author: "ghost", Type: "User", Body: c.Body, URL: c.URL, At: c.CreatedAt}
			tc.Pending = c.State == "PENDING"
			if c.Author != nil {
				tc.Author, tc.Type = c.Author.Login, c.Author.Typename
			}
			out = append(out, tc)
		}
		if !page.PageInfo.HasNextPage {
			break
		}
		var data struct {
			Node *struct{ Comments commentPage }
		}
		err := graphQL(ctx, `query($id: ID!, $after: String) { node(id: $id) { ... on PullRequestReviewThread {
			comments(first: 100, after: $after) { `+commentFields+` } } } }`,
			map[string]any{"id": id, "after": page.PageInfo.EndCursor}, &data)
		if err != nil {
			return nil, fmt.Errorf("reading the comments of %s: %w", id, err)
		}
		if data.Node == nil {
			return nil, fmt.Errorf("reading the comments of %s: GitHub returned no thread", id)
		}
		page = data.Node.Comments
	}
	if len(out) != first.TotalCount {
		return nil, fmt.Errorf("%s has %d comments on GitHub, and %d were read", id, first.TotalCount, len(out))
	}
	return out, nil
}

// isBot reports whether c is a configured review bot's: its login matches
// the bot's pattern, and GitHub types the account a bot.
func isBot(bots []*Bot, c ThreadComment) bool {
	return c.Type == "Bot" && botNamed(bots, c.Author) != nil
}

// Threads reads unresolved threads without pending comments (all with all),
// with every comment. It does not read or change review records.
func Threads(ctx context.Context, number int, all bool) (any, error) {
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	threads, err := ReadThreads(ctx, repo.Slug, number)
	if err != nil {
		return nil, err
	}
	out := []Thread{}
	for _, t := range threads {
		if all || (!t.Resolved && !t.Pending) {
			out = append(out, t)
		}
	}
	return out, nil
}

// RefreshThreads reads every review thread of pull request number of slug,
// owner/name, with every comment, and writes them to the PR's review record
// while preserving finding links, in the record directory of ctx.
func RefreshThreads(ctx context.Context, slug string, number int) ([]Thread, error) {
	threads, err := ReadThreads(ctx, slug, number)
	if err != nil {
		return nil, err
	}
	if err := writeThreads(ctx, &Repo{Slug: slug}, number, threads); err != nil {
		return nil, err
	}
	return threads, nil
}

// ReadThreads reads all review threads and comments without changing records.
func ReadThreads(ctx context.Context, slug string, number int) ([]Thread, error) {
	bots, err := botsFor(ctx, slug)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(slug, "/")
	var threads []Thread
	var cursor *string
	for {
		var data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads struct {
						PageInfo struct {
							HasNextPage bool
							EndCursor   string
						}
						Nodes []struct {
							ID         string
							IsResolved bool
							IsOutdated bool
							Path       string
							Line       *int
							Comments   commentPage
						}
					}
				}
			}
		}
		err := graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!, $after: String) {
			repository(owner: $owner, name: $name) { pullRequest(number: $number) {
				reviewThreads(first: 50, after: $after) {
					pageInfo { hasNextPage endCursor }
					nodes { id isResolved isOutdated path line comments(first: 100) { `+commentFields+` } }
				}
			} }
		}`, map[string]any{"owner": owner, "name": name, "number": number, "after": cursor}, &data)
		if err != nil {
			return nil, err
		}
		page := data.Repository.PullRequest.ReviewThreads
		for _, t := range page.Nodes {
			thread := Thread{ID: t.ID, Path: t.Path, Line: t.Line, Outdated: t.IsOutdated, Resolved: t.IsResolved, Reviewer: "human"}
			if thread.Comments, err = comments(ctx, t.ID, t.Comments); err != nil {
				return nil, err
			}
			if len(thread.Comments) > 0 && isBot(bots, thread.Comments[0]) {
				thread.Reviewer = botNamed(bots, thread.Comments[0].Author).Name
			}
			for _, c := range thread.Comments {
				thread.Pending = thread.Pending || c.Pending
			}
			threads = append(threads, thread)
		}
		if !page.PageInfo.HasNextPage {
			break
		}
		next := page.PageInfo.EndCursor
		cursor = &next
	}
	return threads, nil
}

// unsafeLogin is what a record's AUTHORS cannot hold of a login.
var unsafeLogin = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// writeThreads replaces the threads in PR number's record with threads,
// keeping local metadata even for comments deleted on GitHub.
func writeThreads(ctx context.Context, repo *Repo, number int, threads []Thread) error {
	path, err := prFile(ctx, repo, number)
	if err != nil {
		return err
	}
	return record.Update(path, func(p *record.PR) error {
		p.Repo, p.Number, p.Updated = repo.Slug, number, time.Now()
		refreshed := make([]record.Thread, 0, len(threads))
		for _, t := range threads {
			rt := record.Thread{ID: t.ID, Resolved: t.Resolved, Path: t.Path}
			if t.Line != nil {
				rt.Line = *t.Line
			}
			for _, c := range t.Comments {
				kind := c.Type
				if kind == "" {
					kind = "User"
				}
				rt.Comments = append(rt.Comments, record.Comment{Author: unsafeLogin.ReplaceAllString(c.Author, "-"),
					Type: unsafeLogin.ReplaceAllString(kind, ""), Body: c.Body})
			}
			refreshed = append(refreshed, rt)
		}
		p.RefreshThreads(refreshed)
		return nil
	})
}

// prFile is PR number's record in repo, under the state directory of ctx's
// Env.
func prFile(ctx context.Context, repo *Repo, number int) (string, error) {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	return record.PRFile(env.From(ctx), owner, name, number)
}

// threadPolicy permits bot replies and resolution on the viewer's open PRs.
type threadPolicy struct {
	repo    *Repo
	bots    []*Bot
	botsErr error
	loaded  bool
}

func newThreadPolicy(ctx context.Context) (*threadPolicy, error) {
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	return &threadPolicy{repo: repo}, nil
}

// threadCheck is what the policy read of a thread.
type threadCheck struct {
	pr         int
	resolved   bool
	lastAuthor string
	comments   []ThreadComment
}

// read reads thread id with every comment, refusing one that is not on an
// open PR by the authenticated user in this repository.
func (p *threadPolicy) read(ctx context.Context, id string) (*threadCheck, error) {
	var data struct {
		Node *struct {
			IsResolved  bool
			PullRequest struct {
				Number     int
				State      string
				Author     login
				Repository struct{ NameWithOwner string }
			}
			Comments commentPage
		}
	}
	err := graphQL(ctx, `query($id: ID!) { node(id: $id) { ... on PullRequestReviewThread {
		isResolved
		pullRequest { number state author { login } repository { nameWithOwner } }
		comments(first: 100) { `+commentFields+` }
	} } }`, map[string]any{"id": id}, &data)
	if err != nil {
		return nil, err
	}
	if data.Node == nil || data.Node.Comments.TotalCount == 0 {
		return nil, refuse("%s is not a review thread; take thread IDs from `agent-pr threads PR`", id)
	}
	pr := data.Node.PullRequest
	switch {
	case pr.Repository.NameWithOwner != p.repo.Slug:
		return nil, refuse("%s is in %s, not %s; take thread IDs from `agent-pr threads PR`", id, pr.Repository.NameWithOwner, p.repo.Slug)
	case pr.State != "OPEN" || pr.Author.Login != p.repo.Viewer:
		return nil, refuse("#%d is not an open pull request by %s, which agent-pr never writes to; leave it to the operator", pr.Number, p.repo.Viewer)
	}
	all, err := comments(ctx, id, data.Node.Comments)
	if err != nil {
		return nil, err
	}
	lastAuthor := ""
	for _, c := range all {
		if !c.Pending {
			lastAuthor = c.Author
		}
	}
	return &threadCheck{pr: pr.Number, resolved: data.Node.IsResolved, lastAuthor: lastAuthor, comments: all}, nil
}

// check is read, refusing a thread with a comment by anyone but a
// configured bot and the authenticated user.
func (p *threadPolicy) check(ctx context.Context, id string) (*threadCheck, error) {
	thread, err := p.read(ctx, id)
	if err != nil {
		return nil, err
	}
	if !p.loaded {
		p.loaded = true
		p.bots, p.botsErr = botsFor(ctx, p.repo.Slug)
	}
	if p.botsErr != nil {
		return nil, p.botsErr
	}
	for _, c := range thread.comments {
		if c.Pending {
			return nil, refuse("%s has pending review comments; finish that review in GitHub before replying or resolving", id)
		}
		if c.Author != p.repo.Viewer && !isBot(p.bots, c) {
			return nil, refuse("%s on #%d has a comment by %s, who is neither a configured review bot nor %s, and a person's "+
				"thread is the operator's to answer; draft the answer with `agent-pr draft-comment PR --thread THREAD --body-file FILE`",
				id, thread.pr, c.Author, p.repo.Viewer)
		}
	}
	return thread, nil
}

// postReply replies in thread id, on PR pr, and logs the reply.
func postReply(ctx context.Context, pr int, id, body string) (string, error) {
	var data struct {
		AddPullRequestReviewThreadReply struct{ Comment struct{ URL string } }
	}
	err := graphQL(ctx, `mutation($input: AddPullRequestReviewThreadReplyInput!) {
		addPullRequestReviewThreadReply(input: $input) { comment { url } } }`,
		map[string]any{"input": map[string]any{"pullRequestReviewThreadId": id, "body": body}}, &data)
	if err == nil {
		logEvent(ctx, plans.Event{Kind: "replied", Summary: fmt.Sprintf("in thread %s on #%d", id, pr)})
	}
	return data.AddPullRequestReviewThreadReply.Comment.URL, err
}

// resolveThread resolves thread id, on PR pr, and logs it.
func resolveThread(ctx context.Context, pr int, id string) error {
	err := graphQL(ctx, `mutation($id: ID!) { resolveReviewThread(input: { threadId: $id }) { thread { isResolved } } }`,
		map[string]any{"id": id}, nil)
	if err == nil {
		logEvent(ctx, plans.Event{Kind: "resolved", Summary: fmt.Sprintf("thread %s on #%d", id, pr)})
	}
	return err
}

// Reply posts body inside a review thread the policy allows, in a
// review loop.
func Reply(ctx context.Context, id, body string) (any, error) {
	if err := requireLoop(ctx, "reply"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(body) == "" {
		return nil, refuse("the reply is empty; pass its text with `--body-file FILE`, or on stdin with `--body-file -`")
	}
	policy, err := newThreadPolicy(ctx)
	if err != nil {
		return nil, err
	}
	check, err := policy.check(ctx, id)
	if err != nil {
		return nil, err
	}
	threads, err := prThreads(ctx, policy.repo.Slug, check.pr)
	if err != nil {
		return nil, err
	}
	if err := checkPublic(ctx, "the reply", body, append(threads, id), "run `agent-pr reply` again"); err != nil {
		return nil, err
	}
	url, err := postReply(ctx, check.pr, id, body)
	if err != nil {
		return nil, err
	}
	return map[string]string{"url": url}, nil
}

// Resolve resolves a thread the policy allows, once its last comment is the
// user's reply, so no thread is closed without an answer.
func Resolve(ctx context.Context, id string) (any, error) {
	policy, err := newThreadPolicy(ctx)
	if err != nil {
		return nil, err
	}
	check, err := policy.check(ctx, id)
	if err != nil {
		return nil, err
	}
	if check.lastAuthor != policy.repo.Viewer {
		return nil, refuse("the last comment in %s is from %s, so it has no answer yet; reply with `agent-pr reply %s` before resolving",
			id, check.lastAuthor, id)
	}
	if err := resolveThread(ctx, check.pr, id); err != nil {
		return nil, err
	}
	return map[string]string{"resolved": id}, nil
}
