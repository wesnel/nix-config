package review

import (
	"strings"
	"testing"
)

// A heading's section runs to the next heading of its level or above,
// outside code fences, in any case and with CRLF lines.
func TestSectionNamed(t *testing.T) {
	t.Parallel()
	text := "# Title\n\n### rollout AND reverting\n\nRevert it.\n\n```\n# not a heading\n```\n\n#### A subheading\n\nmore\n\n## Limits\n\nnone\n"
	got, ok := SectionNamed(text, "Rollout and reverting")
	if !ok || !strings.Contains(got, "Revert it.") || !strings.Contains(got, "# not a heading") ||
		!strings.Contains(got, "more") || strings.Contains(got, "none") {
		t.Errorf("section %v:\n%s", ok, got)
	}
	if _, ok := SectionNamed(text, "Verification beyond CI"); ok {
		t.Error("a heading the text lacks has a section")
	}
	if got, ok := SectionNamed("## Rollout and reverting ##\r\n\r\n- one\r\n\r\n## Next\r\n\r\n- no\r\n", "Rollout and reverting"); !ok ||
		strings.TrimSpace(got) != "- one" {
		t.Errorf("a closed heading with CRLF lines: %v %q", ok, got)
	}
	if got, ok := SectionNamed("## Rollout and reverting\n\n## Next\n", "Rollout and reverting"); !ok || strings.TrimSpace(got) != "" {
		t.Errorf("an empty section: %v %q", ok, got)
	}
	if got, ok := SectionNamed("intro\n\n## Rollout and reverting\n\nlast\n", "Rollout and reverting"); !ok || strings.TrimSpace(got) != "last" {
		t.Errorf("a section that ends the text: %v %q", ok, got)
	}
}

// A fence closes only on a line of its own character, at least as long as
// the one that opened it, so a heading inside it is never read.
func TestSectionFences(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"a shorter fence inside": "````md\n```\n## Rollout and reverting\n\nexample\n```\n````\n\n## Rollout and reverting\n\nreal\n",
		"the other character":    "~~~\n```\n## Rollout and reverting\n\nexample\n~~~\n\n## Rollout and reverting\n\nreal\n",
		"text after the closer":  "```\n``` not a closer\n## Rollout and reverting\n\nexample\n```\n\n## Rollout and reverting\n\nreal\n",
	} {
		if got, ok := SectionNamed(text, "Rollout and reverting"); !ok || strings.TrimSpace(got) != "real" {
			t.Errorf("%s: %v %q", name, ok, got)
		}
	}
}

// A Rollout and reverting section of only a template's comment is no
// section, a description with only the heading it was renamed from is
// refused with its new name, and a long section is cut short.
func TestRolloutSection(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"only a comment":              "## Rollout and reverting\n\n<!-- say what\nreverting leaves behind -->\n\n## Next\n",
		"a comment holding a heading": "## Rollout and reverting\n<!--\n## Template\n\nfill this in\n-->\n",
		"the heading in a comment":    "intro\n<!--\n## Rollout and reverting\n\nexample\n-->\n",
		"an unterminated comment":     "## Rollout and reverting\n\n<!-- placeholder\n\nmore of it\n",
	} {
		if got, err := rolloutSection(text, "it"); err == nil {
			t.Errorf("%s was taken: %q", name, got)
		}
	}
	// The old heading's refusal says how to migrate, to the heading the
	// parser takes, which the refusal of a description with neither heading
	// does not.
	if _, err := rolloutSection("## Reverting\n\nRevert it.\n", "it"); err == nil ||
		!strings.Contains(err.Error(), "has a `## Reverting` section") ||
		!strings.Contains(err.Error(), "renamed `## Rollout and reverting`") ||
		!strings.Contains(err.Error(), "rename it") {
		t.Errorf("the renamed heading: %v", err)
	}
	got, err := rolloutSection("## Rollout and reverting\n\n<!-- hint -->\nRevert it.\n", "it")
	if err != nil || strings.Contains(got, "hint") || !strings.Contains(got, "Revert it.") {
		t.Errorf("%v %q", err, got)
	}
	// A `<!--` in code is text, not a comment, so the section after it
	// stands; a comment after the code still goes.
	for name, text := range map[string]string{
		"in inline code":       "Templates open comments with `<!--`.\n\n## Rollout and reverting\n\nRevert it. <!-- hint -->\n",
		"in a fenced block":    "```html\n<!-- an example\n```\n\n## Rollout and reverting\n\nRevert it. <!-- hint -->\n",
		"in a tilde fence":     "~~~\n<!--\n~~~\n\n## Rollout and reverting\n\nRevert it. <!-- hint -->\n",
		"in a double span":     "Write ``a `<!--` b`` there.\n\n## Rollout and reverting\n\nRevert it. <!-- hint -->\n",
		"after a code comment": "`<!-- x -->` <!-- real\ncomment --> text\n\n## Rollout and reverting\n\nRevert it. <!-- hint -->\n",
	} {
		got, err := rolloutSection(text, "it")
		if err != nil || !strings.Contains(got, "Revert it.") || strings.Contains(got, "hint") {
			t.Errorf("%s: %v %q", name, err, got)
		}
	}
	long := strings.Repeat("Backing it out leaves nothing behind.\n", 2000)
	if got, err := rolloutSection("## Rollout and reverting\n\n"+long, "it"); err != nil || len(got) > rolloutCap+1024 {
		t.Errorf("%v: %d bytes", err, len(got))
	}
}
