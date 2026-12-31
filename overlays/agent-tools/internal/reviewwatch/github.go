package reviewwatch

import (
	"context"
	"fmt"
	"regexp"

	"github.com/wesnel/agent-tools/internal/gh"
)

// found is an open pull request that requests the operator's review.
// Nothing its author wrote is in it.
type found struct {
	repo   string // owner/name
	number int
	head   string
	// reviewed is whether the operator has submitted a review of it, at any
	// head. Their pending one does not count: the watcher's drafts make one.
	reviewed bool
}

const requestsQuery = `query($search: String!, $after: String) {
	search(type: ISSUE, query: $search, first: 100, after: $after) {
		pageInfo { hasNextPage endCursor }
		nodes { ... on PullRequest {
			number headRefOid repository { name owner { login } }
			reviews(last: 100, states: [APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED]) { nodes { viewerDidAuthor } }
		} }
	}
}`

var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// requests is the open pull requests in c's repositories that request the
// operator, by name or through a team. GitHub drops one once they have
// submitted a review, until they are requested again.
func requests(ctx context.Context, c Config) ([]found, error) {
	search := "is:pr is:open archived:false review-requested:@me"
	for _, r := range c.Repositories {
		search += " repo:" + r
	}
	var all []found
	variables := map[string]any{"search": search, "after": nil}
	for {
		var data struct {
			Search struct {
				PageInfo struct {
					HasNextPage bool
					EndCursor   string
				}
				Nodes []struct {
					Number     int
					HeadRefOid string
					Repository struct {
						Name  string
						Owner struct{ Login string }
					}
					Reviews struct {
						Nodes []struct{ ViewerDidAuthor bool }
					}
				}
			}
		}
		if err := gh.GraphQL(ctx, requestsQuery, variables, &data); err != nil {
			return nil, fmt.Errorf("asking GitHub for review requests: %w", err)
		}
		for _, n := range data.Search.Nodes {
			repo := n.Repository.Owner.Login + "/" + n.Repository.Name
			if !c.allows(repo) {
				continue
			}
			// These become paths and arguments.
			if !commit.MatchString(n.HeadRefOid) || n.Number <= 0 {
				return nil, fmt.Errorf("GitHub gave #%d at %q as a pull request of %s", n.Number, n.HeadRefOid, repo)
			}
			f := found{repo: repo, number: n.Number, head: n.HeadRefOid}
			for _, r := range n.Reviews.Nodes {
				f.reviewed = f.reviewed || r.ViewerDidAuthor
			}
			all = append(all, f)
		}
		if !data.Search.PageInfo.HasNextPage {
			return all, nil
		}
		variables["after"] = data.Search.PageInfo.EndCursor
	}
}
