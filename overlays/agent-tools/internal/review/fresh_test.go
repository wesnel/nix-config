package review

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/gitenv/gitenvtest"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/refusal"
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

// claudeLog is the fake claude's file name as agent.
func (f *fixture) claudeLog(t *testing.T, agent, name string) string {
	t.Helper()
	return string(must(os.ReadFile(filepath.Join(f.log, agent+"-"+name))))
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
		"settings": "/store/reviewer-settings.json"}})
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

// ctx carries f's Env and seams, and its GitHub where it has one.
func (f *fixture) ctx(t *testing.T) context.Context {
	ctx := withSeams(env.With(t.Context(), f.env), f.seams)
	if f.api != "" {
		ctx = gh.WithAPI(ctx, f.api)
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

// writeGatewayConfig writes agent-tools' config as writeConfig does, and
// names a model provider for Codex, as the llm module does on a machine
// whose agents go through an AI gateway, with the provider's id.
func (f *fixture) writeGatewayConfig(t *testing.T, id string) {
	t.Helper()
	f.config(t, map[string]any{"delegate": map[string]any{
		"agents":   "/store/review-agents.json",
		"settings": "/store/reviewer-settings.json",
		"codex": map[string]any{
			"model":         "gateway-model",
			"contextWindow": 200000,
			"provider": map[string]any{
				"id":          id,
				"name":        "ngrok.ai",
				"baseURL":     "https://gateway.example/v1",
				"authCommand": "/bin/cat",
				"authArgs":    []string{"/keys/ngrok-ai-key"},
			},
		},
	}})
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

// link is a symbolic link to file, named as no plan's file is.
func link(t *testing.T, file string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "goal.org")
	if err := os.Symlink(file, name); err != nil {
		t.Fatal(err)
	}
	return name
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
	file := filepath.Join(f.repo, ".git", "info", "agents.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	repo, log, base, tip string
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

func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	return runWith(t, nil, dir, name, args...)
}

// runWith is run with extra added to its environment.
func runWith(t *testing.T, extra []string, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(append(gitenv.Without(os.Environ()), identity...), extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// setUp makes a repository of github.com/o/r with a two-commit change, an
// uncommitted notes file beside it, records and a cache of the test's own,
// and a PATH whose only codex and claude are the fakes, if withCodex; the
// fake claude replies to a security review with no findings.
func setUp(t *testing.T, withCodex bool) *fixture {
	t.Helper()
	f := &fixture{repo: t.TempDir(), log: t.TempDir(),
		plans: plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}, seams: productionSeams()}
	f.env = env.Process().In(f.repo).Set(append([]string{
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"PR_LOOP_SESSION=", "CODEX_SANDBOX=", "CODEX_THREAD_ID=", "FAKE_CODEX=", "FAKE_CODEX_COPY=", "CLAUDECODE=1",
		"XDG_STATE_HOME=" + t.TempDir(), "XDG_CACHE_HOME=" + t.TempDir(),
	}, identity...)...)
	f.writeConfig(t)
	created, err := f.plans.New(t.Context(), plans.NewOptions{Title: "Grow the code", Slug: "grow",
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
	run(t, f.repo, "git", "init", "-q", "-b", "main")
	run(t, f.repo, "git", "remote", "add", "origin", "https://github.com/o/r.git")
	os.WriteFile(filepath.Join(f.repo, "code.txt"), []byte("a\n"), 0o644)
	run(t, f.repo, "git", "add", "code.txt")
	run(t, f.repo, "git", "commit", "-q", "-m", "Start")
	f.base = run(t, f.repo, "git", "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(f.repo, "code.txt"), []byte("a\nb\nc\n"), 0o644)
	run(t, f.repo, "git", "commit", "-q", "-am", "Grow the code")
	f.tip = run(t, f.repo, "git", "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(f.repo, "notes.md"), []byte("the author's reasoning\n"), 0o644)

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

// review is the part of the review reviewer gave, or an empty one.
func (r runOutput) review(reviewer string) output {
	for _, o := range r.Reviews {
		if o.Reviewer == reviewer {
			return o
		}
	}
	return output{}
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

// freshReview runs `agent-review` with args and returns Codex's part of
// the review, in f's Env.
func (f *fixture) freshReview(t *testing.T, args ...string) (int, output, string) {
	t.Helper()
	code, out, stderr := f.runDelegate(t, args...)
	return code, out.review("codex"), stderr
}

// checkCleanedUp holds the run to leaving no worktree behind.
func (f *fixture) checkCleanedUp(t *testing.T) {
	t.Helper()
	if wt, err := os.ReadFile(filepath.Join(f.log, "worktree")); err == nil {
		if _, err := os.Stat(strings.TrimSpace(string(wt))); err == nil {
			t.Errorf("the review's worktree %s is still there", wt)
		}
	}
	if list := run(t, f.repo, "git", "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Errorf("worktrees left behind:\n%s", list)
	}
	for _, dir := range []string{filepath.Join(f.repo, ".git", "delegate"), filepath.Join(Root(f.env), "ranges", "work")} {
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("files left under %s: %v", dir, left)
		}
	}
}

func TestCodex(t *testing.T) {
	t.Parallel()
	t.Run("review", testCodexReview)
	t.Run("GIT_DIR naming the repository under review", testCodexGitDirUnderReview)
	t.Run("GIT_DIR naming another repository", testCodexGitDirElsewhere)
	t.Run("no findings", testCodexNoFindings)
	t.Run("confinement", testCodexConfinement)
	t.Run("home", testCodexHome)
	t.Run("failure", testCodexFailures)
}

// testCodexHome holds the sandbox probe and the review to a Codex home of
// their own beside the checkout, which has the user's login and none of
// their instructions or skills, and is gone with the checkout; without a
// login to give it, Codex does not run.
func testCodexHome(t *testing.T) {
	logged := func(t *testing.T, f *fixture, name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(f.log, name))
		if err != nil {
			t.Fatalf("codex left no %s: %v", name, err)
		}
		return string(data)
	}
	// homeOf checks that sub ran in a Codex home beside the review's
	// checkout, not the user's, and returns the files it held.
	homeOf := func(t *testing.T, f *fixture, sub string) []string {
		t.Helper()
		home := logged(t, f, sub+"-home")
		wt := strings.TrimSpace(logged(t, f, "worktree"))
		if home == "" || home == f.codexHome || filepath.Dir(home) != filepath.Dir(wt) {
			t.Errorf("codex %s ran with CODEX_HOME %q, not a home beside the checkout %s", sub, home, wt)
		}
		if _, err := os.Stat(home); err == nil {
			t.Errorf("codex %s's home %s is still there", sub, home)
		}
		return strings.Fields(logged(t, f, sub+"-home-files"))
	}

	t.Run("login alone", func(t *testing.T) {
		f := setUp(t, true)
		f.setenv("FAKE_CODEX", "none")
		if code, _, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD"); code != 0 {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		for _, sub := range []string{"sandbox", "exec"} {
			files := homeOf(t, f, sub)
			if !slices.Contains(files, "auth.json") || slices.Contains(files, "AGENTS.md") || slices.Contains(files, "skills") {
				t.Errorf("codex %s's home holds %q, want the login and none of the user's instructions or skills", sub, files)
			}
			if auth := logged(t, f, sub+"-auth"); auth != `{"login":"the user's"}` {
				t.Errorf("codex %s's login is %q, not the user's", sub, auth)
			}
			// Codex holds this lock while it refreshes the login.
			if lock := strings.TrimSpace(logged(t, f, sub+"-lock")); lock != filepath.Join(f.codexHome, "auth.lock") {
				t.Errorf("codex %s's login lock is %q, not the user's", sub, lock)
			}
		}
		f.checkCleanedUp(t)
	})
	t.Run("no login", func(t *testing.T) {
		f := setUp(t, true)
		f.setenv("FAKE_CODEX", "none")
		os.Remove(filepath.Join(f.codexHome, "auth.json"))
		code, out, stderr := f.runDelegate(t, "--plan", f.plan, f.base+"..HEAD")
		if code != 4 {
			t.Fatalf("exit %d, want 4 for a review that could not run\n%s", code, stderr)
		}
		auth := filepath.Join(f.codexHome, "auth.json")
		if len(out.NotRun) != 1 || out.NotRun[0]["reviewer"] != "codex" || !strings.Contains(out.NotRun[0]["why"], auth) {
			t.Errorf("not run: %v, want codex's, naming %s", out.NotRun, auth)
		}
		if calls, _ := os.ReadFile(filepath.Join(f.log, "calls")); bytes.Contains(calls, []byte("exec")) ||
			bytes.Contains(calls, []byte("sandbox")) {
			t.Errorf("codex ran without a login: %q", calls)
		}
		f.checkCleanedUp(t)
	})
	// A model provider's own auth command stands in for the login.
	t.Run("provider", func(t *testing.T) {
		f := setUp(t, true)
		f.writeGatewayConfig(t, "ngrok-ai")
		f.setenv("FAKE_CODEX", "none")
		os.Remove(filepath.Join(f.codexHome, "auth.json"))
		if code, _, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD"); code != 0 {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if files := homeOf(t, f, "exec"); len(files) != 0 {
			t.Errorf("codex exec's home holds %q, want nothing", files)
		}
	})
}

func testCodexReview(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	code, out, stderr := f.freshReview(t, "--model", "fake-model", "--plan", f.plan, f.base+"..HEAD")
	if code != 3 {
		t.Fatalf("exit %d, want 3 for findings\n%s", code, stderr)
	}
	if out.Reviewer != "codex" || out.Tip != f.tip || out.Range != f.base+"..HEAD" {
		t.Errorf("reviewer %q, tip %q, range %q", out.Reviewer, out.Tip, out.Range)
	}
	if out.Model == nil || *out.Model != "fake-model" {
		t.Errorf("model %v, want the explicitly requested model", out.Model)
	}
	if len(out.Findings) != 1 || out.Findings[0]["path"] != "code.txt" || out.Findings[0]["line"] != 2.0 {
		t.Fatalf("findings: %v", out.Findings)
	}
	if _, ok := out.Findings[0]["endLine"]; ok {
		t.Errorf("an endLine past the end of the file was kept: %v", out.Findings[0])
	}
	if len(out.Dropped) != 3 {
		t.Errorf("dropped: %v", out.Dropped)
	}
	for _, d := range out.Dropped {
		if d["reason"] == "" || d["finding"] == nil {
			t.Errorf("a dropped finding without its reason: %v", d)
		}
	}
	if len(out.Unverified) != 1 || out.Unverified[0] != "the tests need a network" {
		t.Errorf("unverified: %v", out.Unverified)
	}
	head, _ := os.ReadFile(filepath.Join(f.log, "head"))
	if strings.TrimSpace(string(head)) != f.tip {
		t.Errorf("Codex ran at %s, not TIP %s", head, f.tip)
	}
	files, _ := os.ReadFile(filepath.Join(f.log, "files"))
	if strings.Contains(string(files), "notes.md") {
		t.Errorf("Codex could see the uncommitted notes: %s", files)
	}
	prompt, _ := os.ReadFile(filepath.Join(f.log, "prompt"))
	if !strings.Contains(string(prompt), "Grow the code to three lines.") || !strings.HasPrefix(string(prompt), Contract) {
		t.Errorf("Codex was not given the contract and the goal:\n%s", prompt)
	}
	f.checkCleanedUp(t)
}

// GIT_DIR naming the repository under review, as git sets it for a hook,
// reaches neither the review's worktree nor Codex.
func testCodexGitDirUnderReview(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	f.setenv("FAKE_CODEX", "none")
	f.setenv("GIT_DIR", filepath.Join(f.repo, ".git"))
	if code, _, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD"); code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	if location, _ := os.ReadFile(filepath.Join(f.log, "location")); len(location) != 0 {
		t.Errorf("Codex inherited %s", location)
	}
	f.checkCleanedUp(t)
}

// GIT_DIR naming another repository is refused.
func testCodexGitDirElsewhere(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	f.setenv("FAKE_CODEX", "none")
	decoy, _ := gitenvtest.DecoyEnv(t)
	f.setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	if code, _, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD"); code != 2 || !strings.Contains(stderr, "GIT_DIR") {
		t.Errorf("GIT_DIR naming another repository: exit %d\n%s", code, stderr)
	}
}

func testCodexNoFindings(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	f.setenv("FAKE_CODEX", "none")
	if code, out, stderr := f.freshReview(t, "--plan", f.plan, f.base+".."+f.tip); code != 0 || len(out.Findings) != 0 {
		t.Errorf("exit %d, findings %v\n%s", code, out.Findings, stderr)
	}
	f.checkCleanedUp(t)
}

// testCodexConfinement holds Codex to reading the worktree under review and
// the parts of the repository's git directory git needs to show the change,
// with nothing of the user's Codex configuration, and checks that its
// sandbox starts before it reviews.
func testCodexConfinement(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	f.setenv("FAKE_CODEX", "none")
	tools := t.TempDir()
	link := filepath.Join(t.TempDir(), "tools")
	if err := os.Symlink(tools, link); err != nil {
		t.Fatal(err)
	}
	f.setenv("PATH", f.env.Get("PATH")+string(os.PathListSeparator)+link)
	if code, _, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD"); code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	path := filepath.SplitList(string(must(os.ReadFile(filepath.Join(f.log, "path")))))
	if slices.Contains(path, link) || !slices.Contains(path, must(filepath.EvalSymlinks(tools))) {
		t.Errorf("Codex's PATH names a directory by a symbolic link the sandbox cannot follow: %q", path)
	}
	read := func(name string) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(f.log, name))
		if err != nil {
			t.Fatalf("codex was not run with the arguments in %s: %v", name, err)
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	execArgs, sandboxArgs := read("exec-args"), read("sandbox-args")
	has := func(args []string, want ...string) bool {
		for i := range args {
			if i+len(want) <= len(args) && slices.Equal(args[i:i+len(want)], want) {
				return true
			}
		}
		return false
	}
	for _, want := range [][]string{
		{"--ignore-user-config"}, {"--ignore-rules"},
		{"-c", `default_permissions="delegate"`},
		{"-c", `web_search="disabled"`},
		{"-c", `shell_environment_policy.inherit="core"`},
		{"--disable", "plugins"}, {"--disable", "apps"}, {"--disable", "hooks"},
		{"--disable", "view_image"}, {"--disable", "multi_agent"}, {"--disable", "browser_use"},
	} {
		if !has(execArgs, want...) {
			t.Errorf("codex exec was not passed %q: %q", want, execArgs)
		}
	}

	var filesystem string
	for _, arg := range execArgs {
		if s, ok := strings.CutPrefix(arg, "permissions.delegate.filesystem="); ok {
			filesystem = s
		}
	}
	if filesystem == "" {
		t.Fatalf("no filesystem permissions in %q", execArgs)
	}
	wt := strings.TrimSpace(string(must(os.ReadFile(filepath.Join(f.log, "worktree")))))
	if !has(sandboxArgs, "-c", "permissions.delegate.filesystem="+filesystem) ||
		!has(sandboxArgs, "-P", "delegate") || !has(sandboxArgs, "-C", wt) {
		t.Errorf("the sandbox was not tried with the review's permissions in %s: %q", wt, sandboxArgs)
	}
	common := run(t, f.repo, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	codex := must(filepath.EvalSymlinks(must(f.env.LookPath("codex"))))
	entries := regexp.MustCompile(`"([^"]+)"=("[a-z]+"|\{[^}]*\})`).FindAllStringSubmatch(filesystem, -1)
	readable := map[string]bool{}
	for _, e := range entries {
		path, access := e[1], e[2]
		switch {
		case access == `"deny"`:
		case path == ":workspace_roots" && access == `{"."="read"}`:
		case access == `"read"` && (path == ":minimal" || path == "/nix/store" || path == codex || strings.HasPrefix(path, common+"/")):
			readable[strings.TrimPrefix(path, common+"/")] = true
		default:
			t.Errorf("Codex may reach %s as %s: %s", path, access, filesystem)
		}
	}
	for _, want := range []string{":minimal", codex, "objects", "refs", "HEAD", "config"} {
		if !readable[want] {
			t.Errorf("Codex may not read %s: %s", want, filesystem)
		}
	}
	if !strings.Contains(filesystem, `":workspace_roots"={"."="read"}`) {
		t.Errorf("Codex may not read the worktree: %s", filesystem)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func testCodexFailures(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode string
		args []string
	}{
		{"fail", nil},
		{"hang", []string{"--timeout", "1"}},
	} {
		t.Run(c.mode, func(t *testing.T) {
			t.Parallel()
			f := setUp(t, true)
			f.setenv("FAKE_CODEX", c.mode)
			args := append(append([]string{"--plan", f.plan}, c.args...), f.base+"..HEAD")
			if code, _, stderr := f.freshReview(t, args...); code != 4 {
				t.Errorf("exit %d, want 4\n%s", code, stderr)
			}
			f.checkCleanedUp(t)
		})
	}
}

// TestUnavailable covers each case where Codex must not or cannot review,
// which exits 4 and says where to run the review instead, and the cases
// beside them where it may. gateway is the id of the model provider
// agent-tools' config names, if any.
func TestUnavailable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		withCodex bool
		gateway   string
		env       map[string]string
		args      []string
		want      int
	}{
		{"Codex's sandbox cannot start", true, "", map[string]string{"FAKE_CODEX": "nosandbox"}, nil, 4},
		{"missing", false, "", nil, nil, 4},
		{"unauthenticated", true, "", map[string]string{"FAKE_CODEX": "unauthenticated"}, nil, 4},
		// A provider's own auth command stands in for Codex's login.
		{"unauthenticated, through a gateway", true, "ngrok-ai", map[string]string{"FAKE_CODEX": "unauthenticated"}, nil, 3},
		{"gateway whose id is not a TOML key", true, `ngrok"ai`, nil, nil, 4},
		// A review loop's text may reach either provider.
		{"in a loop session", true, "", map[string]string{"PR_LOOP_SESSION": "1", "FAKE_CODEX": "none"}, nil, 0},
		{"in a loop session, through a gateway", true, "ngrok-ai", map[string]string{"PR_LOOP_SESSION": "1", "FAKE_CODEX": "none"}, nil, 0},
		{"loop session, Codex asked for", true, "", map[string]string{"PR_LOOP_SESSION": "1", "FAKE_CODEX": "none"}, []string{"--reviewer", "codex"}, 0},
		{"Codex author, Codex asked for", true, "", map[string]string{"CODEX_SANDBOX": "seatbelt", "FAKE_CODEX": "none"}, []string{"--reviewer", "codex"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := setUp(t, c.withCodex)
			if c.gateway != "" {
				f.writeGatewayConfig(t, c.gateway)
			}
			for k, v := range c.env {
				f.setenv(k, v)
			}
			args := append(append([]string{"--plan", f.plan}, c.args...), f.base+"..HEAD")
			code, _, stderr := f.freshReview(t, args...)
			if code != c.want {
				t.Fatalf("exit %d, want %d\n%s", code, c.want, stderr)
			}
			if c.want == 4 {
				reason := strings.TrimPrefix(strings.TrimSpace(stderr), "agent-review: ")
				if !strings.Contains(reason, "--print-prompt") || !refusal.SaysInstead(reason) {
					t.Errorf("does not say how to review instead: %q", stderr)
				}
				if _, err := os.Stat(filepath.Join(f.log, "worktree")); err == nil {
					t.Error("Codex ran")
				}
				f.checkCleanedUp(t)
			}
		})
	}
}

// TestGateway holds Codex's run to the model provider agent-tools' config
// names, which the user's Codex configuration, ignored, cannot supply: its
// table and its model on the command line, --model over the config's.
func TestGateway(t *testing.T) {
	t.Parallel()
	const (
		selects  = `model_provider="ngrok-ai"`
		provider = `model_providers.ngrok-ai={name="ngrok.ai", base_url="https://gateway.example/v1", ` +
			`wire_api="responses", auth={command="/bin/cat", args=["/keys/ngrok-ai-key"]}}`
	)
	// review returns the arguments codex exec was given; the review's model
	// is the one they name, model, or null for none.
	review := func(t *testing.T, gateway bool, model string, args ...string) []string {
		t.Helper()
		f := setUp(t, true)
		if gateway {
			f.writeGatewayConfig(t, "ngrok-ai")
		}
		f.setenv("FAKE_CODEX", "none")
		code, out, stderr := f.freshReview(t, append(append([]string{"--plan", f.plan}, args...), f.base+"..HEAD")...)
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, stderr)
		}
		if model == "" && out.Model != nil || model != "" && (out.Model == nil || *out.Model != model) {
			t.Errorf("model %v, want %q", out.Model, model)
		}
		data, err := os.ReadFile(filepath.Join(f.log, "exec-args"))
		if err != nil {
			t.Fatalf("codex exec was not run: %v", err)
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	has := func(args []string, want ...string) bool {
		for i := range args {
			if i+len(want) <= len(args) && slices.Equal(args[i:i+len(want)], want) {
				return true
			}
		}
		return false
	}

	t.Run("provider and its model", func(t *testing.T) {
		t.Parallel()
		args := review(t, true, "gateway-model")
		for _, want := range [][]string{{"-c", selects}, {"-c", provider}, {"-m", "gateway-model"},
			{"-c", "model_context_window=200000"}, {"-c", "analytics.enabled=false"}} {
			if !has(args, want...) {
				t.Errorf("codex exec was not passed %q: %q", want, args)
			}
		}
	})
	t.Run("--model over the provider's", func(t *testing.T) {
		t.Parallel()
		args := review(t, true, "other-model", "--model", "other-model")
		if !has(args, "-m", "other-model") || has(args, "-m", "gateway-model") {
			t.Errorf("codex exec was not passed --model's model alone: %q", args)
		}
		if !has(args, "-c", provider) {
			t.Errorf("codex exec was not passed the provider: %q", args)
		}
	})
	t.Run("none named", func(t *testing.T) {
		t.Parallel()
		args := review(t, false, "")
		for _, arg := range args {
			if strings.HasPrefix(arg, "model_provider") || strings.HasPrefix(arg, "model_context_window") || arg == "-m" {
				t.Errorf("codex exec was passed a provider, window or model no config named: %q", args)
			}
		}
	})
	// A name or path holding `"` or `\` stays one TOML string.
	t.Run("quotes and backslashes", func(t *testing.T) {
		t.Parallel()
		config := &codexConfig{Provider: codexProvider{ID: "ngrok-ai", Name: `ngrok "ai" \ x`,
			BaseURL: "https://gateway.example/v1", AuthCommand: `/bin/c\at`, AuthArgs: []string{`/keys/a"b\c`}}}
		args, err := config.args()
		if err != nil {
			t.Fatal(err)
		}
		want := `model_providers.ngrok-ai={name="ngrok \"ai\" \\ x", base_url="https://gateway.example/v1", ` +
			`wire_api="responses", auth={command="/bin/c\\at", args=["/keys/a\"b\\c"]}}`
		if !has(args, "-c", want) {
			t.Errorf("the provider's table is not %s: %q", want, args)
		}
	})
	t.Run("real Codex", testGatewayRealCodex)
}

// testGatewayRealCodex runs the codex on PATH with the provider's
// arguments against a local stand-in for the gateway, which must see the
// auth command's output as the bearer token, on the Responses path, for
// the model given. It needs the real codex, so it runs only with
// AGENT_TOOLS_REAL_CODEX=1.
func testGatewayRealCodex(t *testing.T) {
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

func TestRedCheck(t *testing.T) {
	t.Parallel()
	t.Run("never on the host", testRedCheckNotOnHost)
}

// testRedCheckNotOnHost holds delegate to never running the
// repository's test command where it runs, whatever the settings say: the
// commits under review may be anyone's, and red-check runs them.
func testRedCheckNotOnHost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args []string
	}{
		{"print-prompt", []string{"--print-prompt"}},
		{"codex", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := setUp(t, true)
			f.setenv("FAKE_CODEX", "none")
			marker := filepath.Join(t.TempDir(), "ran")
			writeSettings(t, f, `{"suites": [{"name": "txt", "test": "touch `+marker+`; false", "build": "touch `+marker+`", `+
				`"testFiles": ["*_test.txt"]}]}`)
			os.WriteFile(filepath.Join(f.repo, "code.txt"), []byte("a\nb\nc\nd\n"), 0o644)
			os.WriteFile(filepath.Join(f.repo, "code_test.txt"), []byte("d\n"), 0o644)
			run(t, f.repo, "git", "add", "code.txt", "code_test.txt")
			run(t, f.repo, "git", "commit", "-q", "-m", "Test the code")

			var stdout, stderr bytes.Buffer
			args := append(append([]string{}, c.args...), "--plan", f.plan, f.base+"..HEAD")
			if code := Main(f.ctx(t), args, nil, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d\n%s", code, stderr.String())
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the repository's test command ran on the host")
			}
			prompt := stdout.String()
			if c.args == nil {
				prompt = string(must(os.ReadFile(filepath.Join(f.log, "prompt"))))
			}
			if strings.Contains(strings.TrimPrefix(prompt, Contract), "red-check") {
				t.Errorf("the prompt has a red-check section:\n%s", prompt)
			}
			if !strings.Contains(stderr.String(), "red-check runs in the session") {
				t.Errorf("stderr does not say red-check was skipped: %q", stderr.String())
			}
		})
	}
}

func TestPrintPrompt(t *testing.T) {
	t.Parallel()
	f := setUp(t, false)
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

// The goal statement reaches Codex with known secret shapes taken out, as
// the items and earlier findings do.
func TestGoalRedacted(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	f.setenv("FAKE_CODEX", "none")
	token := "ghp_" + strings.Repeat("d", 36)
	f.setGoal(t, "", "Grow the code; the CI token "+token+" stays out.\nBuilds on: nothing found.\nQualities: none moved.\nLikely next changes: none.")
	if code, _, stderr := f.freshReview(t, "--plan", f.plan, f.base+"..HEAD"); code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	prompt := string(must(os.ReadFile(filepath.Join(f.log, "prompt"))))
	if strings.Contains(prompt, token) || !strings.Contains(prompt, "the CI token [REDACTED") {
		t.Errorf("the prompt:\n%s", prompt)
	}
}

// The goal statement is the Goal of the plan --plan names, or of the part
// --part names, never the other's.
func TestGoalFromPlan(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// plan returns --plan and --part's arguments, given the plan's
		// file and its part's.
		plan       func(plan, part string) []string
		want, lack string
	}{
		{"plan", func(plan, _ string) []string { return []string{"--plan", plan} },
			"Grow the code to three lines.", "Add the third line alone."},
		{"part", func(plan, _ string) []string { return []string{"--plan", plan, "--part", "P1"} },
			"Add the third line alone.", "Grow the code to three lines."},
		{"the part's file with its part", func(_, part string) []string { return []string{"--plan", part, "--part", "P1"} },
			"Add the third line alone.", "Grow the code to three lines."},
		{"a link to the part's file with its part", func(_, part string) []string {
			return []string{"--plan", link(t, part), "--part", "P1"}
		}, "Add the third line alone.", "Grow the code to three lines."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := setUp(t, true)
			f.setenv("FAKE_CODEX", "none")
			part := f.addPart(t)
			args := append(c.plan(f.plan, part), f.base+"..HEAD")
			if code, _, stderr := f.freshReview(t, args...); code != 0 {
				t.Fatalf("exit %d\n%s", code, stderr)
			}
			prompt := string(must(os.ReadFile(filepath.Join(f.log, "prompt"))))
			_, goal, _ := strings.Cut(prompt, "## Goal statement\n")
			if !strings.Contains(goal, c.want) || strings.Contains(goal, c.lack) {
				t.Errorf("the prompt's goal statement:\n%s", goal)
			}
		})
	}
}

// A hint to run a review elsewhere names the plan and part given, the
// plan quoted where the shell would split it.
func TestGoalHint(t *testing.T) {
	t.Parallel()
	f := setUp(t, true)
	f.plans.Dir = filepath.Join(t.TempDir(), "my plans", "agents")
	f.writeConfig(t)
	f.plan = must(f.plans.New(t.Context(), plans.NewOptions{Title: "Grow the code", Slug: "grow", Goal: "Grow the code."}, time.Now())).Plan
	f.addPart(t)
	f.setenv("FAKE_CODEX", "unauthenticated")
	code, _, stderr := f.runDelegate(t, "--reviewer", "codex", "--plan", f.plan, "--part", "P1", f.base+"..HEAD")
	want := "`agent-review --print-prompt --reviewer codex --plan '" + f.plan + "' --part P1 " + f.base + "..HEAD`"
	if code != 4 || !strings.Contains(stderr, want) {
		t.Errorf("exit %d, want the hint %s\n%s", code, want, stderr)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// args returns the arguments, given the fixture.
		args func(t *testing.T, f *fixture) []string
		// says is what the reason holds.
		says string
	}{
		{"no goal", func(t *testing.T, f *fixture) []string { return []string{f.base + "..HEAD"} }, "--plan"},
		{"empty goal", func(t *testing.T, f *fixture) []string {
			created := must(f.plans.New(t.Context(), plans.NewOptions{Title: "No goal", Slug: "no-goal"}, time.Now()))
			return []string{"--plan", created.Plan, f.base + "..HEAD"}
		}, "agent-plan section"},
		{"not a plan", func(t *testing.T, f *fixture) []string {
			os.WriteFile(filepath.Join(f.repo, ".git", "goal.md"), []byte("Grow the code.\n"), 0o644)
			return []string{"--plan", ".git/goal.md", f.base + "..HEAD"}
		}, "is not a plan"},
		{"no such part", func(t *testing.T, f *fixture) []string {
			return []string{"--plan", f.plan, "--part", "P9", f.base + "..HEAD"}
		}, "agent-plan new"},
		{"a part without its plan", func(t *testing.T, f *fixture) []string { return []string{"--part", "P1", f.base + "..HEAD"} }, "--plan"},
		// A part's own file opens its plan, whose Goal is not the part's.
		{"a part's file without its part", func(t *testing.T, f *fixture) []string {
			return []string{"--plan", f.addPart(t), f.base + "..HEAD"}
		}, "--part P1"},
		{"a part's file with another part", func(t *testing.T, f *fixture) []string {
			return []string{"--plan", f.addPart(t), "--part", "P2", f.base + "..HEAD"}
		}, "--part P1"},
		// A link is judged by the file it names, not by its own name.
		{"a link to a part's file without its part", func(t *testing.T, f *fixture) []string {
			return []string{"--plan", link(t, f.addPart(t)), f.base + "..HEAD"}
		}, "--part P1"},
		{"--goal", func(t *testing.T, f *fixture) []string {
			os.WriteFile(filepath.Join(f.repo, ".git", "goal.md"), []byte("Grow the code.\n"), 0o644)
			return []string{"--goal", ".git/goal.md", f.base + "..HEAD"}
		}, "in place of `--goal`"},
		{"--goal -", func(t *testing.T, f *fixture) []string {
			return []string{"--goal", "-", "--plan", f.plan, f.base + "..HEAD"}
		}, "in place of `--goal`"},
		{"no range", func(t *testing.T, f *fixture) []string { return []string{"--plan", f.plan, "HEAD"} }, ""},
		{"empty range", func(t *testing.T, f *fixture) []string { return []string{"--plan", f.plan, "HEAD..HEAD"} }, ""},
		{"symmetric difference", func(t *testing.T, f *fixture) []string { return []string{"--plan", f.plan, "HEAD...HEAD~1"} }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := setUp(t, true)
			args := c.args(t, f)
			code, _, stderr := f.freshReview(t, args...)
			reason := strings.TrimPrefix(strings.TrimSpace(stderr), "agent-review: refused: ")
			if code != 2 || !refusal.SaysInstead(reason) || !strings.Contains(reason, c.says) {
				t.Errorf("%v: exit %d, %q", args, code, stderr)
			}
			if _, err := os.Stat(filepath.Join(f.log, "prompt")); err == nil {
				t.Error("Codex ran")
			}
			f.checkCleanedUp(t)
		})
	}
}
