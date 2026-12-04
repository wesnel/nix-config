// Package export writes, model-free, the documents the "Agent plans" page
// keeps in its claude.ai database: one per plan, every host's, and
// GitHub's status and the plans' sync state. Everything it writes leaves
// the host, so each document is a fixed struct whose JSON tags are the
// allowlist, each always written. Plan fields are read only from the plans
// directory, through plans.Config.Open, which refuses a file outside it or
// with another name: the title, the Goal section, the headings with IDs
// under Steps sections, the titles of open follow-ups, the questions under Questions with their
// RECOMMENDATION, ANSWER or LOGBOOK note and list items, STATUS, and the
// title of the workstream WORKSTREAM links, from the workstream's own file
// in the plans directory (its title alone, never its summary) or else from
// the link; of the log, only event kinds and times. No other property, section, drawer
// or log text is read into a document. Outside the plans directory, only
// the newest digests are read, whole, from digests/ in the notes
// repository, and parsed (digest.go), and for each pull request GitHub's status lists, this host's
// review records of it, of which only counts and the diagrams' Mermaid
// leave it (review.go). Free text is stripped of control
// and formatting characters, has known secret shapes redacted and is
// capped in runes, and lists are capped, so that a document stays within
// maxDoc. Redaction knows shapes, not data: what must not reach claude.ai
// must stay out of plans. A field added here is published; the sentinel
// test's allowlist names each.
package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/redact"
	"github.com/wesnel/agent-tools/internal/status"
)

// The caps on text, in runes.
const (
	short  = 200  // a title or a label
	medium = 500  // a question, or why an option
	answer = 1000 // a decision's answer
	long   = 2000 // a goal or a question's context
)

// The caps on a plan's lists. With the text caps, and at most four bytes
// a rune in JSON once text is stripped, they bound a plan's document at
// 140,200 runes of text, 560,800 bytes, plus its keys and IDs.
const (
	maxSteps     = 100
	maxDecisions = 30
	maxQuestions = 10
	maxOptions   = 6
	maxFollowups = 30
)

// maxDoc is the most a document written may hold: under half of the
// 1 MiB an ArtifactData batch body takes, so a batch can carry any one
// document. Batching more is by size, not by count.
const maxDoc = 600 << 10

// maxID is the longest ArtifactData document ID.
const maxID = 200

// Plan is the document plans/<ID>: a plan that is not halted.
type Plan struct {
	// Schema, in every document, is agentplans.Schema.
	Schema int    `json:"schema"`
	ID     string `json:"id"`
	Title  string `json:"title"`
	Goal   string `json:"goal"`
	// Status is STATUS, or "unknown" where it is not a lower-case word.
	Status string `json:"status"`
	// Host alone writes the plan.
	Host string `json:"host"`
	// Updated is, for this host's plan, the time of its log's newest event
	// and, for another host's, when its log last arrived in a commit:
	// RFC 3339 with the zone, or "".
	Updated string `json:"updated"`
	// Workstream is the title of the plan's workstream, "" for none; the
	// page groups the plans by it.
	Workstream string     `json:"workstream"`
	Steps      []Step     `json:"steps"`
	Decisions  []Decision `json:"decisions"`
	// Questions are those the operator can answer now.
	Questions []Question `json:"questions"`
	// Followups are the open follow-ups of the plan and its parts, the
	// first maxFollowups that plans.OpenItems lists.
	Followups []Followup `json:"followups"`
}

// Followup is an open follow-up: its ID and title alone.
type Followup struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Step is a heading with a step's ID under a Steps section of the plan or
// its parts, in file order.
type Step struct {
	ID    string `json:"id"`
	Order int    `json:"order"`
	Title string `json:"title"`
	// Keyword is the one the log gives it.
	Keyword string `json:"keyword"`
	Ready   bool   `json:"ready"`
}

// Decision is a question settled as DECIDED, the newest maxDecisions.
type Decision struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// Question is an open question.
type Question struct {
	ID       string   `json:"id"`
	Text     string   `json:"text"`
	Priority string   `json:"priority"`
	Context  string   `json:"context"`
	Options  []Option `json:"options"`
}

// Option is one answer to a question. Key is the answer's place: A is
// always the recommendation and B on the alternatives, so a question
// without a recommendation starts at B, and a choice maps back to its
// answer by Key, never by its index in Options. An Org description item,
// "label :: why", gives Why.
type Option struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Why         string `json:"why"`
	Recommended bool   `json:"recommended"`
}

// Sync is the document meta/sync: when the export ran on Host, and how far
// Host's plans have reached the notes repository's remote, as
// plans.SyncState reads it; times are RFC 3339, or "".
type Sync struct {
	Schema   int    `json:"schema"`
	Updated  string `json:"updated"`
	Host     string `json:"host"`
	Repo     bool   `json:"repo"`
	Pushed   string `json:"pushed"`
	Unsynced bool   `json:"unsynced"`
	Fetched  string `json:"fetched"`
	// Failed counts the plans found but not exported for an error, whose
	// documents the page still shows as last exported.
	Failed int `json:"failed"`
	// Staged is whether plan changes are staged in the notes repository,
	// after which at most one sync sends Host's plans until they are
	// committed or unstaged.
	Staged bool `json:"staged"`
}

// GitHub is the document github/status: status.GitHubAt's result, At ""
// where no fetch ever succeeded.
type GitHub struct {
	Schema        int       `json:"schema"`
	At            string    `json:"at"`
	Stale         bool      `json:"stale"`
	Mine          []PR      `json:"mine"`
	MineTotal     int       `json:"mineTotal"`
	Requests      []Request `json:"requests"`
	RequestsTotal int       `json:"requestsTotal"`
}

// PR is status.PR.
type PR struct {
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	Title      string `json:"title"`
	Draft      bool   `json:"draft"`
	CI         string `json:"ci"`
	Review     string `json:"review"`
	Unresolved int    `json:"unresolved"`
	// Parent is the number of the pull request in Mine this one is stacked
	// on, or 0.
	Parent int `json:"parent"`
	// RecordExists is whether a review record of it exists on this host,
	// and the rest what it holds (review.go).
	RecordExists     bool            `json:"recordExists"`
	RecordFindings   []FindingCount  `json:"recordFindings"`
	RecordThreads    int             `json:"recordThreads"`
	RecordUnanswered int             `json:"recordUnanswered"`
	RecordDrafted    int             `json:"recordDrafted"`
	RecordDiagrams   []ReviewDiagram `json:"recordDiagrams"`
}

func (p *PR) setReview(s reviewSummary) {
	p.RecordExists, p.RecordFindings, p.RecordThreads, p.RecordUnanswered, p.RecordDrafted, p.RecordDiagrams =
		s.exists, s.findings, s.threads, s.unanswered, s.drafted, s.diagrams
}

// Request is status.Request, Requested RFC 3339 or "".
type Request struct {
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Draft     bool   `json:"draft"`
	Team      bool   `json:"team"`
	Requested string `json:"requested"`
	Head      string `json:"head"`
	CI        string `json:"ci"`
	Record    string `json:"record"`
	// Parent is the number of the request in Requests this one is stacked
	// on, or 0.
	Parent int `json:"parent"`
	// The Record* fields are PR's: a review record of any of its heads.
	RecordExists     bool            `json:"recordExists"`
	RecordFindings   []FindingCount  `json:"recordFindings"`
	RecordThreads    int             `json:"recordThreads"`
	RecordUnanswered int             `json:"recordUnanswered"`
	RecordDrafted    int             `json:"recordDrafted"`
	RecordDiagrams   []ReviewDiagram `json:"recordDiagrams"`
}

func (r *Request) setReview(s reviewSummary) {
	r.RecordExists, r.RecordFindings, r.RecordThreads, r.RecordUnanswered, r.RecordDrafted, r.RecordDiagrams =
		s.exists, s.findings, s.threads, s.unanswered, s.drafted, s.diagrams
}

// Today is the document today/digest: the newest day's demo digest of the
// last week, if any; Date is that day, YYYY-MM-DD, or "" with no Digests.
type Today struct {
	Schema  int      `json:"schema"`
	Date    string   `json:"date"`
	Digests []Digest `json:"digests"`
}

// Digest is one digest: Kind is "demo", and Text its Org text, cut to
// digestCap. The rest is the digest parsed in the demo digest's format
// (digest.go), each empty where no level-1 heading has a PR or PLAN
// property: Summary is the text before the first change, Changes the
// changes, and Dropped what the parse left out, each with why.
type Digest struct {
	Kind    string    `json:"kind"`
	Text    string    `json:"text"`
	Summary string    `json:"summary"`
	Changes []Change  `json:"changes"`
	Dropped []Dropped `json:"dropped"`
}

// Change is a level-1 heading of a digest: its title; the pull request
// its PR property names, Repo "" and Number 0 where it names none; the
// text that comes before no step; and its steps, diagrams and https links.
type Change struct {
	Title    string          `json:"title"`
	Repo     string          `json:"repo"`
	Number   int             `json:"number"`
	Summary  string          `json:"summary"`
	Steps    []DemoStep      `json:"steps"`
	Diagrams []DigestDiagram `json:"diagrams"`
	Links    []DigestLink    `json:"links"`
}

// DemoStep is a verified demo step: the text just before it, the command
// of its sh block, and the result of the example block after it, "" where
// none follows.
type DemoStep struct {
	Text    string `json:"text"`
	Command string `json:"command"`
	Result  string `json:"result"`
}

// DigestDiagram is a mermaid block with its caption; its source is in the
// grammar diagram.ValidSource takes.
type DigestDiagram struct {
	Caption string `json:"caption"`
	Source  string `json:"source"`
}

// DigestLink is an Org link to an https URL, such as a recording's or a
// screenshot's, with its caption, the URL itself where it has none.
type DigestLink struct {
	URL     string `json:"url"`
	Caption string `json:"caption"`
}

// Dropped is what a digest's parse left out: the line it starts on, 0 for
// the whole file, what it is, and why.
type Dropped struct {
	Line int    `json:"line"`
	What string `json:"what"`
	Why  string `json:"why"`
}

// Export is one export's documents. Failed are the IDs of plans found but
// not exported for an error, whose documents Write keeps; Listed is
// whether the plans directory was listed, without which Write removes no
// document; TodayFailed is whether the digests could not be read, which
// keeps the last today/digest written.
type Export struct {
	Plans       []Plan
	Sync        Sync
	GitHub      GitHub
	Today       Today
	Failed      []string
	Listed      bool
	TodayFailed bool
}

// Collect reads c's plans, sync state and digests, and GitHub through
// cache, as at now. Its error is what failed; the Export still holds what
// did not.
func Collect(ctx context.Context, c plans.Config, cache string, now time.Time) (Export, error) {
	var e Export
	var errs [4]error
	e.Plans, e.Failed, errs[0] = Plans(ctx, c, now)
	e.Listed = e.Plans != nil
	e.Sync, errs[1] = SyncOf(ctx, c, now)
	e.Sync.Failed = len(e.Failed)
	e.GitHub, errs[2] = GitHubOf(ctx, cache, now)
	e.Today, errs[3] = TodayOf(c, now)
	e.TodayFailed = errs[3] != nil
	return e, errors.Join(errs[:]...)
}

// maxDigestFile is the most of a digest file read, and so the most
// agent-plan digest writes.
const maxDigestFile = plans.MaxDigest

// digestCap caps a digest's text, in runes.
const digestCap = 8000

// TodayOf is the demo digest of the newest day in the week up to now, read
// from digests/YYYY/MM-DD-demo.org in the notes repository that holds c's
// plans: regular files only, never through a link, the directories
// included.
func TodayOf(c plans.Config, now time.Time) (Today, error) {
	t := Today{Schema: agentplans.Schema, Digests: []Digest{}}
	repo := c.Repo
	if repo == "" {
		repo = filepath.Dir(c.Dir)
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	all, err := recentDigests(repo, now, today)
	if err != nil {
		return t, err
	}
	var newest time.Time
	for _, f := range all {
		if f.day.After(newest) {
			newest = f.day
		}
	}
	var errs []error
	for _, kind := range []string{"demo"} {
		for _, f := range all {
			if !f.day.Equal(newest) || f.kind != kind {
				continue
			}
			data, err := readRegular(f.file, maxDigestFile+1)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			t.Digests = append(t.Digests, digestOf(kind, data))
		}
	}
	if len(t.Digests) > 0 {
		t.Date = newest.Format("2006-01-02")
	}
	return t, errors.Join(errs...)
}

type digestCandidate struct {
	day  time.Time
	kind string
	file string
}

func recentDigests(repo string, now, today time.Time) ([]digestCandidate, error) {
	var all []digestCandidate
	for _, year := range []int{now.Year() - 1, now.Year()} {
		dir := filepath.Join(repo, "digests", strconv.Itoa(year))
		if !realDir(filepath.Join(repo, "digests")) || !realDir(dir) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			day, ok := plans.DigestDay(year, entry.Name(), now.Location())
			if !ok || !entry.Type().IsRegular() || day.After(today) || day.Before(today.AddDate(0, 0, -7)) {
				continue
			}
			all = append(all, digestCandidate{day, "demo", filepath.Join(dir, entry.Name())})
		}
	}
	return all, nil
}

// realDir reports whether dir is a directory and not a link to one.
func realDir(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir()
}

// readRegular reads at most limit bytes of file, a regular file opened
// without following a link.
func readRegular(file string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", file)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

var (
	state    = regexp.MustCompile(`^[a-z][a-z-]*$`)
	priority = regexp.MustCompile(`^[A-Z0-9]$`)
	keywords = map[string]bool{"TODO": true, "STARTED": true, "DONE": true, "VERIFIED": true, "ABANDONED": true}
)

// Plans are c's plans of every host, newest first, but those halted or
// whose work was carried to another, and
// the IDs of those that failed: refused by Open, unreadable, or with an ID
// longer than maxID, each named in the error. Plans is nil only where the
// plans directory could not be listed. Git runs in ctx's Env.
func Plans(ctx context.Context, c plans.Config, now time.Time) ([]Plan, []string, error) {
	all, failed, err := c.Plans()
	if err != nil {
		return nil, nil, fmt.Errorf("listing the plans: %w", err)
	}
	var errs []error
	for _, name := range failed {
		errs = append(errs, fmt.Errorf("%s: not a plan's own files, or its log is missing", name))
	}
	// A workstream that cannot be read leaves its plans the title their
	// link gives it.
	titles, err := c.WorkstreamTitles()
	if err != nil {
		errs = append(errs, fmt.Errorf("reading the workstreams: %w", err))
	}
	out := []Plan{}
	for _, p := range all {
		if len(p.Name) > maxID {
			failed = append(failed, p.Name)
			errs = append(errs, fmt.Errorf("%s: its ID is longer than the %d characters a document ID may be", p.Name, maxID))
			continue
		}
		if p.CarriedTo() != "" {
			continue
		}
		plan, err := planOf(ctx, c, p, titles, now)
		if err != nil {
			failed = append(failed, p.Name)
			errs = append(errs, fmt.Errorf("%s: %w", p.Name, err))
			continue
		}
		if plan.Status != "halted" {
			out = append(out, plan)
		}
	}
	return out, failed, errors.Join(errs...)
}

// planOf is p's document, its workstream titled as titles, by ID, name it.
func planOf(ctx context.Context, c plans.Config, p plans.Plan, titles map[string]string, now time.Time) (Plan, error) {
	st, err := p.StatusAt(now)
	if err != nil {
		return Plan{}, err
	}
	ws, err := p.Workstream()
	if err != nil {
		return Plan{}, err
	}
	if titles[ws.ID] != "" {
		ws.Title = titles[ws.ID]
	}
	plan := Plan{Schema: agentplans.Schema, ID: p.Name, Title: text(st.Title, short), Status: st.State, Host: p.Host,
		Workstream: text(ws.Title, short),
		Steps:      []Step{}, Decisions: []Decision{}, Questions: []Question{}, Followups: []Followup{}}
	if !state.MatchString(plan.Status) {
		plan.Status = "unknown"
	}
	if goal, err := p.Goal(""); err == nil {
		plan.Goal = text(strings.TrimSpace(goal), long)
	}
	if plan.Updated, err = updated(ctx, c, p); err != nil {
		return Plan{}, err
	}
	steps, err := p.InSection("Steps")
	if err != nil {
		return Plan{}, err
	}
	plan.Steps = planSteps(st, steps)
	ds, err := p.Decisions(true)
	if err != nil {
		return Plan{}, err
	}
	for _, d := range ds[max(0, len(ds)-maxDecisions):] {
		plan.Decisions = append(plan.Decisions, Decision{ID: d.ID, Question: text(d.Question, medium), Answer: text(d.Answer, answer)})
	}
	qs, err := p.Questions(true)
	if err != nil {
		return Plan{}, err
	}
	askable := plans.Askable(qs)
	for _, q := range askable[:min(len(askable), maxQuestions)] {
		plan.Questions = append(plan.Questions, questionOf(q))
	}
	items, err := p.OpenItems(now)
	if err != nil {
		return Plan{}, err
	}
	for _, it := range items {
		if it.Kind == "follow-up" && len(plan.Followups) < maxFollowups {
			plan.Followups = append(plan.Followups, Followup{ID: it.Item, Title: text(it.Title, short)})
		}
	}
	return plan, nil
}

func planSteps(st plans.Status, steps map[string]bool) []Step {
	out := []Step{}
	ready := map[string]bool{}
	for _, id := range st.ReadySteps {
		ready[id] = true
	}
	for _, s := range st.Steps {
		if !steps[s.ID] || len(out) == maxSteps {
			continue
		}
		keyword := s.Keyword
		if !keywords[keyword] {
			keyword = "unknown"
		}
		out = append(out, Step{ID: s.ID, Order: len(out), Title: text(s.Title, short),
			Keyword: keyword, Ready: ready[s.ID]})
	}
	return out
}

func questionOf(q plans.Question) Question {
	question := Question{ID: q.ID, Text: text(q.Question, medium), Context: text(q.Context, long), Options: []Option{}}
	if priority.MatchString(q.Priority) {
		question.Priority = q.Priority
	}
	answers := append([]string{q.Recommendation}, q.Alternatives...)
	for i, a := range answers {
		if a == "" || len(question.Options) == maxOptions {
			continue
		}
		label, why, _ := strings.Cut(a, " :: ")
		question.Options = append(question.Options, Option{Key: string(rune('A' + i)), Label: text(label, short),
			Why: text(why, medium), Recommended: i == 0})
	}
	return question
}

// updated is Plan.Updated of p: a log's times carry no zone, so only this
// host's are read as local time.
func updated(ctx context.Context, c plans.Config, p plans.Plan) (string, error) {
	if !p.Own {
		at, err := c.Committed(ctx, p)
		return stamp(at), err
	}
	events, err := p.Events()
	if err != nil {
		return "", err
	}
	var at time.Time
	for _, e := range events {
		if t, err := time.ParseInLocation("[2006-01-02 Mon 15:04]", e.Time, time.Local); err == nil && t.After(at) {
			at = t
		}
	}
	return stamp(at), nil
}

// SyncOf is c's sync state as at now, git running in ctx's Env.
func SyncOf(ctx context.Context, c plans.Config, now time.Time) (Sync, error) {
	s, err := c.SyncState(ctx)
	return Sync{Schema: agentplans.Schema, Updated: stamp(now), Host: c.Host, Repo: s.Repo, Pushed: stamp(s.Pushed), Unsynced: s.Unsynced,
		Fetched: stamp(s.Fetched), Staged: s.Staged}, err
}

var (
	slug     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	fullHead = regexp.MustCompile(`^[0-9a-f]{40}$`)
	word     = regexp.MustCompile(`^[a-z][a-z-]{0,30}$`)
)

// GitHubOf is status.GitHubAt's result through cache, as at now, keeping
// only the pull requests whose keys and heads have their shapes, each with
// its review record's summary.
func GitHubOf(ctx context.Context, cache string, now time.Time) (GitHub, error) {
	g := GitHub{Schema: agentplans.Schema, Mine: []PR{}, Requests: []Request{}}
	got, stale, err := status.GitHubAt(ctx, cache, now)
	if got == nil {
		return g, err
	}
	budget := diagramBudget
	g.At, g.Stale, g.MineTotal, g.RequestsTotal = stamp(got.At), stale, got.MineTotal, got.RequestsTotal
	for _, p := range got.Mine {
		if slug.MatchString(p.Repo) && p.Number > 0 {
			pr := PR{Repo: p.Repo, Number: p.Number, Title: text(p.Title, short), Draft: p.Draft,
				CI: enum(p.CI), Review: enum(p.Review), Unresolved: p.Unresolved, Parent: max(p.Parent, 0)}
			pr.setReview(reviewOf(env.From(ctx), p.Repo, p.Number, &budget))
			g.Mine = append(g.Mine, pr)
		}
	}
	for _, r := range got.Requests {
		if slug.MatchString(r.Repo) && r.Number > 0 && fullHead.MatchString(r.Head) {
			req := Request{Repo: r.Repo, Number: r.Number, Title: text(r.Title, short),
				Draft: r.Draft, Team: r.Team, Requested: stamp(r.Requested), Head: r.Head, CI: enum(r.CI),
				Record: enum(r.Record), Parent: max(r.Parent, 0)}
			req.setReview(reviewOf(env.From(ctx), r.Repo, r.Number, &budget))
			g.Requests = append(g.Requests, req)
		}
	}
	return g, err
}

// enum is v where it is a lower-case word, as status writes its states,
// and "unknown" otherwise.
func enum(v string) string {
	if word.MatchString(v) {
		return v
	}
	return "unknown"
}

// text is s without control characters but tab and newline, nor format
// characters, such as bidirectional overrides and zero-width ones, which
// could reorder or hide what the page shows, nor line and paragraph
// separators; then with known secret shapes redacted, and cut to max
// runes. Stripping comes first, so a hidden character cannot split a
// secret's shape.
func text(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	s = redact.Secrets(s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

// stamp is t in RFC 3339, or "" for the zero time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// collections are the directories Write writes in.
var collections = []string{"plans", "github", "meta", "today"}

// Write puts e's documents under dir, as an ArtifactData read's out_dir
// lays them out, <collection>/<doc_id>.json: plans/<ID>.json,
// github/status.json, meta/sync.json and, unless e.TodayFailed,
// today/digest.json, each replaced by a rename. It refuses a collection
// directory that is a link. Where e.Listed, it removes
// the plan documents of plans neither exported nor failed; nothing else in
// dir is touched.
func Write(dir string, e Export) error {
	for _, collection := range collections {
		info, err := os.Lstat(filepath.Join(dir, collection))
		switch {
		case err == nil && !info.IsDir():
			return fmt.Errorf("%s is not a directory, which export writes in", filepath.Join(dir, collection))
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	keep := map[string]bool{}
	for _, id := range e.Failed {
		keep[id+".json"] = true
	}
	errs := []error{os.MkdirAll(filepath.Join(dir, "plans"), 0o700)}
	for _, p := range e.Plans {
		name := p.ID + ".json"
		keep[name] = true
		errs = append(errs, writeJSON(filepath.Join(dir, "plans", name), p))
	}
	errs = append(errs, writeJSON(filepath.Join(dir, "github", "status.json"), e.GitHub),
		writeJSON(filepath.Join(dir, "meta", "sync.json"), e.Sync))
	if !e.TodayFailed {
		errs = append(errs, writeJSON(filepath.Join(dir, "today", "digest.json"), e.Today))
	}
	if !e.Listed {
		return errors.Join(errs...)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "plans"))
	errs = append(errs, err)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") && !keep[entry.Name()] {
			errs = append(errs, os.Remove(filepath.Join(dir, "plans", entry.Name())))
		}
	}
	return errors.Join(errs...)
}

// writeJSON writes v to file, unescaped for HTML, which the page never
// parses it as; or refuses it where it is over maxDoc.
func writeJSON(file string, v any) error {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(v); err != nil {
		return err
	}
	if b.Len() > maxDoc {
		return fmt.Errorf("%s would hold %d bytes, over the %d a document may", file, b.Len(), maxDoc)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(b.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}
