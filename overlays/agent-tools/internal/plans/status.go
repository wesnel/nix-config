package plans

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Step is one step's progress.
type Step struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Part      string   `json:"part,omitempty"`
	Done      bool     `json:"done"`
	Verified  bool     `json:"verified"`
	Abandoned bool     `json:"abandoned,omitempty"`
	Commits   []string `json:"commits,omitempty"`
	// Keyword is the keyword the log gives the step.
	Keyword string `json:"keyword"`
	// Minutes is how long the step has been worked on: the sum of its spans
	// from a started event to the next done, abandoned or carried event, to the
	// minute the log stamps. A span still open at the time of the status
	// runs to it, and Running is set. Nil for a step never started.
	Minutes *int `json:"minutes,omitempty"`
	Running bool `json:"running,omitempty"`
}

// Status is a plan's progress: its steps, which are the items whose IDs are
// S1, S2… or P1.S1…, against its log.
type Status struct {
	Plan  string `json:"plan"`
	Title string `json:"title"`
	State string `json:"status"`
	Steps []Step `json:"steps"`
	// Unsettled are the steps the log leaves TODO or STARTED, which a
	// hand-back waits for; Carried those it carried to the next plan.
	// Abandoned steps are in neither.
	Unsettled []string `json:"unsettled"`
	Carried   []string `json:"carried"`
	// Implemented is the steps the log leaves DONE or VERIFIED, of Total,
	// the steps neither abandoned nor carried, as "N/M"; Verified counts
	// the VERIFIED ones.
	Verified    int    `json:"verified"`
	Total       int    `json:"total"`
	Implemented string `json:"implemented"`
	// Ready are the parts that wait for nothing, are not scheduled for
	// later, and have not begun: no commit in their worktree, and no event
	// that starts or ends them or their items. Waiting are the parts and
	// open questions that still wait, with what for.
	Ready   []string  `json:"ready"`
	Waiting []Waiting `json:"waiting"`
	// ReadySteps are the open steps that can be worked on now: none of
	// their AFTER items open, every earlier sibling settled under a parent
	// whose ORDERED property is t, and not scheduled for later, as Emacs's
	// agenda shows them.
	ReadySteps []string `json:"readySteps"`
	// Followups are the follow-ups not yet done, verified or abandoned.
	Followups []string `json:"followups"`
	// Stale are the steps started whose newest event is older than
	// staleAfter.
	Stale []string `json:"stale"`
	// Unrecorded are the subjects of the commits logged that no done or
	// verified event names, a fixup, amend or squash commit counting as
	// itself or as the commit it names, which such an event in a plan this
	// one links under Related or was carried from may name instead.
	Unrecorded []string `json:"unrecorded"`
	// KeywordDrift are the steps and parts whose heading keyword is not the
	// one their log gives them: changed in Emacs, or not written while
	// Emacs held unsaved changes to the file.
	KeywordDrift []Drift `json:"keywordDrift"`
	// PropertyDrift are the tracked properties, References and Related
	// whose value in the file is not the one the log gives them: edited by
	// hand.
	PropertyDrift []PropertyDrift `json:"propertyDrift"`
	// DanglingLinks are the id: links under Related, as id:ID, whose ID is
	// the file-level ID of no Org file in the plans' repository.
	DanglingLinks []string `json:"danglingLinks"`
	// StructureDrift are the headings of the plan's files that its
	// structure has no place for, such as a dated section of events.
	StructureDrift []StructureDrift `json:"structureDrift"`
}

// Drift is an item whose heading keyword, File, is not Log, the one its
// log gives it.
type Drift struct {
	ID   string `json:"id"`
	File string `json:"file"`
	Log  string `json:"log"`
}

// scheduledLater reports whether h is scheduled after now: for a
// timestamp with a time of day, after that time; for one without, on a
// later day, as Org's agenda reads it.
func scheduledLater(h heading, now time.Time) bool {
	if h.ScheduledHasTime {
		return h.Scheduled.After(now)
	}
	y, m, d := now.Date()
	return h.Scheduled.After(time.Date(y, m, d, 0, 0, 0, 0, now.Location()))
}

// readySteps are the plan's open steps, in file order, that can be worked
// on at now: see Status.ReadySteps.
func (p Plan) readySteps(isSettled func(string) bool, events []Event, now time.Time) ([]string, error) {
	files, err := p.files()
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, f := range files {
		data, err := readPlan(f)
		if err != nil {
			return nil, err
		}
		hs := parseOrg(string(data))
		for i, h := range hs {
			id := itemID(h)
			if !stepPattern.MatchString(id) || planKeywords.done[stepState(events, id)] ||
				len(unsettled(afterIDs(h.Props), isSettled)) > 0 || scheduledLater(h, now) || !earlierSettled(hs, i, isSettled) {
				continue
			}
			out = append(out, id)
		}
	}
	return out, nil
}

// earlierSettled reports whether the siblings before hs[i] are settled,
// where its parent's ORDERED property says they must be.
func earlierSettled(hs []heading, i int, isSettled func(string) bool) bool {
	parent := i - 1
	for parent >= 0 && hs[parent].Level >= hs[i].Level {
		parent--
	}
	if parent < 0 || hs[parent].Props["ORDERED"] != "t" {
		return true
	}
	for j := parent + 1; j < i; j++ {
		if hs[j].Level != hs[i].Level {
			continue
		}
		if id := itemID(hs[j]); id != "" && !isSettled(id) || id == "" && hs[j].Keyword != "" && !hs[j].Done {
			return false
		}
	}
	return true
}

// eventTime is the time e's stamp names in loc, which the log writes in the
// local zone of the host that logged it, to the minute.
func eventTime(e Event, loc *time.Location) (time.Time, bool) {
	at, err := time.ParseInLocation(logTime, e.Time, loc)
	return at, err == nil
}

// workTime sets Minutes and Running of the steps of s that events started:
// the sum of each step's spans, from a started event to the next done,
// abandoned or carried one, and a span still open at now runs to it. A
// started event inside an open span, and a closing one outside any, change
// nothing. An event whose stamp does not parse is ignored.
func workTime(steps []Step, index map[string]int, events []Event, now time.Time) {
	opened := map[string]time.Time{}
	total := map[string]time.Duration{}
	timed := map[string]bool{}
	for _, e := range events {
		at, ok := eventTime(e, now.Location())
		if !ok {
			continue
		}
		switch start, open := opened[e.Item]; {
		case e.Kind == "started" && !open:
			opened[e.Item], timed[e.Item] = at, true
		case (e.Kind == "done" || e.Kind == "abandoned" || e.Kind == carriedKind) && open:
			total[e.Item] += at.Sub(start)
			delete(opened, e.Item)
		}
	}
	for id, start := range opened {
		total[id] += now.Sub(start)
	}
	for id := range timed {
		i, ok := index[id]
		if !ok {
			continue
		}
		m := int(total[id] / time.Minute)
		_, running := opened[id]
		steps[i].Minutes, steps[i].Running = &m, running
	}
}

// staleAfter is how long a started step goes with nothing logged before
// status calls it stale.
const staleAfter = 24 * time.Hour

// stale are the started steps of list whose newest event is older than
// staleAfter at now.
func stale(list []item, events []Event, now time.Time) []string {
	newest := map[string]time.Time{}
	for _, e := range events {
		if e.Kind == "observed" {
			continue
		}
		if at, ok := eventTime(e, now.Location()); ok && at.After(newest[e.Item]) {
			newest[e.Item] = at
		}
	}
	out := []string{}
	for _, it := range list {
		if stepPattern.MatchString(it.ID) && stepState(events, it.ID) == kwStarted && now.Sub(newest[it.ID]) > staleAfter {
			out = append(out, it.ID)
		}
	}
	return out
}

var rewritePrefix = regexp.MustCompile(`^(?:fixup|amend|squash)! `)

// RewritesCommit is whether subject is a fixup!, amend! or squash!
// commit's: one folded into the commit it names, which completes no step
// of its own.
func RewritesCommit(subject string) bool { return rewritePrefix.MatchString(subject) }

// rewriteTarget is the subject of the commit a fixup!, amend! or squash!
// subject names, every such prefix removed, and any other subject itself.
func rewriteTarget(subject string) string {
	for rewritePrefix.MatchString(subject) {
		subject = rewritePrefix.ReplaceAllString(subject, "")
	}
	return subject
}

// recordsCommit reports whether e accounts for the commit it names: a done
// event, or a verified one, which is how a commit that completes a step
// already verified is recorded, since log refuses done there.
func recordsCommit(e Event) bool {
	return (e.Kind == "done" || e.Kind == "verified") && e.Commit != ""
}

// doneRevisions are the revisions of the events of events that record a
// commit, by the commit subject each names; "" for an event that names
// none.
func doneRevisions(events []Event) map[string][]string {
	out := map[string][]string{}
	for _, e := range events {
		if recordsCommit(e) {
			out[e.Commit] = append(out[e.Commit], e.Revision)
		}
	}
	return out
}

// doneRepositories are the repositories of the events of events that
// record a commit, by the commit subject each names; "" for an event that
// names none.
func doneRepositories(events []Event) map[string][]string {
	out := map[string][]string{}
	for _, e := range events {
		if recordsCommit(e) {
			out[e.Commit] = append(out[e.Commit], e.Repository)
		}
	}
	return out
}

// matches reports whether a revision or repository one event carries is
// v, another's: the same, or either is "", as on events logged before
// it was recorded.
func matches(v string) func(string) bool {
	return func(w string) bool { return w == "" || v == "" || w == v }
}

// unrecorded are the subjects of the committed events no event that
// records a commit (recordsCommit) names by its subject. A fixup!, amend!
// or squash! commit counts as the commit it names, or as itself, by its
// revision as well where both events carry one, so fixups with one
// subject are told apart. Such a commit's target may instead
// be named in an earlier plan of the same work, whose events linked
// returns, by such an event of the same repository or of one either event
// leaves unnamed, as events logged before repositories were recorded do;
// linked is called at most once, and only when a fixup's target is named
// nowhere in events, since it reads other plans.
func unrecorded(events []Event, linked func() []Event) []string {
	here := doneRevisions(events)
	var there map[string][]string
	out := []string{}
	for _, e := range events {
		target := rewriteTarget(e.Commit)
		if e.Kind != "committed" || len(here[target]) > 0 || slices.ContainsFunc(here[e.Commit], matches(e.Revision)) {
			continue
		}
		if target != e.Commit {
			if there == nil {
				there = doneRepositories(linked())
			}
			if slices.ContainsFunc(there[target], matches(e.Repository)) {
				continue
			}
		}
		out = append(out, e.Commit)
	}
	return out
}

// Status reads the plan and its log, now.
func (p Plan) Status() (Status, error) { return p.StatusAt(time.Now()) }

// StatusAt reads the plan and its log as at now.
func (p Plan) StatusAt(now time.Time) (Status, error) {
	list, err := p.itemList()
	if err != nil {
		return Status{}, err
	}
	events, err := p.Events()
	if err != nil {
		return Status{}, err
	}
	data, err := readPlan(p.file(""))
	if err != nil {
		return Status{}, err
	}
	s := Status{Plan: p.file(""), Title: orgTitle(string(data)), Steps: []Step{}, Unsettled: []string{},
		Carried: []string{}, Ready: []string{}, Waiting: []Waiting{}, KeywordDrift: []Drift{}, Followups: []string{}}
	open, err := p.Questions(true)
	if err != nil {
		return Status{}, err
	}
	isOpen := map[string]bool{}
	for _, q := range open {
		isOpen[q.ID] = true
	}
	isSettled := settled(list, events)
	if s.ReadySteps, err = p.readySteps(isSettled, events, now); err != nil {
		return Status{}, err
	}
	s.Stale, s.Unrecorded = stale(list, events, now), unrecorded(events, p.linkedEvents)
	if s.PropertyDrift, err = p.propertyDrift(events); err != nil {
		return Status{}, err
	}
	if s.StructureDrift, err = p.structureDrift(); err != nil {
		return Status{}, err
	}
	if s.DanglingLinks, err = p.danglingLinks(); err != nil {
		return Status{}, err
	}
	index := s.indexItems(p.Name, list, events, isOpen, isSettled, now)
	markOutcomes(s.Steps, index, events)
	workTime(s.Steps, index, events, now)
	for _, step := range s.Steps {
		switch step.Keyword {
		case kwAbandoned:
			continue
		case kwCarried:
			s.Carried = append(s.Carried, step.ID)
			continue
		case kwDone:
		case kwVerified:
			s.Verified++
		default:
			s.Unsettled = append(s.Unsettled, step.ID)
		}
		s.Total++
	}
	s.Implemented = fmt.Sprintf("%d/%d", s.Total-len(s.Unsettled), s.Total)
	return s, nil
}

// markOutcomes sets on each of steps, located by index, what its done,
// verified and abandoned events say: Done, Verified, Abandoned, and the
// subjects of the commits its events record (recordsCommit), one for each
// revision and subject: the hook logs done again for an amended commit, an
// agent may log done for the revision the hook did, and a step logged done
// and then verified with the same commit names it once.
func markOutcomes(steps []Step, index map[string]int, events []Event) {
	listed := map[[3]string]bool{}
	for _, e := range events {
		i, ok := index[e.Item]
		if !ok {
			continue
		}
		step := &steps[i]
		if at := [3]string{e.Item, e.Revision, e.Commit}; recordsCommit(e) && !listed[at] {
			step.Commits = append(step.Commits, e.Commit)
			listed[at] = true
		}
		switch e.Kind {
		case "done":
			step.Done, step.Abandoned = true, false
		case "verified":
			step.Verified = true
		case "abandoned":
			step.Abandoned = true
		}
	}
}

// worked is the step's Minutes as the status table shows them: "<1m", "12m",
// "1h 35m" or "2d 3h", with " so far" while it runs; "" for a step never
// started.
func (s Step) worked() string {
	if s.Minutes == nil {
		return ""
	}
	m, text := *s.Minutes, ""
	switch {
	case m < 1:
		text = "<1m"
	case m < 60:
		text = fmt.Sprintf("%dm", m)
	case m < 24*60:
		text = fmt.Sprintf("%dh", m/60)
		if m%60 > 0 {
			text += fmt.Sprintf(" %dm", m%60)
		}
	default:
		text = fmt.Sprintf("%dd", m/(24*60))
		if h := m % (24 * 60) / 60; h > 0 {
			text += fmt.Sprintf(" %dh", h)
		}
	}
	if s.Running {
		text += " so far"
	}
	return text
}

// row is an Org table row; a cell's | is written as \vert.
func row(cells ...string) string {
	var b strings.Builder
	b.WriteString("|")
	for _, c := range cells {
		if c == "" {
			b.WriteString(" |")
		} else {
			b.WriteString(" " + strings.ReplaceAll(c, "|", `\vert{}`) + " |")
		}
	}
	return b.String() + "\n"
}

func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func list(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// Gaps are the lines naming what the log lacks that s shows: steps started
// with nothing logged since (Stale) and commits no done or verified event
// names (Unrecorded). The remind hook and a handed-back event give them to the
// agent, so it logs them without running status.
func (s Status) Gaps() []string {
	var out []string
	if len(s.Stale) > 0 {
		out = append(out, "Stale, started with nothing logged for a day: "+list(s.Stale))
	}
	if len(s.Unrecorded) > 0 {
		out = append(out, "Commits no step records: "+strings.Join(s.Unrecorded, "; "))
	}
	return out
}

// GapsText is Gaps as context for the agent, naming the plan, or "" when
// there are none.
func (s Status) GapsText() string {
	gaps := s.Gaps()
	if len(gaps) == 0 {
		return ""
	}
	return fmt.Sprintf("agent-plan status %s shows what its log lacks:\n- %s\n"+
		"For each commit that completes a step, amend it to close with a `%s: ID` trailer naming the step, "+
		"or log `done` with `--revision REF` in its worktree, or `verified` with it where the step is already VERIFIED; "+
		"say why for a commit that completes none, "+
		"and log where each stale step stands.", s.Plan, strings.Join(gaps, "\n- "), StepTrailer)
}

// Org is s as Org: a table of steps, and what is left.
func (s Status) Org() string {
	var b strings.Builder
	fmt.Fprintf(&b, "* Status of %s\n", s.Title)
	b.WriteString(row("Step", "Title", "Done", "Verified", "Commit"))
	b.WriteString("|-\n")
	for _, step := range s.Steps {
		done := yes(step.Done)
		switch step.Keyword {
		case kwAbandoned:
			done = "abandoned"
		case kwCarried:
			done = "carried"
		}
		b.WriteString(row(step.ID, step.Title, done, yes(step.Verified), strings.Join(step.Commits, "; ")))
	}
	fmt.Fprintf(&b, "\n- Status: %s\n- Implemented: %s\n- Unsettled: %s\n- Carried: %s\n",
		s.State, s.Implemented, list(s.Unsettled), list(s.Carried))
	fmt.Fprintf(&b, "- Parts ready to start: %s\n", list(s.Ready))
	fmt.Fprintf(&b, "- Steps ready: %s\n", list(s.ReadySteps))
	fmt.Fprintf(&b, "- Follow-ups open: %s\n", list(s.Followups))
	var worked []string
	for _, step := range s.Steps {
		if text := step.worked(); text != "" {
			worked = append(worked, step.ID+" "+text)
		}
	}
	if len(worked) > 0 {
		fmt.Fprintf(&b, "- Time worked: %s\n", strings.Join(worked, "; "))
	}
	for _, gap := range s.Gaps() {
		fmt.Fprintf(&b, "- %s\n", gap)
	}
	if len(s.Waiting) > 0 {
		var waits []string
		for _, w := range s.Waiting {
			waits = append(waits, w.ID+" for "+strings.Join(w.On, ", "))
		}
		fmt.Fprintf(&b, "- Waiting: %s\n", strings.Join(waits, "; "))
	}
	s.writeDrift(&b)
	return b.String()
}

func (s *Status) indexItems(name string, list []item, events []Event, isOpen map[string]bool, isSettled func(string) bool, now time.Time) map[string]int {
	index := map[string]int{}
	for _, it := range list {
		if it.ID == name {
			s.State = it.Props["STATUS"]
		}
		if partPattern.MatchString(it.ID) && !isSettled(it.ID) || isOpen[it.ID] {
			if on := unsettled(afterIDs(it.Props), isSettled); len(on) > 0 {
				s.Waiting = append(s.Waiting, Waiting{ID: it.ID, On: on})
			} else if partPattern.MatchString(it.ID) && !started(it.ID, events) && !scheduledLater(it.heading, now) {
				s.Ready = append(s.Ready, it.ID)
			}
		}
		if state := stepState(events, it.ID); projected(it.ID) && it.Keyword != state {
			s.KeywordDrift = append(s.KeywordDrift, Drift{ID: it.ID, File: it.Keyword, Log: state})
		}
		if followupID.MatchString(it.ID) && !isSettled(it.ID) {
			s.Followups = append(s.Followups, it.ID)
		}
		if !stepPattern.MatchString(it.ID) {
			continue
		}
		index[it.ID] = len(s.Steps)
		s.Steps = append(s.Steps, Step{ID: it.ID, Title: it.Title, Part: it.Part, Keyword: stepState(events, it.ID)})
	}
	return index
}

func (s Status) writeDrift(b *strings.Builder) {
	if len(s.KeywordDrift) > 0 {
		var drifts []string
		for _, d := range s.KeywordDrift {
			file := d.File
			if file == "" {
				file = "none"
			}
			drifts = append(drifts, fmt.Sprintf("%s (file %s, log %s)", d.ID, file, d.Log))
		}
		fmt.Fprintf(b, "- Keyword drift: %s\n", strings.Join(drifts, "; "))
	}
	if len(s.PropertyDrift) > 0 {
		var drifts []string
		for _, d := range s.PropertyDrift {
			drifts = append(drifts, fmt.Sprintf("%s %s (file %s, log %s)", d.ID, d.Property, orNone(d.File), orNone(d.Log)))
		}
		fmt.Fprintf(b, "- Property drift: %s\n", strings.Join(drifts, "; "))
	}
	if len(s.DanglingLinks) > 0 {
		fmt.Fprintf(b, "- Related links to nothing: %s\n", strings.Join(s.DanglingLinks, ", "))
	}
	if len(s.StructureDrift) > 0 {
		var drifts []string
		for _, d := range s.StructureDrift {
			drifts = append(drifts, fmt.Sprintf("%s `%s` (%s)", filepath.Base(d.File), clip(d.Heading, headingShown), d.Problem))
		}
		fmt.Fprintf(b, "- Structure drift: %s\n", strings.Join(drifts, "; "))
	}
}
