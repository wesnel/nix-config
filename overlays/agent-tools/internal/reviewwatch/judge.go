package reviewwatch

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/record"
)

// verdict is what the records say of one review: the conditions of a
// complete one it does not meet, the findings the operator has to place or
// settle, and when its last round was recorded.
type verdict struct {
	unmet, notes []string
	last         time.Time
}

// inspect reads the verdict on the review of repo's pull request number at
// head, claimed at claimed, from the records agent-review and agent-pr keep,
// never from what the session says. A record it cannot read is a condition
// not met.
func inspect(e env.Env, repo string, number int, head string, claimed time.Time) verdict {
	owner, name, _ := strings.Cut(repo, "/")
	unreadable := func(err error) verdict { return verdict{unmet: []string{"its record cannot be read: " + err.Error()}} }
	r, _, err := record.NewestRange(e, owner, name, number, "")
	if err != nil {
		return unreadable(err)
	}
	if r == nil || r.Head != head {
		return verdict{unmet: []string{"no review recorded for " + head[:12]}}
	}
	path, err := record.PRFile(e, owner, name, number)
	if err != nil {
		return unreadable(err)
	}
	threads, err := record.ReadPR(path)
	if errors.Is(err, fs.ErrNotExist) {
		threads = &record.PR{}
	} else if err != nil {
		return unreadable(err)
	}
	drafted := func(finding string) bool {
		return slices.ContainsFunc(threads.Threads, func(t record.Thread) bool {
			return t.Finding == r.Base+".."+r.Head+" "+finding
		})
	}

	v := inspectRounds(r.Rounds, claimed)
	for _, f := range r.Findings {
		switch {
		case f.State == record.Open:
			v.unmet = append(v.unmet, f.ID+" not settled")
		case f.State == record.Operator:
			v.notes = append(v.notes, f.ID+" is left for you")
		case f.State == record.Propose && (f.Path == "" || f.Line == 0):
			v.notes = append(v.notes, f.ID+" is proposed but names no line to comment on")
		case f.State == record.Propose && !drafted(f.ID):
			v.unmet = append(v.unmet, f.ID+" proposed but not drafted")
		}
	}
	return v
}

// inspectRounds is the part of a verdict the rounds alone decide. A round
// from before claimed is an earlier review's of the same head.
func inspectRounds(rounds []record.Round, claimed time.Time) verdict {
	// A record keeps a round's time to the minute.
	claimed = claimed.Truncate(time.Minute)
	var v verdict
	var general, tested bool
	for _, round := range rounds {
		if round.At.Before(claimed) {
			continue
		}
		if round.At.After(v.last) {
			v.last = round.At
		}
		// A round with no model is one that never ran.
		if round.Reviewer == "codex" && round.Model != "" {
			general = true
			tested = tested || round.RedCheck == "session"
		}
	}
	if !general {
		v.unmet = append(v.unmet, "no Codex general review recorded")
	} else if !tested {
		v.unmet = append(v.unmet, "no red-check evidence")
	}
	return v
}

// judge settles the review that holds the one place, or says why it is
// reported. Complete is final: a draft the operator then submits or deletes
// leaves the records.
func (w Watcher) judge(e env.Env, s *State) error {
	p, head, r := s.running()
	if r == nil {
		return nil
	}
	now := w.Now()
	alive, err := w.Alive(r.Session)
	if err != nil {
		return err
	}
	v := inspect(e, p.Repo, p.Number, head, r.Claimed)
	r.Notes, r.Unmet = v.notes, nil
	if r.StartError != "" {
		v.unmet = append([]string{"its session may not have started: " + r.StartError}, v.unmet...)
	}
	age := now.Sub(r.Claimed)
	gone := !alive && age >= startGrace
	ended := !r.TurnEnded.IsZero() && !r.TurnEnded.Before(v.last)
	switch {
	case len(v.unmet) == 0 && (gone || ended):
		r.Outcome = Complete
	case gone:
		r.Gone, r.Unmet = true, v.unmet
	case age >= Overdue:
		r.Unmet = append([]string{fmt.Sprintf("still running after %d hours", int(Overdue.Hours()))}, v.unmet...)
	case ended && now.Sub(r.TurnEnded) >= Idle:
		r.Unmet = v.unmet
	}
	return nil
}

// Status is s as text for the operator, and whether anything in it is
// reported. A review of a head since replaced is left out, since the new
// head's own says more, unless it still keeps that one from starting. So is
// a pull request that no longer requests the operator, unless its review
// runs or fell short.
func (s *State) Status() (text string, reported bool) {
	var b strings.Builder
	if s.Off {
		b.WriteString("off; `review-watch on` starts reviews again\n")
	} else {
		b.WriteString("on\n")
	}
	if s.Fault != "" {
		reported = true
		fmt.Fprintf(&b, "the last poll failed: %s\n", s.Fault)
	}
	for _, p := range s.sorted() {
		if r := p.Reviews[p.Head]; p.Requested || r != nil && r.Outcome == "" {
			reported = r.describe(&b, p, p.Head) || reported
		}
		for head, r := range p.Reviews {
			if head != p.Head && r.holds() {
				reported = r.describe(&b, p, head) || reported
			}
		}
	}
	return b.String(), reported
}

// describe writes what the operator is told of r, p's review at head or nil
// where none has started, and returns whether it is reported.
func (r *Review) describe(b *strings.Builder, p *PR, head string) (reported bool) {
	if r == nil {
		fmt.Fprintf(b, "%s %s waiting\n", p, head[:12])
		if p.Failed != "" {
			fmt.Fprintf(b, "  its review could not be prepared: %s\n", p.Failed)
		}
		return p.Failed != ""
	}
	state, lines := string(r.Outcome), r.Notes
	switch {
	case state != "":
	case len(r.Unmet) > 0:
		state, lines, reported = "FELL SHORT", slices.Concat(r.Unmet, r.Notes), true
	case r.holds():
		state = "running"
	}
	fmt.Fprintf(b, "%s %s\n", strings.TrimSpace(fmt.Sprintf("%s %s %s", p, head[:12], state)), r.Buffer)
	for _, line := range lines {
		fmt.Fprintf(b, "  %s\n", line)
	}
	return reported
}
