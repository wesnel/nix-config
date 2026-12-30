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

// Mirror renders a self-contained page of one plan's file, all of it, or of
// every host's open items when planFile is empty. It reads local sources
// only, and redacts known secret shapes. One plan's page is refused over
// agentplans.MaxSnapshot. The aggregate names each plan Open refused
// in place of its items. The aggregate links each plan's Plan.PullRequests
// and lists its Plan.OpenItems; where that is over agentplans.MaxSnapshot,
// the fewest oldest plans that bring it within show their counts in place
// of their items, and a line says how many items those hold and that
// agent-plan open lists them.
// Where every plan shown by its counts is still over, the fewest oldest
// plans that bring it within are left out too, and that line says how many.
func Mirror(ctx context.Context, c plans.Config, planFile string, now time.Time) ([]byte, error) {
	b, err := mirrorPage(ctx, c, planFile, now)
	if err != nil {
		return nil, err
	}
	if len(b) > agentplans.MaxSnapshot {
		return nil, fmt.Errorf("mirror exceeds the %d KiB visualization limit (%d bytes)", agentplans.MaxSnapshot>>10, len(b))
	}
	return b, nil
}

func mirrorPage(ctx context.Context, c plans.Config, planFile string, now time.Time) ([]byte, error) {
	if planFile == "" {
		return aggregatePage(ctx, c, now)
	}
	p, err := c.Open(planFile)
	if err != nil {
		return nil, err
	}
	return planPage(p, now)
}

func aggregatePage(ctx context.Context, c plans.Config, now time.Time) ([]byte, error) {
	if _, err := os.ReadDir(c.Dir); err != nil {
		return nil, err
	}
	all, failed, err := c.Plans()
	if err != nil {
		return nil, err
	}
	titles, err := c.WorkstreamTitles()
	if err != nil {
		return nil, err
	}
	doc := mirrorDocument{Title: "All open plan items", Collected: stamp(now), Host: mirrorText(c.Host), Sources: len(all)}
	for _, name := range failed {
		doc.Unreadable = append(doc.Unreadable, mirrorText(name))
	}
	for _, p := range all {
		out, err := mirrorPlanOf(ctx, c, p, titles, now)
		if err != nil {
			return nil, fmt.Errorf("mirror incomplete: %w", err)
		}
		if len(out.Items) > 0 {
			doc.Plans = append(doc.Plans, out)
		}
	}
	return renderMirror(doc.fitted())
}

func renderMirror(doc mirrorDocument) ([]byte, error) {
	var b bytes.Buffer
	err := mirrorTemplate.ExecuteTemplate(&b, "aggregate", doc)
	return b.Bytes(), err
}

type mirrorDocument struct {
	Title, Collected, Host string
	Sources                int
	// More counts the open items of the plans that show counts in place of
	// items or are left out, and Omitted the plans left out.
	More, Omitted int
	// Unreadable names the plans that Open refused, as agent-plan open
	// lists them.
	Unreadable []string
	Plans      []mirrorPlan
}

// fitted is doc with the fewest of its last plans collapsed for its
// rendering to fit agentplans.MaxSnapshot; where collapsing every plan
// does not fit, every plan collapsed and the fewest last left out, or all of
// them where none fits. c.Plans lists newest first, so the last are the
// oldest.
func (doc mirrorDocument) fitted() mirrorDocument {
	fits := func(d mirrorDocument) bool {
		b, err := renderMirror(d)
		return err == nil && len(b) <= agentplans.MaxSnapshot
	}
	n := len(doc.Plans)
	if fits(doc) {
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

// collapse is doc with its last k plans showing counts in place of items.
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
	ID, Title, Status, Host, Updated, Source, Workstream string
	PullRequests                                         []plans.PullRequestLink
	// Items are the plan's Plan.OpenItems, and Counts their number by kind,
	// which a Collapsed plan shows in their place.
	Items     []mirrorItem
	Counts    string
	Collapsed bool
}

type mirrorItem struct{ Kind, ID, Title, Part, Scheduled string }

// mirrorText is visible Org text s with known secret shapes redacted, in
// and around its code markup too.
func mirrorText(s string) string { return hideSecrets(visible(s)) }

func scheduled(t plans.ItemTiming) string {
	switch {
	case t.Scheduled.IsZero():
		return ""
	case t.ScheduledHasTime:
		return t.Scheduled.Format("2006-01-02 15:04")
	}
	return t.Scheduled.Format("2006-01-02")
}

func mirrorPlanOf(ctx context.Context, c plans.Config, p plans.Plan, titles map[string]string, now time.Time) (mirrorPlan, error) {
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
	prs, err := p.PullRequests()
	if err != nil {
		return out, err
	}
	for _, pr := range prs {
		if hideSecrets(pr.Name) == pr.Name {
			out.PullRequests = append(out.PullRequests, pr)
		}
	}
	timings, err := p.ItemTiming()
	if err != nil {
		return out, err
	}
	items, err := p.OpenItems(now)
	if err != nil {
		return out, err
	}
	out.Items, out.Counts = mirrorItems(items, timings)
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
		// The schedule under a waiting item's ID is its step's, not the wait's.
		if it.Kind == "waiting" {
			mi.Title = waitTitle(it)
		} else {
			mi.Scheduled = scheduled(timings[it.Item])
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

//go:embed mirror.html
var mirrorHTML string

var mirrorTemplate = template.Must(template.New("mirror").Funcs(pageFuncs).Parse(mirrorHTML))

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
