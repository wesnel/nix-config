package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/plans"
)

// fakeCodex stands in for `codex`: it accepts only the flags the real
// `codex exec --help` and `codex sandbox --help` list that delegate is
// meant to pass, records them one to a line and where it ran, records for
// each subcommand the CODEX_HOME it ran with, the files there, its login
// and where its login lock links to, copies the file $FAKE_CODEX_COPY names
// in its working directory, and replies as $FAKE_CODEX says. As the real
// one does, `codex login status` fails without CODEX_HOME/auth.json.
const fakeCodex = `#!/bin/sh
echo "$1" >> "$FAKE_CODEX_LOG/calls"
printf '%s' "$CODEX_HOME" > "$FAKE_CODEX_LOG/$1-home"
ls -A "$CODEX_HOME" > "$FAKE_CODEX_LOG/$1-home-files" 2>&1
cat "$CODEX_HOME/auth.json" > "$FAKE_CODEX_LOG/$1-auth" 2>/dev/null
readlink "$CODEX_HOME/auth.lock" > "$FAKE_CODEX_LOG/$1-lock" 2>/dev/null
if [ "$1" = login ] && [ "$2" = status ]; then
  if [ "$FAKE_CODEX" = unauthenticated ] || [ ! -e "$CODEX_HOME/auth.json" ]; then echo "Not logged in"; exit 1; fi
  echo "Logged in"; exit 0
fi
if [ "$1" = sandbox ]; then
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      -c|-P|--disable) printf '%s\n%s\n' "$1" "$2" >> "$FAKE_CODEX_LOG/sandbox-args"; shift 2 ;;
      -C) printf '%s\n%s\n' "$1" "$2" >> "$FAKE_CODEX_LOG/sandbox-args"; cd "$2" || exit 1; shift 2 ;;
      --) shift; break ;;
      *) echo "fake codex: unknown sandbox flag $1" >&2; exit 64 ;;
    esac
  done
  if [ "$FAKE_CODEX" = nosandbox ]; then echo "sandbox-exec: sandbox_apply: Operation not permitted" >&2; exit 71; fi
  exec "$@"
fi
if [ "$1" != exec ]; then echo "fake codex: unexpected $*" >&2; exit 64; fi
shift
wt= schema= out= stdin= json=
while [ $# -gt 0 ]; do
  case "$1" in
    -c|--disable) printf '%s\n%s\n' "$1" "$2" >> "$FAKE_CODEX_LOG/exec-args"; shift 2 ;;
    --ignore-user-config|--ignore-rules) echo "$1" >> "$FAKE_CODEX_LOG/exec-args"; shift ;;
    --ephemeral) shift ;;
    --json) json=1; shift ;;
    -C) wt=$2; shift 2 ;;
    --output-schema) schema=$2; shift 2 ;;
    -o) out=$2; shift 2 ;;
    -m) printf '%s\n%s\n' "$1" "$2" >> "$FAKE_CODEX_LOG/exec-args"; shift 2 ;;
    -) stdin=1; shift ;;
    *) echo "fake codex: unknown flag $1" >&2; exit 64 ;;
  esac
done
if [ -z "$wt" ] || [ ! -s "$schema" ] || [ -z "$out" ] || [ -z "$stdin" ]; then
  echo "fake codex: missing -C, --output-schema, -o or -" >&2; exit 64
fi
if [ -z "$json" ]; then
  printf 'OpenAI Codex v0\n--------\nworkdir: %s\nmodel: fake-model\nsandbox: read-only\n--------\n' "$wt" >&2
fi
cat > "$FAKE_CODEX_LOG/prompt"
cp "$schema" "$FAKE_CODEX_LOG/schema"
echo "$wt" > "$FAKE_CODEX_LOG/worktree"
printf '%s' "$GIT_DIR$GIT_WORK_TREE" > "$FAKE_CODEX_LOG/location"
printf '%s' "$PATH" > "$FAKE_CODEX_LOG/path"
git -C "$wt" rev-parse HEAD > "$FAKE_CODEX_LOG/head"
ls -A "$wt" > "$FAKE_CODEX_LOG/files"
if [ -n "$FAKE_CODEX_COPY" ]; then cp "$wt/$FAKE_CODEX_COPY" "$FAKE_CODEX_LOG/copy"; fi
mode=$FAKE_CODEX
if [ "$mode" = fault-once ]; then
  if [ -e "$FAKE_CODEX_LOG/faulted" ]; then mode=critique; else : > "$FAKE_CODEX_LOG/faulted"; mode=fault; fi
fi
case "$mode" in
  quota) echo '{"type":"turn.failed","error":{"message":"You’ve hit your usage limit. Try again later."}}'; exit 1 ;;
  ratelimit) echo '{"type":"turn.failed","error":{"message":"exceeded retry limit, last status: 429 Too Many Requests"}}'; exit 1 ;;
  quota-prose) echo '{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"You’ve hit your usage limit."}}'; echo "fake codex: model error" >&2; exit 1 ;;
  fail) echo "fake codex: model error" >&2; exit 1 ;;
  hang) exec sleep 60 ;;
  fork) echo $$ > "$FAKE_CODEX_LOG/group"; i=0; while [ $i -lt 300 ]; do sleep 30 > /dev/null 2>&1 & i=$((i+1)); if [ $i = 20 ]; then echo > "$FAKE_CODEX_LOG/started"; fi; done; wait ;;
  none) echo '{"findings": [], "unverified": [], "routes": []}' > "$out" ;;
  routed) echo '{"findings": [], "unverified": [], "routes": [{"route": "security", "why": "it reads a token", "paths": ["code.txt"]}, {"route": "style", "why": "x", "paths": []}]}' > "$out" ;;
  answer) echo '{"answer": "Extend the seam.", "unverified": ["the callers"]}' > "$out" ;;
  critique) echo '{"findings": [], "unverified": [], "checked": '"$FAKE_CHECKED"'}' > "$out" ;;
  fault) echo '{"findings": [{"id": "1", "path": "code.txt", "line": 2, "endLine": null, "kind": "untrue-doc", "claim": "c", "evidence": "e", "about": "N1", "reopens": null}], "unverified": [], "checked": '"$FAKE_CHECKED"'}' > "$out" ;;
  unsure) echo '{"findings": [], "unverified": ["E1: the call could not be traced"], "checked": '"$FAKE_CHECKED"'}' > "$out" ;;
  misfault) echo '{"findings": [{"id": "1", "path": "code.txt", "line": 2, "endLine": null, "kind": "bug", "claim": "c", "evidence": "e", "about": "N1", "reopens": null}], "unverified": [], "checked": '"$FAKE_CHECKED"'}' > "$out" ;;
  security) echo '{"findings": [{"id": "1", "path": "code.txt", "line": 2, "endLine": null, "kind": "vulnerability", "claim": "c", "evidence": "e", "about": null, "reopens": null}], "unverified": [], "checked": '"$FAKE_CHECKED"'}' > "$out" ;;
  *) cat > "$out" <<EOF
{"findings": [
 {"id": "1", "path": "$wt/code.txt", "line": 2, "endLine": 9, "kind": "bug", "claim": "c", "evidence": "e", "about": null, "reopens": null},
 {"id": "2", "path": "gone.txt", "line": 1, "endLine": null, "kind": "bug", "claim": "c", "evidence": "e", "about": null, "reopens": null},
 {"id": "3", "path": "code.txt", "line": 40, "endLine": null, "kind": "regression", "claim": "c", "evidence": "e", "about": "T1", "reopens": null},
 {"id": "4", "path": "code.txt", "line": 1, "endLine": null, "kind": "style", "claim": "c", "evidence": "e", "about": null, "reopens": null}
], "unverified": ["the tests need a network"], "routes": []}
EOF
  ;;
esac
`

// fakeClaude stands in for `claude`: for the agent --agent names, it
// records each run's arguments, NUL-separated, its environment, the commit
// and the files where it ran, and prints the result document
// $FAKE_CLAUDE_LOG/AGENT-out-N for its Nth run, else AGENT-out. Where
// $FAKE_CLAUDE_RANGE is set, it records git diff --stat of that range, and
// git's exit status, as AGENT-diff; while it runs, the file
// $FAKE_CLAUDE_DENY, where set, cannot be read, as the reviewer's sandbox
// denies a file.
const fakeClaude = `#!/bin/sh
log=$FAKE_CLAUDE_LOG
agent=
prev=
for a in "$@"; do
  if [ "$prev" = --agent ]; then agent=$a; fi
  prev=$a
done
[ -z "$FAKE_CLAUDE_DENY" ] || chmod 000 "$FAKE_CLAUDE_DENY"
n=$(( $(cat "$log/$agent-runs" 2>/dev/null || echo 0) + 1 ))
echo $n > "$log/$agent-runs"
printf '%s\0' "$@" > "$log/$agent-args-$n"
env > "$log/$agent-env-$n"
git rev-parse HEAD > "$log/$agent-head" 2>/dev/null
if [ -n "$FAKE_CLAUDE_RANGE" ]; then
  git diff --stat "$FAKE_CLAUDE_RANGE" > "$log/$agent-diff" 2>&1
  echo "exit $?" >> "$log/$agent-diff"
fi
[ -z "$FAKE_CLAUDE_DENY" ] || chmod 600 "$FAKE_CLAUDE_DENY"
ls -A > "$log/$agent-files"
if [ -f "$log/$agent-out-$n" ]; then cat "$log/$agent-out-$n"; else cat "$log/$agent-out"; fi
`

// claudeResult is a result document as `claude -p --output-format json`
// prints it: with structured output, where structured is not nil, and the
// final text result.
func claudeResult(structured any, result string) string {
	doc := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": result,
		"modelUsage": map[string]any{"claude-fake": map[string]any{}}}
	if structured != nil {
		doc["structured_output"] = structured
	}
	return string(must(json.Marshal(doc)))
}

// claudeSays has the fake claude print outs as agent, the Nth for its Nth
// run and the last for every run after.
func (f *fixture) claudeSays(t *testing.T, agent string, outs ...string) {
	t.Helper()
	for i, out := range outs {
		os.WriteFile(filepath.Join(f.log, fmt.Sprintf("%s-out-%d", agent, i+1)), []byte(out), 0o644)
	}
	os.WriteFile(filepath.Join(f.log, agent+"-out"), []byte(outs[len(outs)-1]), 0o644)
}

// securityReply is a security reply naming every category as checked,
// with findings.
func securityReply(findings ...map[string]any) map[string]any {
	if findings == nil {
		findings = []map[string]any{}
	}
	return map[string]any{"findings": findings, "unverified": []string{}, "checked": Categories}
}

// writeConfig writes agent-tools' config with the Claude Code module's
// delegate paths, and points the tools at it.
func (f *fixture) writeConfig(t *testing.T) {
	t.Helper()
	f.config(t, map[string]any{"delegate": map[string]any{"agents": "/store/review-agents.json",
		"settings": reviewerSettings(t), "commands": []string{"git", "go test"}}})
}

// reviewerSettingsJSON stands for reviewer-settings.json.
const reviewerSettingsJSON = `{"sandbox":{"enabled":true,"filesystem":{"denyRead":["/secret"]}},"permissions":{"deny":["Read(/secret)"]}}`

// reviewerSettings writes reviewerSettingsJSON to a file of t's and
// returns its path.
func reviewerSettings(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "reviewer-settings.json")
	if err := os.WriteFile(file, []byte(reviewerSettingsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// claudeRun is the arguments and environment the fake claude ran agent
// with on its nth run.
func (f *fixture) claudeRun(t *testing.T, agent string, n int) (args, environ []string) {
	t.Helper()
	args = strings.Split(strings.TrimSuffix(string(must(os.ReadFile(filepath.Join(f.log, fmt.Sprintf("%s-args-%d", agent, n))))), "\x00"), "\x00")
	environ = strings.Split(string(must(os.ReadFile(filepath.Join(f.log, fmt.Sprintf("%s-env-%d", agent, n))))), "\n")
	return args, environ
}

// flagValue is the argument after flag in args, and whether flag is there.
func flagValue(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

// config writes agent-tools' config as settings, with f's plans directory
// added, and points the tools at it.
func (f *fixture) config(t *testing.T, settings map[string]any) {
	t.Helper()
	settings["plans"] = f.plans
	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, must(json.Marshal(settings)), 0o644)
	f.setenv("AGENT_TOOLS_CONFIG", config)
}

// setenv sets name to value in f's Env.
func (f *fixture) setenv(name, value string) { f.env = f.env.Set(name + "=" + value) }

// ctx carries f's Env and seams, its GitHub where it has one, and its
// git's answers where it has them.
func (f *fixture) ctx(t *testing.T) context.Context {
	ctx := withSeams(env.With(t.Context(), f.env), f.seams)
	if f.api != "" {
		ctx = gh.WithAPI(ctx, f.api)
	}
	if f.git != nil {
		ctx = git.Fake(ctx, f.git)
	}
	return ctx
}

// withSeams carries s, where it is not nil, in ctx, for the code under
// test to use in place of production's.
func withSeams(ctx context.Context, s *seams) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, seamsKey{}, s)
}

// addPart adds part P1 to f's plan, its Goal "Add the third line alone.",
// and returns the part's file.
func (f *fixture) addPart(t *testing.T) string {
	t.Helper()
	p := must(f.plans.Open(f.plan))
	if _, err := p.AddEntry(plans.EntryOptions{Section: "Distribution", Title: "Third line", Repo: "o/r"},
		time.Now()); err != nil {
		t.Fatal(err)
	}
	created, err := f.plans.New(t.Context(), plans.NewOptions{Title: "Third line", Parent: f.plan, Part: "P1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.setGoal(t, "P1", "Add the third line alone.\nBuilds on: the first two lines.\nQualities: none moved.\nLikely next changes: none.")
	return created.File
}

// setGoal writes goal as the Goal of f's plan, or of its part.
func (f *fixture) setGoal(t *testing.T, part, goal string) {
	t.Helper()
	p := must(f.plans.Open(f.plan))
	if _, err := p.SetSection(part, "Goal", goal, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// writeSettings writes settings as the agent settings of f's clone.
func writeSettings(t *testing.T, f *fixture, settings string) {
	t.Helper()
	file := filepath.Join(f.common, "info", "agents.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	repo, log, base, tip string
	// common is the repository's git common directory, where its agent
	// settings are kept.
	common string
	// git answers the git ctx runs where it is set; where it is nil, ctx
	// runs git.
	git git.Answer
	// codexHome is the user's Codex home, CODEX_HOME, holding a login,
	// global instructions and a skill.
	codexHome string
	// plans is the test's plans directory, and plan the file of the plan
	// whose Goal is the review's goal statement.
	plans plans.Config
	plan  string
	// env is the environment delegate runs in: its directory the
	// repository, and its PATH the fakes'.
	env env.Env
	// seams are what delegate reaches GitHub, upstreams and the clock
	// through: production's unless a test stands in for one.
	seams *seams
	// api is the test's GitHub, where a test serves one, that ctx sends
	// gh's calls to.
	api string
}

// identity is the author and committer of the fixtures' commits.
var identity = []string{"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e"}

// newFixture is what setUpFake makes but the repository: an
// empty directory for it, a plan, records, a cache and a TMPDIR of the
// test's own, and a PATH whose only codex and claude are the fakes, if withCodex; the
// fake claude replies to a security review with no findings.
func newFixture(t *testing.T, withCodex bool) *fixture {
	t.Helper()
	f := &fixture{repo: t.TempDir(), log: t.TempDir(),
		plans: plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}, seams: productionSeams()}
	f.env = env.Process().In(f.repo).Set(append([]string{
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"PR_LOOP_SESSION=", "CODEX_SANDBOX=", "CODEX_THREAD_ID=", "FAKE_CODEX=", "FAKE_CODEX_COPY=", "CLAUDECODE=1",
		"XDG_STATE_HOME=" + t.TempDir(), "XDG_CACHE_HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
	}, identity...)...)
	f.writeConfig(t)
	// The plans directory is in no repository, as git would find.
	created, err := f.plans.New(git.Fake(t.Context(), outsideRepository), plans.NewOptions{Title: "Grow the code", Slug: "grow",
		Goal: "Grow the code to three lines."}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.plan = created.Plan
	f.codexHome = t.TempDir()
	for name, data := range map[string]string{"auth.json": `{"login":"the user's"}`,
		"AGENTS.md": "the user's instructions\n", "skills/s/SKILL.md": "the user's skill\n"} {
		os.MkdirAll(filepath.Dir(filepath.Join(f.codexHome, name)), 0o755)
		os.WriteFile(filepath.Join(f.codexHome, name), []byte(data), 0o600)
	}
	f.setenv("CODEX_HOME", f.codexHome)
	f.setenv("FAKE_CODEX_LOG", f.log)
	f.setenv("FAKE_CLAUDE_LOG", f.log)
	f.claudeSays(t, "security-reviewer", claudeResult(securityReply(), "Reviewed."))
	f.claudeSays(t, "review-guide", claudeResult(map[string]any{"chunks": []any{}, "unverified": []any{}}, "Walked."))

	bin := t.TempDir()
	if withCodex {
		os.WriteFile(filepath.Join(bin, "codex"), []byte(fakeCodex), 0o755)
		os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeClaude), 0o755)
	}
	path := []string{bin}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		_, codex := os.Stat(filepath.Join(dir, "codex"))
		_, claude := os.Stat(filepath.Join(dir, "claude"))
		if codex != nil && claude != nil {
			path = append(path, dir)
		}
	}
	f.setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
	return f
}

type output struct {
	Reviewer   string           `json:"reviewer"`
	Model      *string          `json:"model"`
	Range      string           `json:"range"`
	Tip        string           `json:"tip"`
	Findings   []map[string]any `json:"findings"`
	Dropped    []map[string]any `json:"dropped"`
	Unverified []string         `json:"unverified"`
	Focus      string           `json:"focus"`
	Upgrades   []map[string]any `json:"upgrades"`
	Routes     []struct {
		Route   string   `json:"route"`
		Why     []string `json:"why"`
		Commits []string `json:"commits"`
	} `json:"routes"`
}

// runOutput is what a review prints.
type runOutput struct {
	Source  string              `json:"source"`
	Range   string              `json:"range"`
	Tip     string              `json:"tip"`
	Record  string              `json:"record"`
	Reviews []output            `json:"reviews"`
	NotRun  []map[string]string `json:"notRun"`
	Counts  map[string]int      `json:"counts"`
}

// runDelegate runs `agent-review` with args, in f's Env.
func (f *fixture) runDelegate(t *testing.T, args ...string) (int, runOutput, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(f.ctx(t), args, strings.NewReader(""), &stdout, &stderr)
	var out runOutput
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
		}
	}
	return code, out, stderr.String()
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestPrintPrompt(t *testing.T) {
	t.Parallel()
	f := setUpFake(t, false)
	os.WriteFile(filepath.Join(f.repo, ".git", "items.md"), []byte("Thread T1: make it three lines\n"), 0o644)

	var stdout, stderr bytes.Buffer
	args := []string{"--print-prompt", "--plan", f.plan, "--items", ".git/items.md", f.base + "..HEAD"}
	if code := Main(f.ctx(t), args, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr.String())
	}
	prompt := stdout.String()
	for _, want := range []string{"Grow the code to three lines.", "Thread T1: make it three lines",
		f.base, f.tip, "Grow the code", "git show " + f.tip + ":"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, prompt)
		}
	}
	if !strings.HasPrefix(prompt, Contract) {
		t.Error("the prompt does not start with the reviewer's contract")
	}
	// The repository has no test settings.
	if !strings.Contains(prompt, "no mechanical test adequacy") {
		t.Errorf("the prompt does not say that nothing checked the tests:\n%s", prompt)
	}
}

// --print-prompt --out FILE writes the prompt to FILE, in a scratch
// directory, and prints only FILE's path, so the prompt reaches the
// sub-agent that reads FILE and not the caller's context.
func TestPrintPromptOut(t *testing.T) {
	t.Parallel()
	// setUp is a fixture of the subtest's own, the arguments that print
	// its prompt and its scratch directory.
	setUp := func(t *testing.T) (*fixture, []string, string) {
		t.Helper()
		f := setUpFake(t, false)
		scratch, _ := filepath.EvalSymlinks(f.env.Get("TMPDIR"))
		return f, []string{"--print-prompt", "--plan", f.plan, f.base + "..HEAD"}, scratch
	}

	t.Run("in a scratch directory", func(t *testing.T) {
		t.Parallel()
		f, args, scratch := setUp(t)
		code, prompt, stderr := f.delegateCmd(t, args...)
		if code != 0 || !strings.HasPrefix(prompt, Contract) {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		out := filepath.Join(scratch, "prompt.md")
		code, stdout, stderr := f.delegateCmd(t, append([]string{"--out", out}, args...)...)
		if code != 0 || stdout != out+"\n" {
			t.Fatalf("exit %d, stdout %q, want %q\n%s", code, stdout, out+"\n", stderr)
		}
		if data, _ := os.ReadFile(out); string(data) != prompt {
			t.Errorf("%s holds %d bytes, want the %d of the printed prompt", out, len(data), len(prompt))
		}
	})

	// A relative path is the caller's directory's, here the repository,
	// which the test's temporary directory, a scratch one, holds.
	t.Run("a relative path", func(t *testing.T) {
		t.Parallel()
		f, args, _ := setUp(t)
		code, stdout, stderr := f.delegateCmd(t, append([]string{"--out", "prompt.md"}, args...)...)
		repo, _ := filepath.EvalSymlinks(f.repo)
		if want := filepath.Join(repo, "prompt.md"); code != 0 || stdout != want+"\n" {
			t.Fatalf("exit %d, stdout %q, want %q\n%s", code, stdout, want+"\n", stderr)
		}
	})

	// A file outside the scratch directories, such as in a worktree under
	// the home directory, is refused before anything is made; so is a
	// link, which is not followed.
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		// Each case's fixture, given its scratch directory, makes what the
		// case needs and returns the --out it passes, what the refusal
		// says and a path the refusal leaves absent.
		for _, c := range []struct {
			name    string
			fixture func(scratch string) (out, says, absent string)
		}{
			// The root directory is on every host and outside every scratch
			// one, and a random name is in none of them.
			{"outside the scratch directories", func(string) (string, string, string) {
				out := fmt.Sprintf("/agent-review-test-%d.md", rand.Uint64())
				return out, "not in a scratch directory", out
			}},
			{"a link", func(scratch string) (string, string, string) {
				link, target := filepath.Join(scratch, "link.md"), filepath.Join(scratch, "elsewhere.md")
				os.Symlink(target, link)
				return link, "--out " + link, target
			}},
			// The path printed is all of one line.
			{"a newline", func(scratch string) (string, string, string) {
				out := filepath.Join(scratch, "a\nb.md")
				return out, "control character", out
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				f, args, scratch := setUp(t)
				out, says, absent := c.fixture(scratch)
				code, stdout, stderr := f.delegateCmd(t, append([]string{"--out", out}, args...)...)
				if code != 2 || stdout != "" || !strings.Contains(stderr, says) {
					t.Errorf("exit %d, stdout %q, stderr %q, want 2 and %q", code, stdout, stderr, says)
				}
				if _, err := os.Lstat(absent); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%q: %v, want it absent", absent, err)
				}
			})
		}
	})

	// An empty --out, as an unset variable gives, names no file: the
	// prompt does not fall back to stdout.
	t.Run("an empty --out", func(t *testing.T) {
		t.Parallel()
		f, args, _ := setUp(t)
		code, stdout, stderr := f.delegateCmd(t, append([]string{"--out", ""}, args...)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "--out") {
			t.Errorf("exit %d, stdout %d bytes, stderr %q, want 2 naming --out", code, len(stdout), stderr)
		}
	})

	t.Run("without --print-prompt", func(t *testing.T) {
		t.Parallel()
		f, _, scratch := setUp(t)
		code, stdout, stderr := f.delegateCmd(t, "--out", filepath.Join(scratch, "review.md"), "--plan", f.plan, f.base+"..HEAD")
		if code != 2 || stdout != "" || !strings.Contains(stderr, "--print-prompt") {
			t.Errorf("exit %d, stdout %q, stderr %q, want 2 naming --print-prompt", code, stdout, stderr)
		}
	})
}

// A hint to run a review elsewhere names the plan and part given, the
// plan quoted where the shell would split it.
func TestGoalHint(t *testing.T) {
	t.Parallel()
	f := setUpFake(t, true)
	f.plans.Dir = filepath.Join(t.TempDir(), "my plans", "agents")
	f.writeConfig(t)
	f.plan = must(f.plans.New(f.ctx(t), plans.NewOptions{Title: "Grow the code", Slug: "grow", Goal: "Grow the code."}, time.Now())).Plan
	f.addPart(t)
	f.setenv("FAKE_CODEX", "unauthenticated")
	code, _, stderr := f.runDelegate(t, "--reviewer", "codex", "--plan", f.plan, "--part", "P1", f.base+"..HEAD")
	want := "`agent-review --print-prompt --reviewer codex --plan '" + f.plan + "' --part P1 " + f.base + "..HEAD`"
	if code != 4 || !strings.Contains(stderr, want) {
		t.Errorf("exit %d, want the hint %s\n%s", code, want, stderr)
	}
}

// TestGatewayRealCodex runs the codex on PATH with the provider's
// arguments against a local stand-in for the gateway, which must see the auth command's output as the bearer token, on the
// Responses path, for the model given. It needs the real codex, so it runs
// only with AGENT_TOOLS_REAL_CODEX=1.
func TestGatewayRealCodex(t *testing.T) {
	t.Parallel()
	if os.Getenv("AGENT_TOOLS_REAL_CODEX") != "1" {
		t.Skip("set AGENT_TOOLS_REAL_CODEX=1 to run the codex on PATH against a local stand-in for the gateway")
	}
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	type request struct{ path, authorization, model string }
	got := make(chan request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			select {
			case got <- request{r.URL.Path, r.Header.Get("Authorization"), body.Model}:
			default:
			}
		}
		http.Error(w, `{"error": {"message": "stand-in"}}`, http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("stand-in-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	config := &codexConfig{Provider: codexProvider{ID: "ngrok-ai", Name: "ngrok.ai", BaseURL: server.URL + "/v1",
		AuthCommand: cat, AuthArgs: []string{key}}}
	provider, err := config.args()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, codex, append(append([]string{"exec", "--ignore-user-config", "--ephemeral",
		"--skip-git-repo-check"}, provider...), "-m", "stand-in-model", "hi")...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "CODEX_HOME="+t.TempDir())
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); cmd.Wait() })
	select {
	case r := <-got:
		if r.path != "/v1/responses" || r.authorization != "Bearer stand-in-token" || r.model != "stand-in-model" {
			t.Errorf("the gateway saw %+v, want a Responses request for stand-in-model with the key file's token", r)
		}
	case <-ctx.Done():
		cmd.Wait()
		t.Fatalf("codex sent the gateway no request:\n%s", output.String())
	}
}

// tableKey matches each key of an inline TOML table of basic strings.
var tableKey = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"=`)

// tableDeny is one path the table denies.
var tableDeny = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"="deny"`)

// TestCodexConfinement checks the filesystem table a review gives Codex.
// TOML holds each key of a table once: given one twice, Codex reads the
// whole -c value as a string and refuses to start. That Codex enforces the
// table has no test here.
func TestCodexConfinement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		vars   []string
		denied []string
	}{
		{"names /tmp once when TMPDIR is unset", nil, []string{"/tmp", "/private/tmp", "/private/var/folders"}},
		{"denies the review's own TMPDIR", []string{"TMPDIR=/review/tmp/"},
			[]string{"/tmp", "/private/tmp", "/private/var/folders", "/review/tmp"}},
		{"denies a relative TMPDIR by its absolute path", []string{"TMPDIR=./scratch"},
			[]string{"/tmp", "/private/tmp", "/private/var/folders", "/work/scratch"}},
		{"denies a TMPDIR under /tmp, as a nix-shell's, by /tmp alone", []string{"TMPDIR=/tmp/nix-shell.a"},
			[]string{"/tmp", "/private/tmp", "/private/var/folders"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			// The working directory is not the test's own, which may be
			// under /tmp.
			ctx := env.With(t.Context(), env.New("/work", append([]string{"PATH=" + bin}, tc.vars...)...))
			answers := map[string]string{"--verify HEAD": "abc123",
				"--path-format=absolute --git-dir": "/r/.git/worktrees/task", "--path-format=absolute --git-common-dir": "/r/.git"}
			// git is faked: the test has no repository at /r. Like git, it
			// fails on what it cannot answer.
			c := Codex{Git: func(args ...string) (string, error) {
				out, ok := answers[strings.Join(args[1:], " ")]
				if !ok {
					return "", fmt.Errorf("git %q: exit status 128", args)
				}
				return out, nil
			}}
			_, _, args, err := codexConfinement(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			var table string
			for _, arg := range args {
				if rest, ok := strings.CutPrefix(arg, "permissions."+profile+".filesystem="); ok {
					table = rest
				}
			}
			seen := map[string]bool{}
			for _, m := range tableKey.FindAllStringSubmatch(table, -1) {
				if seen[m[1]] {
					t.Errorf("table names %s more than once:\n%s", m[1], table)
				}
				seen[m[1]] = true
				// Codex refuses a path that is neither absolute nor built in.
				if !strings.HasPrefix(m[1], "/") && !strings.HasPrefix(m[1], ":") && m[1] != "." {
					t.Errorf("table names the relative path %s:\n%s", m[1], table)
				}
			}
			var denied []string
			for _, m := range tableDeny.FindAllStringSubmatch(table, -1) {
				denied = append(denied, m[1])
			}
			if !slices.Equal(denied, tc.denied) {
				t.Errorf("table denies %q, want %q", denied, tc.denied)
			}
			for _, want := range []string{`"/r/.git/HEAD"="read"`, `"/r/.git/worktrees/task"="read"`} {
				if !strings.Contains(table, want) {
					t.Errorf("table lacks %s:\n%s", want, table)
				}
			}
		})
	}
}

// TestFilesystemTable checks the paths the table refuses, each of which
// would make Codex refuse the profile.
func TestFilesystemTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, path string }{
		{"refuses a relative path", "scratch"},
		{"refuses the built-in :minimal", ":minimal"},
		{"refuses the built-in :workspace_roots", ":workspace_roots"},
		{"refuses an empty path", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := NewFilesystemTable("read")
			if err := fs.Add(tc.path, "deny"); !errors.Is(err, ErrNotAbsolute) {
				t.Errorf("Add(%q) = %v, want ErrNotAbsolute:\n%s", tc.path, err, fs)
			}
		})
	}
	denied := func(t *testing.T) *FilesystemTable {
		t.Helper()
		fs := NewFilesystemTable("read")
		if err := fs.Add("/scratch", "deny"); err != nil {
			t.Fatal(err)
		}
		return fs
	}
	// Codex on Linux mounts over each path denied, and cannot create the
	// mount point of one inside a directory already denied.
	for _, tc := range []struct {
		name  string
		paths [][2]string // path, access
		want  string
	}{
		{"leaves out a deny inside a denied directory",
			[][2]string{{"/scratch/a/b", "deny"}}, `"/scratch"="deny"`},
		{"leaves out a deny inside a directory denied after it",
			[][2]string{{"/other/a", "deny"}, {"/other", "deny"}}, `"/scratch"="deny", "/other"="deny"`},
		{"keeps a deny beside a denied directory",
			[][2]string{{"/scratch2", "deny"}}, `"/scratch"="deny", "/scratch2"="deny"`},
		{"keeps a read inside a denied directory",
			[][2]string{{"/scratch/a", "read"}}, `"/scratch"="deny", "/scratch/a"="read"`},
		{"keeps a deny inside a read inside a denied directory",
			[][2]string{{"/scratch/a", "read"}, {"/scratch/a/b", "deny"}},
			`"/scratch"="deny", "/scratch/a"="read", "/scratch/a/b"="deny"`},
		{"keeps a denied glob that matches inside a read inside a denied directory",
			[][2]string{{"/scratch/a", "read"}, {"/scratch/**/*.d", "deny"}},
			`"/scratch"="deny", "/scratch/a"="read", "/scratch/**/*.d"="deny"`},
		{"keeps the deny of what lies under a denied glob",
			[][2]string{{"/w", "read"}, {"/w/**/*.d", "deny"}, {"/w/**/*.d/**", "deny"}},
			`"/scratch"="deny", "/w"="read", "/w/**/*.d"="deny", "/w/**/*.d/**"="deny"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := denied(t)
			for _, p := range tc.paths {
				if err := fs.Add(p[0], p[1]); err != nil {
					t.Fatal(err)
				}
			}
			if got, want := fs.String(), `{":minimal"="read", ":workspace_roots"={"."="read"}, `+tc.want+`}`; got != want {
				t.Errorf("table = %s, want %s", got, want)
			}
		})
	}
	t.Run("names a path once when it is added again with the same access", func(t *testing.T) {
		t.Parallel()
		fs := denied(t)
		if err := fs.Add("/scratch", "deny"); err != nil {
			t.Errorf("naming /scratch again with the same access: %v", err)
		}
		if got, want := fs.String(), `{":minimal"="read", ":workspace_roots"={"."="read"}, "/scratch"="deny"}`; got != want {
			t.Errorf("table = %s, want %s", got, want)
		}
	})
	t.Run("refuses a path added again with another access", func(t *testing.T) {
		t.Parallel()
		fs := denied(t)
		if err := fs.Add("/scratch", "read"); err == nil || errors.Is(err, ErrNotAbsolute) {
			t.Errorf("naming /scratch read after deny = %v, want a conflict", err)
		}
	})
}

// TestConfinementRealCodex runs the probe a review runs before Codex
// starts, with the codex and git on PATH, in a repository of its own. Codex
// must load the confinement's permissions profile and run git confined to
// the repository. It needs the real codex, outside any other sandbox, so it
// runs only with AGENT_TOOLS_REAL_CODEX=1.
func TestConfinementRealCodex(t *testing.T) {
	t.Parallel()
	if os.Getenv("AGENT_TOOLS_REAL_CODEX") != "1" {
		t.Skip("set AGENT_TOOLS_REAL_CODEX=1, outside any sandbox, to run the codex on PATH with the review's permissions profile")
	}
	for _, tc := range []struct {
		name   string
		tmpdir func(t *testing.T) string
	}{
		{"with TMPDIR /tmp, as Linux has it unset", func(*testing.T) string { return "/tmp" }},
		{"with a TMPDIR under /tmp, as a nix-shell's", func(t *testing.T) string {
			// Not t.TempDir, which is under /tmp only where TMPDIR is.
			dir, err := os.MkdirTemp("/tmp", "confinement-test.")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probeRealCodex(t, tc.tmpdir(t))
		})
	}
}

// undeniedDir is a temporary directory outside those the confinement denies,
// as a review's checkout is. t.TempDir is inside one wherever the caller's
// TMPDIR is under /tmp.
func undeniedDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "confinement-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// probeRealCodex is one TestConfinementRealCodex case, with TMPDIR tmpdir.
func probeRealCodex(t *testing.T, tmpdir string) {
	t.Helper()
	// gitenv bans git through PATH; this test needs the real one, in the
	// sandbox as well.
	ban := filepath.Join(filepath.Dir(must(os.Executable())), "nogit")
	path := slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool { return dir == ban })
	// Every path it reads is the test's own, but the real codex and git
	// on PATH.
	home := undeniedDir(t)
	repo := undeniedDir(t)
	e := env.New(repo, append([]string{"PATH=" + strings.Join(path, string(os.PathListSeparator)),
		"TMPDIR=" + tmpdir, "GIT_CONFIG_NOSYSTEM=1", "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache")},
		identity...)...)
	ctx := git.At(env.With(t.Context(), e), repo)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "one"}} {
		if _, err := git.In(ctx).Run(args...); err != nil {
			t.Fatal(err)
		}
	}
	head, codex, confined, err := codexConfinement(ctx, Codex{Checkout: repo})
	if err != nil {
		t.Fatal(err)
	}
	err = probeConfinement(ctx, codex, repo, head, confined, codexVars(e, undeniedDir(t)))
	if err != nil && strings.Contains(err.Error(), "sandbox_apply") {
		// macOS refuses a sandbox inside another, after Codex has
		// loaded the profile.
		t.Skipf("codex loaded the profile but could not apply its sandbox inside this one; run it outside any sandbox: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}
