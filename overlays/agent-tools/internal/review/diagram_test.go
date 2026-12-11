package review

import (
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/record"
)

func TestReplaceDiagrams(t *testing.T) {
	t.Parallel()
	old := []record.Diagram{{ID: "D1", Title: "a"}, {ID: "D3", Title: "b"}}
	got := replaceDiagrams(old, []record.Diagram{{Title: "c"}, {Title: "b"}, {Title: "d"}})
	var ids []string
	for _, d := range got {
		ids = append(ids, d.ID+" "+d.Title)
	}
	if strings.Join(ids, ", ") != "D4 c, D3 b, D5 d" {
		t.Errorf("replaced: %v", ids)
	}
}

// A diagram review needs Codex for its critic.
func TestDiagramsWithoutCodex(t *testing.T) {
	t.Parallel()
	f := setUpFake(t, true)
	f.setenv("FAKE_CODEX", "unauthenticated")
	code, out, stderr := f.runDelegate(t, "--reviewer", "diagram", "--plan", f.plan, f.base+"..HEAD")
	if code != 4 || len(out.NotRun) != 1 || out.NotRun[0]["reviewer"] != "diagram" {
		t.Errorf("exit %d, %+v\n%s", code, out, stderr)
	}
}
