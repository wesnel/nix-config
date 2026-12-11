package review

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/record"
)

// oddPath is a path git quotes in a diff: it holds quotes, a non-ASCII
// letter and a tab.
const oddPath = "odd \"näme\"\tx.txt"

// guideDiff is `git diff --no-ext-diff --no-textconv --no-color
// --no-renames startID grownID` as git 2.56.0 writes it for a change that
// grows code.txt from "a\n" to "a\nb\nc\n", removes gone.txt ("y\n-- z\n"),
// drops the first line of oddPath ("-- a\nb\n"), adds other.txt ("x\n")
// and rewrites "with space.txt" from "one\n" to "two\n". A removed line
// that starts "-- " reads as "--- ", like a file header, and git ends the
// --- and +++ lines of a path holding a space with a tab.
const guideDiff = `diff --git a/code.txt b/code.txt
index 7898192..de98044 100644
--- a/code.txt
+++ b/code.txt
@@ -1 +1,3 @@
 a
+b
+c
diff --git a/gone.txt b/gone.txt
deleted file mode 100644
index 1a954de..0000000
--- a/gone.txt
+++ /dev/null
@@ -1,2 +0,0 @@
-y
--- z
diff --git "a/odd \"n\303\244me\"\tx.txt" "b/odd \"n\303\244me\"\tx.txt"
index 89a5d72..6178079 100644
--- "a/odd \"n\303\244me\"\tx.txt"
+++ "b/odd \"n\303\244me\"\tx.txt"
@@ -1,2 +1 @@
--- a
 b
diff --git a/other.txt b/other.txt
new file mode 100644
index 0000000..587be6b
--- /dev/null
+++ b/other.txt
@@ -0,0 +1 @@
+x
diff --git a/with space.txt b/with space.txt
index 5626abf..f719efd 100644
` + "--- a/with space.txt\t\n+++ b/with space.txt\t\n" + `@@ -1 +1 @@
-one
+two
`

// guideSpan is the range startID..grownID of a repository at /repo, whose
// diff git answers with guideDiff.
func guideSpan(t *testing.T) *span {
	t.Helper()
	return &span{given: startID + ".." + grownID, base: startID, tip: grownID, top: "/repo",
		under: git.Fake(t.Context(), gittest.Script(t, gittest.Reply{
			Args:   []string{"-C", "/repo", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", startID, grownID},
			Stdout: guideDiff,
		}))}
}

// guideReply is the guide's reply with chunks, each a title and the hunks
// it cites.
func guideReply(chunks ...[]string) string {
	var parts []map[string]any
	for _, c := range chunks {
		parts = append(parts, map[string]any{"title": c[0], "summary": "s", "hunks": c[1:]})
	}
	return string(must(json.Marshal(map[string]any{"chunks": parts, "unverified": []string{}})))
}

// The guide's walkthrough is each chunk with the hunks of the diff it
// cites; a citation of no hunk, a chunk citing none and a hunk no chunk
// cites go to Dropped.
func TestGuide(t *testing.T) {
	t.Parallel()
	at := func(path string, line int, rev string) string {
		return fmt.Sprintf("file:%s::%d@%s", path, line, rev[:12])
	}

	t.Run("hunks read as the diff means them", func(t *testing.T) {
		t.Parallel()
		hunks := must(diffHunks(guideSpan(t)))
		want := []record.Hunk{
			{Path: "code.txt", OldStart: 1, OldLines: 1, NewStart: 1, NewLines: 3},
			{Path: "gone.txt", OldStart: 1, OldLines: 2, NewStart: 0, NewLines: 0},
			{Path: oddPath, OldStart: 1, OldLines: 2, NewStart: 1, NewLines: 1},
			{Path: "other.txt", OldStart: 0, OldLines: 0, NewStart: 1, NewLines: 1},
			{Path: "with space.txt", OldStart: 1, OldLines: 1, NewStart: 1, NewLines: 1},
		}
		if !slices.Equal(hunks, want) {
			t.Errorf("hunks\n%+v\nwant\n%+v", hunks, want)
		}
	})

	t.Run("walkthrough and dropped", func(t *testing.T) {
		t.Parallel()
		out := must(validateGuide(guideReply(
			[]string{"Grow the code", at("code.txt", 2, grownID), at("nowhere.txt", 1, grownID), at("code.txt", 3, grownID)},
			[]string{"Nothing", at("code.txt", 9, grownID)},
			[]string{"Remove gone.txt", at("gone.txt", 2, startID)},
			[]string{"Odd and spaced", at(oddPath, 1, grownID), at("with space.txt", 1, grownID)},
		), guideSpan(t)))
		var got []string
		for _, c := range walkthroughOf(out.Walkthrough) {
			for _, h := range c.Hunks {
				got = append(got, fmt.Sprintf("%s %s %s %d,%d %d,%d", c.ID, c.Title, h.Path, h.OldStart, h.OldLines, h.NewStart, h.NewLines))
			}
		}
		want := []string{
			"C1 Grow the code code.txt 1,1 1,3",
			"C2 Remove gone.txt gone.txt 1,2 0,0",
			"C3 Odd and spaced " + oddPath + " 1,2 1,1",
			"C3 Odd and spaced with space.txt 1,1 1,1",
		}
		if !slices.Equal(got, want) {
			t.Errorf("walkthrough\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		var dropped []string
		for _, d := range out.Dropped {
			dropped = append(dropped, string(d.Finding)+": "+d.Reason)
		}
		wantDropped := []string{
			`"` + at("nowhere.txt", 1, grownID) + `": cites no hunk of ` + "`git diff BASE TIP`",
			`"` + at("code.txt", 3, grownID) + `": cites a hunk an earlier chunk cites`,
			`"` + at("code.txt", 9, grownID) + `": cites no hunk of ` + "`git diff BASE TIP`",
			`{"title":"Nothing","summary":"s","hunks":["` + at("code.txt", 9, grownID) + `"]}: the chunk cites no hunk of the diff`,
			`{"path":"other.txt","newStart":1,"newLines":1,"oldStart":0,"oldLines":0}: no chunk cites this hunk`,
		}
		if !slices.Equal(dropped, wantDropped) {
			t.Errorf("dropped\n%s\nwant\n%s", strings.Join(dropped, "\n"), strings.Join(wantDropped, "\n"))
		}
		if out.Range != startID+".."+grownID || out.Tip != grownID {
			t.Errorf("range %s, tip %s", out.Range, out.Tip)
		}
	})

	// A hunk that only removes lines has no line at TIP to cite.
	t.Run("a removal is cited at BASE alone", func(t *testing.T) {
		t.Parallel()
		out := must(validateGuide(guideReply([]string{"Remove gone.txt", at("gone.txt", 1, grownID)}), guideSpan(t)))
		if len(out.Walkthrough) != 0 {
			t.Errorf("a removal cited at TIP: %+v", out.Walkthrough)
		}
	})

	t.Run("a reply outside the schema", func(t *testing.T) {
		t.Parallel()
		if _, err := validateGuide(`{"chunks": [{"title": "t", "hunks": []}], "unverified": []}`, guideSpan(t)); err == nil {
			t.Error("a chunk without a summary was taken")
		}
	})
}
