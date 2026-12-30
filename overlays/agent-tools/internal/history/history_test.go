package history

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/plans"
)

func TestFold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, message string
		kind          Kind
		target        string
	}{
		{"plain subject", "A first", Kept, ""},
		{"prefix without a space", "fixup!A first", Kept, ""},
		{"fixup", "fixup! A first\n\nbody", Fixup, "A first"},
		{"amend", "amend! A first\n\nA new", Amend, "A first"},
		{"squash", "squash! A first", Squash, "A first"},
		{"fixup of a fixup", "fixup! fixup! A first", Fixup, "A first"},
		{"fixup of an amend", "fixup! amend! A first\n\nbody", Fixup, "A first"},
		{"squash of a fixup", "squash! fixup! A first", Squash, "A first"},
		{"amend of a squash of a fixup", "amend! squash! fixup! A first", Amend, "A first"},
		{"prefix inside the subject", "A first mentions fixup! itself", Kept, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if kind, target := Fold(c.message); kind != c.kind || target != c.target {
				t.Errorf("Fold(%q) = %v %q, want %v %q", c.message, kind, target, c.kind, c.target)
			}
		})
	}
}

func TestBody(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, message, want string
	}{
		{"subject alone", "fixup! A first", ""},
		{"a trailer", "fixup! A first\n\nReview-Finding: 1.F1\n", ""},
		{"a trailer with no space after its colon", "fixup! A first\n\nReview-Finding:1.F1", ""},
		{"a trailer with a continuation line", "fixup! A first\n\nReview-Thread: https://example.com/a\n  /b\nReview-Round: 2", ""},
		{"a trailer with a space before its colon", "fixup! A first\n\nReview-Finding :1.F1", ""},
		{"a body that starts with a URL", "fixup! A first\n\nhttps://example.com/design says why.", "https://example.com/design says why."},
		{"a body and trailers", "fixup! A first\n\nSay why.\n\nReview-Finding: 1.F1", "Say why."},
		{"a body alone", "fixup! A first\n\nSay why.\nAnd where.", "Say why.\nAnd where."},
		{"a body whose last paragraph is prose", "fixup! A first\n\nSay why.\n\nStart at next.go.", "Say why.\n\nStart at next.go."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := Body(c.message); got != c.want {
				t.Errorf("Body(%q) = %q, want %q", c.message, got, c.want)
			}
		})
	}
}

func TestLintMessage(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 73)
	for _, c := range []struct{ name, message, want string }{
		{"subject only", "Add the run loop", ""},
		{"subject and body", "Add the run loop\n\nIt runs.", ""},
		{"72 characters of two bytes each", strings.Repeat("é", 72), ""},
		{"73 characters", long, "subject is 73 characters, over 72"},
		{"73 characters with a type prefix", "feat(loop): " + strings.Repeat("x", 61), "subject is 73 characters, over 72"},
		{"trailing period", "Add the run loop.", "subject ends with a period"},
		{"Co-Authored-By trailer", "Add x\n\nWhy.\n\nCo-Authored-By: C <c@e>", `"Co-Authored-By: C <c@e>" is attribution`},
		{"generated-with line", "Add x\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", "is attribution"},
		{"Claude session link", "Add x\n\nhttps://claude.ai/code/session_01ab", "is attribution"},
		{"Codex task link", "Add x\n\nhttps://chatgpt.com/codex/tasks/task_e_1", "is attribution"},
		{"Signed-off-by trailer", "Add x\n\nSigned-off-by: T <t@e>", ""},
		{"generated in prose", "Add x\n\nThe table is generated with go generate.", ""},
		{"long fixup subject", "fixup! " + long, ""},
		{"fixup with Review trailers", "fixup! A\n\nReview-Thread: x\nReview-Finding: y", ""},
		{"fixup with another trailer", "fixup! A\n\nReview-Thread: x\nSigned-off-by: T <t@e>", `trailer "Signed-off-by" is not a Review-* trailer`},
		{"fixup with attribution", "fixup! A\n\nCo-authored-by: C <c@e>", "is attribution"},
		{"long amend body", "amend! A\n\n" + long, ""},
		{"a thread's short key", "Resolve symlinks first\n\nThe symlinked ~/.local case (tZ1Cm) predates it.",
			`names "tZ1Cm" (a review thread's short key), which mean nothing to a reader who has never seen the harness`},
		{"a plan's ID", "Keep the flag\n\nAs D188 settled.", `"D188" (a plan's ID)`},
		{"a scratch path", "Add x\n\nThe notes are in /tmp/claude-501/s/notes.md.", `"/tmp/claude-501/s/notes.md" (a local path)`},
		{"a fixup's Review trailers", "fixup! A\n\nReview-Thread: https://github.com/o/r/pull/1#discussion_r2\nReview-Round: 3\nReview-Finding: 2.Q12", ""},
		{"a fixup's body", "fixup! A\n\nFor D188.\n\nReview-Round: 3", `"D188"`},
		{"commits, tickets and code", "Resolve symlinks first\n\nAfter 1a2b3c4, `filepath.EvalSymlinks` runs first (AGENT-1191).", ""},
		{"a step in the closing trailer", "Add x\n\nWhy.\n\nPlan-Step: S2", ""},
		{"a part's step in the closing trailer", "Add x\n\nWhy.\n\nPlan-Step: P1.S2, S3", ""},
		{"closing trailers in any case of the key", "Add x\n\nPlan-Step: S2\nplan-step: P1.S2 P2.S1", ""},
		{"an amend's closing trailer", "amend! A\n\nA\n\nWhy.\n\nPlan-Step: P1.S2", ""},
		{"a plan's ID beside the trailer", "Add x\n\nAs D188 settled.\n\nPlan-Step: P1.S2", `"D188" (a plan's ID)`},
		{"a trailer holding more than steps", "Add x\n\nPlan-Step: P1.S2 as D188 settled", `"D188"`},
		{"a trailer above the closing paragraph", "Add x\n\nPlan-Step: P1.S2\n\nIt runs.", `"P1.S2" (a plan's ID)`},
		{"a step line ending a paragraph of prose", "Add x\n\nOrdinary prose.\nPlan-Step: P1.S2", `"P1.S2" (a plan's ID)`},
		{"a step line directly under the subject", "Add x\nPlan-Step: P1.S2", `"P1.S2" (a plan's ID)`},
		{"a step trailer below another trailer", "Add x\n\nSigned-off-by: T <t@e>\nPlan-Step: P1.S2", ""},
		{"fixup with a step trailer", "fixup! A\n\nPlan-Step: S2", `trailer "Plan-Step" is not a Review-* trailer`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := strings.Join(LintMessage(outsideRepository(t), c.message), "; ")
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("LintMessage(%q) = %q, want %q", c.message, got, c.want)
			}
		})
	}
	t.Run("a step of the session's plan", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		c := plans.Config{Dir: filepath.Join(home, "agents"), Host: "box"}
		config := filepath.Join(home, "config.json")
		if err := os.WriteFile(config, []byte(`{"plans":{"dir":"`+c.Dir+`","host":"box"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := env.With(outsideRepository(t), env.New(t.TempDir(), "HOME="+home, "AGENT_TOOLS_CONFIG="+config, "CLAUDE_CODE_SESSION_ID=lint"))
		now := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
		made, err := c.New(ctx, plans.NewOptions{Title: "Add the loop", Slug: "loop", Sessions: []string{"claude:lint"}, Harness: "claude"}, now)
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		for range 10 {
			if _, err := p.AddEntry(plans.EntryOptions{Section: "Steps", Title: "Tag it"}, now); err != nil {
				t.Fatal(err)
			}
		}
		// The plan is found: its tenth step is refused in prose.
		if got := strings.Join(LintMessage(ctx, "Add x\n\nS10 is next."), "; "); !strings.Contains(got, `"S10" (a plan's ID)`) {
			t.Errorf("LintMessage with S10 in the body = %q, want S10 named as a plan's ID", got)
		}
		if got := LintMessage(ctx, "Add x\n\nWhy.\n\nPlan-Step: S9 S10"); got != nil {
			t.Errorf("LintMessage with S10 in the closing trailer = %q, want none", got)
		}
	})
}

// gitReads is what git 2.56's interpret-trailers --parse --no-divider printed
// for each message the lint sends it from these tests, observed outside the
// tests: gitenv bans git in them. The lint sends a message with each line
// shaped like a step trailer holding a value that names the line.
var gitReads = map[string]string{
	"Add x\nPlan-Step: step-line-1":                                                           "",
	"Add x\n\nAs D188 settled.\n\nPlan-Step: step-line-4":                                     "Plan-Step: step-line-4\n",
	"Add x\n\nOrdinary prose.\n  \nPlan-Step: step-line-4":                                    "Plan-Step: step-line-4\n",
	"Add x\n\nOrdinary prose.\nPlan-Step: step-line-3":                                        "",
	"Add x\n\nOrdinary prose.\nSigned-off-by: T <t@e>\nPlan-Step: step-line-4":                "Signed-off-by: T <t@e>\nPlan-Step: step-line-4\n",
	"Add x\n\nPlan-Step: step-line-2":                                                         "Plan-Step: step-line-2\n",
	"Add x\n\nPlan-Step: step-line-2\n P1.S3":                                                 "Plan-Step: step-line-2 P1.S3\n",
	"Add x\n\nPlan-Step: step-line-2\n \nPlan-Step: step-line-4":                              "Plan-Step: step-line-4\n",
	"Add x\n\nPlan-Step: step-line-2\n \nRefs: abc":                                           "Refs: abc\n",
	"Add x\n\nPlan-Step: step-line-2\n# note":                                                 "Plan-Step: step-line-2\n",
	"Add x\n\nPlan-Step: step-line-2\n\n# note\n":                                             "Plan-Step: step-line-2\n",
	"Add x\n\nPlan-Step: step-line-2\n\nIt runs.":                                             "",
	"Add x\n\nPlan-Step: step-line-2\nplan-step: step-line-3":                                 "Plan-Step: step-line-2\nplan-step: step-line-3\n",
	"Add x\n\nPlan-Step: xstep-line-2\n\nPlan-Step: step-line-2":                              "Plan-Step: step-line-2\n",
	"Add x\n\nRefs_x: abc\nPlan-Step: step-line-3":                                            "",
	"Add x\n\nSigned-off-by: T <t@e>\nPlan-Step: step-line-3":                                 "Signed-off-by: T <t@e>\nPlan-Step: step-line-3\n",
	"Add x\n\nWhy.\n\n" + scissors + "\n\nPlan-Step: step-line-6":                             "",
	"Add x\n\nWhy.\n\nPlan-Step: step-line-4":                                                 "Plan-Step: step-line-4\n",
	"Add x\n\n```\n\nPlan-Step: step-line-4\n" + scissors + "\n```\n\nPlan-Step: step-line-8": "Plan-Step: step-line-4\n",
	"amend! A\n\nA\n\nWhy.\n\nPlan-Step: step-line-6":                                         "Plan-Step: step-line-6\n",
}

// scissors is the line git cuts a message at when it reads trailers.
const scissors = "# ------------------------ >8 ------------------------"

// TestStepTrailersAsGitReads holds the lint to git's reading of a message:
// it leaves a step line alone only where git reads that line as a trailer,
// which is where the commit hook logs it.
func TestStepTrailersAsGitReads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, message string
		exempt        bool
	}{
		{"a closing paragraph of its own", "Add x\n\nWhy.\n\nPlan-Step: P1.S2", true},
		{"the paragraph under the subject's", "Add x\n\nPlan-Step: P1.S2", true},
		{"below another trailer", "Add x\n\nSigned-off-by: T <t@e>\nPlan-Step: P1.S2", true},
		{"directly under the subject", "Add x\nPlan-Step: P1.S2", false},
		{"ending a paragraph of prose", "Add x\n\nOrdinary prose.\nPlan-Step: P1.S2", false},
		{"above the closing paragraph", "Add x\n\nPlan-Step: P1.S2\n\nIt runs.", false},
		{"beside a key git does not take", "Add x\n\nRefs_x: abc\nPlan-Step: P1.S2", false},
		{"indented under the subject's paragraph", "Add x\n\n Plan-Step: P1.S2", false},
		{"above a line of spaces and another trailer", "Add x\n\nPlan-Step: P1.S2\n \nRefs: abc", false},
		{"above a line of spaces and a step line git reads", "Add x\n\nPlan-Step: P1.S2\n \nPlan-Step: P1.S3", false},
		{"below a scissors line", "Add x\n\nWhy.\n\n" + scissors + "\n\nPlan-Step: P1.S2", false},
		{"below prose and another trailer", "Add x\n\nOrdinary prose.\nSigned-off-by: T <t@e>\nPlan-Step: P1.S2", true},
		{"below a line of spaces", "Add x\n\nOrdinary prose.\n  \nPlan-Step: P1.S2", true},
		{"above a comment line", "Add x\n\nPlan-Step: P1.S2\n# note", true},
		{"above a closing paragraph of comments", "Add x\n\nPlan-Step: P1.S2\n\n# note\n", true},
		{"below a scissors line with its copy fenced above", "Add x\n\n```\n\nPlan-Step: P1.S2\n" + scissors + "\n```\n\nPlan-Step: P1.S2", false},
		{"above a trailer holding the value the lint would give its line", "Add x\n\nPlan-Step: P1.S2\n\nPlan-Step: step-line-2", false},
		// Git reads these too; the lint refuses them.
		{"a space before the colon", "Add x\n\nPlan-Step : P1.S2", false},
		{"a continuation line naming a step", "Add x\n\nPlan-Step: P1.S2\n P1.S3", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			problems := strings.Join(LintMessage(outsideRepository(t), c.message), "; ")
			if exempt := problems == ""; exempt != c.exempt {
				t.Errorf("LintMessage(%q) finds nothing: %t, want %t (%q)", c.message, exempt, c.exempt, problems)
			}
		})
	}
	t.Run("a git that fails", func(t *testing.T) {
		t.Parallel()
		ctx := git.Fake(t.Context(), func(string, []string, []byte, []string) ([]byte, string, int) {
			return []byte("Plan-Step: step-line-2\n"), "fatal: unusable\n", 128
		})
		if got := strings.Join(LintMessage(ctx, "Add x\n\nPlan-Step: P1.S2"), "; "); !strings.Contains(got, `"P1.S2" (a plan's ID)`) {
			t.Errorf("LintMessage = %q, want the step ID refused", got)
		}
	})
}

// outsideRepository is a context whose git answers as outside any
// repository, wherever -C aims it: the harness's own repository is
// publictext's to test. It reads a message's trailers as gitReads says.
func outsideRepository(t *testing.T) context.Context {
	t.Helper()
	return git.Fake(t.Context(), func(_ string, _ []string, stdin []byte, args []string) ([]byte, string, int) {
		if len(args) > 2 && args[0] == "-C" {
			args = args[2:]
		}
		switch strings.Join(args, " ") {
		case "interpret-trailers --parse --no-divider":
			reads, ok := gitReads[string(stdin)]
			if !ok {
				t.Errorf("gitReads holds no reading of %q", stdin)
			}
			return []byte(reads), "", 0
		case "rev-parse --show-toplevel":
		default:
			t.Errorf("git %q has no answer", args)
		}
		return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
	})
}

// squashCommit is a commit of a history TestSquashed folds; an empty
// author is "T <t@e>".
type squashCommit struct{ message, author string }

// squashHistories are the branches TestSquashed folds, each on a base
// commit "base" on main.
var squashHistories = func() map[string][]squashCommit {
	type commit = squashCommit
	orig := "Orig <o@e>"
	return map[string][]commit{
		"fixup":             {{"A1\n\nA body", orig}, {"fixup! A1\n\ndropped", ""}},
		"reword":            {{"A1\n\nA body\n\nCo-Authored-By: X <x@e>", orig}, {"amend! A1\n\nA1\n\nA body", ""}},
		"amend new subject": {{"A1\n\nA body", orig}, {"B1", ""}, {"amend! A1\n\nA renamed\n\nnew body", ""}},
		"squash":            {{"A1\n\nA body", orig}, {"squash! A1\n\nmore", ""}},
		"squash no body":    {{"A1\n\nA body", orig}, {"squash! A1", ""}},
		"amend then amend":  {{"A1", orig}, {"amend! A1\n\nFirst", ""}, {"amend! A1\n\nSecond", ""}},
		"squash then amend": {{"A1\n\nA body", orig}, {"squash! A1\n\nsq", ""}, {"amend! A1\n\nAm", ""}},
		"amend then squash": {{"A1\n\nA body", orig}, {"amend! A1\n\nAm", ""}, {"squash! A1\n\nsq", ""}},
		"squash then fixup": {{"A1\n\nA body", orig}, {"squash! A1\n\nsq", ""}, {"fixup! A1\n\ndropped", ""}},
		"nested":            {{"A1\n\nA body", orig}, {"fixup! amend! A1\n\ndropped", ""}, {"squash! fixup! A1\n\nsq", ""}},
		"two targets":       {{"A1", orig}, {"B1", orig}, {"amend! B1\n\nB2", ""}, {"squash! A1\n\nsq", ""}},
		"same subject":      {{"X\n\nfirst", orig}, {"X\n\nsecond", ""}, {"amend! X\n\nX new", ""}},
		"no target":         {{"A1", orig}, {"squash! gone\n\nsq", ""}},
	}
}()

// squashLogs is, for each of squashHistories, Log's command over main..HEAD
// after git 2.56.0's `git rebase -i --autosquash --force-rebase main` with
// NoEditor: the commits git's own autosquash left.
var squashLogs = map[string]string{
	"amend new subject": "A renamed\n\nnew body\n\x00Orig <o@e>\x01\nB1\n\x00T <t@e>\x01\n",
	"amend then amend":  "Second\n\x00Orig <o@e>\x01\n",
	"amend then squash": "Am\n\nsq\n\x00Orig <o@e>\x01\n",
	"fixup":             "A1\n\nA body\n\x00Orig <o@e>\x01\n",
	"nested":            "A1\n\nA body\n\nsq\n\x00Orig <o@e>\x01\n",
	"no target":         "A1\n\x00Orig <o@e>\x01\nsquash! gone\n\nsq\n\x00T <t@e>\x01\n",
	"reword":            "A1\n\nA body\n\x00Orig <o@e>\x01\n",
	"same subject":      "X new\n\x00Orig <o@e>\x01\nX\n\nsecond\n\x00T <t@e>\x01\n",
	"squash":            "A1\n\nA body\n\nmore\n\x00Orig <o@e>\x01\n",
	"squash no body":    "A1\n\nA body\n\x00Orig <o@e>\x01\n",
	"squash then amend": "A1\n\nA body\n\nsq\n\nAm\n\x00Orig <o@e>\x01\n",
	"squash then fixup": "A1\n\nA body\n\nsq\n\x00Orig <o@e>\x01\n",
	"two targets":       "A1\n\nsq\n\x00Orig <o@e>\x01\nB2\n\x00Orig <o@e>\x01\n",
}

// TestNoEditor checks NoEditor keeps both of a rebase's editors from running
// where the operator's environment names one that fails. git answers as
// 2.56.0 does: the todo list goes to GIT_SEQUENCE_EDITOR, else GIT_EDITOR,
// and a squash!'s message to GIT_EDITOR, the last value of each winning.
func TestNoEditor(t *testing.T) {
	t.Parallel()
	ctx := git.Fake(t.Context(), func(_ string, environ []string, _ []byte, args []string) ([]byte, string, int) {
		if strings.Join(args, " ") != "rebase -i --autosquash --force-rebase main" {
			t.Errorf("unexpected git %q", args)
			return nil, "", 128
		}
		last := map[string]string{}
		for _, kv := range environ {
			if name, value, ok := strings.Cut(kv, "="); ok {
				last[name] = value
			}
		}
		sequence, ok := last["GIT_SEQUENCE_EDITOR"]
		if !ok {
			sequence = last["GIT_EDITOR"]
		}
		for _, editor := range []string{sequence, last["GIT_EDITOR"]} {
			if editor != ":" {
				return nil, "error: there was a problem with the editor '" + editor + "'\n", 1
			}
		}
		return nil, "", 0
	})
	ctx = env.With(ctx, env.New(t.TempDir(), "GIT_EDITOR=false", "GIT_SEQUENCE_EDITOR=false"))
	if _, err := git.In(ctx).RunLong(NoEditor, "rebase", "-i", "--autosquash", "--force-rebase", "main"); err != nil {
		t.Errorf("rebase with NoEditor: %v", err)
	}
}

// TestSquashed checks Squashed predicts the commits git's own autosquash
// leaves of each history, messages and authors included, as Between reads
// them from git's log.
func TestSquashed(t *testing.T) {
	t.Parallel()
	for name, history := range squashHistories {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var commits []Commit
			for _, c := range history {
				author := c.author
				if author == "" {
					author = "T <t@e>"
				}
				commits = append(commits, Commit{Message: c.message, Author: author})
			}
			ctx := env.With(git.Fake(t.Context(), gittest.Script(t, gittest.Reply{
				Args:   []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", "main..HEAD"},
				Stdout: squashLogs[name],
			})), env.New(t.TempDir()))
			got, err := Between(ctx, "main", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			want := Squashed(commits)
			if len(got) != len(want) {
				t.Fatalf("git left %q, Squashed predicts %q", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("commit %d: git left %q, Squashed predicts %q", i, got[i], want[i])
				}
			}
		})
	}
}
