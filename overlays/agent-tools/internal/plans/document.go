package plans

import (
	"regexp"
	"slices"
	"strings"
)

// Section is a heading and what stands under it before the next heading,
// of whatever level. What stands before a file's first heading is a
// Section of Level 0, which has no heading.
type Section struct {
	Level    int
	Keyword  string
	Done     bool
	Priority string
	Title    string
	Tags     []string
	Blocks   []Block
}

// Archived reports whether the heading is tagged ARCHIVE.
func (s Section) Archived() bool { return slices.Contains(s.Tags, archiveTag) }

// Block is one element of a Section or a list's item: Properties, an
// OtherDrawer, Planning, Setting, Paragraph, List, Table or Literal.
type Block interface{ block() }

// Properties is a :PROPERTIES: drawer whose every line is a property.
type Properties []Property

// Property is one line of a property drawer, its name as written.
type Property struct{ Name, Value string }

// OtherDrawer is any other drawer.
type OtherDrawer struct {
	Name   string
	Blocks []Block
}

// Planning is a heading's SCHEDULED, DEADLINE or CLOSED line.
type Planning string

// Setting is a #+NAME: VALUE line.
type Setting struct{ Name, Value string }

// Paragraph is lines of text, and each line of no other form.
type Paragraph []string

// List is items of one kind, numbered or not.
type List struct {
	Numbered bool
	Items    []Item
}

// Item is one item of a list, its Bullet as written.
type Item struct {
	Bullet string
	Blocks []Block
}

// Table is a table's rows of cells. Header holds the rows before its first
// rule, where rows follow that rule too.
type Table struct{ Header, Rows [][]string }

// Literal is a #+begin_NAME ARGS block's lines, as written.
type Literal struct {
	Name, Args string
	Lines      []string
}

func (Properties) block()  {}
func (OtherDrawer) block() {}
func (Planning) block()    {}
func (Setting) block()     {}
func (Paragraph) block()   {}
func (List) block()        {}
func (Table) block()       {}
func (Literal) block()     {}

// ParseDocument is an Org file's whole text in the file's order. Only
// blank lines and layout are left out: a line of no form it knows is a
// Paragraph's.
func ParseDocument(text string) []Section {
	keywords := fileKeywords(text)
	lines := documentLines(text)
	var out []Section
	var s Section
	start := 0
	end := func(i int) {
		s.Blocks = parseBlocks(lines[start:i], s.Level > 0)
		if s.Level > 0 || s.Blocks != nil {
			out = append(out, s)
		}
		start = i + 1
	}
	for i, l := range lines {
		m := headingLine.FindStringSubmatch(l.text)
		if m == nil {
			continue
		}
		end(i)
		h := headingOf(len(m[1]), m[2], keywords)
		s = Section{Level: h.Level, Keyword: h.Keyword, Done: h.Done, Priority: h.Priority, Title: h.Title, Tags: h.Tags}
	}
	end(len(lines))
	return out
}

// Text is the plan file as it stands.
func (p Plan) Text() (string, error) {
	data, err := readPlan(p.File())
	return string(data), err
}

var (
	settingLine = regexp.MustCompile(`^\s*#\+([^\s:]+):\s*(.*?)\s*$`)
	beginLine   = regexp.MustCompile(`(?i)^\s*#\+begin_(\S*)\s*(.*?)\s*$`)
	itemLine    = regexp.MustCompile(`^\s*([-+*]|[0-9]+[.)])(?:\s+(.*))?$`)
)

// documentLine is a line, or a whole block standing where its first line
// does, so that what the block holds is never read as anything else.
type documentLine struct {
	text  string
	block *Literal
	// plain is set on the text after an item's bullet, which starts no
	// other form.
	plain bool
}

func (l documentLine) blank() bool { return strings.TrimSpace(l.text) == "" }

func (l documentLine) indent() int { return len(l.text) - len(strings.TrimLeft(l.text, " \t")) }

func documentLines(text string) []documentLine {
	lines := strings.Split(text, "\n")
	var out []documentLine
	for i := 0; i < len(lines); i++ {
		l := documentLine{text: strings.TrimRight(lines[i], " \t")}
		if end := blockEnd(lines, i); end > 0 {
			m := beginLine.FindStringSubmatch(lines[i])
			l.block = &Literal{Name: m[1], Args: m[2], Lines: lines[i+1 : end]}
			i = end
		}
		out = append(out, l)
	}
	return out
}

// parseBlocks is the elements lines hold; underHeading says that the first
// line follows a heading, the only place a planning line has.
func parseBlocks(lines []documentLine, underHeading bool) []Block {
	var out []Block
	var text Paragraph
	flush := func() {
		if text != nil {
			out = append(out, text)
			text = nil
		}
	}
	for i := 0; i < len(lines); {
		l := lines[i]
		if l.blank() {
			flush()
			i++
			continue
		}
		b, n := Block(nil), 0
		switch {
		case l.plain:
		case underHeading && i == 0 && planningLine.MatchString(l.text):
			b, n = Planning(strings.TrimSpace(l.text)), 1
		default:
			b, n = parseBlock(lines[i:])
		}
		if n == 0 {
			text = append(text, l.text)
			i++
			continue
		}
		flush()
		out = append(out, b)
		i += n
	}
	flush()
	return out
}

// parseBlock is the element lines start with and how many of them it
// takes, or 0 where they start with text.
func parseBlock(lines []documentLine) (Block, int) {
	first := lines[0]
	if first.block != nil {
		return *first.block, 1
	}
	if m := settingLine.FindStringSubmatch(first.text); m != nil {
		return Setting{Name: m[1], Value: m[2]}, 1
	}
	if m := drawerStart.FindStringSubmatch(first.text); m != nil {
		return parseDrawer(m[1], lines)
	}
	if strings.HasPrefix(strings.TrimSpace(first.text), "|") {
		return parseTable(lines)
	}
	if itemLine.MatchString(first.text) {
		return parseList(lines)
	}
	return nil, 0
}

func parseDrawer(name string, lines []documentLine) (Block, int) {
	end := slices.IndexFunc(lines, func(l documentLine) bool { return strings.TrimSpace(l.text) == ":END:" })
	if end < 1 {
		return nil, 0
	}
	held := lines[1:end]
	if name != "PROPERTIES" {
		return OtherDrawer{Name: name, Blocks: parseBlocks(held, false)}, end + 1
	}
	var props Properties
	for _, l := range held {
		m := propertyLine.FindStringSubmatch(l.text)
		if m == nil {
			return OtherDrawer{Name: name, Blocks: parseBlocks(held, false)}, end + 1
		}
		props = append(props, Property{Name: m[1], Value: m[2]})
	}
	return props, end + 1
}

// tableRule is a table's rule after its first |. Org takes any row whose
// first cell starts with - as one, which would lose a negative number.
var tableRule = regexp.MustCompile(`^-[-+|]*$`)

func parseTable(lines []documentLine) (Block, int) {
	var t Table
	n := 0
	for ; n < len(lines); n++ {
		row, ok := strings.CutPrefix(strings.TrimSpace(lines[n].text), "|")
		if !ok {
			break
		}
		if tableRule.MatchString(row) {
			if t.Header == nil {
				t.Header, t.Rows = t.Rows, nil
			}
			continue
		}
		cells := strings.Split(strings.TrimSuffix(row, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		t.Rows = append(t.Rows, cells)
	}
	if t.Rows == nil {
		t.Header, t.Rows = nil, t.Header
	}
	return t, n
}

// parseList reads the items at the first one's indentation and of its
// kind, blank lines between them or not.
func parseList(lines []documentLine) (Block, int) {
	indent := lines[0].indent()
	list := List{Numbered: numbered(lines[0])}
	n := 0
	for i := 0; i < len(lines); {
		l := lines[i]
		if l.blank() {
			i++
			continue
		}
		m := itemLine.FindStringSubmatch(l.text)
		if m == nil || l.indent() != indent || numbered(l) != list.Numbered {
			break
		}
		end := itemEnd(lines, i)
		held := append([]documentLine{{text: m[2], plain: true}}, dedent(lines[i+1:end])...)
		list.Items = append(list.Items, Item{Bullet: m[1], Blocks: parseBlocks(held, false)})
		i, n = end, end
	}
	return list, n
}

func numbered(l documentLine) bool {
	return !strings.ContainsAny(strings.TrimSpace(l.text)[:1], "-+*")
}

// itemEnd is the line after the item that starts on line i: past every
// line indented more than its bullet, and the blank lines between those.
func itemEnd(lines []documentLine, i int) int {
	end := i + 1
	for j := end; j < len(lines); j++ {
		if lines[j].blank() {
			continue
		}
		if lines[j].indent() <= lines[i].indent() {
			break
		}
		end = j + 1
	}
	return end
}

// dedent is lines without the indentation they all have.
func dedent(lines []documentLine) []documentLine {
	least := -1
	for _, l := range lines {
		if !l.blank() && (least < 0 || l.indent() < least) {
			least = l.indent()
		}
	}
	out := slices.Clone(lines)
	for i := range out {
		if !out[i].blank() {
			out[i].text = out[i].text[least:]
		}
	}
	return out
}
