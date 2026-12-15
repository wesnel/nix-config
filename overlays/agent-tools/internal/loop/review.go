package loop

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/redact"
)

// BotReview is one bot's standing on a PR's head.
type BotReview struct {
	ReviewedHead       bool   `json:"reviewedHead"`
	Pending            bool   `json:"pending"`
	Verdict            string `json:"verdict,omitempty"`
	NewComments        *int   `json:"newComments,omitempty"`
	OpenThreads        int    `json:"openThreads"`
	UnansweredThreads  int    `json:"unansweredThreads"` // open, with a bot's or pending comment last
	ResolvesOwnThreads bool   `json:"resolvesOwnThreads"`
	At                 string `json:"at,omitempty"`
}

// Review is every bot's standing on a PR, plus the people's open threads.
type Review struct {
	PR               int                   `json:"pr"`
	Branch           string                `json:"branch"`
	Draft            bool                  `json:"draft"`
	HeadOid          string                `json:"headOid"`
	Bots             map[string]*BotReview `json:"bots"`
	OpenHumanThreads int                   `json:"openHumanThreads"`
}

type submittedReview struct {
	Author      *login
	Commit      *struct{ Oid string }
	Body        string
	SubmittedAt string
}

var generated = regexp.MustCompile(`Comments generated:\*\*\s*(\d+)`)

// reviewStatus is each configured bot's standing on PR number, for viewer,
// the authenticated user, whose trigger comments ask comment bots.
func reviewStatus(ctx context.Context, slug string, number int, viewer string) (*Review, error) {
	owner, name, _ := strings.Cut(slug, "/")
	var data struct {
		Repository struct {
			PullRequest struct {
				IsDraft        bool
				HeadRefName    string
				HeadRefOid     string
				ReviewRequests struct {
					Nodes []struct{ RequestedReviewer *login }
				}
				Reviews struct {
					Nodes []submittedReview
				}
			}
		}
	}
	err := graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!) {
		repository(owner: $owner, name: $name) { pullRequest(number: $number) {
			isDraft headRefName headRefOid
			reviewRequests(first: 20) { nodes { requestedReviewer { ... on Bot { login } ... on User { login } } } }
			reviews(last: 50) { nodes { author { login } commit { oid } body submittedAt } }
		} }
	}`, map[string]any{"owner": owner, "name": name, "number": number}, &data)
	if err != nil {
		return nil, err
	}
	pr := data.Repository.PullRequest
	bots, err := botsFor(ctx, slug)
	if err != nil {
		return nil, err
	}
	var requested []string
	for _, r := range pr.ReviewRequests.Nodes {
		if r.RequestedReviewer != nil {
			requested = append(requested, r.RequestedReviewer.Login)
		}
	}
	open, unanswered, err := openThreads(ctx, slug, number, bots)
	if err != nil {
		return nil, err
	}
	var comments []issueComment
	for _, bot := range bots {
		if bot.Request.Comment != "" {
			if comments, err = prComments(ctx, slug, number); err != nil {
				return nil, err
			}
			break
		}
	}
	out := &Review{PR: number, Branch: pr.HeadRefName, Draft: pr.IsDraft, HeadOid: pr.HeadRefOid, Bots: map[string]*BotReview{},
		OpenHumanThreads: open[""]}
	for _, bot := range bots {
		review := botReview(bot, pr.Reviews.Nodes, pr.HeadRefOid, requested, comments, viewer)
		review.OpenThreads, review.UnansweredThreads = open[bot.Name], unanswered[bot.Name]
		out.Bots[bot.Name] = review
	}
	return out, nil
}

func botReview(bot *Bot, reviews []submittedReview, head string, requested []string, comments []issueComment, viewer string) *BotReview {
	review := &BotReview{ResolvesOwnThreads: bot.ResolvesOwnThreads}
	var latest *submittedReview
	for i := range reviews {
		r := &reviews[i]
		if r.Author != nil && bot.Pattern.MatchString(r.Author.Login) {
			latest = r
		}
	}
	if latest != nil {
		review.At = latest.SubmittedAt
		review.ReviewedHead = latest.Commit != nil && latest.Commit.Oid == head
		if len(bot.Verdicts) > 0 {
			review.Verdict = verdictOf(bot.Verdicts, latest.Body)
		}
		if m := generated.FindStringSubmatch(latest.Body); m != nil {
			var n int
			fmt.Sscan(m[1], &n)
			review.NewComments = &n
		}
	}
	if bot.Request.Reviewer != "" {
		for _, login := range requested {
			review.Pending = review.Pending || bot.Pattern.MatchString(login)
		}
		return review
	}
	t := lastTrigger(comments, viewer, bot.Request.Comment)
	if t == nil {
		return review
	}
	c := headComment(comments, bot, t.At, head)
	if c != nil && (latest == nil || c.At > latest.SubmittedAt) {
		review.At, review.ReviewedHead, review.Verdict, review.NewComments = c.At, true, verdictOf(bot.Verdicts, c.Body), nil
	}
	if !review.ReviewedHead {
		// A trigger the bot has not answered with a review since.
		review.Pending = latest == nil || latest.SubmittedAt <= t.At
	}
	return review
}

// headComment is bot's newest top-level comment posted after the trigger at
// after that links head's commit and holds one of bot's ResultComments, or
// nil. A bot asked by comment can answer with such a comment and no review:
// Qodo posts its summary comment when its first review finds nothing, and a
// comment linking the commit when a later review has finished. Only a
// comment's creation counts: Qodo edits its summary comment to link each new
// head soon after a push, reviewed or not.
func headComment(comments []issueComment, bot *Bot, after, head string) *issueComment {
	var found *issueComment
	for i := range comments {
		c := &comments[i]
		if c.At <= after || !bot.Pattern.MatchString(c.Login) || !strings.Contains(c.Body, "/commit/"+head) {
			continue
		}
		for _, text := range bot.ResultComments {
			if strings.Contains(c.Body, text) {
				found = c
				break
			}
		}
	}
	return found
}

// openThreads counts a PR's unresolved review threads by the bot that
// started them, as `agent-pr threads` labels them, with people's under "",
// and the bots' threads whose last comment is a bot's or pending. It reads every page:
// a request is gated on these counts.
func openThreads(ctx context.Context, slug string, number int, bots []*Bot) (open, unanswered map[string]int, err error) {
	owner, name, _ := strings.Cut(slug, "/")
	open, unanswered = map[string]int{}, map[string]int{}
	author := func(nodes []struct{ Author *login }) string {
		if len(nodes) > 0 && nodes[0].Author != nil {
			return nodes[0].Author.Login
		}
		return ""
	}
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
							IsResolved bool
							First      struct{ Nodes []struct{ Author *login } }
							Last       struct {
								Nodes []struct {
									Author *login
									State  string
								}
							}
						}
					}
				}
			}
		}
		err := graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!, $after: String) {
			repository(owner: $owner, name: $name) { pullRequest(number: $number) {
				reviewThreads(first: 100, after: $after) {
					pageInfo { hasNextPage endCursor }
					nodes { isResolved
					first: comments(first: 1) { nodes { author { login } } }
					last: comments(last: 1) { nodes { author { login } state } } }
				}
			} }
		}`, map[string]any{"owner": owner, "name": name, "number": number, "after": cursor}, &data)
		if err != nil {
			return nil, nil, err
		}
		threads := data.Repository.PullRequest.ReviewThreads
		for _, t := range threads.Nodes {
			if t.IsResolved {
				continue
			}
			reviewer := ""
			if bot := botNamed(bots, author(t.First.Nodes)); bot != nil {
				reviewer = bot.Name
			}
			open[reviewer]++
			last := t.Last.Nodes
			if reviewer != "" && len(last) > 0 && needsPublishedReply(last[0].Author, last[0].State, bots) {
				unanswered[reviewer]++
			}
		}
		if !threads.PageInfo.HasNextPage {
			return open, unanswered, nil
		}
		next := threads.PageInfo.EndCursor
		cursor = &next
	}
}

func needsPublishedReply(author *login, state string, bots []*Bot) bool {
	return state == "PENDING" || (author != nil && botNamed(bots, author.Login) != nil)
}

// Status is CI, each bot's review of the head, and open threads, for the
// PRs ciTargets resolves.
func Status(ctx context.Context, args []string) (any, error) {
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	numbers, err := targetsIn(ctx, repo, args)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, n := range numbers {
		review, err := reviewStatus(ctx, repo.Slug, n, repo.Viewer)
		if err != nil {
			return nil, err
		}
		ci, err := ciStatus(ctx, repo.Slug, n, "")
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"pr": n, "branch": review.Branch, "draft": review.Draft, "headOid": review.HeadOid,
			"bots": review.Bots, "openHumanThreads": review.OpenHumanThreads, "ci": ci})
	}
	return out, nil
}

// Request asks each configured bot that has neither reviewed the head nor
// been asked, once CI on the head has finished without failures of the
// PR's own and every thread the bot started has an answer: run after the
// first green CI on a head and after each push, it asks for a review of
// every new head, drafts included. A comment bot's earlier trigger comment
// is deleted before the new one is posted. acceptFailures names the CI
// failures this call accepts as not the PR's, for this call alone.
func Request(ctx context.Context, args, onlyBots, acceptFailures []string) (any, error) {
	if err := requireLoop(ctx, "request"); err != nil {
		return nil, err
	}
	repo, err := repository(ctx)
	if err != nil {
		return nil, err
	}
	numbers, err := targetsIn(ctx, repo, args)
	if err != nil {
		return nil, err
	}
	bots, err := botsFor(ctx, repo.Slug)
	if err != nil {
		return nil, err
	}
	accepted := map[string]bool{}
	for _, name := range acceptFailures {
		accepted[name] = true
	}
	log := []string{}
	for _, number := range numbers {
		ci, err := ciStatus(ctx, repo.Slug, number, "")
		if err != nil {
			return nil, err
		}
		if err := checkRequestCI(number, ci, accepted); err != nil {
			return nil, err
		}
		review, err := reviewStatus(ctx, repo.Slug, number, repo.Viewer)
		if err != nil {
			return nil, err
		}
		ask, messages, err := requestedBots(number, ci.HeadOid, bots, onlyBots, review)
		log = append(log, messages...)
		if err != nil {
			return nil, err
		}
		for _, bot := range ask {
			if err := requestBot(ctx, repo, number, bot); err != nil {
				return nil, err
			}
			log = append(log, fmt.Sprintf("#%d: requested a review from %s of %.12s", number, bot.Name, ci.HeadOid))
		}
	}
	return log, nil
}

func checkRequestCI(number int, ci *CI, accepted map[string]bool) error {
	if !ci.finished() {
		reason := ci.State
		if len(ci.Pending) > 0 {
			reason = strings.Join(ci.Pending, ", ")
		}
		return refuse("CI on #%d has not finished (%s); run `agent-pr wait ci %d` first", number, reason, number)
	}
	var own []string
	for _, c := range ci.Failed {
		if c.OnBase != "failed" && !accepted[c.Name] {
			own = append(own, c.Name)
		}
	}
	if len(own) > 0 {
		return refuse("CI on #%d fails in %s, which do not fail on its base. Fix that before asking for "+
			"review. If a failure is shown not to be this PR's, waiving it is the operator's call: put the evidence in "+
			"the report, with `agent-pr request --accept-failure NAME %d` for them to run", number, strings.Join(own, ", "), number)
	}
	var cancelled []string
	for _, c := range ci.Cancelled {
		if !accepted[c.Name] {
			cancelled = append(cancelled, c.Name)
		}
	}
	if len(cancelled) > 0 {
		return refuse("CI on #%d did not finish: the latest run of %s was cancelled. Rerunning it is the operator's "+
			"call: name the check in the report, with `agent-pr request --accept-failure NAME %d` for them to run "+
			"if they ask for review without it", number, strings.Join(cancelled, ", "), number)
	}
	return nil
}

func requestedBots(number int, head string, bots []*Bot, onlyBots []string, review *Review) ([]*Bot, []string, error) {
	var log []string
	var ask []*Bot
	var unanswered []string
	for _, bot := range bots {
		if len(onlyBots) > 0 && !contains(onlyBots, bot.Name) {
			continue
		}
		current := review.Bots[bot.Name]
		switch {
		case current.ReviewedHead || current.Pending:
			log = append(log, fmt.Sprintf("#%d: %s has already reviewed or been asked to review %.12s", number, bot.Name, head))
		case current.UnansweredThreads > 0:
			unanswered = append(unanswered, fmt.Sprintf("%d from %s", current.UnansweredThreads, bot.Name))
		default:
			ask = append(ask, bot)
		}
	}
	// A pending reply is not a published answer. People's threads are the
	// operator's; a published answer left open has already been triaged.
	if len(unanswered) > 0 {
		return nil, nil, refuse("#%d has review threads nobody has answered (%s). Triage them before asking for another "+
			"review: inspect them with `agent-pr threads %d --all`; the operator submits pending replies in GitHub, "+
			"and other unanswered threads need a reply after triage; "+
			"then run `agent-pr request` again", number, strings.Join(unanswered, ", "), number)
	}
	return ask, log, nil
}

func requestBot(ctx context.Context, repo *Repo, number int, bot *Bot) error {
	if bot.Request.Reviewer != "" {
		if err := requestReviewer(ctx, repo.Slug, number, bot.Request.Reviewer); err != nil {
			return fmt.Errorf("requesting %s on #%d: %w", bot.Name, number, err)
		}
	} else {
		if err := redact.Outgoing(bot.Request.Comment); err != nil {
			return fmt.Errorf("bot %s's request.comment: %w", bot.Name, err)
		}
		if _, err := deleteTriggers(ctx, repo, number, []string{bot.Request.Comment}); err != nil {
			return err
		}
		err := commentsREST(ctx, "POST", fmt.Sprintf("repos/%s/issues/%d/comments", repo.Slug, number),
			map[string]string{"body": bot.Request.Comment}, nil)
		if err != nil {
			return err
		}
	}
	return nil
}

// WaitReviews blocks until requested reviews land. It reports settled=false
// at the deadline rather than failing.
func WaitReviews(ctx context.Context, args []string, timeout, interval time.Duration) (any, bool, error) {
	repo, err := repository(ctx)
	if err != nil {
		return nil, false, err
	}
	numbers, err := targetsIn(ctx, repo, args)
	if err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(timeout)
	for {
		var statuses []any
		settled := true
		for _, n := range numbers {
			review, err := reviewStatus(ctx, repo.Slug, n, repo.Viewer)
			if err != nil {
				return nil, false, err
			}
			for _, b := range review.Bots {
				settled = settled && !b.Pending
			}
			statuses = append(statuses, review)
		}
		if settled || time.Now().After(deadline) {
			return statuses, settled, nil
		}
		time.Sleep(interval)
	}
}

// verdictOf prefers a verdict named in a Markdown heading, since a review's
// prose can mention another verdict's words; it falls back to the whole body
// for verdicts, such as an error, that are not headings.
func verdictOf(verdicts map[string]string, body string) string {
	names := make([]string, 0, len(verdicts))
	for name := range verdicts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, name := range names {
			if strings.Contains(line, verdicts[name]) {
				return name
			}
		}
	}
	for _, name := range names {
		if strings.Contains(body, verdicts[name]) {
			return name
		}
	}
	return "unknown"
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
