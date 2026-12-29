package plans

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// DecideOptions settle a question: Answer is the operator's answer, or with
// Drop why the question is dropped. Supersedes names a settled question
// this decision replaces.
type DecideOptions struct {
	Answer, Supersedes, Role string
	Drop                     bool
}

// Decided is what Decide did.
type Decided struct {
	Question   string `json:"question"`
	State      string `json:"state"`
	Answer     string `json:"answer"`
	Supersedes string `json:"supersedes,omitempty"`
	File       string `json:"file"`
	Event      Event  `json:"event"`
}

// Decide settles open question qid in place: DECIDED, or DROPPED with
// Drop, with CLOSED and the answer written as Org does, and tagged
// ARCHIVE so Org folds it. A question it supersedes becomes SUPERSEDED.
// The log records a decided event.
func (p Plan) Decide(qid string, o DecideOptions, now time.Time) (Decided, error) {
	if err := p.checkOwn(); err != nil {
		return Decided{}, err
	}
	var err error
	if o.Answer, err = decisionAnswer(o.Answer); err != nil {
		return Decided{}, err
	}
	if o.Drop && o.Supersedes != "" {
		return Decided{}, refusal.New("a dropped question settles nothing, so it supersedes nothing. Pass `--drop` or `--supersedes`, not both")
	}
	state := kwDecided
	if o.Drop {
		state = kwDropped
	}
	var d Decided
	err = p.withLock(func(l *lockedPlan) error {
		items, err := p.items()
		if err != nil {
			return err
		}
		q, err := p.openQuestion(items, qid)
		if err != nil {
			return err
		}
		target, err := p.supersededQuestion(o.Supersedes, items)
		if err != nil {
			return err
		}
		err = l.edit(q.File, func(lines []string) ([]string, error) {
			return settle(lines, qid, state, o.Answer, "", o.Supersedes, now)
		})
		if err != nil {
			return err
		}
		if o.Supersedes != "" {
			err = l.supersede(target, o.Supersedes, now)
			if err != nil {
				return err
			}
		}
		e, err := l.log(Event{Kind: "decided", Item: qid, Summary: o.Answer, Role: o.Role}, now)
		d = Decided{Question: qid, State: state, Answer: o.Answer, Supersedes: o.Supersedes, File: q.File, Event: e}
		return err
	})
	return d, err
}

// openQuestion is the open question qid of items, p's.
func (p Plan) openQuestion(items map[string]item, qid string) (item, error) {
	q, ok := items[qid]
	if !ok || !questionID.MatchString(qid) || q.Keyword == "" || q.Done {
		return item{}, refusal.New("%q is not an open question of %s. Use an ID `agent-plan questions %s --all --waiting` lists", qid, p.Name, p.file(""))
	}
	return q, nil
}

// dropLine is a line of DropQuestions' text: PLAN, QID and the reason.
var dropLine = regexp.MustCompile(`^\s*(\S+)\s+(\S+)\s+(\S.*?)\s*$`)

// DropQuestions drops the question each line of text names, as Decide with
// Drop does, logged with role. A line is "PLAN QID REASON": PLAN a file or
// a name of this host's plan, and REASON, the rest of the line, why. Blank
// lines are skipped. Every line is checked before any question is dropped,
// so one naming no open question, or a question twice, refuses them all;
// a plan another writer changes between the check and the drop can still
// fail its Decide after earlier ones, which are returned with the error.
func (c Config) DropQuestions(text, role string, now time.Time) ([]Decided, error) {
	type drop struct {
		p           Plan
		qid, reason string
	}
	var drops []drop
	seen := map[string]bool{}
	for n, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := dropLine.FindStringSubmatch(line)
		if m == nil {
			return nil, refusal.New("line %d, %q, is not PLAN QID REASON. Write each question to drop on a line of its own as `PLAN QID why it is dropped`", n+1, line)
		}
		p, err := c.droppable(m[1], m[2], m[3])
		if err == nil && seen[p.Name+" "+m[2]] {
			err = refusal.New("%s %s is named twice. Keep one `%s %s REASON` line", p.Name, m[2], m[1], m[2])
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		seen[p.Name+" "+m[2]] = true
		drops = append(drops, drop{p, m[2], m[3]})
	}
	if len(drops) == 0 {
		return nil, refusal.New("the file names no question to drop. Write each on a line of its own as `PLAN QID why it is dropped`")
	}
	out := []Decided{}
	for _, d := range drops {
		decided, err := d.p.Decide(d.qid, DecideOptions{Answer: d.reason, Drop: true, Role: role}, now)
		if err != nil {
			return out, fmt.Errorf("%s %s: %w", d.p.Name, d.qid, err)
		}
		out = append(out, decided)
	}
	return out, nil
}

// droppable opens the plan name names, this host's, and checks that qid
// is an open question in it and reason a valid answer.
func (c Config) droppable(name, qid, reason string) (Plan, error) {
	p, err := c.Open(name)
	if err != nil {
		return p, err
	}
	if err := p.checkOwn(); err != nil {
		return p, err
	}
	items, err := p.items()
	if err != nil {
		return p, err
	}
	if _, err := p.openQuestion(items, qid); err != nil {
		return p, err
	}
	_, err = decisionAnswer(reason)
	return p, err
}

// decisionAnswer is answer trimmed of Unicode whitespace, as Decide stores
// it, refused when nothing is left or it is not one line. DropQuestions
// checks each reason with it before dropping any, so a reason Decide would
// refuse refuses the whole batch.
func decisionAnswer(answer string) (string, error) {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return "", refusal.New("a decision needs the operator's answer, or why the question is dropped. Pass it with `--answer 'one line'`")
	}
	return answer, checkLine("answer", answer)
}

// settle is lines with the question whose ID is id settled as state, with
// its answer, who decided it unless the operator did, and the decision it
// supersedes.
func settle(lines []string, id, state, answer, decidedBy, supersedes string, now time.Time) ([]string, error) {
	at := headingWithID(lines, id)
	if at < 0 {
		return nil, fmt.Errorf("%s is no longer in its file", id)
	}
	ks := fileKeywords(strings.Join(lines, "\n"))
	if !ks.done[state] {
		return nil, refusal.New("the plan file of %s does not define %s as a done keyword. Ask the operator to restore its `#+TODO:` lines as `agent-plan new` writes them, then run the command again", id, state)
	}
	lines = setKeyword(lines, at, state, ks, now)
	lines = setProperty(lines, at, "ANSWER", answer)
	if decidedBy != "" {
		lines = setProperty(lines, at, "DECIDED_BY", decidedBy)
	}
	if supersedes != "" {
		lines = setProperty(lines, at, "SUPERSEDES", supersedes)
	}
	return addTag(lines, at, archiveTag), nil
}

// StatusLine is the status line for the plan Locate finds for the session
// its input names and the worktree its cwd is in, the worktree alone as
// Emacs's mode line sends: how many open
// questions of that plan the operator can answer now, which the questions
// skill presents, and apart from them how many retro proposals
// (papercuts), which the retro skill presents, or nothing. It reads only
// this host's plan files and git, never the network, and says nothing on
// any error.
func (c Config) StatusLine(ctx context.Context, input []byte) string {
	var in struct {
		SessionID string `json:"session_id"`
		Cwd       string `json:"cwd"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	questions, papercuts := c.countOpen(ctx, in.SessionID, in.Cwd)
	segments := []string{}
	if questions > 0 {
		segments = append(segments, questionsText(questions))
	}
	if papercuts > 0 {
		segments = append(segments, counted(papercuts, "papercut")+" · /retro")
	}
	return strings.Join(segments, " · ")
}

// countOpen is how many questions the operator can answer now, and apart
// from them how many retro proposals, in the plan Locate finds for the
// Claude Code session, which may be "", and the worktree cwd is in. Both
// are 0 without a plan and on any error.
func (c Config) countOpen(ctx context.Context, sessionID, cwd string) (questions, papercuts int) {
	session := ""
	if sessionID != "" {
		session = "claude:" + sessionID
	}
	p, _, found := c.Locate(ctx, session, topLevel(ctx, cwd))
	if !found {
		return 0, 0
	}
	qs, err := p.Questions(true)
	if err != nil {
		return 0, 0
	}
	for _, q := range Askable(qs) {
		if q.OpenKind() == "retro" {
			papercuts++
		} else {
			questions++
		}
	}
	return questions, papercuts
}

func questionsText(n int) string {
	return counted(n, "open question") + " · /questions"
}

// counted is n and noun, in the plural unless n is 1.
func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func (p Plan) supersededQuestion(id string, items map[string]item) (item, error) {
	var target item
	var ok bool
	if id != "" {
		target, ok = items[id]
		switch {
		case !ok || !questionID.MatchString(id) || target.Keyword == "":
			return item{}, refusal.New("%q is not a question of %s. Pass the ID of the decision this one replaces, as `agent-plan decisions %s --all` lists it", id, p.Name, p.file(""))
		case !target.Done:
			return item{}, refusal.New("%s is still open, so there is no decision to supersede. Drop it with `agent-plan decide %s %s --drop --answer 'why'`", id, p.file(""), id)
		}
	}
	return target, nil
}

func (l *lockedPlan) supersede(target item, id string, now time.Time) error {
	return l.edit(target.File, func(lines []string) ([]string, error) {
		at := headingWithID(lines, id)
		if at < 0 {
			return nil, fmt.Errorf("%s left %s while being superseded", id, target.File)
		}
		return setKeyword(lines, at, kwSuperseded, fileKeywords(strings.Join(lines, "\n")), now), nil
	})
}
