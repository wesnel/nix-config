package plans

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// OpenKinds are the kinds of an open item: a hand-back's command or a
// sign-pass waiting on the operator, a question the operator can answer
// now, a retro proposal, a brag item waiting for approval, a ready step,
// and an open follow-up.
var OpenKinds = []string{"waiting", "question", "retro", "brag", "step", "follow-up"}

// Unreadable is the Kind of the OpenItem Config.OpenItems lists for a plan
// it could not read: its Item is the plan's name and its Title the error.
// It is not one of OpenKinds, so no filter leaves it out.
const Unreadable = "unreadable"

// OpenItem is one thing left open in a plan of any host, with the plan it
// belongs to, so that a listing can group items by any of the plan's
// fields.
type OpenItem struct {
	// Kind is one of OpenKinds, or Unreadable.
	Kind      string `json:"kind"`
	Plan      string `json:"plan"`
	PlanTitle string `json:"planTitle"`
	// Host is the plan's host, from its file name.
	Host string `json:"host"`
	// Workstream and WorkstreamID are the plan's workstream's title and
	// file-level ID, "" for a plan in none.
	Workstream   string `json:"workstream,omitempty"`
	WorkstreamID string `json:"workstreamId,omitempty"`
	// Halted is a plan whose STATUS is halted.
	Halted bool `json:"halted,omitempty"`
	// Item is the item's ID, or the plan's for a sign-pass.
	Item  string `json:"item"`
	Part  string `json:"part,omitempty"`
	Title string `json:"title"`
	// Time is the log's time of the item's own event: a question's asked,
	// a follow-up's discovered, a hand-back or a sign-pass request; for a
	// step, its first event. An item with none takes its plan's first.
	Time string `json:"time"`
	// Command and Dir are a hand-back's; Sign and Branch a sign-pass's.
	Command string `json:"command,omitempty"`
	Dir     string `json:"dir,omitempty"`
	Sign    string `json:"sign,omitempty"`
	Branch  string `json:"branch,omitempty"`
}

// OpenFilter keeps the items of Kind, or of every kind for "", whose
// time is at or after Since and before Before, each the zero time to keep
// all, in the plans that each of Plans, Workstreams and Repos keeps, or
// all for an empty one.
// Plans keeps the plans it names (agent-plan's PLAN: a file or a name),
// Workstreams those in a workstream it names (a title, slug or name, as
// agent-plan workstream list gives), and Repos those whose REPOSITORIES
// name one of them, as owner/name or by the name alone. A plan or
// workstream that names none is refused.
type OpenFilter struct {
	Kind        string
	Since       time.Time
	Before      time.Time
	Plans       []string
	Workstreams []string
	Repos       []string
}

// ParseTime reads the value s of the flag named flag, such as "--since",
// a day as 2006-01-02 or a time as 2006-01-02 15:04, in loc.
func ParseTime(flag, s string, loc *time.Location) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, refusal.New("%q is not a day or a time. Pass `%s 'YYYY-MM-DD'` or `%s 'YYYY-MM-DD HH:MM'`", s, flag, flag)
}

// logTime is the layout of a log event's time.
const logTime = "[2006-01-02 Mon 15:04]"

// OpenItems are the open items of every host's plans, halted ones
// included, that f keeps, grouped by their plan's workstream: the
// workstreams in the order of their newest plan, then the plans in none;
// within each, newest plan first. A plan that cannot be read, or that Open
// refuses, is listed as an Unreadable item beside the rest, whatever the
// kind and times kept, unless the plan, workstream or repository filters
// leave it out; it is not an error, which only a failure to list the plans
// or their workstreams' titles is.
func (c Config) OpenItems(f OpenFilter, now time.Time) ([]OpenItem, error) {
	if f.Kind != "" && !oneOf(f.Kind, OpenKinds) {
		return nil, refusal.New("%q is not a kind of open item. Pass `--kind` with one of %s", f.Kind, strings.Join(OpenKinds, ", "))
	}
	ps, failed, err := c.Plans()
	if err != nil {
		return nil, err
	}
	keep, err := c.openPlans(f, failed)
	if err != nil {
		return nil, err
	}
	titles, titlesErr := c.WorkstreamTitles()
	out := []OpenItem{}
	for _, p := range ps {
		if ok, err := keep(p); err != nil {
			out = append(out, unreadable(p, err))
			continue
		} else if !ok {
			continue
		}
		items, err := p.openItemsInWorkstream(now, titles)
		if err != nil {
			out = append(out, unreadable(p, err))
			continue
		}
		for _, it := range items {
			if f.includes(it, now.Location()) {
				out = append(out, it)
			}
		}
	}
	out = append(out, c.refused(failed, keep)...)
	byWorkstream(out)
	return out, titlesErr
}

// unreadable is the Unreadable item of plan p, which err kept from being
// read.
func unreadable(p Plan, err error) OpenItem {
	return OpenItem{Kind: Unreadable, Plan: p.Name, Host: p.Host, Item: p.Name, Title: err.Error()}
}

// refused is the Unreadable items of the plans named failed, which Plans
// could not list, that keep does not leave out, each with why Open
// refuses it.
func (c Config) refused(failed []string, keep func(Plan) (bool, error)) []OpenItem {
	var out []OpenItem
	for _, name := range failed {
		p := Plan{Dir: c.Dir, Name: name, Host: planFile.FindStringSubmatch(name + ".org")[2]}
		if ok, err := keep(p); err == nil && !ok {
			continue
		}
		_, err := c.Open(p.File())
		if err == nil {
			err = errors.New("refused while listing the plans")
		}
		out = append(out, unreadable(p, err))
	}
	return out
}

// byWorkstream groups items by workstream, in the order of each one's
// first item, keeping their order within each and the items in no
// workstream last.
func byWorkstream(items []OpenItem) {
	rank := map[string]int{"": len(items)}
	for i, it := range items {
		if _, ok := rank[it.WorkstreamID]; !ok {
			rank[it.WorkstreamID] = i
		}
	}
	slices.SortStableFunc(items, func(a, b OpenItem) int { return rank[a.WorkstreamID] - rank[b.WorkstreamID] })
}

// openPlans reports whether f's Plans, Workstreams and Repos keep a plan,
// refusing a plan or workstream that names none. failed are the names of
// the plans Open refused, which f's Plans may name. The predicate's error
// is a plan file it could not read to judge the plan.
func (c Config) openPlans(f OpenFilter, failed []string) (func(Plan) (bool, error), error) {
	names, streams, err := c.filterNames(f, failed)
	if err != nil {
		return nil, err
	}
	inRepo := func(repo string) bool {
		return slices.ContainsFunc(f.Repos, func(r string) bool { return repo == r || strings.HasSuffix(repo, "/"+r) })
	}
	return func(p Plan) (bool, error) {
		if len(names) > 0 && !names[p.Name] {
			return false, nil
		}
		if len(streams) > 0 {
			ws, err := p.Workstream()
			if err != nil || !streams[ws.ID] {
				return false, err
			}
		}
		if len(f.Repos) > 0 {
			props, err := planHeading(p.file(""))
			if err != nil {
				return false, err
			}
			return slices.ContainsFunc(strings.Fields(props["REPOSITORIES"]), inRepo), nil
		}
		return true, nil
	}, nil
}

// filterNames are the names of the plans f's Plans name and the IDs of the
// workstreams its Workstreams name, refusing one that names none. A plan
// named failed, which Open refuses, is kept by its name or any of its
// files in the plans directory, so it is listed as unreadable.
func (c Config) filterNames(f OpenFilter, failed []string) (names, streams map[string]bool, err error) {
	names, streams = map[string]bool{}, map[string]bool{}
	for _, arg := range f.Plans {
		p, err := c.Open(arg)
		if err != nil {
			name := c.failedName(arg, failed)
			if name == "" {
				return nil, nil, err
			}
			names[name] = true
			continue
		}
		names[p.Name] = true
	}
	for _, name := range f.Workstreams {
		w, err := c.workstreamNamed(name)
		if err != nil {
			return nil, nil, err
		}
		streams[w.ID] = true
	}
	return names, streams, nil
}

// failedName is the name in failed that arg names, as a name or as one of
// the plan's files in the plans directory (its own, its log or a part's),
// or "".
func (c Config) failedName(arg string, failed []string) string {
	name := strings.TrimSuffix(filepath.Base(arg), ".org")
	if m := planFile.FindStringSubmatch(filepath.Base(arg)); m != nil {
		name = m[1]
	}
	if strings.Contains(arg, "/") {
		dir, err := filepath.EvalSymlinks(filepath.Dir(arg))
		root, rerr := filepath.EvalSymlinks(c.Dir)
		if err != nil || rerr != nil || dir != root {
			return ""
		}
	}
	if !slices.Contains(failed, name) {
		return ""
	}
	return name
}

// OpenItems are the plan's open items as at now, its parts' included:
// what waits on the operator, the questions they can answer now, the
// ready steps and the open follow-ups, in that order.
func (p Plan) OpenItems(now time.Time) ([]OpenItem, error) {
	st, err := p.StatusAt(now)
	if err != nil {
		return nil, err
	}
	list, err := p.itemList()
	if err != nil {
		return nil, err
	}
	events, err := p.Events()
	if err != nil {
		return nil, err
	}
	waits, err := p.Waiting()
	if err != nil {
		return nil, err
	}
	qs, err := p.Questions(true)
	if err != nil {
		return nil, err
	}
	at := eventTimes(events)
	byID := map[string]item{}
	for _, it := range list {
		byID[it.ID] = it
	}
	open := func(kind, id string) OpenItem {
		return OpenItem{Kind: kind, Plan: p.Name, PlanTitle: st.Title, Host: p.Host, Halted: st.State == "halted", Item: id,
			Part: byID[id].Part, Title: byID[id].Title}
	}

	out := []OpenItem{}
	for _, w := range waits {
		it := open("waiting", w.Item)
		it.Title, it.Time, it.Command, it.Dir = w.Summary, w.Time, w.Command, w.Dir
		out = append(out, it)
	}
	for _, e := range pendingSigns(events) {
		it := open("waiting", e.Item)
		it.Title, it.Time, it.Sign, it.Branch, it.Dir = "sign-pass "+e.Sign, e.Time, e.Sign, e.Branch, e.Worktree
		out = append(out, it)
	}
	for _, q := range Askable(qs) {
		it := open(q.OpenKind(), q.ID)
		it.Part, it.Title, it.Time = q.Part, q.Question, at(q.ID, "asked")
		out = append(out, it)
	}
	for _, id := range st.ReadySteps {
		it := open("step", id)
		it.Time = at(id, "")
		out = append(out, it)
	}
	for _, id := range st.Followups {
		it := open("follow-up", id)
		it.Time = at(id, "discovered")
		out = append(out, it)
	}
	return out, nil
}

// pendingSigns are the sign-requested events of events with no result
// logged: passes handed to the operator and not yet run.
func pendingSigns(events []Event) []Event {
	finished := map[string]bool{}
	for _, e := range events {
		if oneOf(e.Kind, signResultKinds) {
			finished[e.Sign] = true
		}
	}
	var out []Event
	for _, e := range events {
		if e.Kind == signRequested && !finished[e.Sign] {
			out = append(out, e)
		}
	}
	return out
}

// OpenItemsOrg is items as Org: under a heading per workstream, "none" for
// plans in none, and under it one per plan naming its host, in the order
// the items come, one line each.
func OpenItemsOrg(items []OpenItem) string {
	if len(items) == 0 {
		return "No open items.\n"
	}
	var b strings.Builder
	stream, group := "-", ""
	for _, it := range items {
		if it.WorkstreamID != stream {
			stream, group = it.WorkstreamID, ""
			title := it.Workstream
			switch {
			case stream == "":
				title = "none"
			case title == "":
				title = "id:" + stream
			}
			fmt.Fprintf(&b, "* %s\n", title)
		}
		if it.Plan != group {
			group = it.Plan
			if it.PlanTitle == "" {
				fmt.Fprintf(&b, "** %s on %s", it.Plan, it.Host)
			} else {
				fmt.Fprintf(&b, "** %s (%s) on %s", it.PlanTitle, it.Plan, it.Host)
			}
			if it.Halted {
				b.WriteString(" halted")
			}
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "- %s %s %s :: %s", it.Kind, it.Item, it.Time, it.Title)
		if it.Command != "" {
			fmt.Fprintf(&b, ": `%s`", it.Command)
		}
		if it.Dir != "" {
			fmt.Fprintf(&b, " in %s", it.Dir)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (f OpenFilter) includes(it OpenItem, loc *time.Location) bool {
	if f.Kind != "" && it.Kind != f.Kind {
		return false
	}
	at, err := time.ParseInLocation(logTime, it.Time, loc)
	return (f.Since.IsZero() || err == nil && !at.Before(f.Since)) &&
		(f.Before.IsZero() || err == nil && at.Before(f.Before))
}

// eventTimes looks up an item's first event of kind, or any kind for "";
// an item without one uses its plan's first event.
func eventTimes(events []Event) func(string, string) string {
	first := map[string]string{}
	for _, e := range events {
		if first[e.Item] == "" {
			first[e.Item] = e.Time
		}
	}
	created := ""
	if len(events) > 0 {
		created = events[0].Time
	}
	return func(id, kind string) string {
		if kind == "" {
			if t := first[id]; t != "" {
				return t
			}
			return created
		}
		for _, e := range events {
			if e.Item == id && e.Kind == kind {
				return e.Time
			}
		}
		return created
	}
}

func (p Plan) openItemsInWorkstream(now time.Time, titles map[string]string) ([]OpenItem, error) {
	items, err := p.OpenItems(now)
	if err == nil {
		var ws WorkstreamRef
		if ws, err = p.Workstream(); ws.ID != "" && titles[ws.ID] != "" {
			ws.Title = titles[ws.ID]
		}
		for i := range items {
			items[i].Workstream, items[i].WorkstreamID = ws.Title, ws.ID
		}
	}
	return items, err
}
