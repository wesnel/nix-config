package signpass

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/history"
	"github.com/wesnel/agent-tools/internal/plans"
)

// commitRewrites are a pass's rewrites for the plans to record: each old
// commit's new one, in Repository, checked out at Dir.
type commitRewrites struct {
	Dir        string            `json:"dir"`
	Repository string            `json:"repository"`
	Rewrites   map[string]string `json:"rewrites"`
}

// record appends r's rewrites to the plans (plans.Config.RecordRewrites).
func (r *commitRewrites) record(ctx context.Context) error {
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		return err
	}
	_, session := plans.EnvSession(env.From(ctx))
	return c.RecordRewrites(ctx, session, r.Dir, r.Repository, r.Rewrites, time.Now())
}

// rewritesOf pairs each commit p rewrote with the one it became, up to the
// branch's tip, or is nil when no plan names a commit.
func rewritesOf(ctx context.Context, p *pending, tip string) (*commitRewrites, error) {
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		return nil, err
	}
	all, err := c.Commits(plans.CommitOptions{})
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, nil
	}
	identity, err := plans.CommitIdentity(ctx, p.Dir, p.Before[p.Branch])
	if err != nil {
		return nil, err
	}
	from := p.Start
	if p.Fork != "" {
		from = p.Fork
	}
	revs, folded, err := rewrittenFrom(ctx, p, from)
	if err != nil {
		return nil, err
	}
	old, err := git.In(ctx).Run(append([]string{"rev-list", "--reverse"}, revs...)...)
	if err != nil {
		return nil, err
	}
	oldIDs := strings.Fields(old)
	new, err := git.In(ctx).Run("rev-list", "--reverse", p.Start+".."+tip)
	if err != nil {
		return nil, err
	}
	newIDs := strings.Fields(new)
	groups := make([]int, len(oldIDs))
	for i := range groups {
		groups[i] = i
	}
	if folded {
		commits, err := history.Log(ctx, revs...)
		if err != nil {
			return nil, err
		}
		groups = history.FoldGroups(commits)
	}
	if len(oldIDs) != len(groups) {
		return nil, fmt.Errorf("cannot map signing rewrite: original commit count differs")
	}
	rewrites := map[string]string{}
	for i, old := range oldIDs {
		if groups[i] >= len(newIDs) {
			return nil, fmt.Errorf("cannot map signing rewrite: surviving commit count differs")
		}
		rewrites[old] = newIDs[groups[i]]
	}
	return &commitRewrites{Dir: p.Dir, Repository: identity.Repository, Rewrites: rewrites}, nil
}

// unsquashed is, by branch, the refs keeping the tips a squash folded, of
// p's pass or of the plan it is a step of.
func (p *pending) unsquashed() map[string]string {
	if p.Plan != nil {
		return p.Plan.Unsquashed
	}
	return p.Unsquashed
}

// rewrittenFrom gives the git log revisions of the commits the pass
// rewrote, oldest first, and whether they fold. After a squash (Unsquashed)
// those are the commits reviewers saw, chunks and all, up to the
// unsquashed tip: the squash itself left only unsigned commits that no plan
// names. Another branch's unsquashed commits are left out when an earlier
// step of a plan signed them: a lower branch below the pass's start, or,
// for a fork's later child, a sibling holding that start, the signed copy
// of the fork, whose unsquashed commits include the fork's.
func rewrittenFrom(ctx context.Context, p *pending, from string) (revs []string, folded bool, err error) {
	unsquashed := p.unsquashed()
	ref, ok := unsquashed[p.Branch]
	if !ok {
		return []string{from + ".." + p.Before[p.Branch]}, p.Fixups, nil
	}
	revs = []string{ref, "^" + p.Start}
	for b, other := range unsquashed {
		if b == p.Branch {
			continue
		}
		if git.In(ctx).OK("merge-base", "--is-ancestor", "refs/heads/"+b, p.Start) ||
			p.Fork != "" && git.In(ctx).OK("merge-base", "--is-ancestor", p.Start, "refs/heads/"+b) {
			revs = append(revs, "^"+other)
		}
	}
	return revs, true, nil
}
