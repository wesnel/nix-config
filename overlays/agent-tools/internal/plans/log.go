package plans

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/wesnel/agent-tools/internal/refusal"
	"github.com/wesnel/agent-tools/internal/uuid"
)

// Event is one entry of a plan's log.
type Event struct {
	ID          string `json:"event"`
	Time        string `json:"time"`
	Kind        string `json:"kind"`
	Item        string `json:"item"`
	Summary     string `json:"summary,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Role        string `json:"role,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Repository  string `json:"repository,omitempty"`
	Revision    string `json:"revision,omitempty"`
	OldRevision string `json:"old_revision,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
	Review      string `json:"review,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	// Reopens is a finding-settled event's earlier finding, as Review
	// names one, that its finding reports again after that one was
	// settled.
	Reopens string `json:"reopens,omitempty"`
	// Session is the session whose tool call the event records, as its
	// hook names it: Claude Code's or Codex's session_id.
	Session string `json:"session,omitempty"`
	// Worktree is the top level of the worktree the event happened in, and
	// Tip, on a branch-changed event, the commit of a detached HEAD.
	Worktree string `json:"worktree,omitempty"`
	Tip      string `json:"tip,omitempty"`
	// Sign is a sign-pass's ID, Exit its exit status, and Delivers the
	// event ID of the result a sign-delivered event delivered.
	Sign     string `json:"sign,omitempty"`
	Exit     string `json:"exit,omitempty"`
	Delivers string `json:"delivers,omitempty"`
	// Property and Value are a property event's: the property of the
	// item's `* Plan` heading, and its values, separated by spaces.
	Property string `json:"property,omitempty"`
	Value    string `json:"value,omitempty"`
	// Command is a handed-back event's command for the operator to run,
	// and Dir the directory to run it in; Waiting reads them.
	Command      string `json:"command,omitempty"`
	Dir          string `json:"dir,omitempty"`
	Acknowledges string `json:"acknowledges,omitempty"`
	// Base is a sign-requested event's base for git sign-pass --base, ""
	// for main.
	Base string `json:"base,omitempty"`
	// Watermark is a claimed event's last event ID of the claimed plan's
	// log, as the pickup read it; "" for a log with none.
	Watermark string `json:"watermark,omitempty"`
	// Note is what the caller should know about the event, such as a
	// heading keyword Log could not write; the log does not hold it.
	Note string `json:"note,omitempty"`
}

var (
	// Kinds are what an event an agent logs records about its item;
	// toolKinds are beside them.
	Kinds = []string{"planned", "plan-reviewed", "started", "done", "blocked", "abandoned", "verified",
		"reviewed", "finding-settled", "asked", "decided", "handed-back", "postponed", "discovered", "observed"}
	// Roles are who logs an event.
	Roles = []string{"single", "parent", "subagent", "reviewer", "design-reviewer"}
	// Outcomes are the review-change skill's triage outcomes; needs-operator
	// is a finding left for the operator to decide. They are stored in plan
	// logs, so renaming one means rewriting every log that holds it.
	Outcomes = []string{"fix", "rebut", "duplicate-of", "belongs-in", "defer", "needs-operator"}

	reviewPattern = regexp.MustCompile(`^[0-9]+\.[A-Za-z0-9_-]+$`)

	// toolKinds are the kinds only agent-tools' own commands and hooks
	// log, through Record, from what they saw happen; each maps to the
	// refusal Log gives an agent that logs one.
	toolKinds = func() map[string]string {
		kinds := map[string]string{
			"acknowledged":     "agent-plan acknowledge records evidence against a pending command. Use `agent-plan acknowledge PLAN EVENT --evidence TEXT`",
			"commit-rewritten": "git sign-pass records exact rewrite aliases; log an association with --revision REF",
			"committed": "a hook after each shell call logs `committed` for every commit, from what git printed. " +
				"Log `done` with `--revision REF` in its worktree for the step a commit completes, " +
				"or `verified` with it where the step is already VERIFIED",
			propertyKind: "agent-plan logs each change of a plan's WORKTREES, BRANCHES, PULL_REQUESTS, WORKSTREAM and OWNERS that it makes. " +
				"Change one with `agent-plan set PLAN NAME VALUE...`, or OWNERS with `agent-plan own`",
			branchChanged: "the guard logs `branch-changed` when a session's file edit lands on another branch or worktree than its last. " +
				"Confirm the branch with `git branch --show-current` before the edit",
			"pushed": "agent-pr, and a hook after each shell call, log `pushed` for every push, from what they pushed. " +
				"Watch the push's CI with `agent-pr wait ci` as the signing-pass skill says",
			linkedKind: "agent-plan link logs `linked` for each link it writes under Related. " +
				"Link a plan with `agent-plan link PLAN OTHER --why TEXT`",
			"referenced": "agent-plan reference logs `referenced` for each URL it writes under References, and status reads its summary as that URL. " +
				"Add one with `agent-plan reference PLAN URL`",
			claimedKind: "agent-plan pickup logs `claimed` when it takes another host's plan's work. " +
				"Pick the plan up with `agent-plan pickup PLAN`",
			withdrawnKind: "agent-plan withdraw logs `withdrawn` when it withdraws a plan's claim. " +
				"Run `agent-plan withdraw PLAN`",
			carriedKind: "agent-plan carry logs `carried` for each step and follow-up it moves to the next plan. " +
				"Carry what is left with `agent-plan carry PLAN`",
			DesignReviewStarted: "a hook logs `design-review-started` when the main thread starts a design-reviewer sub-agent in the background, " +
				"or one returns in the foreground. Once its report is in, log " + ReviewAnswers,
		}
		for _, k := range []string{"loop-began", "round", "replied", "resolved", "ci-waited"} {
			kinds[k] = "agent-pr logs what it did, from begin on, in the plan of the session that ran it. " +
				"Run the `agent-pr` command that does it"
		}
		for _, k := range signKinds {
			kinds[k] = "a sign-pass's events are logged by `agent-plan sign-id`, `git sign-pass --notify` and the delivery of its result alone. " +
				"Hand the operator the sign-pass as the signing-pass skill says"
		}
		return kinds
	}()
)

func oneOf(value string, allowed []string) bool {
	for _, a := range allowed {
		if value == a {
			return true
		}
	}
	return false
}

// check refuses an event the log must not hold.
func (p Plan) check(e Event) error {
	for what, v := range map[string]string{"summary": e.Summary, "agent": e.Agent, "branch": e.Branch,
		"commit": e.Commit, "evidence": e.Evidence, "item": e.Item, "kind": e.Kind, "session": e.Session,
		"worktree": e.Worktree, "tip": e.Tip, "property": e.Property, "value": e.Value, "acknowledges": e.Acknowledges} {
		if err := checkLine(what, v); err != nil {
			return err
		}
	}
	if err := e.checkCommitIdentity(); err != nil {
		return err
	}
	for what, v := range map[string]string{"command": e.Command, "dir": e.Dir, "base": e.Base} {
		if err := checkLine(what, v); err != nil {
			return err
		}
	}
	if err := e.checkCommand(); err != nil {
		return err
	}
	if err := e.checkReopens(); err != nil {
		return err
	}
	switch {
	case (e.Kind == "acknowledged") != (e.Acknowledges != ""):
		return refusal.New("only an acknowledgement names its handoff. Use `agent-plan acknowledge PLAN EVENT --evidence TEXT`")
	case e.Kind == "observed" && strings.TrimSpace(e.Summary+e.Evidence) == "":
		return refusal.New("an observation needs content. Use `agent-plan log PLAN --kind observed --item ID --summary TEXT` or --evidence TEXT")
	case !oneOf(e.Kind, Kinds) && toolKinds[e.Kind] == "":
		return refusal.New("%q is not an event kind. Use one of `%s`", e.Kind, strings.Join(Kinds, "`, `"))
	case e.Role != "" && !oneOf(e.Role, Roles):
		return refusal.New("%q is not a role. Use one of `%s`", e.Role, strings.Join(Roles, "`, `"))
	case e.Outcome != "" && !oneOf(e.Outcome, Outcomes):
		return refusal.New("%q is not a triage outcome. Use one of `%s`, as the `review-change` skill defines them", e.Outcome, strings.Join(Outcomes, "`, `"))
	case e.Review != "" && !reviewPattern.MatchString(e.Review):
		return refusal.New("review %q is not <round>.<finding id>. Pass it as `--review 1.F3`", e.Review)
	case e.Kind == "finding-settled" && (e.Review == "" || e.Outcome == ""):
		return refusal.New("a settled finding needs the finding and its outcome. Pass `--review <round>.<id> --outcome <outcome>`")
	case e.Kind == "abandoned" && strings.TrimSpace(e.Summary) == "":
		return refusal.New("an abandoned item needs the reason it was dropped. Pass it, as `--summary 'the flag went upstream'`")
	case strings.ContainsAny(e.Agent+e.Branch+e.Session, " \t"):
		return refusal.New("agent, branch and session are single words. Pass them without spaces, as `--agent reviewer`")
	}
	items, err := p.items()
	if err != nil {
		return err
	}
	if _, ok := items[e.Item]; !ok {
		return refusal.New("%q is not an item of %s. Add it first with `agent-plan step` or `agent-plan part`, or use an ID `agent-plan status %s` lists", e.Item, p.Name, p.file(""))
	}
	return p.checkCarried(e)
}

// checkCarried refuses an event about an item this plan carried to the
// next one, which holds it now.
func (p Plan) checkCarried(e Event) error {
	if e.Kind == carriedKind || !projected(e.Item) {
		return nil
	}
	props, err := planHeading(p.file(""))
	if err != nil {
		return err
	}
	// Only a plan carried from has carried items, so others skip the log.
	to := props[propCarriedTo]
	if to == "" {
		return nil
	}
	events, err := p.Events()
	if err != nil {
		return err
	}
	if stepState(events, e.Item) == kwCarried {
		return refusal.New("%s was carried to %s, which holds it now. Log it there, as `agent-plan log %s --item %s --kind %s`",
			e.Item, to, p.carriedToFile(to), e.Item, e.Kind)
	}
	return nil
}

func (e Event) checkCommand() error {
	switch {
	case (e.Command != "" || e.Dir != "") && e.Kind != handedBack:
		return refusal.New("--command and --dir name what the operator runs after a hand-back. Log them with `--kind %s`", handedBack)
	case e.Dir != "" && e.Command == "":
		return refusal.New("--dir is where the operator runs --command. Pass the command too, as `--command 'git sign-pass --push' --dir DIR`")
	case e.Dir != "" && !filepath.IsAbs(e.Dir):
		return refusal.New("--dir %q is not absolute, and the operator runs it from anywhere. Pass the full path, as `--dir /path/to/worktree`", e.Dir)
	}
	return nil
}

func (e Event) checkReopens() error {
	switch {
	case e.Reopens != "" && e.Kind != "finding-settled":
		return refusal.New("only a settled finding reopens an earlier one. Pass --reopens with `--kind finding-settled`")
	case e.Reopens != "" && !reviewPattern.MatchString(e.Reopens):
		return refusal.New("reopens %q is not <round>.<finding id>. Pass it as `--reopens 1.F3`", e.Reopens)
	}
	return nil
}

// checkSettled refuses the hand-back of the plan, or of a part, while any
// of its steps or parts is unsettled, naming them, and adds the gaps
// status shows (Status.Gaps) so the session fixes them in the same pass.
func (p Plan) checkSettled(item string, now time.Time) error {
	if item != p.Name && !partPattern.MatchString(item) {
		return nil
	}
	open, err := p.unsettledSteps(item)
	if err != nil || len(open) == 0 {
		return err
	}
	why := fmt.Sprintf("%s is not handed back while %s is unsettled. Log each step and part done, verified or abandoned with its reason, "+
		"or move what is left to the next plan with `agent-plan carry %s`", item, strings.Join(open, ", "), p.file(""))
	if s, err := p.StatusAt(now); err == nil {
		if gaps := s.GapsText(); gaps != "" {
			why += "\n\n" + gaps
		}
	}
	return refusal.New("%s", why)
}

// readsHistory reports whether checkSequence needs the log to judge e.
func readsHistory(e Event) bool {
	return e.Kind == "done" || e.Kind == handedBack || e.Reopens != "" && e.Outcome == "fix"
}

// checkSequence refuses an event an agent logs that undoes or skips what
// events, the log so far, says of its item: done on a verified item,
// which would put it back to DONE and lose the verification, the
// hand-back of a step not yet started, and a second fix of a finding that
// came back after its fix (refixWithoutPremise). Tools' events go through
// record, which skips it; audit names logs that hold done after verified
// or an early hand-back (auditSequence).
func (p Plan) checkSequence(events []Event, e Event) error {
	if refixWithoutPremise(events, e) {
		return refusal.New("%s reopens %s, which was settled fix, and a second fix on the same premise tends to fail the same way. "+
			"Test the premise first, as the `attack-the-premise` skill says, and log it as "+
			"`agent-plan log %s --item %s --kind observed --review %s --summary 'Premise: ...' --evidence 'Probe: ... Result: ...'`, "+
			"or settle it `--outcome needs-operator`",
			e.Review, e.Reopens, shellWord(p.file("")), e.Item, e.Review)
	}
	state := stepState(events, e.Item)
	switch {
	case e.Kind == "done" && state == kwVerified:
		return refusal.New("%s is VERIFIED, and done would put it back to DONE. Verify the new commit instead, as `agent-plan log %s --item %s --kind verified --evidence TEXT --revision REF`",
			e.Item, shellWord(p.file("")), e.Item)
	case e.Kind == handedBack && stepPattern.MatchString(e.Item) && state == kwTodo:
		return refusal.New("%s is TODO, so it is not handed back yet. Log its work first, as `agent-plan log %s --item %s --kind done --summary TEXT`, then the hand-back",
			e.Item, shellWord(p.file("")), e.Item)
	}
	return nil
}

// refixWithoutPremise reports whether e settles fix a finding that reopens
// one events last settled fix, with no observed event on e's item naming
// e's finding that holds both the premise (summary) and the probe that
// tested it with its result (evidence).
func refixWithoutPremise(events []Event, e Event) bool {
	if e.Reopens == "" || e.Outcome != "fix" {
		return false
	}
	fixed := false
	for _, old := range events {
		switch {
		case old.Kind == "finding-settled" && old.Review == e.Reopens:
			fixed = old.Outcome == "fix"
		case old.Kind == "observed" && old.Item == e.Item && old.Review == e.Review &&
			strings.TrimSpace(old.Summary) != "" && strings.TrimSpace(old.Evidence) != "":
			return false
		}
	}
	return fixed
}

// carriedKind is the kind of event carry logs for each step and follow-up
// it moves to the next plan, which settles it as CARRIED.
const carriedKind = "carried"

// unsettledSteps are the steps and parts of the plan, or with a part's ID
// that part's steps alone, that the log leaves open, in file order.
func (p Plan) unsettledSteps(of string) ([]string, error) {
	list, err := p.itemList()
	if err != nil {
		return nil, err
	}
	events, err := p.Events()
	if err != nil {
		return nil, err
	}
	var open []string
	for _, it := range list {
		mine := stepPattern.MatchString(it.ID) && (of == p.Name || strings.HasPrefix(it.ID, of+".")) ||
			partPattern.MatchString(it.ID) && of == p.Name
		if mine && !planKeywords.done[stepState(events, it.ID)] {
			open = append(open, it.ID)
		}
	}
	return open, nil
}

// Log appends e, an event an agent logs, to the plan's log, with a new
// event ID and now's time, and returns it as written; it refuses the kinds
// only tools log. A step's or part's heading keyword then follows the log:
// the log is the record, and the keyword its projection for Emacs. A
// keyword it cannot write leaves the event logged, says so in the returned
// event's Note, and shows in status as drift. A hand-back is refused while
// a step is unsettled (checkSettled), and its Note names the gaps status
// shows (Status.Gaps), since the hand-back is the checkpoint that should
// leave none.
func (p Plan) Log(e Event, now time.Time) (Event, error) {
	if why := toolKinds[e.Kind]; why != "" {
		return Event{}, refusal.New("%s", why)
	}
	if e.Kind == handedBack {
		if err := p.checkSettled(e.Item, now); err != nil {
			return Event{}, err
		}
	}
	if readsHistory(e) {
		events, err := p.Events()
		if err != nil {
			return Event{}, err
		}
		if err := p.checkSequence(events, e); err != nil {
			return Event{}, err
		}
	}
	e, err := p.record(e, now)
	if err != nil || e.Kind != handedBack {
		return e, err
	}
	if s, err := p.StatusAt(now); err == nil {
		if gaps := s.GapsText(); gaps != "" && e.Note != "" {
			e.Note += "\n\n" + gaps
		} else if gaps != "" {
			e.Note = gaps
		}
	}
	return e, nil
}

// BatchError is LogBatch's refusal of one event, by its index in the
// batch.
type BatchError struct {
	Index int
	Err   error
}

func (b *BatchError) Error() string { return fmt.Sprintf("event %d: %v", b.Index+1, b.Err) }
func (b *BatchError) Unwrap() error { return b.Err }

// LogBatch logs events in order as Log logs each, under one lock and in one
// append: each is checked as Log checks it, and one refused logs none, its
// BatchError naming it. A hand-back is refused: it is logged alone, where
// the hook that asks for the session's retro sees it.
func (p Plan) LogBatch(events []Event, now time.Time) ([]Event, error) {
	if len(events) == 0 {
		return nil, refusal.New("a batch with no event logs nothing. Give it one JSON event a line, or log one with `agent-plan log PLAN --item ID --kind KIND`")
	}
	if err := p.checkOwn(); err != nil {
		return nil, err
	}
	out := make([]Event, len(events))
	err := p.withLock(func(l *lockedPlan) error {
		// history is the log before the batch, read only when an event
		// needs it.
		var history []Event
		if slices.ContainsFunc(events, readsHistory) {
			var err error
			if history, err = l.p.Events(); err != nil {
				return err
			}
		}
		var text strings.Builder
		for i, e := range events {
			if err := l.p.checkBatched(history, out[:i], e); err != nil {
				return &BatchError{Index: i, Err: err}
			}
			out[i] = stamp(e, now)
			text.WriteString(eventText(out[i]))
		}
		if err := l.append(text.String()); err != nil {
			return err
		}
		l.projectBatch(out, now)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// checkBatched checks e as LogBatch logs it, after history, the log, and
// earlier, the batch's events before it.
func (p Plan) checkBatched(history, earlier []Event, e Event) error {
	switch {
	case toolKinds[e.Kind] != "":
		return refusal.New("%s", toolKinds[e.Kind])
	case e.Kind == handedBack:
		return refusal.New("a hand-back is logged alone, so the hook that asks for the retro sees it. Log it with `agent-plan log %s --item %s --kind %s`",
			p.file(""), e.Item, handedBack)
	}
	if err := p.check(e); err != nil || !readsHistory(e) {
		return err
	}
	return p.checkSequence(slices.Concat(history, earlier), e)
}

// record is Log for any kind, the tools' too.
func (p Plan) record(e Event, now time.Time) (Event, error) {
	if err := p.checkOwn(); err != nil {
		return Event{}, err
	}
	err := p.withLock(func(l *lockedPlan) error {
		var err error
		if e, err = l.log(e, now); err != nil {
			return err
		}
		l.projectEvent(&e, now)
		return nil
	})
	return e, err
}

// projectEvent writes the keyword the log gives e's item, as project does,
// for the kinds that change it; a keyword it cannot write leaves e logged
// and says so in its Note.
func (l *lockedPlan) projectEvent(e *Event, now time.Time) {
	if e.Kind == "observed" || e.Kind == "acknowledged" {
		return
	}
	if err := l.project(e.Item, now); err != nil {
		e.Note = unwritten(e.Item, err)
	}
}

// unwritten is the Note of an event logged whose item id's heading
// keyword could not be written, for err.
func unwritten(id string, err error) string {
	return fmt.Sprintf("the event is logged, but not %s's heading keyword: %v", id, err)
}

// changesKeyword reports whether e asks for a heading keyword: its item's
// is the log's projection, and its kind moves it.
func changesKeyword(e Event) bool {
	return e.Kind != "observed" && e.Kind != "acknowledged" && projected(e.Item)
}

// projectBatch writes the keywords of a batch's items, logged as out, as
// the same events logged one at a time write them: each item's heading
// takes in turn the keyword the log gives it after each of its events, in
// one edit, so a step reopened and closed again takes a new CLOSED time.
// A keyword it cannot write, or a log it cannot read again, leaves the
// events logged and says so in their Notes.
func (l *lockedPlan) projectBatch(out []Event, now time.Time) {
	all, err := l.p.Events()
	if err != nil {
		noteUnwritten(out, "", err)
		return
	}
	var ids []string
	states := map[string][]string{}
	for _, e := range out {
		if !changesKeyword(e) {
			continue
		}
		if _, ok := states[e.Item]; !ok {
			ids = append(ids, e.Item)
		}
		at := slices.IndexFunc(all, func(a Event) bool { return a.ID == e.ID })
		states[e.Item] = append(states[e.Item], stepState(all[:at+1], e.Item))
	}
	for _, id := range ids {
		if err := l.projectThrough(id, states[id], now); err != nil {
			noteUnwritten(out, id, err)
		}
	}
}

// noteUnwritten notes err on each of out's events that change a heading
// keyword, only item's unless item is "".
func noteUnwritten(out []Event, item string, err error) {
	for i, e := range out {
		if changesKeyword(e) && (item == "" || e.Item == item) {
			out[i].Note = unwritten(e.Item, err)
		}
	}
}

// projected reports whether id's heading keyword is the log's projection:
// a step's, a part's or a follow-up's.
func projected(id string) bool {
	return stepPattern.MatchString(id) || partPattern.MatchString(id) || followupID.MatchString(id)
}

// project writes the keyword the log gives id into its heading, unless it
// is there, and updates the parent heading's statistics cookie as Org
// does.
func (l *lockedPlan) project(id string, now time.Time) error {
	if !projected(id) {
		return nil
	}
	events, err := l.p.Events()
	if err != nil {
		return err
	}
	return l.projectThrough(id, []string{stepState(events, id)}, now)
}

// projectThrough writes each keyword of states in turn into id's heading,
// as project writes one, in one edit, skipping one the heading already
// has.
func (l *lockedPlan) projectThrough(id string, states []string, now time.Time) error {
	items, err := l.p.items()
	if err != nil {
		return err
	}
	it, ok := items[id]
	if !ok || !slices.ContainsFunc(states, func(s string) bool { return s != it.Keyword }) {
		return nil
	}
	return l.edit(it.File, func(lines []string) ([]string, error) {
		at := headingWithID(lines, id)
		ks := fileKeywords(strings.Join(lines, "\n"))
		was, set := it.Keyword, false
		for _, state := range states {
			if at >= 0 && state != was && ks.all[state] {
				lines, was, set = setKeyword(lines, at, state, ks, now), state, true
			}
		}
		if !set {
			return lines, nil
		}
		return updateCookie(lines, at, ks), nil
	})
}

// log is Log under the lock.
func (l *lockedPlan) log(e Event, now time.Time) (Event, error) {
	if err := l.p.check(e); err != nil {
		return Event{}, err
	}
	e = stamp(e, now)
	return e, l.append(eventText(e))
}

// stamp is e with a new event ID and now's time.
func stamp(e Event, now time.Time) Event {
	e.ID, e.Time = uuid.New(), now.Format("[2006-01-02 Mon 15:04]")
	return e
}

// Reseal accepts a log changed other than through Log: it appends a
// resealed event recording the digest the log had and the one it has, and
// records the log as it then is. It is the operator's to run.
func (p Plan) Reseal(now time.Time) (Event, error) {
	if err := p.checkOwn(); err != nil {
		return Event{}, err
	}
	e := Event{ID: uuid.New(), Time: now.Format("[2006-01-02 Mon 15:04]"), Kind: "resealed", Item: p.Name,
		Summary: "log edited outside agent-plan"}
	return e, p.withLock(func(l *lockedPlan) error {
		return l.appendWith(func(current []byte, recorded string) (string, error) {
			if recorded == "" || recorded == digest(current) {
				return "", refusal.New("%s is as agent-plan last left it, so there is nothing to reseal. Check it with `agent-plan status %s`", l.p.log(), l.p.file(""))
			}
			e.Evidence = "recorded " + recorded + "; found " + digest(current)
			return eventText(e), nil
		})
	})
}

// eventText is e as the log holds it.
func eventText(e Event) string {
	var b strings.Builder
	b.WriteString("* " + e.Kind + " " + e.Item)
	if e.Summary != "" {
		b.WriteString(" — " + e.Summary)
	}
	b.WriteString("\n:PROPERTIES:\n")
	for _, kv := range [][2]string{{"EVENT", e.ID}, {"AGENT", e.Agent}, {"ROLE", e.Role}, {"ITEM", e.Item},
		{"KIND", e.Kind}, {"BRANCH", e.Branch}, {"COMMIT", e.Commit}, {"EVIDENCE", e.Evidence},
		{"REVIEW", e.Review}, {"OUTCOME", e.Outcome}, {"REOPENS", e.Reopens}, {"SESSION", e.Session}, {"WORKTREE", e.Worktree}, {"TIP", e.Tip},
		{"SIGN", e.Sign}, {"EXIT", e.Exit}, {"DELIVERS", e.Delivers}, {"PROPERTY", e.Property}, {"VALUE", e.Value},
		{"COMMAND", e.Command}, {"DIR", e.Dir}, {"BASE", e.Base}, {"ACKNOWLEDGES", e.Acknowledges}, {"WATERMARK", e.Watermark}} {
		if kv[1] != "" {
			b.WriteString(":" + kv[0] + ": " + kv[1] + "\n")
		}
	}
	for _, kv := range [][2]string{{"REPOSITORY", e.Repository}, {"REVISION", e.Revision}, {"OLD_REVISION", e.OldRevision}} {
		if kv[1] != "" {
			b.WriteString(":" + kv[0] + ": " + kv[1] + "\n")
		}
	}
	// The drawer comes straight after the heading, or Org does not read
	// it as one.
	b.WriteString(":END:\n" + e.Time + "\n")
	return b.String()
}

// lockedPlan is a plan whose log's lock this process holds: every change
// to the plan's files goes through one, so that agent-plan calls running
// at once neither lose a write nor reuse an ID.
type lockedPlan struct {
	p    Plan
	lock *os.File
	// originals are the plan files edit has rewritten, as they were;
	// created the ones create made; written each file as either last left
	// it; appended is whether an event reached the log. withLock restores
	// the originals, and removes the created, when its function fails
	// before an event records the change.
	originals, written map[string][]byte
	created            []string
	appended           bool
}

// withLock runs fn holding an exclusive flock on the log's lock file. It
// is the only way to change a plan's files, and never nests: a flock
// belongs to an open file description, so a nested withLock waits for
// itself.
func (p Plan) withLock(fn func(l *lockedPlan) error) error {
	lock, err := os.OpenFile(p.log()+".lock", os.O_RDWR|os.O_CREATE, 0o644) //nolint:gosec // an empty lock file
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	l := &lockedPlan{p: p, lock: lock, originals: map[string][]byte{}, written: map[string][]byte{}}
	err = fn(l)
	// A command refused after it rewrote a plan file, and before any event
	// recorded that, leaves the file as it found it: run again, it would
	// write the change twice. Once an event is logged, the file stays as
	// the event describes, and a file someone saved since stays theirs.
	if err != nil && !l.appended {
		for file, text := range l.originals {
			replaceFile(file, string(text), func() bool {
				now, err := os.ReadFile(file)
				return err == nil && bytes.Equal(now, l.written[file])
			})
		}
		for _, file := range l.created {
			if now, err := os.ReadFile(file); err == nil && bytes.Equal(now, l.written[file]) {
				os.Remove(file)
			}
		}
	}
	return err
}

// create writes the plan file file, which must not exist yet, as
// writeNew does, for withLock to remove again if the command fails
// before an event records it.
func (l *lockedPlan) create(file, text string) error {
	if err := writeNew(file, text); err != nil {
		return err
	}
	l.created = append(l.created, file)
	l.written[file] = []byte(text)
	return nil
}

// append adds text to the log in one write and syncs it. The lock file
// records the log's size and digest after each append; a log that no
// longer matches them was changed some other way, and is refused.
func (l *lockedPlan) append(text string) error {
	return l.appendWith(func(current []byte, recorded string) (string, error) {
		if recorded != "" && recorded != digest(current) {
			return "", l.sealBroken()
		}
		return text, nil
	})
}

// sealBroken is append's refusal of a log changed some other way.
func (l *lockedPlan) sealBroken() error {
	return refusal.New("%s has changed since agent-plan last appended to it, and the log is append-only. Leave it as it is, and tell the operator which plan's log changed; `agent-plan reseal` is theirs to run", l.p.log())
}

// checkSeal refuses, as append would, while the log does not match the
// digest the lock file recorded, so a command whose event append would
// refuse writes no plan file first.
func (l *lockedPlan) checkSeal() error {
	recorded := make([]byte, 256)
	n, err := l.lock.ReadAt(recorded, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	seal := strings.TrimSpace(string(recorded[:n]))
	if seal == "" {
		return nil
	}
	current, err := os.ReadFile(l.p.log())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if seal != digest(current) {
		return l.sealBroken()
	}
	return nil
}

// appendWith appends what build returns, given the log and the digest
// recorded for it, as append does, and records the log's new digest.
func (l *lockedPlan) appendWith(build func(current []byte, recorded string) (string, error)) error {
	recorded := make([]byte, 256)
	n, err := l.lock.ReadAt(recorded, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	log, err := os.OpenFile(l.p.log(), os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o644) //nolint:gosec // a plan: notes on the work, synced through git
	if err != nil {
		return err
	}
	defer log.Close()
	current, err := io.ReadAll(log)
	if err != nil {
		return err
	}
	text, err := build(current, strings.TrimSpace(string(recorded[:n])))
	if err != nil {
		return err
	}
	if len(current) > 0 && current[len(current)-1] != '\n' {
		text = "\n" + text
	}
	// An event lands whole or not at all: part of one is a torn heading
	// that every later append refuses, and the plan change it records is
	// rolled back as if it had never been written.
	if n, err := log.Write([]byte(text)); err != nil || n != len(text) {
		err = fmt.Errorf("appending to %s: wrote %d of %d bytes: %v", l.p.log(), n, len(text), err)
		if n > 0 {
			if terr := log.Truncate(int64(len(current))); terr != nil {
				return fmt.Errorf("%w; removing the part written: %v", err, terr)
			}
		}
		return err
	}
	l.appended = true
	if err := log.Sync(); err != nil {
		return err
	}
	if err := l.lock.Truncate(0); err != nil {
		return err
	}
	if _, err := l.lock.WriteAt([]byte(digest(append(current, text...))+"\n"), 0); err != nil {
		return err
	}
	if err := l.lock.Sync(); err != nil {
		return err
	}
	touch(l.p.Dir)
	return nil
}

// editTries is how many times edit reads a file that changes under it
// before refusing.
const editTries = 3

// edit is the one rewrite of a plan file: it applies fn, which must be
// pure over the lines, and renames the result over the file. A result
// equal to the file is not written, and one that adds structure drift is
// refused before it is, as checkStructure says. The lock excludes other agent-plan
// processes but not Emacs, so edit refuses a file whose buffer has unsaved
// changes, and applies fn again to a file that changed between its read
// and the rename. The window between that last check and the rename stays
// open.
func (l *lockedPlan) edit(file string, fn func(lines []string) ([]string, error)) error {
	emacsLock := filepath.Join(filepath.Dir(file), ".#"+filepath.Base(file))
	if info, err := os.Lstat(emacsLock); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return refusal.New("%s has unsaved changes in an Emacs buffer (%s exists), which would overwrite this change when saved. Ask the operator to save or revert that buffer, then run the command again", file, emacsLock)
	}
	if err := l.checkSeal(); err != nil {
		return err
	}
	for range editTries {
		before, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		lines, err := fn(strings.Split(string(before), "\n"))
		if err != nil {
			return err
		}
		text := strings.Join(lines, "\n")
		if text == string(before) {
			return nil
		}
		if err := l.checkEdit(file, string(before), text); err != nil {
			return err
		}
		err = replaceFile(file, text, func() bool {
			now, err := os.ReadFile(file)
			return err == nil && bytes.Equal(now, before)
		})
		if err == nil {
			if _, ok := l.originals[file]; !ok {
				l.originals[file] = before
			}
			l.written[file] = []byte(text)
		}
		if !errors.Is(err, errChanged) {
			return err
		}
	}
	return refusal.New("%s kept changing while agent-plan edited it. Ask the operator what else is writing it, then run the command again", file)
}

// errChanged is replaceFile's error for a file that changed before the
// rename.
var errChanged = errors.New("changed before the rename")

// staleEdit is how old a temporary file of replaceFile's or writeNew's is
// before the next replaceFile clears it: older than any write takes, so it
// is one a killed process left. Every plan in the directory shares the
// prefix, each under its own lock, so a younger one may be another plan's
// write under way.
const staleEdit = 10 * time.Minute

// replaceFile writes text to path by renaming a new file over it, synced
// first, if unchanged, asked just before the rename, reports path as it
// was read. It clears the stale temporary files others left.
func replaceFile(path, text string, unchanged func() bool) error {
	if old, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".edit-*")); err == nil {
		for _, o := range old {
			if info, err := os.Lstat(o); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > staleEdit {
				os.Remove(o)
			}
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".edit-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !unchanged() {
		return errChanged
	}
	return os.Rename(f.Name(), path)
}

// touch changes the directory's entries and leaves them as they were, so
// that a watcher that sees only a directory's entries change, as launchd's
// WatchPaths does, sees a file in it written in place.
func touch(dir string) {
	if f, err := os.CreateTemp(dir, ".touch-*"); err == nil {
		f.Close()
		os.Remove(f.Name())
	}
}

func digest(data []byte) string {
	return fmt.Sprintf("%d %x", len(data), sha256.Sum256(data))
}

// Events reads the plan's log, oldest first.
func (p Plan) Events() ([]Event, error) {
	data, err := readPlan(p.log())
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, h := range parseOrg(string(data)) {
		if h.Props["EVENT"] == "" {
			continue
		}
		e := Event{ID: h.Props["EVENT"], Kind: h.Props["KIND"], Item: h.Props["ITEM"], Agent: h.Props["AGENT"],
			Role: h.Props["ROLE"], Branch: h.Props["BRANCH"], Commit: h.Props["COMMIT"],
			Evidence: h.Props["EVIDENCE"], Review: h.Props["REVIEW"], Outcome: h.Props["OUTCOME"], Reopens: h.Props["REOPENS"],
			Session: h.Props["SESSION"], Worktree: h.Props["WORKTREE"], Tip: h.Props["TIP"], Sign: h.Props["SIGN"],
			Repository: h.Props["REPOSITORY"], Revision: h.Props["REVISION"], OldRevision: h.Props["OLD_REVISION"],
			Exit: h.Props["EXIT"], Delivers: h.Props["DELIVERS"], Property: h.Props["PROPERTY"], Value: h.Props["VALUE"]}
		if _, summary, ok := strings.Cut(h.Title, " — "); ok {
			e.Summary = summary
		}
		e.Command, e.Dir, e.Base = h.Props["COMMAND"], h.Props["DIR"], h.Props["BASE"]
		e.Acknowledges, e.Watermark = h.Props["ACKNOWLEDGES"], h.Props["WATERMARK"]
		for _, line := range h.Body {
			if strings.HasPrefix(line, "[") {
				e.Time = strings.TrimSpace(line)
				break
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (e Event) checkCommitIdentity() error {
	if e.Revision != "" || e.Repository != "" || e.OldRevision != "" {
		if !validLabel(e.Repository) || !revisionPattern.MatchString(e.Revision) {
			return refusal.New("a commit identity needs a full revision, and its repository label, if any, an owner/name")
		}
		if e.OldRevision != "" && !revisionPattern.MatchString(e.OldRevision) {
			return refusal.New("a rewritten commit needs its full original revision")
		}
		if e.Kind != "committed" && e.Kind != "done" && e.Kind != "verified" && e.Kind != "commit-rewritten" {
			return refusal.New("commit identities belong to committed, done, verified or commit-rewritten events")
		}
		if (e.Kind == "commit-rewritten") != (e.OldRevision != "") {
			return refusal.New("only a rewrite event carries an original revision")
		}
	}
	return nil
}

func (l *lockedPlan) checkEdit(file, before, text string) error {
	if err := checkStructure(file, before, text); err != nil {
		return err
	}
	events, err := l.p.Events()
	if err != nil {
		return err
	}
	if err := checkKeywords(file, before, text, events); err != nil {
		return err
	}
	return nil
}
