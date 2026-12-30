// Package history reads commits the way the signing passes compare them.
package history

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/publictext"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Commit is a commit as a signing pass compares it: message and author,
// since rebasing changes everything else.
type Commit struct {
	Message string `json:"message"`
	Author  string `json:"author"`
}

// CouldNotApply finds the commit a stopped rebase names.
var CouldNotApply = regexp.MustCompile(`could not apply ([0-9a-f]+)\.\.\. (.*)`)

// Between lists base..tip oldest first, in the repository of ctx's Env.
func Between(ctx context.Context, base, tip string) ([]Commit, error) {
	return Log(ctx, base+".."+tip)
}

// Log lists the commits git log selects with revs, oldest first, in the
// repository of ctx's Env.
func Log(ctx context.Context, revs ...string) ([]Commit, error) {
	out, err := git.In(ctx).Run(append([]string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01"}, revs...)...)
	if err != nil {
		return nil, err
	}
	var commits []Commit
	for _, entry := range strings.Split(out, "\x01") {
		entry = strings.TrimLeft(entry, "\n")
		if entry == "" {
			continue
		}
		message, author, _ := strings.Cut(entry, "\x00")
		commits = append(commits, Commit{Message: strings.TrimSpace(message), Author: strings.TrimSpace(author)})
	}
	return commits, nil
}

// Subject is a message's first line.
func Subject(message string) string {
	s, _, _ := strings.Cut(message, "\n")
	return s
}

// Kind is what `git rebase --autosquash` does with a commit.
type Kind int

const (
	Kept   Kind = iota // stays a commit of its own
	Fixup              // "fixup! ": its changes fold in and its message is dropped
	Amend              // "amend! " (--fixup=amend: or reword:): its body replaces the target's message
	Squash             // "squash! ": its body is appended to the target's message
)

var foldPrefixes = []struct {
	prefix string
	kind   Kind
}{{"fixup! ", Fixup}, {"amend! ", Amend}, {"squash! ", Squash}}

// Fold is how --autosquash treats a commit, and the subject of the commit it
// folds into ("" when Kept). git strips nested prefixes of every kind to find
// the target; the outermost one decides the kind.
func Fold(message string) (Kind, string) {
	s, kind := Subject(message), Kept
	for stripped := true; stripped; {
		stripped = false
		for _, p := range foldPrefixes {
			if rest, ok := strings.CutPrefix(s, p.prefix); ok {
				if kind == Kept {
					kind = p.kind
				}
				s, stripped = rest, true
				break
			}
		}
	}
	if kind == Kept {
		return Kept, ""
	}
	return kind, s
}

// Squashed predicts the commits that remain after `git rebase -i --autosquash`
// with GIT_EDITOR=: over commits (oldest first), with the messages git leaves
// them. A folded commit joins the oldest earlier kept commit with the subject
// it names, and that commit keeps its author. An amend! replaces the message
// with its own body unless a squash! has already joined it; a squash!, or an
// amend! after one, appends its body. Its subject line is dropped either way.
// A fold with no target stays a commit of its own, as in git.
func Squashed(commits []Commit) []Commit {
	var kept []Commit
	groups := FoldGroups(commits)
	joined := map[int]bool{}
	for i, c := range commits {
		kind, _ := Fold(c.Message)
		at := groups[i]
		body := strings.TrimSpace(strings.TrimPrefix(c.Message, Subject(c.Message)))
		switch {
		case at == len(kept):
			kept = append(kept, c)
		case kind == Fixup:
		case kind == Amend && !joined[at]:
			kept[at].Message = body
		default:
			joined[at] = joined[at] || kind == Squash
			if body != "" {
				kept[at].Message += "\n\n" + body
			}
		}
	}
	return kept
}

// FoldGroups gives each original commit's surviving position, zero-based.
// Duplicate subjects stay separate; a fold targets the oldest earlier match.
func FoldGroups(commits []Commit) []int {
	groups := make([]int, len(commits))
	var subjects []string
	for i, c := range commits {
		kind, target := Fold(c.Message)
		at := len(subjects)
		if kind != Kept {
			for j, subject := range subjects {
				if subject == target {
					at = j
					break
				}
			}
		}
		if at == len(subjects) {
			subjects = append(subjects, Subject(c.Message))
		}
		groups[i] = at
	}
	return groups
}

// MaxSubject is the longest subject a message may have, in characters,
// counting any `type(scope):` prefix.
const MaxSubject = 72

var (
	// attribution matches a line that credits a tool or links its session.
	attribution = regexp.MustCompile(`(?i)^\s*co-authored-by:|generated (with|by) \[?(claude|codex|eca|chatgpt)|https?://(claude\.ai/code|chatgpt\.com/codex)`)
	trailer     = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]*):\s`)
)

// trailerKey starts a trailer line as git 2.56's interpret-trailers --parse
// was seen to take one: letters, digits and dashes, then any spaces or tabs,
// then a colon that "//" does not follow, as it does in a URL.
var trailerKey = regexp.MustCompile(`^[A-Za-z0-9-]+[ \t]*:([^/]|/[^/]|/?$)`)

// Body is message less its subject and any closing paragraph of trailers:
// what the message says beyond its subject, "" when nothing.
func Body(message string) string {
	paragraphs := strings.Split(strings.TrimSpace(strings.TrimPrefix(message, Subject(message))), "\n\n")
	last := strings.Split(paragraphs[len(paragraphs)-1], "\n")
	if trailerKey.MatchString(last[0]) && !slices.ContainsFunc(last[1:], func(line string) bool {
		// An indented line continues the trailer above it.
		return !trailerKey.MatchString(line) && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t")
	}) {
		paragraphs = paragraphs[:len(paragraphs)-1]
	}
	return strings.TrimSpace(strings.Join(paragraphs, "\n\n"))
}

// withoutStepTrailers is message less each line git reads as a Plan-Step
// trailer holding step IDs alone. Git decides what a trailer is, as it does
// for the commit hook, and is asked about the lines themselves: each line
// shaped like such a trailer is given a value found nowhere else in
// message, and is one when git prints a trailer of that value. That takes
// one git process, and none for a message with no such line.
func withoutStepTrailers(ctx context.Context, message string) string {
	mark := "step-line-"
	for strings.Contains(message, mark) {
		mark = "x" + mark
	}
	lines := strings.Split(message, "\n")
	asked := slices.Clone(lines)
	marked := map[string]int{}
	for i, line := range lines {
		if m := trailer.FindStringSubmatch(line); m != nil && namesSteps(m[1], line[len(m[0]):]) {
			value := mark + strconv.Itoa(i)
			asked[i], marked[value] = m[0]+value, i
		}
	}
	if len(marked) == 0 {
		return message
	}
	// A git that fails prints nothing, so it reads no trailer.
	out, _ := git.In(ctx).Bytes([]byte(strings.Join(asked, "\n")), "interpret-trailers", "--parse", "--no-divider")
	read := map[int]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		_, value, _ := strings.Cut(line, ": ")
		if i, ok := marked[value]; ok {
			read[i] = true
		}
	}
	var kept []string
	for i, line := range lines {
		if !read[i] {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// LintMessage lists what is wrong with a commit message, each as a phrase
// naming the problem; nil when nothing is. A kept commit's subject is at most
// MaxSubject characters, without a trailing period. No line credits a tool
// or links a session. A fixup! carries only Review-* trailers. Nothing else
// names what publictext finds, since GitHub shows every message pushed, but
// the step IDs in the Plan-Step trailers git reads in any other commit's
// message, which takes one git process when a line of it is shaped like
// one. A fold's subject is not a subject the history keeps, so a caller
// that can lints the messages Squashed leaves. What publictext finds depends
// on the repository of ctx's Env.
func LintMessage(ctx context.Context, message string) []string {
	var problems []string
	subject := Subject(message)
	kind, _ := Fold(message)
	if kind == Kept {
		if n := utf8.RuneCountInString(subject); n > MaxSubject {
			problems = append(problems, fmt.Sprintf("its subject is %d characters, over %d", n, MaxSubject))
		}
		if strings.HasSuffix(subject, ".") {
			problems = append(problems, "its subject ends with a period")
		}
	}
	body := strings.TrimSpace(strings.TrimPrefix(message, subject))
	for _, line := range strings.Split(body, "\n") {
		if attribution.MatchString(line) {
			problems = append(problems, fmt.Sprintf("the line %q is attribution", strings.TrimSpace(line)))
		}
	}
	// Any commit's but a fixup's Plan-Step trailers name the steps it
	// completes by the IDs publictext refuses elsewhere, where git reads
	// them as trailers and the commit hook so logs them.
	if kind != Fixup {
		body = strings.TrimSpace(strings.TrimPrefix(withoutStepTrailers(ctx, message), subject))
	}
	paragraphs := strings.Split(body, "\n\n")
	var kept []string
	for _, line := range strings.Split(paragraphs[len(paragraphs)-1], "\n") {
		m := trailer.FindStringSubmatch(line)
		review := m != nil && strings.HasPrefix(m[1], "Review-")
		if kind == Fixup && m != nil && !review && !attribution.MatchString(line) {
			problems = append(problems, fmt.Sprintf("the trailer %q is not a Review-* trailer", m[1]))
		}
		// A fixup's Review-* trailers record the loop's own bookkeeping,
		// and the signing pass drops them with the fixup's message.
		if kind == Fixup && review {
			continue
		}
		kept = append(kept, line)
	}
	paragraphs[len(paragraphs)-1] = strings.Join(kept, "\n")
	public := subject + "\n\n" + strings.Join(paragraphs, "\n\n")
	if problem := publictext.Problem(publictext.Check(public, publicContext(ctx))); problem != "" {
		problems = append(problems, problem)
	}
	return problems
}

// namesSteps is whether a trailer of this key and value is a Plan-Step
// trailer that holds step IDs alone.
func namesSteps(key, value string) bool {
	_, ok := plans.TrailerSteps(value)
	return ok && strings.EqualFold(key, plans.StepTrailer)
}

var contexts sync.Map

// publicContext is publictext.In for the directory of ctx's Env, once per
// directory.
func publicContext(ctx context.Context) publictext.Context {
	dir := env.From(ctx).Dir()
	if c, ok := contexts.Load(dir); ok {
		return c.(publictext.Context)
	}
	c := publictext.In(ctx, dir)
	contexts.Store(dir, c)
	return c
}

// NoEditor keeps a rebase from opening an editor: for the todo list, and for
// the combined message of a squash!, which git then cleans up as Squashed
// predicts. Both variables override the matching config.
var NoEditor = []string{"GIT_SEQUENCE_EDITOR=:", "GIT_EDITOR=:"}

// Match refuses unless base..tip holds exactly the wanted commits.
func Match(ctx context.Context, want []Commit, base, tip, branch string) error {
	got, err := Between(ctx, base, tip)
	if err != nil {
		return err
	}
	if len(got) != len(want) {
		return refusal.New("%s would end with %d commits, not its original %d", branch, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			return refusal.New("%s's commit %q would become %q", branch, Subject(want[i].Message), Subject(got[i].Message))
		}
	}
	return nil
}
