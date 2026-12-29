package plans

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/git"
)

type DiagnosticKind string

const (
	LegacyForm        DiagnosticKind = "legacy-form"
	InvalidReference  DiagnosticKind = "invalid-reference"
	KeywordMismatch   DiagnosticKind = "keyword-drift"
	PropertyMismatch  DiagnosticKind = "property-drift"
	StructureMismatch DiagnosticKind = "structure-drift"
	DanglingLink      DiagnosticKind = "dangling-link"
	UnreadablePlan    DiagnosticKind = "unreadable-plan"
	FinishedOpen      DiagnosticKind = "finished-open"
	MergeUndetermined DiagnosticKind = "merge-undetermined"
	UnmarkedRetro     DiagnosticKind = "unmarked-retro"
	DoneAfterVerified DiagnosticKind = "done-after-verified"
	EarlyHandBack     DiagnosticKind = "early-hand-back"
)

type Diagnostic struct {
	Kind     DiagnosticKind `json:"kind"`
	Severity string         `json:"severity"`
	Plan     string         `json:"plan"`
	File     string         `json:"file,omitempty"`
	Item     string         `json:"item,omitempty"`
	Event    string         `json:"event,omitempty"`
	Property string         `json:"property,omitempty"`
	Message  string         `json:"message"`
}

type Audit struct {
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// Audit reads all hosts' plans without syncing, repairing or resealing them.
// A plan that cannot be read becomes a diagnostic; only enumeration errors
// fail the scan. Supported legacy forms are informational. Of this host's
// plans it also reads, with git, the clones their WORKTREES name.
func (c Config) Audit(ctx context.Context) (Audit, error) {
	result := Audit{Diagnostics: []Diagnostic{}}
	plans, failed, err := c.Plans()
	if err != nil {
		return result, err
	}
	for _, name := range failed {
		file := filepath.Join(c.Dir, name+".org")
		p, err := c.Open(file)
		if err == nil {
			plans = append(plans, p)
		} else {
			result.Diagnostics = append(result.Diagnostics, Diagnostic{Kind: UnreadablePlan, Severity: "error", Plan: file, Message: err.Error()})
		}
	}
	for _, p := range plans {
		diagnostics, err := p.audit(p.Host == c.Host)
		if err == nil && p.Host == c.Host {
			var more []Diagnostic
			if more, err = p.auditOwn(ctx); err == nil {
				diagnostics = append(diagnostics, more...)
			}
		}
		result.Diagnostics = append(result.Diagnostics, diagnostics...)
		if err != nil {
			result.Diagnostics = append(result.Diagnostics, Diagnostic{Kind: UnreadablePlan, Severity: "error", Plan: p.File(), Message: err.Error()})
		}
	}
	key := func(d Diagnostic) string {
		return strings.Join([]string{d.Plan, string(d.Kind), d.File, d.Item, d.Event, d.Property, d.Message}, "\x00")
	}
	slices.SortFunc(result.Diagnostics, func(a, b Diagnostic) int { return strings.Compare(key(a), key(b)) })
	return result, nil
}

// audit is the diagnostics of p any host can make; own says p is this
// host's, whose fixes are this host's to run.
func (p Plan) audit(own bool) ([]Diagnostic, error) {
	var out []Diagnostic
	add := func(d Diagnostic) {
		d.Plan = p.File()
		if d.Severity == "" {
			d.Severity = "warning"
		}
		if d.Kind == LegacyForm {
			d.Severity = "info"
		}
		out = append(out, d)
	}
	events, err := p.Events()
	if err != nil {
		return out, err
	}
	for _, d := range p.auditSequence(events, own) {
		add(d)
	}
	valid := make([]Event, 0, len(events))
	for _, e := range events {
		if e.Kind == "referenced" && !validReference(e.Summary) {
			add(Diagnostic{Kind: InvalidReference, File: p.log(), Event: e.ID, Item: e.Item, Message: "referenced summary is not an http or https URL"})
			continue
		}
		valid = append(valid, e)
	}
	s, err := p.Status()
	if err != nil {
		return out, err
	}
	// Invalid historical summaries are diagnosed above, rather than used
	// as URLs; valid references still participate in drift detection.
	s.PropertyDrift, err = p.propertyDrift(valid)
	if err != nil {
		return out, err
	}
	for _, d := range s.KeywordDrift {
		add(Diagnostic{Kind: KeywordMismatch, Item: d.ID, Message: fmt.Sprintf("file %q; log %q", d.File, d.Log)})
	}
	for _, d := range s.PropertyDrift {
		add(Diagnostic{Kind: PropertyMismatch, Item: d.ID, Property: d.Property, Message: fmt.Sprintf("file %q; log %q", d.File, d.Log)})
	}
	for _, d := range s.StructureDrift {
		kind := StructureMismatch
		if d.Problem == oldFormProblem {
			kind = LegacyForm
		}
		add(Diagnostic{Kind: kind, File: d.File, Message: d.Heading + ": " + d.Problem})
	}
	for _, link := range s.DanglingLinks {
		add(Diagnostic{Kind: DanglingLink, Message: link + " names no file in the plans repository"})
	}
	return out, nil
}

// auditSequence names the events of a log written before log refused them
// (checkSequence): a done on a verified item, and a hand-back of a step
// still TODO. Each is a warning while its item is still in the state the
// event left, with the command that settles it if own (log refuses
// another host's plan), and information once a later event moved it on.
func (p Plan) auditSequence(events []Event, own bool) []Diagnostic {
	var out []Diagnostic
	states := map[string]string{}
	state := func(id string) string {
		if s, ok := states[id]; ok {
			return s
		}
		return kwTodo
	}
	// left is the state each flagged event left its item in.
	var left []string
	for _, e := range events {
		before := state(e.Item)
		switch {
		case e.Kind == "done" && before == kwVerified:
			out = append(out, Diagnostic{Kind: DoneAfterVerified, File: p.log(), Item: e.Item, Event: e.ID,
				Message: fmt.Sprintf("done follows verified, which put %s back to DONE", e.Item)})
			left = append(left, kwDone)
		case e.Kind == handedBack && stepPattern.MatchString(e.Item) && before == kwTodo:
			out = append(out, Diagnostic{Kind: EarlyHandBack, File: p.log(), Item: e.Item, Event: e.ID,
				Message: fmt.Sprintf("handed-back while %s was TODO", e.Item)})
			left = append(left, kwTodo)
		}
		states[e.Item] = nextState(before, e.Kind)
	}
	for i := range out {
		d := &out[i]
		now := state(d.Item)
		switch {
		case now != left[i]:
			d.Severity = "info"
			d.Message += fmt.Sprintf("; %s is %s now", d.Item, now)
		case !own:
		case d.Kind == DoneAfterVerified:
			d.Message += fmt.Sprintf("; verify the new commit with `agent-plan log %s --item %s --kind verified --evidence TEXT --revision REF`",
				shellWord(p.File()), d.Item)
		default:
			d.Message += fmt.Sprintf("; log its work with `agent-plan log %s --item %s --kind done --summary TEXT`", shellWord(p.File()), d.Item)
		}
	}
	return out
}

// retroTitles start the titles of questions the retro skill proposes.
var retroTitles = []string{"Retro:", "Add a review check"}

// auditOwn is the diagnostics only this host can make of its own plan:
// whether the plan is finished but still open, and its retro proposals
// asked without a KIND, which the commands it names would change. A
// carried plan's proposals are left out: edit refuses a carried plan, and
// its open questions were carried to the plan that now holds them.
func (p Plan) auditOwn(ctx context.Context) ([]Diagnostic, error) {
	var out []Diagnostic
	if p.CarriedTo() == "" {
		err := p.questionHeadings(true, func(_ string, h heading) {
			id := itemID(h)
			if h.Props["KIND"] == "" && slices.ContainsFunc(retroTitles, func(s string) bool { return strings.HasPrefix(h.Title, s) }) {
				out = append(out, Diagnostic{Kind: UnmarkedRetro, Severity: "warning", Plan: p.File(), Item: id,
					Message: fmt.Sprintf("%q has no KIND; mark it a retro with `agent-plan edit %s %s --kind retro`", h.Title, shellWord(p.File()), id)})
			}
		})
		if err != nil {
			return out, err
		}
	}
	d, err := p.finished(ctx)
	if d != nil {
		out = append(out, *d)
	}
	return out, err
}

// OpenedPullRequest is the event agent-pr open logs for the pull request
// at url it opened for branch; finished reads it as that branch's own
// pull request, so its kind, Branch and summary prefix are what logs
// already hold.
func OpenedPullRequest(branch, url string) Event {
	return Event{Kind: "pushed", Branch: branch, Summary: openedPrefix + url}
}

const openedPrefix = "opened "

// finished diagnoses a plan whose STATUS is working or planning while
// every branch its files name is in refs/remotes/origin/HEAD of a clone
// that has the branch, once each branch's own pull request or hand-back
// says its work left its builder: a fresh branch is in origin/HEAD too.
// A branch is judged in the clone planBranches.branchClone picks, never in
// another repository's clone that merely has a branch of its name. A
// branch's own is an OpenedPullRequest whose URL a file's PULL_REQUESTS
// still holds or a hand-back event, either naming it; or the
// PULL_REQUESTS, or a hand-back naming no other branch, of the file, the
// plan's or a part's, that names it as its only branch. A clone or branch
// it cannot find, or a git failure judging a branch, makes the plan
// undetermined, never unmerged, whatever its other branches.
func (p Plan) finished(ctx context.Context) (*Diagnostic, error) {
	props, err := planHeading(p.file(""))
	if err != nil {
		return nil, err
	}
	if status := props["STATUS"]; status != "working" && status != "planning" {
		return nil, nil
	}
	files, err := p.branchFiles()
	if err != nil || len(files.branches) == 0 {
		return nil, err
	}
	events, err := p.Events()
	if err != nil {
		return nil, err
	}
	for _, b := range files.branches {
		if !files.leftBuilder(b, events) {
			return nil, nil
		}
	}
	g := git.In(ctx)
	undetermined := &Diagnostic{Kind: MergeUndetermined, Severity: "info", Plan: p.File()}
	clones := originClones(g, files.worktrees[""])
	if len(clones) == 0 {
		undetermined.Message = "no worktree of WORKTREES is a clone with refs/remotes/origin/HEAD"
		return undetermined, nil
	}
	var failed, judgedIn []string
	unmerged := false
	for _, b := range files.branches {
		clone, why := files.branchClone(g, b, clones)
		if why != "" {
			failed = append(failed, why)
			continue
		}
		ok, err := mergedIn(g, clone, "refs/heads/"+b)
		switch {
		case err != nil:
			failed = append(failed, fmt.Sprintf("could not tell whether branch %s is in origin/HEAD of %s: %v", b, clone, err))
		case !ok:
			unmerged = true
		case !slices.Contains(judgedIn, clone):
			judgedIn = append(judgedIn, clone)
		}
	}
	if len(failed) > 0 {
		undetermined.Message = strings.Join(failed, "; ")
		return undetermined, nil
	}
	if unmerged {
		return nil, nil
	}
	return &Diagnostic{Kind: FinishedOpen, Severity: "warning", Plan: p.File(),
		Message: "every branch is in origin/HEAD of " + strings.Join(judgedIn, ", ") + "; set its status with `agent-plan set " + shellWord(p.File()) + " STATUS handed-back`"}, nil
}

// branchOwner is a file of a plan, the plan's or a part's, that names one
// branch only: its PULL_REQUESTS and the item its hand-back logs under.
type branchOwner struct{ pullRequests, item string }

// planBranches is what a plan's files say of its branches: each branch
// once, in the order first named; the WORKTREES of the files naming each
// branch, and under "" every file's; the files naming each branch as
// their only one; and every PULL_REQUESTS value.
type planBranches struct {
	branches  []string
	worktrees map[string][]string
	sole      map[string][]branchOwner
	filed     map[string]bool
}

// branchFiles reads p's files for their branches.
func (p Plan) branchFiles() (planBranches, error) {
	files, err := p.files()
	if err != nil {
		return planBranches{}, err
	}
	out := planBranches{worktrees: map[string][]string{}, sole: map[string][]branchOwner{}, filed: map[string]bool{}}
	for _, f := range files {
		props, err := planHeading(f)
		if err != nil {
			return planBranches{}, err
		}
		trees := strings.Fields(props["WORKTREES"])
		own := appendHostBranches(nil, f)
		for _, b := range own {
			if !slices.Contains(out.branches, b) {
				out.branches = append(out.branches, b)
			}
			out.worktrees[b] = append(out.worktrees[b], trees...)
		}
		if len(own) == 1 {
			out.sole[own[0]] = append(out.sole[own[0]], branchOwner{props["PULL_REQUESTS"], p.item(partOf(f))})
		}
		out.worktrees[""] = append(out.worktrees[""], trees...)
		for _, url := range strings.Fields(props["PULL_REQUESTS"]) {
			out.filed[url] = true
		}
	}
	return out, nil
}

// leftBuilder reports whether branch b has its own pull request or
// hand-back: an OpenedPullRequest naming it whose URL PULL_REQUESTS still
// holds, or a hand-back event naming it; or the PULL_REQUESTS, or a
// hand-back naming no other branch, of one of the files naming b alone.
func (f planBranches) leftBuilder(b string, events []Event) bool {
	if slices.ContainsFunc(events, func(e Event) bool {
		if e.Branch != b {
			return false
		}
		url, opened := strings.CutPrefix(e.Summary, openedPrefix)
		return e.Kind == handedBack || e.Kind == "pushed" && opened && f.filed[url]
	}) {
		return true
	}
	return slices.ContainsFunc(f.sole[b], func(o branchOwner) bool {
		return o.pullRequests != "" || slices.ContainsFunc(events, func(e Event) bool {
			return e.Kind == handedBack && e.Item == o.item && (e.Branch == "" || e.Branch == b)
		})
	})
}

// existingDirs are the worktrees that exist as directories.
func existingDirs(worktrees []string) []string {
	return slices.DeleteFunc(slices.Clone(worktrees), func(w string) bool {
		info, err := os.Stat(w)
		return err != nil || !info.IsDir()
	})
}

// originClones are the worktrees that exist and have
// refs/remotes/origin/HEAD, each once, in order.
func originClones(g git.Where, worktrees []string) []string {
	var out []string
	for _, w := range worktrees {
		if slices.Contains(out, w) {
			continue
		}
		if info, err := os.Stat(w); err == nil && info.IsDir() && g.OK("-C", w, "rev-parse", "--verify", "-q", "refs/remotes/origin/HEAD^{commit}") {
			out = append(out, w)
		}
	}
	return out
}

// mergedIn reports whether ref is in refs/remotes/origin/HEAD of clone.
// Only merge-base's exit 1 says it is not; any other failure is an error,
// since it says nothing either way.
func mergedIn(g git.Where, clone, ref string) (bool, error) {
	_, err := g.Run("-C", clone, "merge-base", "--is-ancestor", ref, "refs/remotes/origin/HEAD")
	if code, ok := git.ExitCode(err); ok && code == 1 {
		return false, nil
	}
	return err == nil, err
}

// branchClone is the clone branch b is judged in, or why there is none:
// the first with the branch among the origin clones of the WORKTREES of
// the files naming b, where any of those exists, else among clones, every
// file's.
func (f planBranches) branchClone(g git.Where, b string, clones []string) (clone, why string) {
	if own := existingDirs(f.worktrees[b]); len(own) > 0 {
		if clones = originClones(g, own); len(clones) == 0 {
			return "", "no worktree of branch " + b + "'s WORKTREES is a clone with refs/remotes/origin/HEAD"
		}
	}
	for _, c := range clones {
		if g.OK("-C", c, "rev-parse", "--verify", "-q", "refs/heads/"+b+"^{commit}") {
			return c, ""
		}
	}
	return "", "branch " + b + " is not in " + strings.Join(clones, ", ")
}

// plainWord is a word a shell reads as itself, unquoted.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9._/:=+-]+$`)

// shellWord is s as one word that bash, zsh and fish each read as s, for
// a command audit prints. Fish reads a backslash before a backslash or an
// apostrophe inside single quotes as an escape, as bash and zsh do not, so
// each backslash and apostrophe is escaped outside the quotes, where all
// three read it alike.
func shellWord(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.NewReplacer(`\`, `'\\'`, "'", `'\''`).Replace(s) + "'"
}
