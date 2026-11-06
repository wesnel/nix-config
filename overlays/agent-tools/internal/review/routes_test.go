package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/routes"
)

// routedFixture is setUp's repository with origin/main at its first
// commit, as github.com/o/r, a commit running a program above the change,
// which it returns, and settings as its agent settings.
func routedFixture(t *testing.T, settings string) (*fixture, string) {
	t.Helper()
	f := setUp(t, true)
	run(t, f.repo, "git", "update-ref", "refs/remotes/origin/main", f.base)
	os.WriteFile(filepath.Join(f.repo, "run.go"), []byte("package main\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n"), 0o644)
	run(t, f.repo, "git", "add", "run.go")
	run(t, f.repo, "git", "commit", "-q", "-m", "Run a helper")
	exec := run(t, f.repo, "git", "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(f.repo, "later.txt"), []byte("later\n"), 0o644)
	run(t, f.repo, "git", "add", "later.txt")
	run(t, f.repo, "git", "commit", "-q", "-m", "Add a later note")
	writeSettings(t, f, settings)
	return f, exec
}

// Paid model providers are faked by routedFixture; Git and dispatch are real.
func TestDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"default", nil, []string{"codex"}},
		{"security", []string{"--reviewer", "security"}, []string{"security"}},
		{"guide", []string{"--reviewer", "guide"}, []string{"guide"}},
		{"combined", []string{"--reviewer", "codex", "--reviewer", "security", "--reviewer", "guide"}, []string{"codex", "security", "guide"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _ := routedFixture(t, `{}`)
			f.setenv("FAKE_CODEX", "none")
			args := append(slices.Clone(tc.args), "--plan", f.plan, "HEAD~1..HEAD")
			code, out, stderr := f.runDelegate(t, args...)
			var got []string
			for _, review := range out.Reviews {
				got = append(got, review.Reviewer)
			}
			if code != 0 || !slices.Equal(got, tc.want) || len(out.NotRun) != 0 {
				t.Fatalf("exit %d, reviewers %v, want %v; not run %v\n%s", code, got, tc.want, out.NotRun, stderr)
			}
			if tc.name == "default" && !strings.Contains(stderr, "--reviewer security") {
				t.Errorf("security candidate lost: %s", stderr)
			}
		})
	}
}

func TestRouting(t *testing.T) {
	t.Parallel()
	t.Run("scan and reviewer", func(t *testing.T) {
		t.Parallel()
		f, exec := routedFixture(t, `{}`)
		f.setenv("FAKE_CODEX", "routed")
		// BASE above the commit that runs a program.
		code, run_, stderr := f.runDelegate(t, "--plan", f.plan, "HEAD~1..HEAD")
		out := run_.review("codex")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		head := run(t, f.repo, "git", "rev-parse", "HEAD")
		if len(out.Routes) != 1 || out.Routes[0].Route != "security" ||
			!slices.Equal(out.Routes[0].Commits, []string{exec, head}) || len(out.Routes[0].Why) != 2 {
			t.Errorf("routes %+v, want security for %s (the scan) and %s (the reviewer's paths)", out.Routes, exec, head)
		}
		if len(run_.Reviews) != 1 || run_.review("security").Reviewer != "" || !strings.Contains(stderr, "candidate security review") {
			t.Errorf("security must be a candidate, not an automatic review: %+v\n%s", run_, stderr)
		}
		if !strings.Contains(stderr, `"style"`) {
			t.Errorf("stderr does not report the unknown route: %s", stderr)
		}
	})

	t.Run("named only by the reviewer", func(t *testing.T) {
		t.Parallel()
		f, _ := routedFixture(t, `{}`)
		f.setenv("FAKE_CODEX", "routed")
		run(t, f.repo, "git", "update-ref", "refs/remotes/origin/main", "HEAD~1")
		code, run_, stderr := f.runDelegate(t, "--plan", f.plan, "HEAD~1..HEAD")
		if code != 0 || len(run_.Reviews) != 1 || run_.review("security").Reviewer != "" ||
			!strings.Contains(stderr, "run `agent-review --reviewer security --plan "+f.plan+" HEAD~1..HEAD`") {
			t.Errorf("exit %d, %+v\n%s", code, run_, stderr)
		}
	})

	t.Run("operator rules", func(t *testing.T) {
		t.Parallel()
		f, exec := routedFixture(t, `{"routes": [{"route": "security", "paths": ["code.txt"], "why": "the code"}]}`)
		f.setenv("FAKE_CODEX", "none")
		grow := run(t, f.repo, "git", "rev-parse", f.tip)
		code, out, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD")
		if code != 0 || len(out.Routes) != 1 || !slices.Equal(out.Routes[0].Commits, []string{grow, exec}) {
			t.Errorf("exit %d, routes %+v\n%s", code, out.Routes, stderr)
		}
	})

	t.Run("nothing to route", func(t *testing.T) {
		t.Parallel()
		f, _ := routedFixture(t, `{}`)
		f.setenv("FAKE_CODEX", "none")
		run(t, f.repo, "git", "update-ref", "refs/remotes/origin/main", "HEAD~1")
		code, out, stderr := f.freshReview(t, "--plan", f.plan, "HEAD~1..HEAD")
		if code != 0 || len(out.Routes) != 0 || strings.Contains(stderr, "security") {
			t.Errorf("exit %d, routes %+v\n%s", code, out.Routes, stderr)
		}
	})

	// Settings the review cannot use refuse it, saying what to fix, rather
	// than leave out the test settings beside them.
	t.Run("a broken rule", func(t *testing.T) {
		t.Parallel()
		f, _ := routedFixture(t, `{"suites": [{"name": "go", "test": "go test ./...", "testFiles": ["*_test.go"]}], "routes": [{"route": "security", "why": "nothing"}]}`)
		f.setenv("FAKE_CODEX", "none")
		for _, args := range [][]string{{"--print-prompt"}, nil} {
			var stdout, stderr strings.Builder
			code := Main(f.ctx(t), append(args, "--plan", f.plan, "HEAD~1..HEAD"), nil, &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), "refused") || !strings.Contains(stderr.String(), "fix the rule") ||
				strings.Contains(stdout.String(), "no test settings") {
				t.Errorf("%v: exit %d\n%s\n%s", args, code, stdout.String(), stderr.String())
			}
		}
	})
}

// The reply's routes are held to the routes a focused review exists for.
func TestSchemaRoutes(t *testing.T) {
	t.Parallel()
	var schema struct {
		Required   []string `json:"required"`
		Properties struct {
			Routes struct {
				Items struct {
					Properties struct {
						Route struct {
							Enum []string `json:"enum"`
						} `json:"route"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"routes"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(schema.Required, "routes") || !slices.Equal(schema.Properties.Routes.Items.Properties.Route.Enum, routes.Known) {
		t.Errorf("schema %+v, want routes required, of %v", schema, routes.Known)
	}
	if !strings.Contains(Contract, "## Routes") || !strings.Contains(Contract, `"routes": [`) {
		t.Error("the contract does not ask for routes")
	}
}

// A changed file that holds tests beside its code is named in the prompt,
// for the reviewer to judge its tests.
func TestSharedFilePrompt(t *testing.T) {
	t.Parallel()
	f := setUp(t, false)
	os.WriteFile(filepath.Join(f.repo, "lib.rs"), []byte("fn f() {}\n#[cfg(test)]\nmod tests {}\n"), 0o644)
	run(t, f.repo, "git", "add", "lib.rs")
	run(t, f.repo, "git", "commit", "-q", "-m", "Add lib")
	var stdout, stderr strings.Builder
	if code := Main(f.ctx(t), []string{"--print-prompt", "--plan", f.plan, f.base + "..HEAD"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "shared-file") || !strings.Contains(stdout.String(), "- lib.rs\n") {
		t.Errorf("the prompt does not name the shared file:\n%s", stdout.String())
	}
}
