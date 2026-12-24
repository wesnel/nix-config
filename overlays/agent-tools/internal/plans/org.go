package plans

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// heading is one Org heading, with its property drawer and the lines up to
// the next heading.
type heading struct {
	Level int
	// Keyword is a TODO keyword its file defines, and Done whether it is
	// one of the file's done keywords.
	Keyword  string
	Done     bool
	Priority string
	Title    string
	Tags     []string
	// Scheduled is the SCHEDULED timestamp's day, or its time when it has
	// one; zero without one.
	Scheduled        time.Time
	ScheduledHasTime bool
	Props            map[string]string
	// Body is the text outside drawers, and Notes the lines inside the
	// LOGBOOK drawer, where Org writes notes; other drawers are neither.
	Body  []string
	Notes []string
}

var (
	// headingLine is a heading as Org reads one: stars, then a space; a
	// tab after the stars makes a line of text. starLine agrees with it.
	headingLine  = regexp.MustCompile(`^(\*+) +(.*?)\s*$`)
	propertyLine = regexp.MustCompile(`^\s*:([^:\s]+):(?:\s+(.*?))?\s*$`)
	planningLine = regexp.MustCompile(`^\s*(SCHEDULED|DEADLINE|CLOSED):`)
	blockLine    = regexp.MustCompile(`(?i)^\s*#\+(begin|end)_(\S*)`)
	priorityWord = regexp.MustCompile(`^\[#([A-Z0-9])\]$`)
	tagsSuffix   = regexp.MustCompile(`\s+:((?:[\p{L}\p{N}_@#%]+:)+)$`)
	drawerStart  = regexp.MustCompile(`^\s*:([A-Za-z0-9_-]+):\s*$`)
	// scheduledStamp is a SCHEDULED timestamp's date and, if it has one,
	// time of day.
	scheduledStamp = regexp.MustCompile(`SCHEDULED:\s*<([0-9]{4}-[0-9]{2}-[0-9]{2})[^>0-9]*(?:([0-9]{1,2}:[0-9]{2})[^>]*)?>`)
)

func set(words ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range words {
		m[w] = true
	}
	return m
}

// blockLines is, for each of lines, whether it is part of a block, its
// #+begin_ and #+end_ lines included, as Org reads one: a #+begin_NAME
// line starts a block only where a #+end_NAME line follows it, and is a
// line of text otherwise.
func blockLines(lines []string) []bool {
	in := make([]bool, len(lines))
	for i := 0; i < len(lines); i++ {
		if end := blockEnd(lines, i); end > 0 {
			for ; i < end; i++ {
				in[i] = true
			}
			in[end] = true
		}
	}
	return in
}

// blockEnd is the line that ends the block line i starts, or 0 where line
// i starts none.
func blockEnd(lines []string, i int) int {
	begin := blockLine.FindStringSubmatch(lines[i])
	if begin == nil || !strings.EqualFold(begin[1], "begin") {
		return 0
	}
	for j := i + 1; j < len(lines); j++ {
		if end := blockLine.FindStringSubmatch(lines[j]); end != nil && strings.EqualFold(end[1], "end") &&
			strings.EqualFold(end[2], begin[2]) {
			return j
		}
	}
	return 0
}

// parseOrg reads the headings of an Org file, with the TODO keywords the
// file defines. A line inside a block, by blockLines, is never a heading.
func parseOrg(text string) []heading {
	keywords := fileKeywords(text)
	var out []heading
	lines := strings.Split(text, "\n")
	blocks := blockLines(lines)
	// Where the current heading's lines are: before its property drawer,
	// in it, after it, or in another drawer.
	const (
		top = iota
		properties
		section
		otherDrawer
	)
	at := top
	logbook := false
	for i, line := range lines {
		inBlock := blocks[i]
		if m := headingLine.FindStringSubmatch(line); m != nil && !inBlock {
			out = append(out, headingOf(len(m[1]), m[2], keywords))
			at = top
			continue
		}
		if len(out) == 0 {
			continue
		}
		h := &out[len(out)-1]
		trimmed := strings.TrimSpace(line)
		switch {
		case at == top && len(h.Body) == 0 && planningLine.MatchString(line):
			h.readSchedule(line)
			continue
		case at == top && len(h.Body) == 0 && trimmed == ":PROPERTIES:":
			at = properties
			continue
		case (at == properties || at == otherDrawer) && trimmed == ":END:":
			at = section
			continue
		case at == properties:
			if m := propertyLine.FindStringSubmatch(line); m != nil {
				h.Props[strings.ToUpper(m[1])] = m[2]
			}
			continue
		case at == otherDrawer:
			if logbook {
				h.Notes = append(h.Notes, line)
			}
			continue
		case !inBlock && drawerStart.MatchString(line) && trimmed != ":END:":
			at, logbook = otherDrawer, strings.EqualFold(trimmed, ":LOGBOOK:")
			continue
		}
		at = section
		h.Body = append(h.Body, line)
	}
	return out
}

// headingOf is the heading of level whose line holds text after its stars.
func headingOf(level int, text string, keywords keywordSet) heading {
	h := heading{Level: level, Props: map[string]string{}}
	if word, rest, _ := strings.Cut(text, " "); keywords.all[word] {
		h.Keyword, h.Done, text = word, keywords.done[word], strings.TrimSpace(rest)
	}
	if word, rest, _ := strings.Cut(text, " "); priorityWord.MatchString(word) {
		h.Priority, text = priorityWord.FindStringSubmatch(word)[1], strings.TrimSpace(rest)
	}
	if m := tagsSuffix.FindStringSubmatch(text); m != nil {
		h.Tags = strings.Split(strings.Trim(m[1], ":"), ":")
		text = strings.TrimSpace(text[:len(text)-len(m[0])])
	}
	h.Title = text
	return h
}

// itemIDProperties are the properties an entry's ID is read from, the
// first one set winning: CUSTOM_ID, where agent-plan writes it, then ID,
// where plans in the old form hold it. emacs-config's
// wgn/agent-plans--id-properties reads the same, in the same order.
var itemIDProperties = []string{"CUSTOM_ID", "ID"}

// itemID is the ID of the entry h, or "".
func itemID(h heading) string { return propsID(h.Props) }

// propsID is the item ID properties give, as itemID reads it.
func propsID(props map[string]string) string {
	for _, name := range itemIDProperties {
		if v := props[name]; v != "" {
			return v
		}
	}
	return ""
}

// ItemID is the index in p of the property that gives an entry's ID, as
// itemIDProperties orders them, or -1.
func (p Properties) ItemID() int {
	for _, name := range itemIDProperties {
		if i := slices.IndexFunc(p, func(q Property) bool { return strings.EqualFold(q.Name, name) && q.Value != "" }); i >= 0 {
			return i
		}
	}
	return -1
}

// drawerProps are the properties of a property drawer's lines, their
// names upper-cased as parseOrg reads them.
func drawerProps(lines []string) map[string]string {
	props := map[string]string{}
	for _, l := range lines {
		if m := propertyLine.FindStringSubmatch(l); m != nil {
			props[strings.ToUpper(m[1])] = m[2]
		}
	}
	return props
}

// fileID is the ID in the property drawer an Org file starts with, after
// blank and comment lines alone, which org-roam takes as the file's node;
// or "".
func fileID(text string) string {
	lines := strings.Split(text, "\n")
	i := 0
	for i < len(lines) && (strings.TrimSpace(lines[i]) == "" || lines[i] == "#" || strings.HasPrefix(lines[i], "# ")) {
		i++
	}
	if i == len(lines) || strings.TrimSpace(lines[i]) != ":PROPERTIES:" {
		return ""
	}
	start := i + 1
	for i = start; i < len(lines) && strings.TrimSpace(lines[i]) != ":END:"; i++ {
		if level(lines[i]) > 0 {
			return ""
		}
	}
	if i == len(lines) {
		return ""
	}
	return drawerProps(lines[start:i])["ID"]
}

// orgTitle is the #+title of an Org file.
func orgTitle(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := cutFold(line, "#+title:"); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

func (h *heading) readSchedule(line string) {
	if m := scheduledStamp.FindStringSubmatch(line); m != nil {
		if m[2] == "" {
			h.Scheduled, _ = time.ParseInLocation("2006-01-02", m[1], time.Local)
		} else {
			h.Scheduled, _ = time.ParseInLocation("2006-01-02 15:04", m[1]+" "+m[2], time.Local)
			h.ScheduledHasTime = true
		}
	}
}
