// Package record keeps review records as Org files: one per reviewed range,
// `ranges/<base>..<head>.org`, and one per pull request's threads,
// `<owner>/<repo>/pr-<n>.org`, under Dir. A range's record at
// `<owner>/<repo>/<base>..<head>.org` is read where it is (FindRange).
// Agents and Emacs read them; only Update and
// UpdateRange write them, through the renderer, which keeps every piece of
// text from a model, GitHub or a test run from forming Org syntax Emacs
// would act on (see text.go).
//
// Nothing derived is stored: Counts are computed from the sections when read.
package record

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// Version is the format the renderer writes and the parser reads. A
// change to what a file holds is a new version.
const Version = "2"

// The first two lines of every record. Line 1 holds nothing from a source,
// since a `-*-` there would set file variables. DEFER and OPERATOR come
// before the bar because review-change's Triage keeps them open.
const (
	titleLine = "#+title: review"
	todoLine  = "#+TODO: OPEN DEFER OPERATOR | FIX PROPOSE REBUT DUPLICATE BELONGS"
)

// State is a finding's Org keyword.
type State string

const (
	Open      State = "OPEN"
	Defer     State = "DEFER"
	Operator  State = "OPERATOR"
	Fix       State = "FIX"
	Propose   State = "PROPOSE"
	Rebut     State = "REBUT"
	Duplicate State = "DUPLICATE"
	Belongs   State = "BELONGS"
)

var states = map[State]bool{Open: true, Defer: true, Operator: true, Fix: true, Propose: true, Rebut: true,
	Duplicate: true, Belongs: true}

// FindingOutcome is how a finding is settled, one of review-change's
// Triage outcomes or open, which the skill does not define: the Word
// `agent-review settle` and `agent-plan log --outcome` take, and the State
// a range's record keeps for it.
type FindingOutcome struct {
	Word  string
	State State
}

// FindingOutcomes are every outcome a finding can be settled with, open
// taking a settled one back. Plan logs store the words and records the
// states, so renaming one means rewriting every log or record holding it.
var FindingOutcomes = []FindingOutcome{{"fix", Fix}, {"propose", Propose}, {"rebut", Rebut}, {"defer", Defer},
	{"duplicate-of", Duplicate}, {"belongs-in", Belongs}, {"needs-operator", Operator}, {"open", Open}}

// FindingOutcomeWords are FindingOutcomes' words, in their order.
func FindingOutcomeWords() []string {
	words := make([]string, len(FindingOutcomes))
	for i, o := range FindingOutcomes {
		words[i] = o.Word
	}
	return words
}

// Outcomes a pull request thread's draft answers it with: review-change's
// Triage outcomes for a thread.
var Outcomes = []string{"fix", "rebut", "defer", "duplicate-of", "belongs-in", "needs-operator"}

// Range is the record of one reviewed range, BASE..HEAD. A rerun of the same
// range adds a round to it.
type Range struct {
	Repo    string // owner/repo, GitHub's name from origin, or "" where it has none
	Base    string // full SHA
	Head    string // full SHA
	PR      int    // the pull request it was reviewed for, or 0
	Title   string
	Updated time.Time

	Walkthrough []Chunk
	Diagrams    []Diagram
	Findings    []Finding
	Rounds      []Round
}

// Chunk is one part of the walkthrough, with the hunks it covers.
type Chunk struct {
	ID      string
	Title   string
	Summary string
	Hunks   []Hunk
}

// Hunk is a diff hunk by its lines on each side, as `@@ -old +new @@`
// numbers them. Its link points at NewStart in HEAD.
type Hunk struct {
	Path               string
	NewStart, NewLines int
	OldStart, OldLines int
}

// Diagram is a diagram's JSON alone: Mermaid is generated when read.
type Diagram struct {
	ID          string
	Title       string
	DrawnBy     string
	CritiquedBy string
	Verdict     string
	JSON        string
}

// Finding is one reviewer finding and how it was settled. Line and EndLine
// are on Side's tree: HEAD for "new", BASE for "old". Reason is the
// outcome's reason, empty while the finding is open.
type Finding struct {
	ID            string
	State         State
	Title         string
	Reviewer      string
	Round         int
	Kind          string
	Path          string
	Line, EndLine int
	Side          string
	OutcomeTarget string
	Evidence      string
	Reason        string
}

// Round is one reviewer's run over the range. RedCheck is "session" when
// the session whose change is reviewed passed red-check's results, and
// "absent" otherwise.
type Round struct {
	ID       string
	Reviewer string
	Model    string
	At       time.Time
	RedCheck string
	// TipChecks is session or absent for new rounds; empty in older records.
	TipChecks  string
	Unverified []string
	Dropped    []string
}

// PR is the record of one pull request's review threads and the drafted
// answers to them. It outlives pushes and re-signing.
type PR struct {
	Repo    string
	Number  int
	Updated time.Time
	Threads []Thread
}

// RefreshThreads replaces live thread data while retaining local finding links
// and legacy drafts, including those whose threads are no longer on GitHub.
func (p *PR) RefreshThreads(threads []Thread) {
	previous := make(map[string]Thread, len(p.Threads))
	for _, t := range p.Threads {
		previous[t.ID] = t
	}
	for i := range threads {
		old := previous[threads[i].ID]
		threads[i].Finding, threads[i].Comment = old.Finding, old.Comment
		threads[i].legacyDraft = old.legacyDraft
		delete(previous, threads[i].ID)
	}
	for _, old := range p.Threads {
		if _, absent := previous[old.ID]; absent && (old.Finding != "" || old.legacyDraft != nil) {
			threads = append(threads, old)
		}
	}
	p.Threads = threads
}

// LinkFinding replaces a finding's thread identity without losing a legacy
// local draft or attributing the deleted thread's live data to its replacement.
func (p *PR) LinkFinding(thread Thread) {
	for i, old := range p.Threads {
		if old.Finding == thread.Finding {
			thread.legacyDraft = old.legacyDraft
			p.Threads[i] = thread
			return
		}
	}
	p.Threads = append(p.Threads, thread)
}

// Thread is a review thread, by its GitHub node ID, with every comment.
type Thread struct {
	ID          string
	Finding     string // BASE..HEAD and finding ID, separated by a space
	Comment     string // the finding's GitHub comment node ID
	Resolved    bool
	Path        string
	Line        int // 0 when GitHub gives none
	Comments    []Comment
	legacyDraft *legacyDraft
}

// Comment is one comment of a thread. Type is GitHub's author type, such as
// User or Bot.
type Comment struct {
	Author string
	Type   string
	Body   string
}

// legacyDraft preserves version-2 records already on disk.
type legacyDraft struct {
	Outcome string
	Posted  time.Time
	Body    string
}

// Counts are computed from a record's sections, never stored.
type Counts struct {
	// Findings still open, deferred, and held for the operator.
	Open     int `json:"open"`
	Deferred int `json:"deferred"`
	Operator int `json:"operator"`
	// Unresolved threads.
	Unanswered int `json:"unanswered"`
}

// Counts of a range's findings.
func (r *Range) Counts() Counts {
	var c Counts
	for _, f := range r.Findings {
		switch f.State {
		case Open:
			c.Open++
		case Defer:
			c.Deferred++
		case Operator:
			c.Operator++
		}
	}
	return c
}

// Counts of a pull request's threads.
func (p *PR) Counts() Counts {
	var c Counts
	for _, t := range p.Threads {
		if !t.Resolved {
			c.Unanswered++
		}
	}
	return c
}

// Dir is where records are kept, a fixed path under the host's XDG state
// directory as e gives it, which Emacs computes too. The sandbox denies its
// commands writing here, and Claude Code's file tools are denied it
// (modules/home-manager/claude), so only what runs outside the sandbox, the
// agent_ops server's tools among it, changes it.
func Dir(e env.Env) string {
	return filepath.Join(hostpaths.StateHome(e), "agent-tools", "reviews")
}

// name is an owner or repository name, GitHub's form, which keeps a record
// inside Dir.
var name = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// ValidName reports whether s is a GitHub owner or repository name.
func ValidName(s string) bool { return name.MatchString(s) }

var sha = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// RangesDir holds every range record written, keyed by its commits' IDs
// alone, so a repository needs no GitHub name to have one.
func RangesDir(e env.Env) string { return filepath.Join(Dir(e), "ranges") }

// RangeFile is where the record of base..head, both full SHAs, is
// written: ranges/BASE..HEAD.org under Dir.
func RangeFile(e env.Env, base, head string) (string, error) { return rangeFile(Dir(e), base, head) }

// rangeFile is RangeFile with the records kept under dir in place of Dir,
// as are the other unexported functions taking a dir, so a test passes a
// directory of its own.
func rangeFile(dir, base, head string) (string, error) {
	if !sha.MatchString(base) || !sha.MatchString(head) {
		return "", fmt.Errorf("a range's record needs full SHAs, got %q..%q", base, head)
	}
	return filepath.Join(dir, "ranges", base+".."+head+".org"), nil
}

// FindRange is the record of base..head to read: RangeFile's where that
// exists, else the one at owner/repo/BASE..HEAD.org, owner/repo being
// origin's GitHub name, where that exists, else RangeFile's. owner and
// repo are "" for a repository with no GitHub name. A record under
// owner/repo is never moved; UpdateRange writes a change to one at
// RangeFile's path.
func FindRange(e env.Env, owner, repo, base, head string) (string, error) {
	return findRange(Dir(e), owner, repo, base, head)
}

func findRange(dir, owner, repo, base, head string) (string, error) {
	path, err := rangeFile(dir, base, head)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err == nil || checkRepo(owner, repo) != nil {
		return path, nil
	}
	old := filepath.Join(dir, owner, repo, filepath.Base(path))
	if _, err := os.Stat(old); err == nil {
		return old, nil
	}
	return path, nil
}

// PRFile is the record of pull request n's threads in owner/repo, in
// Dir(e).
func PRFile(e env.Env, owner, repo string, n int) (string, error) {
	if err := checkRepo(owner, repo); err != nil {
		return "", err
	}
	if n <= 0 {
		return "", fmt.Errorf("%d is not a pull request number", n)
	}
	return filepath.Join(Dir(e), owner, repo, fmt.Sprintf("pr-%d.org", n)), nil
}

func checkRepo(owner, repo string) error {
	if !ValidName(owner) || !ValidName(repo) {
		return fmt.Errorf("%q/%q is not a GitHub owner/name", owner, repo)
	}
	return nil
}
