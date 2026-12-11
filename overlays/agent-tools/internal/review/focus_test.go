package review

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// TestFocusContracts holds each focus's contract to where the package's
// Nix passthru.focusPrompts.ROUTE builds it for the ROUTE-reviewer agent:
// the general contract split at its one "## Checks" line, then ROUTE.md;
// and each focus's reviewer type to that agent.
func TestFocusContracts(t *testing.T) {
	t.Parallel()
	const heading = "\n## Checks\n"
	if n := strings.Count(Contract, heading); n != 1 {
		t.Fatalf("reviewer.md has %d %q lines; the Nix split needs one", n, strings.TrimSpace(heading))
	}
	for route, f := range focuses {
		checks, err := os.ReadFile(route + ".md")
		if err != nil {
			t.Fatalf("the %s focus has no %s.md, which the Nix split reads: %v", route, route, err)
		}
		if got, want := f.contract(), Contract[:strings.Index(Contract, heading)+1]+string(checks); got != want {
			t.Errorf("the %s focus's contract is not the general contract up to %q and then %s.md, as the Nix split builds it",
				route, strings.TrimSpace(heading), route)
		}
		if ty := reviewerTypes[route]; !ty.claude || ty.agent != route+"-reviewer" {
			t.Errorf("the %s type runs %+v, not Claude Code's %s-reviewer agent", route, ty, route)
		}
	}
}

// TestSecurityChecklistInBandSignaling holds the security checklist to a
// category for control values that share a type with data, and the reply
// schema to requiring it as checked.
func TestSecurityChecklistInBandSignaling(t *testing.T) {
	const category = "in-band-signaling"
	if !slices.Contains(Categories, category) {
		t.Fatalf("the security checklist has no %s category: %v", category, Categories)
	}
	if !strings.Contains(string(focuses["security"].schema()), `"`+category+`"`) {
		t.Errorf("the security reply schema does not require %s as checked", category)
	}
}

// Where a focused review cannot run headless, delegate names the agent
// type to start on the prompt it prints.
func TestFocusAgentNamed(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"security", "perf"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			f := setUpFake(t, true)
			f.config(t, map[string]any{})
			code, _, stderr := f.runDelegate(t, "--reviewer", route, "--plan", f.plan, f.base+"..HEAD")
			if code != 4 || !strings.Contains(stderr, "start a new `"+route+"-reviewer` sub-agent on what `agent-review --print-prompt "+
				"--reviewer "+route) {
				t.Errorf("exit %d\n%s", code, stderr)
			}
		})
	}

	// Codex has no agent type a reviewer is held to reading by, so a
	// Codex caller is told to start a default one told to only read.
	t.Run("codex caller", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, true)
		f.config(t, map[string]any{})
		f.setenv("CODEX_THREAD_ID", "thread")
		code, _, stderr := f.runDelegate(t, "--reviewer", "security", "--plan", f.plan, f.base+"..HEAD")
		if code != 4 || !strings.Contains(stderr, "start a default `spawn_agent` whose task says it only reads, on what "+
			"`agent-review --print-prompt --reviewer security") || strings.Contains(stderr, "security-reviewer") {
			t.Errorf("exit %d\n%s", code, stderr)
		}
	})
}

// The perf reply names every category of its checklist as checked, which
// includes the plan's budgets.
func TestPerfChecklist(t *testing.T) {
	t.Parallel()
	f, ok := focuses["perf"]
	if !ok {
		t.Fatal("no perf focus")
	}
	if !slices.Contains(f.categories, "budgets") {
		t.Errorf("the perf checklist has no budgets category: %v", f.categories)
	}
	for _, kind := range []string{"costlier", "unmeasured"} {
		if !strings.Contains(string(f.schema()), `"`+kind+`"`) {
			t.Errorf("the perf reply schema takes no %s finding", kind)
		}
	}
}

func refused(t *testing.T, what string, code int, stderr string) {
	t.Helper()
	reason := strings.TrimPrefix(strings.TrimSpace(stderr), "agent-review: refused: ")
	if code != 2 || !refusal.SaysInstead(reason) {
		t.Errorf("%s: exit %d, %q", what, code, stderr)
	}
}

// securityPrompt holds prompt to the general rules and the security
// checklist, with every category, in place of the general checks.
func securityPrompt(t *testing.T, prompt string) {
	t.Helper()
	general := Contract[strings.Index(Contract, "## Checks"):]
	if !strings.HasPrefix(prompt, Contract[:strings.Index(Contract, "## Checks")]) || strings.Contains(prompt, general[:200]) ||
		!strings.Contains(prompt, "## Checklist") {
		t.Errorf("the prompt is not the rules and the security checklist:\n%s", prompt)
	}
	for _, c := range Categories {
		if !strings.Contains(prompt, "`"+c+"`") {
			t.Errorf("the prompt lacks the category %s", c)
		}
	}
}

// What the tests printed, and the items and earlier findings,
// which carry CI logs and threads, reach the reviewer with known secret
// shapes taken out.
func TestRedCheckRedacted(t *testing.T) {
	t.Parallel()
	text := prompt(inputs{r: &span{given: "a..b", base: "a", tip: "b"}, goal: "g",
		redCheck: `{"output": "AWS_SECRET_KEY=hunter2 and AKIA` + strings.Repeat("Q", 16) + `"}`,
		items:    "CI log: Authorization: Bearer itemsecret1",
		prior:    "1. the log printed password: priorsecret2"})
	for _, secret := range []string{"hunter2", "QQQQQQQQ", "itemsecret1", "priorsecret2"} {
		if strings.Contains(text, secret) {
			t.Errorf("prompt keeps %s:\n%s", secret, text)
		}
	}
	if !strings.Contains(text, "CI log: Authorization: [REDACTED]") || !strings.Contains(text, "the log printed password: [REDACTED]") {
		t.Errorf("prompt:\n%s", text)
	}
}

// --print-prompt --reviewer security prints the security review's prompt,
// the contract a security-reviewer agent works to.
func TestFocusPrompt(t *testing.T) {
	t.Parallel()
	f := setUpFake(t, false)
	var stdout, stderr strings.Builder
	if code := Main(f.ctx(t), []string{"--print-prompt", "--reviewer", "security", "--plan", f.plan, f.base + "..HEAD"},
		nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr.String())
	}
	securityPrompt(t, stdout.String())
}
