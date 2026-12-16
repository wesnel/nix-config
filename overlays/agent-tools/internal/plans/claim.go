package plans

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// claimedKind is the kind of the event a pickup of another host's plan X
// logs last on the plan Z it took X's work into; its Watermark is the
// last event of X's log the pickup read. The owner of X settles X to Z on
// finding it. A Z without one is half-made, not a claim.
const claimedKind = "claimed"

// PickupOptions are a pickup's session, as harness:id, and the worktree it
// runs in, which a plan it makes records in WORKTREES.
type PickupOptions struct{ Session, Worktree string }

// Pickup picks the plan plan names up in o's session. A plan of this host
// is picked up as Plan.Pickup says. Another host's plan X is claimed: its
// open work is taken into a plan Z of this host, as a carry's taking half
// does, a claimed event is logged on Z, and Z is picked up; nothing of X's
// is written, since only X's host writes X. A second pickup of X finds
// the same Z.
func (c Config) Pickup(ctx context.Context, plan string, o PickupOptions, now time.Time) (string, error) {
	x, err := c.Open(plan)
	if err != nil {
		return "", err
	}
	if x.Own {
		return x.Pickup(o.Session, now)
	}
	if o.Session == "" {
		return "", refusal.New("pickup adds the session it runs in to the plan it takes %s's work into, and none is named. Run it in a Claude Code or Codex session, or pass `--session HARNESS:ID`", x.Name)
	}
	z, err := c.claim(ctx, x, o, now)
	if err != nil {
		return "", err
	}
	out, err := z.Pickup(o.Session, now)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s is %s's plan, so its open work was taken into %s and claimed there; %s settles %s to it at its next sync or pickup.\n",
		x.Name, x.Host, z.Name, x.Host, x.Name)
	for _, line := range branchesOnOrigin(ctx, z, x.Host, o.Worktree) {
		b.WriteString(line + "\n")
	}
	return b.String() + out, nil
}

// claim takes x's open work into the plan of this host carried from x,
// making it the first time, and logs the claim on it unless it stands.
// The watermark is read before the work, so an event x gains meanwhile
// comes after it, where its owner sees it.
func (c Config) claim(ctx context.Context, x Plan, o PickupOptions, now time.Time) (Plan, error) {
	props, err := planHeading(x.file(""))
	if err != nil {
		return Plan{}, err
	}
	if to := props[propCarriedTo]; to != "" {
		return Plan{}, refusal.New("%s's work was carried to %s. Pick that one up: `agent-plan pickup %s`", x.Name, to, x.carriedToFile(to))
	}
	events, err := x.Events()
	if err != nil {
		return Plan{}, err
	}
	watermark := ""
	if len(events) > 0 {
		watermark = events[len(events)-1].ID
	}
	left, err := x.leftOver()
	if err != nil {
		return Plan{}, err
	}
	var worktrees []string
	if o.Worktree != "" {
		worktrees = []string{o.Worktree}
	}
	z, _, err := c.takeWork(ctx, x, left, CarryOptions{worktrees: worktrees}, now)
	if err != nil {
		return Plan{}, err
	}
	zEvents, err := z.Events()
	if err != nil {
		return Plan{}, err
	}
	if !claimStands(zEvents) {
		if _, err := z.record(Event{Kind: claimedKind, Item: z.Name, Summary: "claims " + x.Name, Watermark: watermark}, now); err != nil {
			return Plan{}, err
		}
	}
	return z, nil
}

// claimStands is whether the last claimed or withdrawn event of a plan's
// events is a claim.
func claimStands(events []Event) bool {
	for _, e := range slices.Backward(events) {
		switch e.Kind {
		case claimedKind:
			return true
		case withdrawnKind:
			return false
		}
	}
	return false
}

// withdrawnKind is the kind of the event that withdraws a plan's claim.
const withdrawnKind = "withdrawn"

// branchesOnOrigin says, for each branch z names, whether origin has it as
// worktree last fetched, where worktree is a checkout of a repository z
// names; a branch origin lacks may be only on host. Elsewhere it says it
// could not check.
func branchesOnOrigin(ctx context.Context, z Plan, host, worktree string) []string {
	props, err := planHeading(z.file(""))
	if err != nil {
		return []string{fmt.Sprintf("Could not check that origin has %s's branches: %v", z.Name, err)}
	}
	var branches []string
	for _, b := range strings.Fields(props["BRANCHES"]) {
		if _, tip, ok := strings.Cut(b, ".."); ok {
			b = tip
		}
		branches = append(branches, b)
	}
	if len(branches) == 0 {
		return nil
	}
	repos := strings.Fields(props["REPOSITORIES"])
	if worktree == "" || !slices.Contains(repos, repoName(ctx, worktree)) {
		return []string{fmt.Sprintf("Could not check that origin has %s: run pickup in a worktree of %s to check.",
			strings.Join(branches, " "), strings.Join(repos, " "))}
	}
	var lines []string
	for _, b := range branches {
		if _, err := git.In(ctx).Run("-C", worktree, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+b); err != nil {
			lines = append(lines, fmt.Sprintf("%s is not on origin as last fetched, so its commits may be only on %s: push it there, or start it again here.", b, host))
		}
	}
	return lines
}
