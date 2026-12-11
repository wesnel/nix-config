package export

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"html/template"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/plans"
)

// Mirror renders a self-contained, sanitized snapshot of one plan, or every
// host's open items when planFile is empty. It reads local sources only.
// One plan's snapshot is complete, and refused on an incomplete read or
// over agentplans.MaxSnapshot. The aggregate names each plan Open refused
// in place of its items. The aggregate lists each plan's
// Plan.OpenItems; where that is over agentplans.MaxSnapshot, the fewest
// oldest plans that bring it within show only their counts, and a line
// says how many items those hold and that agent-plan open lists them.
// Where every plan shown by its counts is still over, the fewest oldest
// plans that bring it within are left out too, and that line says how many.
func Mirror(ctx context.Context, c plans.Config, planFile string, now time.Time) ([]byte, error) {
	if _, err := os.ReadDir(c.Dir); err != nil {
		return nil, err
	}
	var all []plans.Plan
	var failed []string
	if planFile != "" {
		p, err := c.Open(planFile)
		if err != nil {
			return nil, err
		}
		all = []plans.Plan{p}
	} else {
		var err error
		if all, failed, err = c.Plans(); err != nil {
			return nil, err
		}
	}
	titles, err := c.WorkstreamTitles()
	if err != nil {
		return nil, err
	}
	sync, err := SyncOf(ctx, c, now)
	if err != nil {
		return nil, err
	}
	doc := mirrorDocument{Title: "All open plan items", Collected: stamp(now), Host: mirrorText(c.Host), Fetched: sync.Fetched, Sources: len(all), Aggregate: planFile == ""}
	if planFile != "" {
		doc.Title = "Current plan"
	}
	for _, name := range failed {
		doc.Unreadable = append(doc.Unreadable, mirrorText(name))
	}
	for _, p := range all {
		out, err := mirrorPlanOf(ctx, c, p, titles, now, planFile != "")
		if err != nil {
			return nil, fmt.Errorf("mirror incomplete: %w", err)
		}
		if planFile != "" || len(out.Items) > 0 {
			doc.Plans = append(doc.Plans, out)
		}
	}
	b, err := renderMirror(doc.fitted())
	if err != nil {
		return nil, err
	}
	if len(b) > agentplans.MaxSnapshot {
		return nil, fmt.Errorf("mirror exceeds the %d KiB visualization limit (%d bytes)", agentplans.MaxSnapshot>>10, len(b))
	}
	return b, nil
}

func renderMirror(doc mirrorDocument) ([]byte, error) {
	var b bytes.Buffer
	err := mirrorTemplate.Execute(&b, doc)
	return b.Bytes(), err
}

type mirrorDocument struct {
	Title, Collected, Host, Fetched string
	Sources                         int
	Aggregate                       bool
	// More counts the open items of the plans shown by their counts alone
	// or left out, and Omitted the plans left out.
	More, Omitted int
	// Unreadable names the aggregate's plans that Open refused, as
	// agent-plan open lists them.
	Unreadable []string
	Plans      []mirrorPlan
}

// fitted is an aggregate doc with the fewest of its last plans collapsed for
// its rendering to fit agentplans.MaxSnapshot; where collapsing every plan
// does not fit, every plan collapsed and the fewest last left out, or all of
// them where none fits. One plan's snapshot is returned whole. c.Plans lists
// newest first, so the last are the oldest.
func (doc mirrorDocument) fitted() mirrorDocument {
	fits := func(d mirrorDocument) bool {
		b, err := renderMirror(d)
		return err == nil && len(b) <= agentplans.MaxSnapshot
	}
	n := len(doc.Plans)
	if !doc.Aggregate || fits(doc) {
		return doc
	}
	// fewest is the least k of 1 to n for which fits(of(k)), else n. The
	// first plan collapsed adds the "N more" line and the first left out
	// its clause, either of which can make the page larger than none, so
	// each search covers one plan or more.
	fewest := func(of func(k int) mirrorDocument) mirrorDocument {
		return of(min(n, 1+sort.Search(n, func(k int) bool { return fits(of(k + 1)) })))
	}
	if all := doc.collapse(n); !fits(all) {
		return fewest(all.omit)
	}
	return fewest(doc.collapse)
}

// collapse is doc with its last k plans shown by their counts alone.
func (doc mirrorDocument) collapse(k int) mirrorDocument {
	doc.Plans = slices.Clone(doc.Plans)
	for i := len(doc.Plans) - k; i < len(doc.Plans); i++ {
		doc.Plans[i].Collapsed = true
		doc.More += len(doc.Plans[i].Items)
	}
	return doc
}

// omit is doc with its last k plans left out; their items stay in More.
func (doc mirrorDocument) omit(k int) mirrorDocument {
	doc.Plans = doc.Plans[:len(doc.Plans)-k]
	doc.Omitted += k
	return doc
}

type mirrorPlan struct {
	ID, Title, Goal, Status, Host, Updated, Source, Workstream string
	// Items and Counts are the aggregate's: the plan's Plan.OpenItems, and
	// their number by kind, which a Collapsed plan shows in their place.
	Items     []mirrorItem
	Counts    string
	Collapsed bool
	Steps     []mirrorStep
	Parts     []mirrorStep
	Questions []mirrorQuestion
	Decisions []Decision
	Followups []Followup
	Waiting   []mirrorWait
}

type mirrorItem struct {
	Kind, ID, Title, Part string
	mirrorTiming
}

type mirrorTiming struct{ After, Scheduled string }
type mirrorStep struct {
	Step
	mirrorTiming
}
type mirrorQuestion struct {
	Question
	mirrorTiming
	Ready bool
}
type mirrorWait struct{ ID, Title string }

func mirrorText(s string) string { return text(s, int(^uint(0)>>1)) }

func timingOf(t plans.ItemTiming) mirrorTiming {
	o := mirrorTiming{After: mirrorText(strings.Join(t.After, ", "))}
	if !t.Scheduled.IsZero() {
		layout := "2006-01-02"
		if t.ScheduledHasTime {
			layout += " 15:04"
		}
		o.Scheduled = t.Scheduled.Format(layout)
	}
	return o
}

func mirrorPlanOf(ctx context.Context, c plans.Config, p plans.Plan, titles map[string]string, now time.Time, full bool) (mirrorPlan, error) {
	st, err := p.StatusAt(now)
	if err != nil {
		return mirrorPlan{}, err
	}
	out := mirrorPlan{ID: mirrorText(p.Name), Title: mirrorText(st.Title), Status: st.State, Host: mirrorText(p.Host), Source: "Local log event"}
	if !state.MatchString(out.Status) {
		out.Status = "unknown"
	}
	if !p.Own {
		out.Source = "Last arrived log commit"
	}
	if out.Updated, err = updated(ctx, c, p); err != nil {
		return out, err
	}
	ws, err := p.Workstream()
	if err != nil {
		return out, err
	}
	if titles[ws.ID] != "" {
		ws.Title = titles[ws.ID]
	}
	out.Workstream = mirrorText(ws.Title)
	timings, err := p.ItemTiming()
	if err != nil {
		return out, err
	}
	items, err := p.OpenItems(now)
	if err != nil {
		return out, err
	}
	if !full {
		out.Items, out.Counts = mirrorItems(items, timings)
		return out, nil
	}
	steps, err := p.InSection("Steps")
	if err != nil {
		return out, err
	}
	out.Steps = mirrorSteps(st, steps, timings)
	out.Parts, err = mirrorParts(p, st, timings)
	if err != nil {
		return out, err
	}
	qs, err := p.Questions(true)
	if err != nil {
		return out, err
	}
	out.Questions = mirrorQuestions(qs, timings, now)
	out.Goal, out.Decisions, err = mirrorDetails(p)
	if err != nil {
		return out, err
	}
	for _, it := range items {
		switch it.Kind {
		case "follow-up":
			out.Followups = append(out.Followups, Followup{ID: mirrorText(it.Item), Title: mirrorText(it.Title)})
		case "waiting":
			out.Waiting = append(out.Waiting, mirrorWait{ID: mirrorText(it.Item), Title: waitTitle(it)})
		}
	}
	return out, nil
}

// waitTitle names what it waits for, never its summary or command, which
// may hold paths and text the page must not show.
func waitTitle(it plans.OpenItem) string {
	if it.Sign != "" {
		return "Signing pending"
	}
	return "Hand-back pending"
}

func mirrorItems(items []plans.OpenItem, timings map[string]plans.ItemTiming) ([]mirrorItem, string) {
	var out []mirrorItem
	var kinds []string
	count := map[string]int{}
	for _, it := range items {
		mi := mirrorItem{Kind: mirrorText(it.Kind), ID: mirrorText(it.Item), Title: mirrorText(it.Title), Part: mirrorText(it.Part)}
		// An open item's After is met; a waiting one's timing is its item's.
		if it.Kind == "waiting" {
			mi.Title = waitTitle(it)
		} else {
			mi.Scheduled = timingOf(timings[it.Item]).Scheduled
		}
		if count[mi.Kind] == 0 {
			kinds = append(kinds, mi.Kind)
		}
		count[mi.Kind]++
		out = append(out, mi)
	}
	counts := make([]string, len(kinds))
	for i, k := range kinds {
		counts[i] = fmt.Sprintf("%s %d", k, count[k])
	}
	noun := "items"
	if len(out) == 1 {
		noun = "item"
	}
	return out, fmt.Sprintf("%d open %s (%s)", len(out), noun, strings.Join(counts, " · "))
}

func mirrorSteps(st plans.Status, steps map[string]bool, timings map[string]plans.ItemTiming) []mirrorStep {
	var out []mirrorStep
	for _, s := range st.Steps {
		if !steps[s.ID] {
			continue
		}
		keyword := s.Keyword
		if !keywords[keyword] {
			keyword = "unknown"
		}
		out = append(out, mirrorStep{Step: Step{ID: mirrorText(s.ID), Title: mirrorText(s.Title), Keyword: keyword, Ready: slices.Contains(st.ReadySteps, s.ID)}, mirrorTiming: timingOf(timings[s.ID])})
	}
	return out
}

func mirrorParts(p plans.Plan, st plans.Status, timings map[string]plans.ItemTiming) ([]mirrorStep, error) {
	parts, err := p.Distribution()
	if err != nil {
		return nil, err
	}
	var out []mirrorStep
	for _, part := range parts {
		out = append(out, mirrorStep{Step: Step{ID: mirrorText(part.ID), Title: mirrorText(part.Title), Keyword: part.Keyword, Ready: slices.Contains(st.Ready, part.ID)}, mirrorTiming: timingOf(timings[part.ID])})
	}
	return out, nil
}

func mirrorQuestions(qs []plans.Question, timings map[string]plans.ItemTiming, now time.Time) []mirrorQuestion {
	var out []mirrorQuestion
	for _, q := range qs {
		mq := mirrorQuestion{Question: Question{ID: mirrorText(q.ID), Text: mirrorText(q.Question), Context: mirrorText(q.Context)}, mirrorTiming: timingOf(timings[q.ID]), Ready: len(q.Waiting) == 0}
		if priority.MatchString(q.Priority) {
			mq.Priority = q.Priority
		}
		if t := timings[q.ID]; !t.Scheduled.IsZero() {
			cutoff := now
			if !t.ScheduledHasTime {
				y, m, d := now.Date()
				cutoff = time.Date(y, m, d, 0, 0, 0, 0, now.Location())
			}
			mq.Ready = mq.Ready && !t.Scheduled.After(cutoff)
		}
		for i, a := range append([]string{q.Recommendation}, q.Alternatives...) {
			if a == "" {
				continue
			}
			label, why, _ := strings.Cut(a, " :: ")
			mq.Options = append(mq.Options, Option{Label: mirrorText(label), Why: mirrorText(why), Recommended: i == 0})
		}
		out = append(out, mq)
	}
	return out
}

func mirrorDetails(p plans.Plan) (string, []Decision, error) {
	goal, err := p.Goal("")
	if err != nil {
		return "", nil, err
	}
	ds, err := p.Decisions(true)
	if err != nil {
		return "", nil, err
	}
	var decisions []Decision
	for _, d := range ds {
		decisions = append(decisions, Decision{ID: mirrorText(d.ID), Question: mirrorText(d.Question), Answer: mirrorText(d.Answer)})
	}
	return mirrorText(strings.TrimSpace(goal)), decisions, nil
}

//go:embed mirror.html
var mirrorHTML string

var mirrorTemplate = template.Must(template.New("mirror").Parse(mirrorHTML))

// MirrorRevision identifies rendered content while ignoring only the marked
// collection timestamp. Source timestamps and the template remain significant.
func MirrorRevision(html []byte) string {
	if matches := collectionStamp.FindAllIndex(html, -1); len(matches) == 1 {
		at := matches[0]
		copy := make([]byte, 0, len(html))
		copy = append(copy, html[:at[0]]...)
		copy = append(copy, `Collected <time id="collected"></time>`...)
		html = append(copy, html[at[1]:]...)
	}
	return fmt.Sprintf("%x", sha256.Sum256(html))
}

var collectionStamp = regexp.MustCompile(`Collected <time id="collected">[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:Z|[+-][0-9]{2}:[0-9]{2})</time>`)
