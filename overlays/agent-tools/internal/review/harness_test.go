package review

import (
	"strings"
	"testing"
)

// A Codex caller's change gets its general review, and its design
// questions, from Claude; any other caller's from Codex. Both providers
// are held, so no reviewer runs: which one a review tries first is told by
// what it says it could not run.
func TestPrimaryHarness(t *testing.T) {
	t.Parallel()
	held := func(t *testing.T, marker string) *fixture {
		t.Helper()
		f := askFiles(setUpFake(t, true))
		if marker != "" {
			f.setenv(marker, "codex-session")
		}
		for _, p := range []string{"claude", "codex"} {
			if code, out := f.runAvailability(t, "--disable", p); code != 0 {
				t.Fatalf("disable %s: exit %d, %s", p, code, out)
			}
		}
		return f
	}
	for _, c := range []struct{ marker, first string }{
		{"CODEX_SANDBOX", "claude"}, {"CODEX_THREAD_ID", "claude"}, {"", "codex"},
	} {
		name := c.marker
		if name == "" {
			name = "no Codex marker"
		}
		t.Run(name+"/general review", func(t *testing.T) {
			t.Parallel()
			f := held(t, c.marker)
			code, out, stderr := f.runDelegate(t, "--plan", f.plan, f.base+"..HEAD")
			if code != 4 {
				t.Fatalf("exit %d, want 4\n%s", code, stderr)
			}
			// Where Claude cannot review a Codex author's change, Codex is
			// tried in its place, rather than leave the review undone.
			fellBack := strings.Contains(stderr, "the claude review could not run here") &&
				strings.Contains(stderr, "codex reviews in its place")
			if fellBack != (c.first == "claude") {
				t.Errorf("fell back from claude to codex: %v, want %v\n%s", fellBack, c.first == "claude", stderr)
			}
			if len(out.NotRun) != 1 || out.NotRun[0]["reviewer"] != "codex" {
				t.Errorf("not run %v, want codex alone", out.NotRun)
			}
			noProviderCall(t, f, "calls", "prompt", "adversarial-reviewer-runs")
		})
		t.Run(name+"/design question", func(t *testing.T) {
			t.Parallel()
			f := held(t, c.marker)
			code, _, stderr := f.askCodex(t, "--question", ".git/question.md", "code.txt")
			if want := "the " + c.first + " reviewer cannot answer here"; code != 4 || !strings.Contains(stderr, want) {
				t.Errorf("exit %d, want 4 and %q\n%s", code, want, stderr)
			}
			noProviderCall(t, f, "calls", "prompt", "adversarial-reviewer-runs")
		})
	}
}
