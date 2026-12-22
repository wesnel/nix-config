package plans

import (
	"fmt"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// pickupLine is the command that picks up the plan named name. It names the
// plan alone, never a path, since every host's plans directory resolves the
// name and the operator may paste the line on another host.
func pickupLine(name string) string { return "`agent-plan pickup " + name + "`" }

// pickupPrompt is the line carry prints for the operator to paste into a
// fresh session, which picks the plan up from it.
func pickupPrompt(p Plan) string {
	return fmt.Sprintf("Pick up the plan %s: run %s, and go on from what it prints.", p.Name, pickupLine(p.Name))
}

// Pickup adds session, as harness:id, to the plan's SESSIONS, sets its
// STATUS working, and returns what the session reads first: the skills
// the plan works under, its open follow-ups, and its brief. A plan halted
// after planning is picked up as it is; one whose work was carried on is
// refused, naming the plan that holds it, and so is another host's plan,
// with the line to run on that host. A second run in the same session
// changes nothing.
func (p Plan) Pickup(session string, now time.Time) (string, error) {
	return p.pickup(session, now, nil)
}

// pickup is Pickup, its brief taking the other hosts' claims on p from
// scan, as claimsFrom says.
func (p Plan) pickup(session string, now time.Time, scan *claimScan) (string, error) {
	if !p.Own {
		return "", refusal.New("%s is %s's plan, and only agent-plan on %s writes its files. Pick it up in a session on %s: %s", p.Name, p.Host, p.Host, p.Host, pickupLine(p.Name))
	}
	if session == "" {
		return "", refusal.New("pickup adds the session it runs in to %s, and none is named. Run it in a Claude Code or Codex session, or pass `--session HARNESS:ID`", p.Name)
	}
	props, err := planHeading(p.file(""))
	if err != nil {
		return "", err
	}
	if to := props[propCarriedTo]; to != "" {
		return "", refusal.New("%s's work was carried to %s. Pick that one up: %s", p.Name, to, pickupLine(to))
	}
	if _, err := p.AddToProperty("", "SESSIONS", session, now); err != nil {
		return "", err
	}
	if props["STATUS"] != "working" {
		if err := p.SetProperty("", "STATUS", []string{"working"}, now); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Picked up plan %s in session %s.\n", p.file(""), session)
	if skills := strings.Fields(props["SKILLS"]); len(skills) > 0 {
		fmt.Fprintf(&b, "Load these skills before going on: %s\n", strings.Join(skills, " "))
	}
	s, err := p.StatusAt(now)
	if err != nil {
		return "", err
	}
	if len(s.Followups) > 0 {
		items, err := p.items()
		if err != nil {
			return "", err
		}
		b.WriteString("Follow-ups open, outside the plan's job until made a step:\n")
		for _, id := range s.Followups {
			fmt.Fprintf(&b, "- %s %s\n", id, items[id].Title)
		}
	}
	brief, err := p.brief(now, scan)
	if err != nil {
		return "", err
	}
	b.WriteString(brief)
	return b.String(), nil
}
