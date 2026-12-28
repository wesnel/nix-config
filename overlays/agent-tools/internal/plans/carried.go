package plans

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// Nothing here carries a plan any more: a plan covers its change across
// sessions. Stored plans still hold what a carry wrote, which is read
// and never written: the old plan's CARRIED_TO names the plan its open
// work went to, that plan's CARRIED_FROM names the old one, each carried
// item kept its ID, and the old plan's log holds a carried event for it.
const (
	propCarriedTo   = "CARRIED_TO"
	propCarriedFrom = "CARRIED_FROM"
)

// carriedFrom is the plan the plan's CARRIED_FROM names, or a Plan with no
// name where it names none. Its host is the one its name ends in, which
// is another host's where the work was picked up across hosts; it is
// this host's own only where that host is p's and p is.
func (p Plan) carriedFrom() (Plan, error) {
	props, err := planHeading(p.file(""))
	name := props[propCarriedFrom]
	if err != nil || name == "" {
		return Plan{}, err
	}
	host := name[strings.LastIndex(name, ".")+1:]
	return Plan{Dir: p.Dir, Name: name, Host: host, Own: p.Own && host == p.Host, Repo: p.Repo}, nil
}

// CarriedTo is the name of the plan the plan's work was carried to, or ""
// for one carried nowhere.
func (p Plan) CarriedTo() string {
	props, _ := planHeading(p.file(""))
	return props[propCarriedTo]
}

// carriedChain are the plans the plan's work was carried from, nearest
// first; a plan deleted since ends the chain, and one that cannot be read
// is an error, since it may hold IDs and decisions the chain's readers
// need. With that error come the plans read before it, without it.
func (p Plan) carriedChain() ([]Plan, error) {
	var out []Plan
	seen := map[string]bool{p.Name: true}
	q, err := p.carriedFrom()
	for err == nil && q.Name != "" && !seen[q.Name] {
		if _, err := os.Stat(q.file("")); errors.Is(err, fs.ErrNotExist) {
			break
		} else if err != nil {
			return out, err
		}
		next, err := q.carriedFrom()
		if err != nil {
			return out, err
		}
		seen[q.Name] = true
		out = append(out, q)
		q = next
	}
	return out, err
}

// carryLines are the lines a brief starts with to say which plan the
// plan's work came from and which it went to.
func (p Plan) carryLines() []string {
	props, err := planHeading(p.file(""))
	if err != nil {
		return nil
	}
	var out []string
	if from := props[propCarriedFrom]; from != "" {
		out = append(out, "Carried from: "+from)
	}
	if to := props[propCarriedTo]; to != "" {
		out = append(out, "Carried to: "+to+", which takes what is new")
	}
	return out
}

// lastCarriedTo is the last of this host's plans along p's chain of
// CARRIED_TO, or p where it was carried nowhere: another host's plan, which
// this host does not write, is passed through, and a plan named that cannot
// be opened, or one already passed, ends the chain.
func (c Config) lastCarriedTo(p Plan) Plan {
	last := p
	seen := map[string]bool{p.Name: true}
	for {
		props, err := planHeading(p.file(""))
		if err != nil || props[propCarriedTo] == "" || seen[props[propCarriedTo]] {
			return last
		}
		next, err := c.Open(props[propCarriedTo])
		if err != nil {
			return last
		}
		seen[next.Name], p = true, next
		if next.Own {
			last = next
		}
	}
}

// lineKeyword is the keyword a heading line starts with, or "".
func lineKeyword(line string) string {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return ""
	}
	return fields[1]
}

// checkOpen refuses new work in a plan whose work was carried on: it
// belongs in the plan it was carried to.
func (p Plan) checkOpen() error {
	props, err := planHeading(p.file(""))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if to := props[propCarriedTo]; to != "" {
		return refusal.New("%s's work was carried to %s, which takes what is new. Run the same command with `%s` as its plan",
			p.Name, to, p.carriedToFile(to))
	}
	return nil
}

// carriedToFile is the file of the plan named to, beside the plan's.
func (p Plan) carriedToFile(to string) string { return Plan{Dir: p.Dir, Name: to}.file("") }
