package plans

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
// is first settled to another host's claim on it, as applyClaims says, then
// picked up as Plan.Pickup says, which refuses it once settled and names
// the claiming plan; the lines saying what was settled come back with that
// refusal, so print them before it. Another host's plan X is claimed: its
// open work is taken into a plan Z of this host, as a carry's taking half
// does, Z is picked up, and a claimed event is logged on Z; nothing of X's
// is written, since only X's host writes X. A second pickup of X finds
// the same Z.
func (c Config) Pickup(ctx context.Context, plan string, o PickupOptions, now time.Time) (string, error) {
	x, err := c.Open(plan)
	if err != nil {
		return "", err
	}
	if x.Own {
		foreign, applied := c.claims(x.Name)
		applied = append(applied, settleClaims(foreign, now)...)
		out, err := x.pickup(o.Session, now, &claimScan{claims: foreign})
		if len(applied) > 0 {
			out = strings.Join(applied, "\n") + "\n" + out
		}
		return out, err
	}
	if o.Session == "" {
		return "", refusal.New("pickup adds the session it runs in to the plan it takes %s's work into, and none is named. Run it in a Claude Code or Codex session, or pass `--session HARNESS:ID`", x.Name)
	}
	z, watermark, err := c.takeForClaim(ctx, x, o, now)
	if err != nil {
		return "", err
	}
	out, err := z.Pickup(o.Session, now)
	if err != nil {
		return "", err
	}
	if err := z.recordClaim(x, watermark, now); err != nil {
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

// takeForClaim takes x's open work into the plan z of this host carried
// from x, making it the first time, and returns z and the watermark for
// its claim: the last event of x's log, read before the work, so an event
// x gains meanwhile comes after it, where its owner sees it.
func (c Config) takeForClaim(ctx context.Context, x Plan, o PickupOptions, now time.Time) (z Plan, watermark string, err error) {
	props, err := planHeading(x.file(""))
	if err != nil {
		return Plan{}, "", err
	}
	if to := props[propCarriedTo]; to != "" {
		return Plan{}, "", refusal.New("%s's work was carried to %s. Pick that one up: `agent-plan pickup %s`", x.Name, to, x.carriedToFile(to))
	}
	events, err := x.Events()
	if err != nil {
		return Plan{}, "", err
	}
	if len(events) > 0 {
		watermark = events[len(events)-1].ID
	}
	left, err := x.leftOver()
	if err != nil {
		return Plan{}, "", err
	}
	var worktrees []string
	if o.Worktree != "" {
		worktrees = []string{o.Worktree}
	}
	z, _, err = c.takeWork(ctx, x, left, CarryOptions{worktrees: worktrees}, now)
	if err != nil {
		return Plan{}, "", err
	}
	return z, watermark, nil
}

// recordClaim logs the plan's claim on x, with watermark, unless a claim
// stands. It is a pickup's last write: a plan without one is half-made,
// which applyClaims leaves alone and the next pickup of x finishes.
func (z Plan) recordClaim(x Plan, watermark string, now time.Time) error {
	events, err := z.Events()
	if err != nil {
		return err
	}
	if claimStands(events) {
		return nil
	}
	_, err = z.record(Event{Kind: claimedKind, Item: z.Name, Summary: "claims " + x.Name, Watermark: watermark}, now)
	return err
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

// claim is a plan z of another host carried from x, one of this host's,
// whose claim on x stands, read from x's log up to watermark.
type claim struct {
	x, z      Plan
	watermark string
}

// claims are the claims that stand on this host's plans, or on the plan
// named only alone unless it is "", and a line for each plan that could
// not be read for them.
func (c Config) claims(only string) ([]claim, []string) {
	others, failed, err := c.plans(func(host string) bool { return host != c.Host })
	if err != nil {
		return nil, []string{fmt.Sprintf("Could not look for other hosts' claims on this host's plans: %v", err)}
	}
	var out []claim
	var problems []string
	for _, name := range failed {
		problems = append(problems, fmt.Sprintf("Could not open %s to look for a claim on this host's plans.", name))
	}
	for _, z := range others {
		cl, ok, err := c.claimOf(z, only)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("Could not read %s for a claim on this host's plans: %v", z.Name, err))
		case ok:
			out = append(out, cl)
		}
	}
	return out, problems
}

// claimOf is z's claim, if z is carried from a plan of this host, named
// only unless only is "", and its claim stands.
func (c Config) claimOf(z Plan, only string) (claim, bool, error) {
	props, err := planHeading(z.file(""))
	if err != nil {
		return claim{}, false, err
	}
	from := props[propCarriedFrom]
	if from == "" || from[strings.LastIndex(from, ".")+1:] != c.Host || (only != "" && from != only) {
		return claim{}, false, nil
	}
	events, err := z.Events()
	if err != nil || !claimStands(events) {
		return claim{}, false, err
	}
	x, err := c.Open(filepath.Join(c.Dir, from+".org"))
	if err != nil {
		return claim{}, false, fmt.Errorf("it claims %s, which could not be opened: %w", from, err)
	}
	// A link in the plans directory can open another host's plan under
	// this host's name; settling it would write that host's files.
	if !x.Own || x.Name != from {
		return claim{}, false, fmt.Errorf("it claims %s, which opens %s, not a plan of this host's", from, x.Name)
	}
	cl := claim{x: x, z: z}
	for _, e := range events {
		if e.Kind == claimedKind {
			cl.watermark = e.Watermark
		}
	}
	return cl, true, nil
}

// applyClaims settles each of this host's plans, or the plan named only
// alone unless it is "", to the plan of another host whose claim on it
// stands, as a local carry would, and says what it did. An error settling
// one is a line of its own, so one plan cannot keep the others unsettled.
func (c Config) applyClaims(only string, now time.Time) []string {
	claims, lines := c.claims(only)
	return append(lines, settleClaims(claims, now)...)
}

// settleClaims settles each claim's plan to the plan claiming it, as
// applyClaims says, and says what it did.
func settleClaims(claims []claim, now time.Time) []string {
	var lines []string
	for _, cl := range claims {
		line, err := cl.apply(now)
		if err != nil {
			line = fmt.Sprintf("Could not settle %s to %s, which claims it: %v", cl.x.Name, cl.z.Name, err)
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// apply settles x to z. It first lists every event of x's log after the
// claim's watermark, on any item, in a question in x naming z, which a
// rerun finds again.
// An x already carried to z is settled again, which finishes a settling
// cut short and changes nothing otherwise; one carried elsewhere is left.
func (cl claim) apply(now time.Time) (string, error) {
	x, z := cl.x, cl.z
	props, err := planHeading(x.file(""))
	if err != nil {
		return "", err
	}
	switch to := props[propCarriedTo]; to {
	case z.Name:
		return "", x.settleTo(z, now)
	case "":
	default:
		return fmt.Sprintf("%s claims %s, whose work was carried to %s, so the claim was not applied. Withdraw it on %s: `agent-plan withdraw %s`",
			z.Name, x.Name, to, z.Host, z.file("")), nil
	}
	// leftOver's refusal comes before askLate's question, so a claim that
	// cannot be applied asks nothing.
	if _, err := x.leftOver(); err != nil {
		return "", err
	}
	asked, err := cl.askLate(now)
	if err != nil {
		return "", err
	}
	if err := x.settleTo(z, now); err != nil {
		return "", err
	}
	line := fmt.Sprintf("Settled %s to %s, which %s picked it up into.", x.Name, z.Name, z.Host)
	if asked != "" {
		line += fmt.Sprintf(" %s of %s asks what becomes of the work done on it since.", asked, x.Name)
	}
	return line, nil
}

// askLate asks in x about the events x's log gained after the claim's
// watermark, unless a question of x already names z, and returns the new
// question's ID, or "" for none. A watermark missing from the log counts
// every event as later.
func (cl claim) askLate(now time.Time) (string, error) {
	x, z := cl.x, cl.z
	events, err := x.Events()
	if err != nil {
		return "", err
	}
	if at := slices.IndexFunc(events, func(e Event) bool { return e.ID == cl.watermark }); at >= 0 {
		events = events[at+1:]
	}
	var late []string
	for _, e := range events {
		late = append(late, e.Item+" "+e.Kind)
	}
	if len(late) == 0 {
		return "", nil
	}
	own, err := x.items()
	if err != nil {
		return "", err
	}
	for id, it := range own {
		if questionID.MatchString(id) && strings.Contains(it.Title, z.Name) {
			return "", nil
		}
	}
	asked, err := x.Ask(AskOptions{
		Question:       fmt.Sprintf("Which of the work done here since %s claimed this plan does %s lack?", z.Host, z.Name),
		Recommendation: fmt.Sprintf("Bring it into %s on %s, then settle this question.", z.Name, z.Host),
		Context: fmt.Sprintf("This host logged %s after the last event %s read. Its open items were settled to %s all the same.",
			strings.Join(late, ", "), z.Name, z.Name),
	}, now)
	return asked.ID, err
}

// Withdraw withdraws the claim of plan, a plan of this host a pickup took
// another host's plan X's work into, by logging a withdrawn event on it;
// its CARRIED_FROM stays, so the IDs and decisions still lead back to X.
// X's owner then settles nothing to it, and a later pickup of X claims X
// again. Once the owner has settled X to it, the work is the plan's, and
// Withdraw refuses: picking it up on X's host moves the work back.
func (c Config) Withdraw(plan string, now time.Time) (string, error) {
	z, err := c.Open(plan)
	if err != nil {
		return "", err
	}
	if !z.Own {
		return "", refusal.New("%s is %s's plan, so only %s can withdraw its claim. Run `agent-plan withdraw %s` there", z.Name, z.Host, z.Host, z.Name)
	}
	props, err := planHeading(z.file(""))
	if err != nil {
		return "", err
	}
	from := props[propCarriedFrom]
	host := from[strings.LastIndex(from, ".")+1:]
	if from == "" || host == c.Host {
		return "", refusal.New("%s claims no other host's plan: its CARRIED_FROM is %q. Withdraw a plan `agent-plan pickup` took another host's plan's work into", z.Name, from)
	}
	events, err := z.Events()
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(events, func(e Event) bool { return e.Kind == claimedKind }) {
		return "", refusal.New("%s holds no claim on %s: its pickup stopped before claiming it. Pick %s up again to claim it: `agent-plan pickup %s`", z.Name, from, from, z.carriedToFile(from))
	}
	fromProps, err := planHeading(Plan{Dir: z.Dir, Name: from}.file(""))
	if err != nil {
		return "", fmt.Errorf("could not read %s to see whether %s settled it: %w", from, host, err)
	}
	if fromProps[propCarriedTo] == z.Name {
		return "", refusal.New("%s already settled %s to %s, so the work is %s's now. To move it back, pick %s up on %s: `agent-plan pickup %s`", host, from, z.Name, z.Name, z.Name, host, z.file(""))
	}
	if !claimStands(events) {
		return fmt.Sprintf("%s's claim on %s was already withdrawn.", z.Name, from), nil
	}
	if _, err := z.record(Event{Kind: withdrawnKind, Item: z.Name, Summary: "withdraws its claim on " + from}, now); err != nil {
		return "", err
	}
	return fmt.Sprintf("Withdrew %s's claim on %s: %s will not settle %s to it, and %s goes on there.", z.Name, from, host, from, from), nil
}

// ClaimState is a claim of Plan, on host Host, on another host's plan
// Claims.
type ClaimState struct {
	Plan   string `json:"plan"`
	Host   string `json:"host"`
	Claims string `json:"claims"`
	// SettledTo is Claims's CARRIED_TO in the copy this host has: Plan
	// once its owner settled the claim, another plan when its owner
	// carried it there instead, and empty while the claim waits.
	SettledTo string `json:"settledTo,omitempty"`
	// Withdrawn is whether the claim was withdrawn.
	Withdrawn bool `json:"withdrawn,omitempty"`
}

// Claims are p's claims: those of other hosts' plans on p its owner has
// not settled, or p's own on the plan it was carried from on another
// host. Each plan that could not be read for them is a line of problems,
// never a missing claim. It reads every other host's plan's heading, so
// status and brief call it, and Status, which every log calls, does not.
func (p Plan) Claims() ([]ClaimState, []string) {
	return p.claimsFrom(nil)
}

// claimScan is a scan of the other hosts' plans for claims on one plan,
// handed on by a caller that already made it, such as the owner's pickup,
// so each of those plans is read once; the caller has already reported
// the problems it found.
type claimScan struct {
	claims   []claim
	problems []string
}

// claimsFrom are p's Claims, taking the other hosts' claims on p from
// scan, or scanning for them when scan is nil. A plan it cannot read, and
// a claim on p that apply would refuse, are problems, never states.
func (p Plan) claimsFrom(scan *claimScan) ([]ClaimState, []string) {
	props, err := planHeading(p.file(""))
	if err != nil {
		return nil, []string{fmt.Sprintf("Could not read %s for its claims: %v", p.Name, err)}
	}
	out, problems := p.claimMade(props)
	if scan == nil {
		claims, found := Config{Dir: p.Dir, Host: p.Host}.claims(p.Name)
		scan = &claimScan{claims: claims, problems: found}
	}
	problems = append(problems, scan.problems...)
	var refused error
	checked := false
	for _, cl := range scan.claims {
		switch to := props[propCarriedTo]; to {
		case cl.z.Name:
			continue
		case "":
		default:
			problems = append(problems, fmt.Sprintf("%s on %s claims this plan, but its work was carried to %s, so the claim will not be applied. Withdraw it on %s: `agent-plan withdraw %s`", cl.z.Name, cl.z.Host, to, cl.z.Host, cl.z.file("")))
			continue
		}
		if !checked {
			_, refused = p.leftOver()
			checked = true
		}
		if refused != nil {
			problems = append(problems, fmt.Sprintf("%s on %s claims this plan, but it cannot be settled to it: %v", cl.z.Name, cl.z.Host, refused))
			continue
		}
		out = append(out, ClaimState{Plan: cl.z.Name, Host: cl.z.Host, Claims: p.Name})
	}
	return out, problems
}

// claimMade is the claim p, a plan of props, makes on another host's
// plan it was carried from, if any, and what kept it from being read.
func (p Plan) claimMade(props map[string]string) ([]ClaimState, []string) {
	from := props[propCarriedFrom]
	if from == "" || from[strings.LastIndex(from, ".")+1:] == p.Host {
		return nil, nil
	}
	events, err := p.Events()
	if err != nil {
		return nil, []string{fmt.Sprintf("Could not read %s's log for its claim: %v", p.Name, err)}
	}
	if !slices.ContainsFunc(events, func(e Event) bool { return e.Kind == claimedKind }) {
		return nil, nil
	}
	// The owner's scan opens only a plan with both files, so one without
	// its log is never settled.
	x := Plan{Dir: p.Dir, Name: from}
	fromProps, err := planHeading(x.file(""))
	if err == nil {
		_, err = os.Stat(x.log())
	}
	if err != nil {
		return nil, []string{fmt.Sprintf("Could not read %s to see whether it was settled to %s: %v", from, p.Name, err)}
	}
	return []ClaimState{{Plan: p.Name, Host: p.Host, Claims: from,
		SettledTo: fromProps[propCarriedTo],
		Withdrawn: !claimStands(events)}}, nil
}

// WithClaims is s, the status of p, with p's Claims and the plans that
// could not be read for them.
func (p Plan) WithClaims(s Status) Status {
	s.Claims, s.ClaimProblems = p.Claims()
	return s
}

// claimLines say the claims and problems of the plan named name, as
// Claims returns them, for status and brief.
func claimLines(name string, states []ClaimState, problems []string) []string {
	var out []string
	for _, s := range states {
		host := s.Claims[strings.LastIndex(s.Claims, ".")+1:]
		switch {
		case s.Plan != name:
			out = append(out, fmt.Sprintf("Claimed by %s on %s: %s settles this plan to it at its next sync or pickup, asking first about work done here since. To keep the work here, withdraw it on %s: `agent-plan withdraw %s`",
				s.Plan, s.Host, host, s.Host, s.Plan))
		// Settling comes first: a withdrawal logged before this host pulled
		// the owner's settling leaves both, and the work is then this plan's.
		case s.SettledTo == s.Plan && s.Withdrawn:
			out = append(out, fmt.Sprintf("Claims %s: %s settled it to this plan before the withdrawal reached it, so the work is this plan's. To move it back, pick this plan up on %s: `agent-plan pickup %s`", s.Claims, host, host, s.Plan))
		case s.SettledTo == s.Plan:
			out = append(out, fmt.Sprintf("Claims %s: %s settled it to this plan.", s.Claims, host))
		case s.SettledTo != "" && !s.Withdrawn:
			out = append(out, fmt.Sprintf("Claims %s: %s carried it to %s, not to this plan, so the claim will never be applied and this plan's copies of its items duplicate those in %s. Withdraw it: `agent-plan withdraw %s`", s.Claims, host, s.SettledTo, s.SettledTo, s.Plan))
		case s.Withdrawn:
			out = append(out, fmt.Sprintf("Claim on %s withdrawn: %s goes on with it.", s.Claims, host))
		default:
			out = append(out, fmt.Sprintf("Claims %s: %s has not settled it to this plan, as this host's copy shows; it does at its next sync or pickup.", s.Claims, host))
		}
	}
	return append(out, problems...)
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
	refs, err := git.In(ctx).Run("-C", worktree, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/")
	if err != nil {
		return []string{fmt.Sprintf("Could not read origin's branches in %s: %v", worktree, err)}
	}
	onOrigin := strings.Fields(refs)
	var lines []string
	for _, b := range branches {
		if !slices.Contains(onOrigin, "refs/remotes/origin/"+b) {
			lines = append(lines, fmt.Sprintf("%s is not on origin as last fetched, so its commits may be only on %s: push it there, or start it again here.", b, host))
		}
	}
	return lines
}
