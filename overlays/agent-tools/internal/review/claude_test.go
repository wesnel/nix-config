package review

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
