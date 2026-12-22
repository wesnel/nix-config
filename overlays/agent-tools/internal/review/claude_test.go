package review

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/record"
)

// A command Claude Code refused a headless reviewer comes back with the
// run, whether the reviewer replied or ran out of turns, and a run out of
// turns is an error naming the limit, not a reply to ask for again. The
// replies are claude -p's own, captured with the session's identifiers
// replaced.
func TestClaudeRefusals(t *testing.T) {
	t.Parallel()
	refused := []string{"Claude Code refused Bash: go version"}
	for _, c := range []struct {
		name, fixture string
		// structured is the reply's structured output, or nil for none.
		structured any
		// err is what the run's error must say, or "" for none.
		err string
	}{
		{name: "with output", fixture: "claude-denied.json", structured: securityReply()},
		{name: "max turns", fixture: "claude-maxturns.json", err: "Reached maximum number of turns"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var doc map[string]any
			if err := json.Unmarshal(must(os.ReadFile("testdata/"+c.fixture)), &doc); err != nil {
				t.Fatal(err)
			}
			if c.structured != nil {
				doc["structured_output"] = c.structured
			}
			f := newFixture(t, true)
			f.claudeSays(t, "security-reviewer", string(must(json.Marshal(doc))))
			reply, err := ClaudeRun(f.ctx(t), Claude{Checkout: t.TempDir(), Agent: "security-reviewer", Prompt: "Review.",
				Schema: []byte(`{}`), Timeout: time.Minute, Log: io.Discard})
			var bad badReply
			switch {
			case c.err == "" && err != nil:
				t.Fatalf("the run failed: %v", err)
			case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err) || errors.As(err, &bad)):
				t.Fatalf("the run's error is %#v, not one saying %q that is no bad reply", err, c.err)
			}
			if reply == nil || !slices.Equal(reply.Refused, refused) {
				t.Errorf("the run's refusals are %+v, not %q", reply, refused)
			}
		})
	}
}

// A headless reviewer that runs the change's code is allowed git, the
// configured test commands and the clone's own, and edits inside its
// checkout alone, with a Go build cache of its own beside the checkout
// that its sandbox lets it write, and the guard told which checkout is its
// own; one that only reads gets none of these, whatever its caller's
// environment held.
func TestClaudeRunsCode(t *testing.T) {
	t.Parallel()
	for _, runsCode := range []bool{true, false} {
		t.Run(map[bool]string{true: "runs code", false: "reads only"}[runsCode], func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, true)
			f.setenv("AGENT_REVIEW_CHECKOUT", "/elsewhere")
			f.setenv("GOMODCACHE", "/host/mod")
			f.setenv("GOPROXY", "https://proxy.example")
			f.setenv("GOFLAGS", "-tags=x")
			dir := t.TempDir()
			checkout := filepath.Join(dir, "tree")
			if err := os.Mkdir(checkout, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := ClaudeRun(f.ctx(t), Claude{Checkout: checkout, GitDir: "/repo/.git", Agent: "security-reviewer", Prompt: "Review.",
				Schema: []byte(`{}`), Timeout: time.Minute, Log: io.Discard,
				RunsCode: runsCode, Commands: []string{"make check-changed"}}); err != nil {
				t.Fatal(err)
			}
			args, environ := f.claudeRun(t, "security-reviewer", 1)
			allowed, hasAllowed := flagValue(args, "--allowedTools")
			settings, _ := flagValue(args, "--settings")
			gocache := filepath.Join(dir, "gocache")
			gomod := filepath.Join(dir, "gomod")
			if !runsCode {
				checkoutVar := slices.IndexFunc(environ, func(kv string) bool { return strings.HasPrefix(kv, "AGENT_REVIEW_CHECKOUT=") })
				if hasAllowed || !strings.HasSuffix(settings, "/reviewer-settings.json") ||
					slices.Contains(environ, "GOCACHE="+gocache) || checkoutVar >= 0 {
					t.Errorf("a reader ran with --allowedTools %q, --settings %q, its own cache %v and the checkout variable at %d",
						allowed, settings, slices.Contains(environ, "GOCACHE="+gocache), checkoutVar)
				}
				return
			}
			if want := "Bash(git:*),Bash(go test:*),Bash(make check-changed:*),Edit(/" + checkout + "/**)"; allowed != want {
				t.Errorf("--allowedTools %q, want %q", allowed, want)
			}
			var got, want map[string]any
			if err := json.Unmarshal([]byte(settings), &got); err != nil {
				t.Fatalf("--settings %q is no JSON: %v", settings, err)
			}
			filesystem := `"denyRead":["/secret"],"allowWrite":["` + gocache + `","` + gomod + `"]`
			if runtime.GOOS == "linux" {
				i := slices.IndexFunc(environ, func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") })
				if i < 0 {
					t.Fatal("the environment lacks TMPDIR")
				}
				tmp := strings.TrimPrefix(environ[i], "TMPDIR=")
				if _, err := os.Stat(tmp); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the run's TMPDIR %s outlived it: %v", tmp, err)
				}
				filesystem = `"denyRead":["/secret","/tmp","/run"],"allowRead":["` + tmp + `","` + dir + `","/repo/.git","/run/current-system","/run/wrappers"],` +
					`"allowWrite":["` + gocache + `","` + gomod + `","` + tmp + `"]`
			}
			if err := json.Unmarshal([]byte(`{"sandbox":{"enabled":true,"filesystem":{`+filesystem+
				`,"denyWrite":["/repo/.git"]}},"permissions":{"deny":["Read(/secret)"]}}`), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("--settings %v, want %v", got, want)
			}
			for _, kv := range []string{"GOCACHE=" + gocache, "GOMODCACHE=" + gomod,
				"GOPROXY=file:///host/mod/cache/download,https://proxy.example", "GOFLAGS=-tags=x -modcacherw",
				"AGENT_REVIEW_CHECKOUT=" + checkout} {
				if !slices.Contains(environ, kv) {
					t.Errorf("the environment lacks %s", kv)
				}
			}
			for _, cache := range []string{gocache, gomod} {
				if info, err := os.Stat(cache); err != nil || !info.IsDir() {
					t.Errorf("no cache directory %s: %v", cache, err)
				}
			}
		})
	}
}

// A reviewer fetches modules first from the host's download cache, found
// as go finds its module cache, then from the host's proxy or Go's
// default, into a cache of its own that it leaves removable.
func TestReviewerGoVars(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		vars []string
		want []string
	}{
		{"module cache named", []string{"GOMODCACHE=/m", "GOPATH=/p", "GOPROXY=https://x", "GOFLAGS=-v"},
			[]string{"GOPROXY=file:///m/cache/download,https://x", "GOFLAGS=-v -modcacherw"}},
		{"first GOPATH entry", []string{"GOPATH=/p" + string(os.PathListSeparator) + "/q"},
			[]string{"GOPROXY=file:///p/pkg/mod/cache/download,https://proxy.golang.org,direct", "GOFLAGS=-modcacherw"}},
		{"home", []string{"HOME=/h"},
			[]string{"GOPROXY=file:///h/go/pkg/mod/cache/download,https://proxy.golang.org,direct", "GOFLAGS=-modcacherw"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := env.New("/", c.vars...)
			want := append([]string{"GOCACHE=/r/gocache", "GOMODCACHE=/r/gomod"}, c.want...)
			if got := reviewerGoVars(e, "/r/gocache", "/r/gomod"); !slices.Equal(got, want) {
				t.Errorf("%v gives %v, want %v", c.vars, got, want)
			}
		})
	}
}

// A reviewer command that an allow rule cannot hold whole stops the run
// before claude starts, rather than reaching it as other rules.
func TestReviewerCommandRefused(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"make a,b", "go test ./...)", "go test *", " "} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, true)
			checkout := filepath.Join(t.TempDir(), "tree")
			_, err := ClaudeRun(f.ctx(t), Claude{Checkout: checkout, Agent: "security-reviewer", Prompt: "Review.",
				Schema: []byte(`{}`), Timeout: time.Minute, Log: io.Discard, RunsCode: true, Commands: []string{command}})
			if err == nil || !strings.Contains(err.Error(), "reviewer command") {
				t.Errorf("the run's error is %v, not one naming the reviewer command", err)
			}
			if _, err := os.Stat(filepath.Join(f.log, "security-reviewer-args-1")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("claude ran: %v", err)
			}
		})
	}
}

// A reviewer that runs code is not started without the git directory its
// settings deny it, where TestClaudeRunsCode starts one with it.
func TestClaudeRunsCodeWithoutGitDir(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	checkout := filepath.Join(t.TempDir(), "tree")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := ClaudeRun(f.ctx(t), Claude{Checkout: checkout, Agent: "security-reviewer", Prompt: "Review.",
		Schema: []byte(`{}`), Timeout: time.Minute, Log: io.Discard, RunsCode: true})
	if err == nil || !strings.Contains(err.Error(), "git directory") {
		t.Errorf("ClaudeRun without a git directory: %v, want it refused for that", err)
	}
	if _, err := os.Stat(filepath.Join(f.log, "security-reviewer-args-1")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("claude ran without a git directory to deny: %v", err)
	}
}

// Each path joins its list in the settings' sandbox filesystem, after what
// the list already holds, each list and object made where the settings
// name none, and settings whose sandbox is no object are refused rather
// than replaced.
func TestSandboxSettings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, settings, want string }{
		{name: "none", settings: `{"model":"m"}`,
			want: `{"model":"m","sandbox":{"filesystem":{"allowWrite":["/c"],"denyWrite":["/g"]}}}`},
		{name: "some", settings: `{"sandbox":{"filesystem":{"allowWrite":["/a"],"denyWrite":["/d"]}}}`,
			want: `{"sandbox":{"filesystem":{"allowWrite":["/a","/c"],"denyWrite":["/d","/g"]}}}`},
		{name: "no object", settings: `{"sandbox":true}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte(c.settings), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := sandboxSettings(path, map[string][]string{"allowWrite": {"/c"}, "denyWrite": {"/g"}})
			switch {
			case c.want == "" && err == nil:
				t.Errorf("%s was not refused: %s", c.settings, got)
			case c.want != "" && got != c.want:
				t.Errorf("%s with /c writable and /g not is %s (%v), want %s", c.settings, got, err, c.want)
			}
		})
	}
}

// A code-running reviewer writes its caches and never its git directory.
// On Linux, where its sandbox lets it reach every unix socket it can see,
// it sees nothing of /tmp and /run, which hold other sessions' proxy
// sockets and the host's control sockets, but its own temporary
// directory, its run directory and its git directory, wherever those are.
func TestRunSandbox(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		goos string
		want map[string][]string
	}{
		{"linux", map[string][]string{
			"allowWrite": {"/r/gocache", "/r/gomod", "/tmp/ar-1"}, "denyWrite": {"/g"},
			"denyRead":  {"/tmp", "/run"},
			"allowRead": {"/tmp/ar-1", "/r", "/g", "/run/current-system", "/run/wrappers"}}},
		{"darwin", map[string][]string{
			"allowWrite": {"/r/gocache", "/r/gomod"}, "denyWrite": {"/g"}}},
	} {
		t.Run(c.goos, func(t *testing.T) {
			t.Parallel()
			if got := runSandbox(c.goos, "/r", "/g", "/tmp/ar-1"); !reflect.DeepEqual(got, c.want) {
				t.Errorf("the sandbox paths on %s are %v, want %v", c.goos, got, c.want)
			}
		})
	}
}

// The reviewers that try to break a change run its code with the clone's
// reviewer commands, and the walkthrough only reads. Only claude's first
// run of each matters, so the walkthrough's reply is checked against an
// empty diff and may fail.
func TestReviewersThatRunCode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		reviewer, agent string
		runsCode        bool
	}{
		{reviewer: "security", agent: "security-reviewer", runsCode: true},
		{reviewer: "guide", agent: "review-guide", runsCode: false},
	} {
		t.Run(c.reviewer, func(t *testing.T) {
			t.Parallel()
			f := setUpFake(t, true)
			answer := withCheckouts(f.git, f.common)
			f.git = func(dir string, e []string, stdin []byte, args []string) ([]byte, string, int) {
				if _, rest := aim(dir, args); len(rest) > 0 && rest[0] == "diff" && !slices.Contains(rest, "--name-only") {
					return nil, "", 0
				}
				return answer(dir, e, stdin, args)
			}
			writeSettings(t, f, `{"reviewerCommands":["make check-changed"]}`)
			f.runDelegate(t, "--reviewer", c.reviewer, "--plan", f.plan, f.base+"..HEAD")
			args, _ := f.claudeRun(t, c.agent, 1)
			allowed, _ := flagValue(args, "--allowedTools")
			if strings.Contains(allowed, "Bash(make check-changed:*)") != c.runsCode {
				t.Errorf("--allowedTools %q, want the clone's command there: %v", allowed, c.runsCode)
			}
			settings, _ := flagValue(args, "--settings")
			if denied := strings.Contains(settings, `"denyWrite":["`+f.common+`"]`); denied != c.runsCode {
				t.Errorf("--settings %q, want %s denied writes: %v", settings, f.common, c.runsCode)
			}
		})
	}
}

// A command Claude Code refused a headless reviewer reaches its round's
// unverified list in the record, whether the reviewer replied or ran out of
// turns, and running out of turns is not asked again.
func TestRefusalsReachRecord(t *testing.T) {
	t.Parallel()
	const refused = "Claude Code refused Bash: go version"
	for _, c := range []struct {
		name, fixture, reviewer, agent string
		structured                     any
		code                           int
		dropped                        string
	}{
		{name: "with output", fixture: "claude-denied.json", reviewer: "security", agent: "security-reviewer",
			structured: securityReply(), code: 0},
		{name: "max turns", fixture: "claude-maxturns.json", reviewer: "security", agent: "security-reviewer",
			code: 4, dropped: "Reached maximum number of turns"},
		{name: "diagrammer", fixture: "claude-maxturns.json", reviewer: "diagram", agent: "diagrammer",
			code: 4, dropped: "Reached maximum number of turns"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var doc map[string]any
			if err := json.Unmarshal(must(os.ReadFile("testdata/"+c.fixture)), &doc); err != nil {
				t.Fatal(err)
			}
			if c.structured != nil {
				doc["structured_output"] = c.structured
			}
			f := setUpFake(t, true)
			f.git = withCheckouts(f.git, f.common)
			f.claudeSays(t, c.agent, string(must(json.Marshal(doc))))
			if code, _, stderr := f.runDelegate(t, "--reviewer", c.reviewer, "--plan", f.plan, f.base+"..HEAD"); code != c.code {
				t.Fatalf("exit %d, want %d\n%s", code, c.code, stderr)
			}
			code, stdout, stderr := f.delegateCmd(t, "show", f.base+"..HEAD")
			var doc2 ShowDoc
			if code != 0 || json.Unmarshal([]byte(stdout), &doc2) != nil || doc2.Range == nil || len(doc2.Range.Rounds) != 1 {
				t.Fatalf("show: exit %d\n%s\n%s", code, stdout, stderr)
			}
			round := doc2.Range.Rounds[0]
			if n := strings.Count(strings.Join(round.Unverified, "\n"), refused); n != 1 {
				t.Errorf("unverified holds %q %d times, not once: %q", refused, n, round.Unverified)
			}
			dropped := strings.Join(round.Dropped, "\n")
			if c.dropped != "" && !strings.Contains(dropped, c.dropped) || strings.Contains(dropped, "did not fit twice") {
				t.Errorf("dropped %q, want it to say %q and ask once", round.Dropped, c.dropped)
			}
		})
	}
}

// withCheckouts is git answering as answer does, but making the review
// checkouts it is asked for as empty directories, recorded under common.
func withCheckouts(answer git.Answer, common string) git.Answer {
	made := map[string]bool{}
	var mu sync.Mutex
	return func(dir string, e []string, stdin []byte, args []string) ([]byte, string, int) {
		at, rest := aim(dir, args)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(rest) == 6 && strings.Join(rest[:4], " ") == "worktree add --quiet --detach":
			made[rest[4]] = true
			if err := os.MkdirAll(rest[4], 0o755); err != nil {
				return nil, err.Error(), 128
			}
			return nil, "", 0
		case made[at] && strings.Join(rest, " ") == "rev-parse --absolute-git-dir":
			return []byte(filepath.Join(common, "worktrees", filepath.Base(filepath.Dir(at))) + "\n"), "", 0
		case len(rest) >= 2 && rest[0] == "worktree" && rest[1] == "remove":
			return nil, "", 0
		}
		return answer(dir, e, stdin, args)
	}
}

// A refusal names the tool and what it was given, redacted, then capped.
func TestRefusalLine(t *testing.T) {
	t.Parallel()
	token := "ghp_" + strings.Repeat("A1b2C3d4", 5)
	for _, c := range []struct {
		name, tool, input string
		want              func(string) bool
	}{
		{name: "command", tool: "Bash", input: `{"command":"go test ./...","description":"Run the tests"}`,
			want: func(s string) bool { return s == "Claude Code refused Bash: go test ./..." }},
		{name: "file", tool: "Edit", input: `{"file_path":"/x/y.go","old_string":"a","new_string":"b"}`,
			want: func(s string) bool { return s == "Claude Code refused Edit: /x/y.go" }},
		{name: "other", tool: "WebFetch", input: `{"url":"https://example.com"}`,
			want: func(s string) bool { return s == `Claude Code refused WebFetch: {"url":"https://example.com"}` }},
		{name: "secret", tool: "Bash", input: `{"command":"curl -H 'Authorization: token ` + token + `'"}`,
			want: func(s string) bool {
				return strings.HasPrefix(s, "Claude Code refused Bash: curl") && !strings.Contains(s, token)
			}},
		{name: "long", tool: "Bash", input: `{"command":"` + strings.Repeat("x", 4096) + `"}`,
			want: func(s string) bool { return len(s) < 1024 && strings.HasPrefix(s, "Claude Code refused Bash: xxx") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := refusalLine(c.tool, json.RawMessage(c.input)); !c.want(got) {
				t.Errorf("refusalLine(%s, %s) = %q", c.tool, c.input, got)
			}
		})
	}
}

// A run's refusals reach its round's unverified list once each, after the
// reviewer's own, whether or not the run gave output.
func TestRefusalsRecorded(t *testing.T) {
	t.Parallel()
	const denial = "Claude Code refused Bash: go version"
	for _, c := range []struct {
		name string
		run  typeRun
		want []string
	}{
		{name: "with output", run: typeRun{name: "security", out: &Output{Unverified: []string{"the callers"}},
			denials: []string{denial, denial}}, want: []string{"the callers", denial}},
		{name: "without output", run: typeRun{name: "security", why: "the turns ran out", denials: []string{denial}},
			want: []string{denial}},
		{name: "none", run: typeRun{name: "security", out: &Output{Unverified: []string{"the callers"}}},
			want: []string{"the callers"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var rec record.Range
			run := c.run
			appendRuns(&rec, []*typeRun{&run}, time.Now(), nil, nil)
			if len(rec.Rounds) != 1 || !slices.Equal(rec.Rounds[0].Unverified, c.want) {
				t.Errorf("rounds %+v, want one whose unverified is %q", rec.Rounds, c.want)
			}
		})
	}
}
