package export

import (
	"bytes"
	"fmt"
	"html/template"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/redact"
)

// planPage is p's file as a web page: all of its text, in its order, with
// known secret shapes redacted before anything reads its form. Its log is
// not read, so the page changes only when the file does.
func planPage(p plans.Plan, now time.Time) ([]byte, error) {
	source, err := p.Text()
	if err != nil {
		return nil, err
	}
	sections := plans.ParseDocument(mirrorText(source))
	title := takeTitle(sections)
	if title == "" {
		title = mirrorText(p.Name)
	}
	var b bytes.Buffer
	err = mirrorTemplate.ExecuteTemplate(&b, "plan", struct {
		Title, Status, Collected string
		Sections                 []pageSection
	}{title, planStatus(sections), stamp(now), pageSections(sections, nil)})
	return b.Bytes(), err
}

// takeTitle removes the file's first #+title from sections and returns it.
func takeTitle(sections []plans.Section) string {
	if len(sections) == 0 || sections[0].Level > 0 {
		return ""
	}
	for i, b := range sections[0].Blocks {
		if s, ok := b.(plans.Setting); ok && strings.EqualFold(s.Name, "title") {
			sections[0].Blocks = slices.Delete(sections[0].Blocks, i, i+1)
			return s.Value
		}
	}
	return ""
}

// planStatus is the first STATUS a top-level heading gives.
func planStatus(sections []plans.Section) string {
	for _, s := range sections {
		if s.Level != 1 {
			continue
		}
		if status := valueOf(s, "STATUS"); status != "" {
			return status
		}
	}
	return ""
}

// valueOf is the first value s's own drawers give the property name.
func valueOf(s plans.Section, name string) string {
	for _, b := range s.Blocks {
		props, _ := b.(plans.Properties)
		for _, p := range props {
			if strings.EqualFold(p.Name, name) {
				return p.Value
			}
		}
	}
	return ""
}

// pageFuncs are what mirror.html calls. They return text for it to escape,
// never HTML.
var pageFuncs = template.FuncMap{
	"tone":    tone,
	"form":    form,
	"inline":  inline,
	"literal": literal,
	"join":    strings.Join,
	"number":  func(bullet string) string { return strings.TrimRight(bullet, ".)") },
}

// tones are the colours of the keywords and statuses that are not to do.
var tones = map[string]string{
	"STARTED": "started", "working": "started",
	"DONE": "done", "DECIDED": "done", "reviewing": "done",
	"VERIFIED": "verified", "handed-back": "verified",
	"ABANDONED": "stopped", "DROPPED": "stopped", "SUPERSEDED": "stopped", "halted": "stopped",
	"CARRIED": "carried",
}

func tone(word string) string {
	if t := tones[word]; t != "" {
		return t
	}
	return "todo"
}

func literal(lines []string) string {
	text := strings.Join(lines, "\n")
	if strings.HasPrefix(text, "\n") {
		// HTML drops a newline that directly follows <pre>.
		return "\n" + text
	}
	return text
}

// pageSection is a section as the page shows it. Rank is its heading's in
// HTML, 2 to 6, ID the item ID the heading shows, and Content what stands
// under the heading: each a plans.Block or a fold.
type pageSection struct {
	plans.Section
	Rank    int
	ID      string
	Marks   []string
	Content []any
}

// fold is content collapsed under Summary.
type fold struct {
	Summary  string
	Content  []any
	Sections []pageSection
}

// pageSections collapses an archived section with those under it. above
// holds the levels of the headings the sections stand under, outermost
// first; a heading ranks one below the nearest of them, since Org may skip
// levels and HTML headings should not.
func pageSections(sections []plans.Section, above []int) []pageSection {
	var out []pageSection
	for len(sections) > 0 {
		s, end := sections[0], 1
		for len(above) > 0 && above[len(above)-1] >= s.Level {
			above = above[:len(above)-1]
		}
		shown := pageSection{Section: s, Rank: min(2+len(above), 6)}
		shown.ID, shown.Content = sectionContent(s)
		if s.Level > 0 {
			above = append(above, s.Level)
		}
		if s.Priority != "" {
			shown.Marks = append(shown.Marks, "[#"+s.Priority+"]")
		}
		shown.Marks = append(shown.Marks, s.Tags...)
		if s.Archived() {
			for end < len(sections) && sections[end].Level > s.Level {
				end++
			}
			under := pageSections(sections[1:end], above)
			if len(shown.Content)+len(under) > 0 {
				shown.Content = []any{fold{"Archived", shown.Content, under}}
			}
		}
		out = append(out, shown)
		sections = sections[end:]
	}
	return out
}

// whereProperties are the properties that say where the work is and who
// does it. A drawer that holds any other stays in view.
var whereProperties = strings.Fields(`CUSTOM_ID ID PARENT HOST REPOSITORIES REPOSITORY BRANCHES BRANCH
	WORKTREES WORKTREE SESSIONS HARNESS STATUS PULL_REQUESTS PIPELINE SKILLS WORKSTREAM OWNERS
	CARRIED_FROM CARRIED_TO`)

func saysWhere(props plans.Properties) bool {
	return !slices.ContainsFunc(props, func(p plans.Property) bool {
		return !slices.Contains(whereProperties, strings.ToUpper(p.Name))
	})
}

// sectionContent is the item ID s's heading shows and what stands under the
// heading, with the file's settings and the drawers that only say where the
// work is collapsed.
func sectionContent(s plans.Section) (id string, out []any) {
	summary := "Properties"
	if s.Level == 0 {
		summary = "File properties"
	}
	collapse := func(b plans.Block) {
		if n := len(out); n > 0 {
			if f, ok := out[n-1].(fold); ok {
				f.Content = append(f.Content, b)
				out[n-1] = f
				return
			}
		}
		out = append(out, fold{Summary: summary, Content: []any{b}})
	}
	for _, b := range s.Blocks {
		switch b := b.(type) {
		case plans.Properties:
			if i := b.ItemID(); i >= 0 && id == "" && s.Level > 0 {
				id, b = b[i].Value, slices.Delete(slices.Clone(b), i, i+1)
			}
			switch {
			case len(b) == 0:
			case saysWhere(b):
				collapse(b)
			default:
				out = append(out, b)
			}
		case plans.Setting:
			if s.Level == 0 {
				collapse(b)
			} else {
				out = append(out, b)
			}
		default:
			out = append(out, b)
		}
	}
	return id, out
}

// form names the branch of mirror.html's "blocks" that shows b.
func form(b any) (string, error) {
	switch b.(type) {
	case fold:
		return "fold", nil
	case plans.Properties:
		return "properties", nil
	case plans.OtherDrawer:
		return "drawer", nil
	case plans.Planning:
		return "planning", nil
	case plans.Setting:
		return "setting", nil
	case plans.Paragraph:
		return "paragraph", nil
	case plans.List:
		return "list", nil
	case plans.Table:
		return "table", nil
	case plans.Literal:
		return "literal", nil
	}
	return "", fmt.Errorf("no HTML for a %T", b)
}

var (
	webAddress = regexp.MustCompile("^https?://[^\\s<>\"\\[\\]`]+")
	// orgCode is Org's =code= or ~verbatim~, which may span one line break.
	orgCode = regexp.MustCompile(`^(?:=([^\s=](?:[^=\n]*\n?[^=\n]*[^\s=])?)=|~([^\s~](?:[^~\n]*\n?[^~\n]*[^\s~])?)~)`)
)

// beforeOrg and afterOrg report whether Org takes c beside code.
func beforeOrg(c byte) bool { return strings.IndexByte(" \t\n-('\"{", c) >= 0 }
func afterOrg(c byte) bool  { return strings.IndexByte(" \t\n-.,:;!?'\")}[\\", c) >= 0 }

// codeAt is what the =code= or ~verbatim~ starting at text[i] holds, or ""
// where none does or before or after refuses the character beside it.
func codeAt(text string, i int, before, after func(byte) bool) string {
	if text[i] != '=' && text[i] != '~' || i > 0 && !before(text[i-1]) {
		return ""
	}
	m := orgCode.FindStringSubmatch(text[i:])
	if m == nil {
		return ""
	}
	if end := i + len(m[0]); end < len(text) && !after(text[end]) {
		return ""
	}
	return m[1] + m[2]
}

// hideSecrets is Org text s with known secret shapes redacted. Code markup
// hides a secret from redact, so redact reads all of s four ways, and what
// it finds in any of them is redacted: as written, so that no less is
// redacted than from plain text; with the markup left out, as the page shows
// it; with quotes in its place and any bracket, quote or emphasis mark before
// it blank, which holds a name or value with spaces; and with line breaks in
// its place, which part the code from what stands beside it.
func hideSecrets(s string) string {
	quoted, parted := []byte(s), []byte(s)
	shown, at := make([]byte, 0, len(s)), make([]int, 0, len(s)) // shown[i] is s[at[i]]
	show := func(from, to int) {
		for i := from; i < to; i++ {
			shown, at = append(shown, s[i]), append(at, i)
		}
	}
	for i := 0; i < len(s); {
		code := codeAt(s, i, besideSecret, besideSecret)
		if code == "" {
			show(i, i+1)
			i++
			continue
		}
		end := i + 1 + len(code)
		show(i+1, end)
		for j := len(strings.TrimRight(s[:i], "*_/+([{\"'“‘")); j < i; j++ {
			quoted[j] = ' '
		}
		copy(quoted[i:], `"`+strings.NewReplacer(`"`, "'", "\n", " ").Replace(code)+`"`)
		parted[i], parted[end] = '\n', '\n'
		i = end + 1
	}
	found := slices.Concat(redact.Find(s), redact.Find(string(quoted)), redact.Find(string(parted)))
	for _, f := range redact.Find(string(shown)) {
		f.Start, f.End = at[f.Start], at[f.End-1]+1
		found = append(found, f)
	}
	return redact.Cut(s, found)
}

// besideSecret reports whether c may stand beside code that is searched for
// secrets. It takes more than Org does, since reading text as code that is
// not can only redact more.
func besideSecret(c byte) bool {
	return c == '_' || c >= 0x80 || !wordByte(c) && c != '=' && c != '~'
}

// piece is a run of a text. Its Form is "" for plain text, "code", "web" for
// a link to an http or https address, or "link" for one to anything else,
// which the page does not make an anchor.
type piece struct{ Form, Text, Target string }

// inline is text cut at Org's links, code and verbatim markup and at its
// bare web addresses.
func inline(text string) []piece {
	var out []piece
	plain := 0
	for i := 0; i < len(text); {
		p, length := markupAt(text, i)
		if length == 0 {
			i++
			continue
		}
		if plain < i {
			out = append(out, piece{Text: text[plain:i]})
		}
		out = append(out, p)
		i += length
		plain = i
	}
	if plain < len(text) {
		out = append(out, piece{Text: text[plain:]})
	}
	return out
}

// markupAt is the markup that starts at text[i] and the bytes it takes, 0
// where none starts there.
func markupAt(text string, i int) (piece, int) {
	rest := text[i:]
	switch text[i] {
	case '[':
		if at := orgLink.FindStringIndex(rest); strings.HasPrefix(rest, "[[") && at != nil && at[0] == 0 {
			m := orgLink.FindStringSubmatch(rest)
			return link(m[1], m[2]), at[1]
		}
	case '=', '~':
		if code := codeAt(text, i, beforeOrg, afterOrg); code != "" {
			return piece{Form: "code", Text: code}, len(code) + 2
		}
	case 'h':
		if i > 0 && wordByte(text[i-1]) {
			break
		}
		address := trimAddress(webAddress.FindString(rest))
		return link(address, ""), len(address)
	}
	return piece{}, 0
}

func link(target, label string) piece {
	if label == "" {
		label = target
	}
	if webAddress.MatchString(target) {
		return piece{"web", label, target}
	}
	return piece{"link", label, target}
}

// trimAddress is address without the punctuation of the sentence around it.
func trimAddress(address string) string {
	for address != "" {
		last := address[len(address)-1]
		unopened := last == ')' && strings.Count(address, ")") > strings.Count(address, "(")
		if !unopened && !strings.ContainsRune(".,;:!?'", rune(last)) {
			break
		}
		address = address[:len(address)-1]
	}
	if !webAddress.MatchString(address) {
		return ""
	}
	return address
}

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}
