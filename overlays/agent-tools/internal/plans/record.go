package plans

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Locate is the plan file that what a session did in a worktree belongs
// to. The session picks the plan: of this host's plans, those whose files
// name both the session and the worktree, else those naming the session,
// else those naming the worktree, and of those the one underWay picks.
// Only a linked worktree
// counts: a repository's main checkout is named by many plans, so it picks
// neither a plan nor a file within one, and a session no plan names gets
// no plan there. A linked worktree never outranks the session either. The
// worktree picks the file within the plan: a part naming the worktree,
// else the plan's own file naming it, else its own file naming the
// session, else its first part naming the session. A part's SESSIONS may
// not name the session (a part made without one, or after a /clear), so a
// commit in a part's worktree lands on the part all the same. part is the
// part whose file it is, or "" for the plan's own.
func (c Config) Locate(ctx context.Context, session, worktree string) (p Plan, part string, ok bool) {
	if !linkedWorktree(ctx, worktree) {
		worktree = ""
	}
	if session == "" && worktree == "" {
		return Plan{}, "", false
	}
	found, err := c.Find(FindOptions{Session: session, Worktree: worktree})
	if err != nil {
		return Plan{}, "", false
	}
	return c.locateIn(session, found)
}

// locateIn is the plan and part Locate picks of found, the files Find
// matched by the session or the worktree.
func (c Config) locateIn(session string, found []Found) (p Plan, part string, ok bool) {
	if len(found) == 0 {
		return Plan{}, "", false
	}
	chosen, ok := underWay(session, c.bestNamed(found))
	if !ok {
		return Plan{}, "", false
	}
	plan := chosen.File()
	var pick Found
	best := 4
	for _, f := range found {
		if r := foundFileRank(f); f.Plan == plan && r < best {
			pick, best = f, r
		}
	}
	p, err := c.Open(pick.Plan)
	return p, pick.Part, err == nil
}

// LocateMade is where a worktree made by a command session ran in the
// worktree at top goes, with branch, the branch the command named or, where
// it named none, the one the worktree has checked out ("" for none): the
// plan and part Locate finds, unless it found them through top,
// a linked worktree the plan names, rather than through session alone.
// Such a plan takes it only where one of its files names branch already
// or it is the one plan in progress that names session. A session starting
// another plan's worktree from a task worktree would otherwise file it in
// that worktree's plan, and the plan made for it would then be linked to
// that one on the branch; agent-plan new files it in the plan it is for.
//
// It reads the plans once, as Locate does. The post hook runs it for a
// git worktree add in a repository outside scratch whose path git shows as
// a worktree's top, or whose branch git shows. A worktree already at that
// path when the command ran passes the same check, so a failed add can
// still reach it.
func (c Config) LocateMade(ctx context.Context, session, top, branch string) (p Plan, part string, ok bool) {
	linked := linkedWorktree(ctx, top)
	worktree := top
	if !linked {
		worktree = ""
	}
	if session == "" && worktree == "" {
		return Plan{}, "", false
	}
	found, err := c.Find(FindOptions{Session: session, Worktree: worktree, Branch: branch})
	if err != nil {
		return Plan{}, "", false
	}
	var located []Found
	for _, f := range found {
		if slices.Contains(f.Matched, "session") || slices.Contains(f.Matched, "worktree") {
			located = append(located, f)
		}
	}
	p, part, ok = c.locateIn(session, located)
	if !ok || !linked || !names(found, p, "worktree") {
		return p, part, ok
	}
	if branch != "" && names(found, p, "branch") {
		return p, part, true
	}
	var going []string
	for _, f := range found {
		if slices.Contains(f.Matched, "session") && !slices.Contains(going, f.Plan) && inProgress(f.Plan) {
			going = append(going, f.Plan)
		}
	}
	if len(going) == 1 && going[0] == p.File() {
		return p, part, true
	}
	return Plan{}, "", false
}

// names is whether a file of p is among found matched by what: "session",
// "worktree" or "branch".
func names(found []Found, p Plan, what string) bool {
	return slices.ContainsFunc(found, func(f Found) bool { return f.Plan == p.File() && slices.Contains(f.Matched, what) })
}

// inProgress is whether the plan whose own file is file takes new work:
// neither handed back, nor halted, nor carried to another plan.
func inProgress(file string) bool {
	props, err := planHeading(file)
	return err == nil && props["STATUS"] != "handed-back" && props["STATUS"] != "halted" && props[propCarriedTo] == ""
}

// bestNamed are the plans of found, in Find's order, that name what Locate
// looks for best: both the session and the worktree, else the session,
// else the worktree.
func (c Config) bestNamed(found []Found) []Plan {
	type named struct{ session, worktree bool }
	plans := map[string]*named{}
	var order []string
	for _, f := range found {
		n := plans[f.Plan]
		if n == nil {
			n = &named{}
			plans[f.Plan] = n
			order = append(order, f.Plan)
		}
		n.session = n.session || slices.Contains(f.Matched, "session")
		n.worktree = n.worktree || slices.Contains(f.Matched, "worktree")
	}
	planRank := func(n *named) int {
		switch {
		case n.session && n.worktree:
			return 0
		case n.session:
			return 1
		}
		return 2
	}
	rank := planRank(plans[order[0]])
	for _, name := range order[1:] {
		rank = min(rank, planRank(plans[name]))
	}
	var ranked []Plan
	for _, name := range order {
		if planRank(plans[name]) == rank {
			if p, err := c.Open(name); err == nil {
				ranked = append(ranked, p)
			}
		}
	}
	return ranked
}

// underWay is the plan of plans, given in Find's order, that session
// works on now, and false for none: a plan whose STATUS is handed-back
// loses to any other, then the one whose log holds session's latest
// event, then the first. Plans made the same day order by slug alone, so
// Find's order cannot tell which is under way; and only session's own
// events count, so another session's work in a plan they share does not
// make it this one's. Event times are to the minute: a tie goes to Find's
// order. Locate and reviewPlan choose by it, so the hooks, the status
// line and a design review's start agree.
func underWay(session string, plans []Plan) (Plan, bool) {
	best, bestAt, bestBack := -1, "", false
	for i, p := range plans {
		props, err := planHeading(p.File())
		back := err == nil && props["STATUS"] == "handed-back"
		at := latestBy(p, session)
		if best < 0 || bestBack && !back || back == bestBack && at > bestAt {
			best, bestAt, bestBack = i, at, back
		}
	}
	if best < 0 {
		return Plan{}, false
	}
	return plans[best], true
}

// latestBy is the time of the latest event in p's log that session
// logged, "" for none or for no session.
func latestBy(p Plan, session string) string {
	if session == "" {
		return ""
	}
	events, err := p.Events()
	if err != nil {
		return ""
	}
	latest := ""
	for _, e := range events {
		if sameSession(e.Session, session) && e.Time > latest {
			latest = e.Time
		}
	}
	return latest
}

// sameSession is whether a and b name one session, either of them with
// its harness (claude:ID) or without, as hooks and SESSIONS differ.
func sameSession(a, b string) bool {
	return a != "" && b != "" && (a == b || strings.HasSuffix(a, ":"+b) || strings.HasSuffix(b, ":"+a))
}

// linkedWorktree is whether top is a linked worktree of its repository,
// whose git directory differs from the repository's common one; false for
// the main checkout, for "" and for what git cannot read.
func linkedWorktree(ctx context.Context, top string) bool {
	if top == "" {
		return false
	}
	out, err := git.In(ctx).Run("-C", top, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	dirs := strings.Split(out, "\n")
	return err == nil && len(dirs) == 2 && dirs[0] != dirs[1]
}

// EnvSession returns the harness and its raw session ID from e, or two
// empty strings outside Claude Code and Codex.
func EnvSession(e env.Env) (harness, id string) {
	for _, v := range []struct{ harness, name string }{{"claude", "CLAUDE_CODE_SESSION_ID"}, {"codex", "CODEX_THREAD_ID"}} {
		if id := e.Get(v.name); id != "" {
			return v.harness, id
		}
	}
	return "", ""
}

// RecordCommit logs e as a commit session made in the worktree at top, in
// the plan Locate finds for them where that plan names top's repository:
// a worktree in its WORKTREES shares top's git common dir. Otherwise it
// goes in a plan of the repository's unplanned work, working under the
// full pipeline and naming the worktree, made first where this host has
// none; that plan names the session too, unless the session has a plan
// of its own already, which keeps the session's other work. Calls running
// at once make one plan between them.
func (c Config) RecordCommit(ctx context.Context, session, top string, e Event, steps []string, now time.Time) (CommitRecord, error) {
	e.Kind, e.Session = "committed", session
	p, part, ok := c.Locate(ctx, session, top)
	elsewhere := ok && !p.namesRepository(ctx, top)
	created := false
	if !ok || elsewhere {
		if top == "" {
			return CommitRecord{}, refusal.New("a commit outside a worktree has no plan to go in. Run the commit inside the repository")
		}
		var err error
		if elsewhere {
			p, part, created, err = c.unplannedElsewhere(ctx, top, now)
		} else {
			p, part, created, err = c.unplanned(ctx, session, top, now)
		}
		if err != nil {
			return CommitRecord{}, err
		}
	}
	e.Item = part
	if part == "" {
		e.Item = p.Name
	}
	r := CommitRecord{Plan: p, Part: part, Created: created}
	if err := p.checkOwn(); err != nil {
		return r, err
	}
	err := p.withLock(func(l *lockedPlan) error {
		outcomes, done, err := l.p.stepOutcomes(part, e, steps)
		if err != nil {
			return err
		}
		// The hook's events skip checkSequence, as record's do.
		_, err = l.logAll(append([]Event{e}, done...), func(_ []Event, e Event) error { return l.p.check(e) }, now)
		var refused *BatchError
		if errors.As(err, &refused) {
			return refused.Err
		}
		r.Steps = outcomes
		return err
	})
	return r, err
}

// stepOutcomes decides what the commit e, logged in part, does for each
// step ID its trailers name, and returns the done event of each step it
// settles: e's identity, branch, worktree and session. A step named twice
// is decided once.
func (p Plan) stepOutcomes(part string, e Event, steps []string) ([]StepOutcome, []Event, error) {
	if len(steps) == 0 {
		return nil, nil, nil
	}
	events, err := p.Events()
	if err != nil {
		return nil, nil, err
	}
	items, err := p.items()
	if err != nil {
		return nil, nil, err
	}
	var outcomes []StepOutcome
	var done []Event
	for _, id := range steps {
		if slices.ContainsFunc(outcomes, func(o StepOutcome) bool { return o.ID == id }) {
			continue
		}
		o := StepOutcome{ID: id, Result: StepUnknown}
		it, ok := items[id]
		switch {
		case part != "" && !strings.Contains(id, "."):
			o.Result = StepOfPart
		case ok && stepPattern.MatchString(id) && strings.HasPrefix(id, partPrefix(part)):
			o.Title, o.Result = it.Title, stepResult(events, id, e)
		}
		if o.Result == StepDone {
			done = append(done, Event{Kind: "done", Item: id, Commit: e.Commit, Repository: e.Repository,
				Revision: e.Revision, Branch: e.Branch, Worktree: e.Worktree, Session: e.Session})
		}
		outcomes = append(outcomes, o)
	}
	return outcomes, done, nil
}

// stepResult is what the commit e does for step id, a step events, its
// plan's log, holds.
func stepResult(events []Event, id string, e Event) StepResult {
	switch state := stepState(events, id); {
	case state == kwAbandoned:
		return StepAbandoned
	case state == kwCarried:
		return StepCarried
	case state == kwVerified && e.Session == "":
		return StepVerified
	case e.Revision == "":
		return StepUnresolved
	case slices.ContainsFunc(events, func(d Event) bool { return d.Kind == "done" && d.Item == id && d.Revision == e.Revision }):
		return StepRecorded
	}
	return StepDone
}

// CommitRecord is where RecordCommit logged a commit: the plan, the part
// the commit went to ("" for the plan's own), whether RecordCommit made
// the plan, and what it did for each step the commit's trailers name, in
// their order.
type CommitRecord struct {
	Plan    Plan
	Part    string
	Created bool
	Steps   []StepOutcome
}

// StepOutcome is what RecordCommit did for one step a commit names.
type StepOutcome struct {
	// ID is the step's ID as the trailer gives it, and Title its heading's,
	// empty for an ID the plan lacks.
	ID, Title string
	Result    StepResult
}

// StepResult says whether a named step got a done event, or why not.
type StepResult string

const (
	// StepDone: a done event with the commit's identity is logged.
	StepDone StepResult = "done"
	// StepRecorded: a done event already names the step with this revision.
	StepRecorded StepResult = "recorded"
	// StepVerified, StepAbandoned and StepCarried: the step is settled
	// that way, and nothing is logged for it. A VERIFIED step is left so
	// only when the call names no session, which a done needs to keep the
	// step VERIFIED.
	StepVerified  StepResult = "verified"
	StepAbandoned StepResult = "abandoned"
	StepCarried   StepResult = "carried"
	// StepUnknown: the plan, or the part the commit went to, has no such
	// step.
	StepUnknown StepResult = "unknown"
	// StepOfPart: a bare step ID in a part's worktree, whose steps are
	// named with the part's ID first.
	StepOfPart StepResult = "part"
	// StepUnresolved: the commit has no revision to record.
	StepUnresolved StepResult = "unresolved"
)

// Unsettled is the IDs of part's steps, or of the plan's own when part is
// "", that events, the plan's log, show planned and leave TODO or STARTED
// as stepState reads it, in the order planned: a blocked step is one. It
// takes the steps from their planned events, which agent-plan step logs
// for a step it adds and new --template for each step it copies from its
// template, so it needs no read of the plan's files; a step written there
// by hand is not seen.
func Unsettled(events []Event, part string) []string {
	var ids []string
	for _, e := range events {
		if e.Kind == "planned" && stepPattern.MatchString(e.Item) && strings.HasPrefix(e.Item, partPrefix(part)) &&
			(part != "" || !strings.HasPrefix(e.Item, "P")) && !slices.Contains(ids, e.Item) {
			ids = append(ids, e.Item)
		}
	}
	return slices.DeleteFunc(ids, func(id string) bool {
		state := stepState(events, id)
		return state != kwTodo && state != kwStarted
	})
}

// namesRepository is whether a worktree any of p's files names in
// WORKTREES is of the repository top is a worktree of, by git common dir.
func (p Plan) namesRepository(ctx context.Context, top string) bool {
	common := commonDir(ctx, top)
	files, err := p.files()
	if common == "" || err != nil {
		return false
	}
	for _, f := range files {
		props, err := planHeading(f)
		if err != nil {
			continue
		}
		for _, w := range strings.Fields(props["WORKTREES"]) {
			if w == top || commonDir(ctx, w) == common {
				return true
			}
		}
	}
	return false
}

// commonDir is the git common dir of the worktree at dir, with symbolic
// links resolved, or "" where git cannot read one.
func commonDir(ctx context.Context, dir string) string {
	out, err := git.In(ctx).Run("-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(out); err == nil {
		return real
	}
	return out
}

// unplannedPrefix begins the title of a plan RecordCommit makes.
const unplannedPrefix = "Unplanned work in "

// unplannedElsewhere is this host's newest plan of unplanned work whose
// own file names top, once the plans directory is locked, or else a new
// one, which names no session, and whether it is new.
func (c Config) unplannedElsewhere(ctx context.Context, top string, now time.Time) (Plan, string, bool, error) {
	return c.lockedNew(ctx, now, func() (Plan, string, bool) {
		found, err := c.Find(FindOptions{Worktree: top})
		if err != nil {
			return Plan{}, "", false
		}
		for _, f := range found {
			if f.Part == "" && strings.HasPrefix(f.Title, unplannedPrefix) {
				p, err := c.Open(f.Plan)
				return p, "", err == nil
			}
		}
		return Plan{}, "", false
	}, c.unplannedOptions(ctx, "", top))
}

// unplanned is the plan Locate finds for session and top once this host's
// plans directory is locked, or else a new one for them, and whether it is
// new.
func (c Config) unplanned(ctx context.Context, session, top string, now time.Time) (Plan, string, bool, error) {
	return c.lockedNew(ctx, now, func() (Plan, string, bool) { return c.Locate(ctx, session, top) }, c.unplannedOptions(ctx, session, top))
}

// unplannedOptions make the plan of the unplanned work in top's
// repository, naming session where it is one.
func (c Config) unplannedOptions(ctx context.Context, session, top string) NewOptions {
	name := repoName(ctx, top)
	o := NewOptions{Title: unplannedPrefix + name, Slug: slug("unplanned " + name), Repos: []string{name},
		Worktrees: []string{top}, Goal: unplannedPrefix + name + ".", Status: "working"}
	if session != "" && checkWords("session", []string{session}) == nil {
		o.Sessions = []string{session}
	}
	return o
}

// lockedNew is, once this host's plans directory is locked, the plan
// existing finds, or else a new plan made with o, and whether it is new.
// Calls running at once make one plan between them.
func (c Config) lockedNew(ctx context.Context, now time.Time, existing func() (Plan, string, bool), o NewOptions) (Plan, string, bool, error) {
	if err := os.MkdirAll(c.Dir, 0o755); err != nil { //nolint:gosec // the plans: notes on the work, synced through git
		return Plan{}, "", false, err
	}
	lock, err := os.OpenFile(filepath.Join(c.Dir, ".new.lock"), os.O_RDWR|os.O_CREATE, 0o644) //nolint:gosec // an empty lock file
	if err != nil {
		return Plan{}, "", false, err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return Plan{}, "", false, err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if p, part, ok := existing(); ok {
		return p, part, false, nil
	}
	made, err := c.New(ctx, o, now)
	if err != nil {
		return Plan{}, "", false, err
	}
	p, err := c.Open(made.Plan)
	return p, "", err == nil, err
}

// repoName is the GitHub owner/name origin of the worktree at top fetches
// from, else the name of the directory its repository is in.
func repoName(ctx context.Context, top string) string {
	if url, err := git.In(ctx).Run("-C", top, "remote", "get-url", "origin"); err == nil {
		if s := gh.Slug(url); s != "" {
			return s
		}
	}
	common, err := git.In(ctx).Run("-C", top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return filepath.Base(top)
	}
	if filepath.Base(common) == ".git" {
		common = filepath.Dir(common)
	}
	return strings.TrimSuffix(filepath.Base(common), ".git")
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(title string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" {
		return "plan"
	}
	return s
}

// Record logs e about part, or about the plan itself when part is "", as
// one of agent-tools' own commands or hooks: unlike Log, it takes the
// kinds only they log.
func (p Plan) Record(part string, e Event, now time.Time) (Event, error) {
	e.Item = part
	if part == "" {
		e.Item = p.Name
	}
	return p.record(e, now)
}

// AddToProperty adds value to the list property name of the `* Plan`
// heading in the plan's file, or the part's, unless it is there, logs the
// property as tracked properties are, and reports whether it added it.
func (p Plan) AddToProperty(part, name, value string, now time.Time) (bool, error) {
	if err := p.checkOwn(); err != nil {
		return false, err
	}
	if err := checkWords(strings.ToLower(name), []string{value}); err != nil {
		return false, err
	}
	added := false
	err := p.withLock(func(l *lockedPlan) error {
		return l.setPlanProperty(part, name, func(values []string) []string {
			added = !slices.Contains(values, value)
			if !added {
				return values
			}
			return append(values, value)
		}, "", now)
	})
	return added, err
}

func foundFileRank(f Found) int {
	inWorktree := slices.Contains(f.Matched, "worktree")
	switch {
	case inWorktree && f.Part != "":
		return 0
	case inWorktree:
		return 1
	case f.Part == "":
		return 2
	}
	return 3
}
