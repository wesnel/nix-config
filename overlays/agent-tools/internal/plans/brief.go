package plans

import (
	"fmt"
	"strings"
	"time"
)

// Brief is what an agent needs from the plan to go on after its
// conversation was compacted: the goal, the decisions, what is ready, the
// questions the operator can answer now, the steps done but not verified,
// how many follow-ups are open, and any structure drift.
func (p Plan) Brief(now time.Time) (string, error) {
	return p.brief(now, nil)
}

// brief is Brief, taking the other hosts' claims on p from scan, as
// claimsFrom says.
func (p Plan) brief(now time.Time, scan *claimScan) (string, error) {
	s, err := p.StatusAt(now)
	if err != nil {
		return "", err
	}
	ds, err := p.Decisions(true)
	if err != nil {
		return "", err
	}
	qs, err := p.Questions(true)
	if err != nil {
		return "", err
	}
	goal, err := p.Goal("")
	if err != nil {
		goal = "none written\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Brief of plan %s, %s:\n", p.file(""), s.Title)
	for _, line := range p.carryLines() {
		b.WriteString(line + "\n")
	}
	states, problems := p.claimsFrom(scan)
	for _, line := range claimLines(p.Name, states, problems) {
		b.WriteString(line + "\n")
	}
	b.WriteString("Goal:\n" + goal)
	b.WriteString("Decided:\n")
	if len(ds) == 0 {
		b.WriteString("none\n")
	}
	b.WriteString(strings.TrimPrefix(DecisionsOrg(ds), "No decisions.\n"))
	// The decisions the carried work was planned under, and the steps done
	// but not verified, stay in the plans it was carried from.
	chain, err := p.carriedChain()
	if err != nil {
		return "", err
	}
	for _, from := range chain {
		ds, err := from.Decisions(true)
		if err != nil {
			return "", err
		}
		if len(ds) > 0 {
			b.WriteString("Decided in " + from.Name + ":\n" + DecisionsOrg(ds))
		}
		fs, err := from.StatusAt(now)
		if err != nil {
			return "", err
		}
		if len(fs.DoneNotVerified) > 0 {
			b.WriteString("Done, not verified in " + from.Name + ": " + list(fs.DoneNotVerified) + "\n")
		}
	}
	var askable []string
	for _, q := range Askable(qs) {
		askable = append(askable, q.ID)
	}
	fmt.Fprintf(&b, "Steps ready: %s\nParts ready to start: %s\nQuestions for the operator: %s\nDone, not verified: %s\nFollow-ups open: %d\n",
		list(s.ReadySteps), list(s.Ready), list(askable), list(s.DoneNotVerified), len(s.Followups))
	if line := s.structureLine(); line != "" {
		b.WriteString(line + "\n")
	}
	return b.String(), nil
}
