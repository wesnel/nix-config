package review

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// runAvailability runs `agent-review availability` with args, in f's Env.
func (f *fixture) runAvailability(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errs bytes.Buffer
	code := Main(f.ctx(t), append([]string{"availability"}, args...), strings.NewReader(""), &out, &errs)
	return code, out.String() + errs.String()
}

func noProviderCall(t *testing.T, f *fixture, files ...string) {
	t.Helper()
	for _, file := range files {
		if _, err := os.Stat(filepath.Join(f.log, file)); !os.IsNotExist(err) {
			t.Errorf("unavailable provider ran: %s, stat %v", file, err)
		}
	}
}

// Disabling a provider takes only a provider's name, and disables made at
// once each last.
func TestDisable(t *testing.T) {
	t.Parallel()
	t.Run("validate provider", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, true)
		if code, _ := f.runAvailability(t, "--disable", "../other"); code != 2 {
			t.Fatalf("invalid provider: %d", code)
		}
	})
	t.Run("concurrent disables preserve both providers", func(t *testing.T) {
		t.Parallel()
		f := askFiles(setUpFake(t, true))
		var wg sync.WaitGroup
		for _, p := range []string{"claude", "codex", "claude", "codex"} {
			wg.Go(func() {
				if code, out := f.runAvailability(t, "--disable", p); code != 0 {
					t.Errorf("disable %s: %d %s", p, code, out)
				}
			})
		}
		wg.Wait()
		for _, p := range []string{"claude", "codex"} {
			if code, _, errs := f.askCodex(t, "--reviewer", p, "--question", ".git/question.md", "code.txt"); code != 4 {
				t.Errorf("lost %s: %d %s", p, code, errs)
			}
		}
		noProviderCall(t, f, "calls", "adversarial-reviewer-runs")
	})
}

func TestFallbackPrompts(t *testing.T) {
	t.Parallel()
	f := askFiles(setUpFake(t, true))
	for _, p := range []string{"claude", "codex"} {
		if code, out := f.runAvailability(t, "--disable", p); code != 0 {
			t.Fatalf("disable: %d %s", code, out)
		}
	}
	code, prompt, errs := f.delegateCmd(t, "ask", "--print-prompt", "--question", ".git/question.md", "code.txt", "docs/design.md")
	if code != 0 || !strings.Contains(prompt, askContract) || !strings.Contains(prompt, "Two ways to add the flag.") || !strings.Contains(prompt, "a\nb\nc\n") {
		t.Fatalf("design fallback lacks contract or file snapshot: %d %s\n%s", code, errs, prompt)
	}
	code, prompt, errs = f.delegateCmd(t, "--print-prompt", "--reviewer", "diagram", "--plan", f.plan, f.base+"..HEAD")
	if strings.Contains(prompt, "Every citation has already been checked mechanically") || !strings.Contains(prompt, "Without mechanical results") {
		t.Error("fallback claims checks that it did not run instead of assigning them to the critic")
	}
	for _, want := range []string{drawContract, diagramChecks, `"diagrams"`, "separate fresh", "citation"} {
		if code != 0 || !strings.Contains(prompt, want) {
			t.Errorf("diagram fallback lacks %q: %d %s", want, code, errs)
		}
	}
	noProviderCall(t, f, "calls", "adversarial-reviewer-runs", "diagrammer-runs", "review-guide-runs")
}
