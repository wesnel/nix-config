// Package redact takes known secret shapes out of text before it goes to
// a reviewer, whichever model that is, and refuses text holding one that
// an agent would post to GitHub. It knows shapes, not secrets: a secret of
// no shape here passes.
package redact

import (
	"regexp"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// Span is a secret, text[Start:End] of the text it was found in, and the
// marker that takes its place.
type Span struct {
	Start, End int
	Marker     string
}

type shape struct {
	re   *regexp.Regexp
	with string
}

// find is each match of s in text, from the end of its first group where
// s has one: every shape with a group has it before the value.
func (s shape) find(text string) []Span {
	var found []Span
	for _, m := range s.re.FindAllStringSubmatchIndex(text, -1) {
		start := m[0]
		if len(m) > 2 && m[3] >= 0 {
			start = m[3]
		}
		found = append(found, Span{start, m[1], strings.TrimPrefix(s.with, "${1}")})
	}
	return found
}

// shapes are the secrets replaced, in order, each with what replaces it;
// $1 keeps what comes before a value. The rules that go by a name come
// before the token shapes, so a token given a name is replaced once.
var shapes = []shape{
	// A private key, PEM or PGP, to its END line or, cut short, to the end
	// of the text; then an END line whose key began before the text did.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)`),
		"[REDACTED private key]"},
	{regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`), "[REDACTED private key]"},
	{regexp.MustCompile(`(?i)(authorization:[ \t]*)[^\r\n]+`), "${1}[REDACTED]"},
	{regexp.MustCompile(`(?i)(\b(?:set-)?cookie:[ \t]*)[^\r\n'"]+`), "${1}[REDACTED]"},
	// A password in a URL: scheme://user:password@host.
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s/:@]+:)[^\s/@]+@`), "${1}[REDACTED]@"},
	// curl's user and password: -u user:password, --user user:password.
	{regexp.MustCompile(`(?m)((?:^|[ \t])(?:-u[ \t]*|--user(?:[ \t]+|=))['"]?[^\s:'"]+:)[^\s'"]+`), "${1}[REDACTED]"},
	// The MySQL clients' password, attached to -p.
	{regexp.MustCompile(`(\b(?:mysql|mysqldump|mysqladmin|mariadb)\b[^\n;&|]*?[ \t]-p)\S+`), "${1}[REDACTED]"},
	// A netrc password, in a line that names its machine or login or alone
	// on its line. A value starting with = or : is the next rule's.
	{regexp.MustCompile(`(?im)((?:^|\b(?:machine|login|default)\b[^\n]*?)[ \t]*\bpassword[ \t]+)[^\s=:]\S*`), "${1}[REDACTED]"},
	// A value given a secret's name, in any case: NAME=value, name: value,
	// "name": "value", "name": {...}, --name=value. A value never starts
	// with = or :, so Go's `key := x` is left alone.
	{regexp.MustCompile(`(?i)(\b[a-z0-9_.-]*(?:token|key|secret|password|passwd|credentials|auth)"?[ \t]*[=:][ \t]*)` +
		`("[^"\n]*"|'[^'\n]*'|\{[^{}\n]*\}|[^\s"',;:=][^\s"',;]*)`), "${1}[REDACTED]"},
	// The same as a flag and its separate argument: --api-key value.
	{regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:token|key|secret|password)[ \t]+)[^\s-]\S*`), "${1}[REDACTED]"},
	{regexp.MustCompile(`(?i)\b(bearer[ \t]+)[A-Za-z0-9._~+/=-]{12,}`), "${1}[REDACTED]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,255}\b`), "[REDACTED GitHub token]"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,255}`), "[REDACTED GitHub token]"},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "[REDACTED AWS key]"},
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), "[REDACTED Slack token]"},
	{regexp.MustCompile(`https://hooks\.slack\.com/services/[A-Za-z0-9/]+`), "[REDACTED Slack webhook]"},
	// An ngrok authtoken: a digit and 26 more, an underscore, and 17 or
	// more.
	{regexp.MustCompile(`\b[0-9][A-Za-z0-9]{26}_[A-Za-z0-9]{17,}\b`), "[REDACTED ngrok token]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}`), "[REDACTED JWT]"},
	{regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`), "[REDACTED Anthropic key]"},
	{regexp.MustCompile(`\b[rs]k_live_[A-Za-z0-9]{16,}`), "[REDACTED Stripe key]"},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`), "[REDACTED GitLab token]"},
	{regexp.MustCompile(`\bbkua_[A-Za-z0-9]{20,}`), "[REDACTED Buildkite token]"},
	{regexp.MustCompile(`\blin_api_[A-Za-z0-9]{20,}`), "[REDACTED Linear key]"},
	{regexp.MustCompile(`\bsk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`), "[REDACTED OpenAI key]"},
	{regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36,}`), "[REDACTED npm token]"},
	{regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}`), "[REDACTED Hugging Face token]"},
	{regexp.MustCompile(`\bglsa_[A-Za-z0-9]{32}_[0-9a-f]{8}\b`), "[REDACTED Grafana token]"},
	{regexp.MustCompile(`\bdo[por]_v1_[0-9a-f]{64}\b`), "[REDACTED DigitalOcean token]"},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), "[REDACTED Google API key]"},
}

// keyLine is a line of a key's base64 body, and keyEnd one of its padded
// last lines.
var (
	keyLine = regexp.MustCompile(`^[ \t]*[A-Za-z0-9+/]{60,}={0,2}[ \t\r]*$`)
	keyEnd  = regexp.MustCompile(`^[ \t]*[A-Za-z0-9+/]+={0,2}[ \t\r]*$`)
)

// keyLines is each line of text from a key's body that shows no BEGIN line,
// as a tail cut from a key's middle does: a long line of base64 mixing
// cases and digits, and the shorter one after it.
func keyLines(text string) []Span {
	var found []Span
	start, prev := 0, false
	for l := range strings.SplitSeq(text, "\n") {
		long := keyLine.MatchString(l) && secretShaped(l)
		if long || prev && keyEnd.MatchString(l) {
			found = append(found, Span{start, start + len(l), "[REDACTED key line]"})
		}
		start, prev = start+len(l)+1, long
	}
	return found
}

// awsSecret is a run of the 40 characters an AWS secret access key is made
// of, with what borders it; secretShaped tells it from a commit hash.
var awsSecret = regexp.MustCompile(`(^|[^A-Za-z0-9/+=])([A-Za-z0-9/+]{40})($|[^A-Za-z0-9/+=])`)

// awsSecrets is each AWS secret access key in text. The search goes on from
// a run's end, not its border's, since the next run may share that border.
func awsSecrets(text string) []Span {
	var found []Span
	for from := 0; ; {
		m := awsSecret.FindStringSubmatchIndex(text[from:])
		if m == nil {
			return found
		}
		start, end := from+m[4], from+m[5]
		if secretShaped(text[start:end]) {
			found = append(found, Span{start, end, "[REDACTED AWS secret key]"})
		}
		from = end
	}
}

// secretShaped reports whether s mixes upper and lower case letters and
// digits, as an AWS secret access key does and a hex commit hash or a
// word does not.
func secretShaped(s string) bool {
	return strings.ContainsAny(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz") &&
		strings.ContainsAny(s, "0123456789")
}

// Secrets is text with each known secret shape replaced by a marker that
// names its kind.
func Secrets(text string) string { return replace(text, nil) }

// replace is Secrets, leaving in place each match of a shape whose value
// keep, when it is not nil, reports true for.
func replace(text string, keep func(value string) bool) string {
	text = Cut(text, keyLines(text))
	for _, s := range shapes {
		found := s.find(text)
		if keep != nil {
			found = slices.DeleteFunc(found, func(f Span) bool { return keep(text[f.Start:f.End]) })
		}
		text = Cut(text, found)
	}
	return Cut(text, awsSecrets(text))
}

// Find is where each known secret shape stands in text. Every rule reads
// text as given, not what the rules before it left, so spans may overlap.
// The AWS secret key's rule also reads it with the other secrets blank, since
// one of them may be the border of a key.
func Find(text string) []Span {
	found := keyLines(text)
	for _, s := range shapes {
		found = append(found, s.find(text)...)
	}
	blanked := []byte(text)
	for _, f := range found {
		copy(blanked[f.Start:f.End], strings.Repeat(" ", f.End-f.Start))
	}
	return slices.Concat(found, awsSecrets(text), awsSecrets(string(blanked)))
}

// Cut is text with each of spans replaced by its marker. Spans that overlap
// are replaced as one, by the marker of the first to start.
func Cut(text string, spans []Span) string {
	spans = slices.SortedStableFunc(slices.Values(spans), func(a, b Span) int { return a.Start - b.Start })
	var b strings.Builder
	last := 0
	for i := 0; i < len(spans); {
		s := spans[i]
		for i++; i < len(spans) && spans[i].Start < s.End; i++ {
			s.End = max(s.End, spans[i].End)
		}
		b.WriteString(text[last:s.Start])
		b.WriteString(s.Marker)
		last = s.End
	}
	b.WriteString(text[last:])
	return b.String()
}

// marker is what Secrets puts in a secret's place, with the kind it names.
var marker = regexp.MustCompile(`\[REDACTED(?: ([^\]]+))?\]`)

// placeholderValue is a value that stands in for a secret rather than
// being one: $NAME, ${NAME}, <...>, {{ ... }} or an obvious example.
var placeholderValue = regexp.MustCompile(`(?i)^(?:\$[a-z_][a-z0-9_]*|\$\{[a-z_][a-z0-9_]*\}|<[^>]*>|\{\{[^{}]*\}\}|` +
	`abc123|x{3,}|example|changeme|redacted)$`)

// placeholderShape is placeholderValue's $NAME, ${NAME}, <...> and
// {{ ... }}, whose ends say where they stop.
var placeholderShape = regexp.MustCompile(`(?i)^(?:\$[a-z_][a-z0-9_]*|\$\{[a-z_][a-z0-9_]*\}|<[^>]*>|\{\{[^{}]*\}\})$`)

// authScheme is the scheme an Authorization value starts with.
var authScheme = regexp.MustCompile(`(?i)^(?:bearer|basic|token)[ \t]+`)

// placeholder reports whether a match's value, without the quotes or
// backticks around it, a URL password's @ and an Authorization value's
// scheme, is a placeholder. A $NAME, ${NAME}, <...> or {{ ... }} may end a
// sentence, so one followed by `.`, `,` or `)` is a placeholder too.
// Nothing else is trimmed, so a placeholder with anything else beside it,
// or an example word with punctuation, is a value.
func placeholder(value string) bool {
	unquote := func(s string) string {
		return authScheme.ReplaceAllString(strings.TrimSuffix(strings.Trim(s, "`\"' \t"), "@"), "")
	}
	if placeholderValue.MatchString(unquote(value)) {
		return true
	}
	return placeholderShape.MatchString(unquote(strings.TrimRight(value, ".,)")))
}

// expression is a template expression, {{ ... }} or GitHub Actions'
// ${{ ... }}, with no braces inside, which may hold spaces that would end
// a value.
var expression = regexp.MustCompile(`\$?\{\{[^{}\n]*\}\}`)

// Outgoing refuses text that Secrets would change, but for values that are
// placeholders, which ordinary PR discussion is full of. Text an agent
// posts to GitHub leaves the host as written, so a secret's shape in it is
// refused, not redacted, and the refusal names the kind of secret but
// never the text that matched.
func Outgoing(text string) error {
	// Each template expression is judged whole, as {{}}, unless it holds a
	// secret's shape itself or mixes cases and digits as a key does.
	text = expression.ReplaceAllStringFunc(text, func(e string) string {
		if Secrets(e) != e || secretShaped(e) {
			return e
		}
		return "{{}}"
	})
	redacted := replace(text, placeholder)
	if redacted == text {
		return nil
	}
	already := map[string]int{}
	for _, m := range marker.FindAllStringSubmatch(text, -1) {
		already[m[1]]++
	}
	var kinds []string
	for _, m := range marker.FindAllStringSubmatch(redacted, -1) {
		if already[m[1]] > 0 {
			already[m[1]]--
			continue
		}
		kind := m[1]
		if kind == "" {
			kind = "secret given by name (a password, token, key or cookie)"
		}
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 {
		kinds = []string{"secret"}
	}
	return refusal.New("the text holds what looks like a %s, which must not leave the host; take it out, or name it "+
		"without its value, and run the command again, or put what must be said in your report for the operator",
		strings.Join(kinds, " and a "))
}
