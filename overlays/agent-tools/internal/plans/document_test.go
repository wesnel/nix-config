package plans

import (
	"os"
	"reflect"
	"testing"
)

func TestDocument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		want       []Section
	}{
		{"what stands before the first heading",
			":PROPERTIES:\n:ID: abc\n:END:\n#+title: A plan\n#+TODO: OPEN | SHUT\n\nLoose text.\n* OPEN Work\n",
			[]Section{
				{Blocks: []Block{Properties{{"ID", "abc"}}, Setting{"title", "A plan"}, Setting{"TODO", "OPEN | SHUT"}, Paragraph{"Loose text."}}},
				{Level: 1, Keyword: "OPEN", Title: "Work"},
			}},
		{"a heading's parts in order",
			"* Plan\n*** DONE [#A] Ship it :ARCHIVE:x:\nCLOSED: [2026-12-22 Tue 10:00]\n:PROPERTIES:\n:CUSTOM_ID: S1\n:Empty:\n:END:\nBody\nmore\n\nNext\n",
			[]Section{
				{Level: 1, Title: "Plan"},
				{Level: 3, Keyword: "DONE", Done: true, Priority: "A", Title: "Ship it", Tags: []string{"ARCHIVE", "x"}, Blocks: []Block{
					Planning("CLOSED: [2026-12-22 Tue 10:00]"), Properties{{"CUSTOM_ID", "S1"}, {"Empty", ""}},
					Paragraph{"Body", "more"}, Paragraph{"Next"},
				}},
			}},
		{"nested, numbered and wrapped lists",
			"* L\nBefore\n- one\n  wrapped\n - in\n   1. deep\n\n  after\n- two\n1) first\n4) fourth\nAfter\n",
			[]Section{{Level: 1, Title: "L", Blocks: []Block{
				Paragraph{"Before"},
				List{Items: []Item{
					{"-", []Block{Paragraph{"one", " wrapped"}, List{Items: []Item{{"-", []Block{Paragraph{"in"},
						List{Numbered: true, Items: []Item{{"1.", []Block{Paragraph{"deep"}}}}}, Paragraph{"after"}}}}}}},
					{"-", []Block{Paragraph{"two"}}},
				}},
				List{Numbered: true, Items: []Item{{"1)", []Block{Paragraph{"first"}}}, {"4)", []Block{Paragraph{"fourth"}}}}},
				Paragraph{"After"},
			}}}},
		{"tables with and without a header",
			"* T\n| a | b |\n|---+---|\n| 1 |   |\n\n| x |\n",
			[]Section{{Level: 1, Title: "T", Blocks: []Block{
				Table{Header: [][]string{{"a", "b"}}, Rows: [][]string{{"1", ""}}}, Table{Rows: [][]string{{"x"}}},
			}}}},
		{"a table row that starts with a minus sign is no rule",
			"* T\n|-12|refund|\n|-|\n|-3|fee|\n",
			[]Section{{Level: 1, Title: "T", Blocks: []Block{
				Table{Header: [][]string{{"-12", "refund"}}, Rows: [][]string{{"-3", "fee"}}},
			}}}},
		{"a block keeps its lines, whatever they look like",
			"* B\n- item\n  #+BEGIN_SRC sh -n\n* not a heading\n\n  | x\n  #+end_src\n- next\n",
			[]Section{{Level: 1, Title: "B", Blocks: []Block{List{Items: []Item{
				{"-", []Block{Paragraph{"item"}, Literal{"SRC", "sh -n", []string{"* not a heading", "", "  | x"}}}},
				{"-", []Block{Paragraph{"next"}}},
			}}}}}},
		{"other drawers",
			"* D\n:LOGBOOK:\n- Note\n:END:\n:PROPERTIES:\n:A: b\nstray\n:END:\n",
			[]Section{{Level: 1, Title: "D", Blocks: []Block{
				OtherDrawer{"LOGBOOK", []Block{List{Items: []Item{{"-", []Block{Paragraph{"Note"}}}}}}},
				OtherDrawer{"PROPERTIES", []Block{Paragraph{":A: b", "stray"}}},
			}}}},
		{"lines of no known form are text",
			"* U\n:OPEN:\n#+begin_src\n#+odd\n# comment\n:END:x\n*\ttab\n-----\n* V\n:PROPERTIES:\n:A: b\n* W\n",
			[]Section{
				{Level: 1, Title: "U", Blocks: []Block{Paragraph{":OPEN:", "#+begin_src", "#+odd", "# comment", ":END:x"},
					List{Items: []Item{{"*", []Block{Paragraph{"tab"}}}}}, Paragraph{"-----"}}},
				{Level: 1, Title: "V", Blocks: []Block{Paragraph{":PROPERTIES:", ":A: b"}}},
				{Level: 1, Title: "W"},
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseDocument(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
	t.Run("a plan's text is its file's", func(t *testing.T) {
		t.Parallel()
		_, p := entryPlan(t)
		want, err := os.ReadFile(p.File())
		if err != nil {
			t.Fatal(err)
		}
		if got, err := p.Text(); err != nil || got != string(want) {
			t.Errorf("Text: %v, %d bytes, want %d", err, len(got), len(want))
		}
	})
}
