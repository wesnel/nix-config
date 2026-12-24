// Package export renders, model-free, the read-only HTML mirror of the plans
// (mirror.go): one plan's, or every host's open items. Everything it renders
// leaves the host for a claude.ai artifact or a ChatGPT Space page. Plan
// fields are read only from the plans directory, through plans.Config.Open,
// which refuses a file outside it or with another name. Free text passes
// through text, which strips control and formatting characters and redacts
// known secret shapes. Redaction knows shapes, not data: what must not
// leave the host must stay out of plans.
package export

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/redact"
)

// Followup is an open follow-up: its ID and title alone.
type Followup struct {
	ID    string
	Title string
}

// Step is a heading with a step's ID under a Steps section of the plan or
// its parts, or a part of its Distribution.
type Step struct {
	ID    string
	Title string
	// Keyword is the one the log gives it.
	Keyword string
	Ready   bool
}

// Decision is a question settled as DECIDED.
type Decision struct {
	ID       string
	Question string
	Answer   string
}

// Question is an open question.
type Question struct {
	ID       string
	Text     string
	Priority string
	Context  string
	Options  []Option
}

// Option is one answer to a question: the recommendation first, then the
// alternatives. An Org description item, "label :: why", gives Why.
type Option struct {
	Label       string
	Why         string
	Recommended bool
}

var (
	state    = regexp.MustCompile(`^[a-z][a-z-]*$`)
	priority = regexp.MustCompile(`^[A-Z0-9]$`)
	keywords = map[string]bool{"TODO": true, "STARTED": true, "DONE": true, "VERIFIED": true, "ABANDONED": true}
)

// updated is when p last changed: for this host's plan, the time of its
// log's newest event, and for another host's, when its log last arrived in
// a commit; RFC 3339 with the zone, or "". A log's times carry no zone, so
// only this host's are read as local time.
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
