package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/loop"
	"github.com/wesnel/agent-tools/internal/record"
)

// delegateCmd runs `agent-review` with args and returns its exit status,
// stdout and stderr, in f's Env.
func (f *fixture) delegateCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(f.ctx(t), args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// A pull request's text is redacted before it is capped, so a secret the
// cap would cut is redacted whole.
func TestPRInputsRedactThenCap(t *testing.T) {
	t.Parallel()
	token := "ghp_" + strings.Repeat("A1b2C3d4", 5)
	near := func(limit int) string { return strings.Repeat("x", limit-len("\n[cut]")-24) + " " + token }
	fake := productionSeams()
	fake.refreshThreads = func(context.Context, string, int) ([]loop.Thread, error) {
		return []loop.Thread{{ID: "PRRT_1", Path: "r.go", Comments: []loop.ThreadComment{{Author: "alice", Body: near(64 << 10)}}}}, nil
	}
	s := &source{owner: "o", repo: "r", number: 7, pr: &PR{Head: strings.Repeat("1", 40), Body: near(32 << 10)}}
	var in inputs
	if err := prInputs(withSeams(t.Context(), fake), s, &in, io.Discard); err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"claims": in.goal, "threads": in.items} {
		if strings.Contains(text, "ghp_") {
			t.Errorf("a token's prefix reaches the %s: %q", what, text[strings.Index(text, "ghp_"):])
		}
	}
}

// writeGoldens puts R1's golden records of owner/repo#12 where show reads
// them, in the Env of the fixture it returns, whose directory is outside
// any repository.
func writeGoldens(t *testing.T) (*fixture, string, string) {
	t.Helper()
	f := &fixture{env: env.Process().In(t.TempDir()).Set("XDG_STATE_HOME=" + t.TempDir())}
	dir := filepath.Join(record.Dir(f.env), "owner", "repo")
	os.MkdirAll(dir, 0o700)
	rangeFile := filepath.Join(dir, "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432..1a2b3c4d5e6f708192a3b4c5d6e7f80912345678.org")
	prFile := filepath.Join(dir, "pr-12.org")
	os.WriteFile(rangeFile, must(os.ReadFile("../record/testdata/range.golden.org")), 0o600)
	os.WriteFile(prFile, must(os.ReadFile("../record/testdata/pr.golden.org")), 0o600)
	return f, rangeFile, prFile
}

// diagrams are the objects anywhere in v holding a string id and a string
// mermaid, as review-guide reads them.
func diagrams(v any) []map[string]any {
	var found []map[string]any
	switch v := v.(type) {
	case map[string]any:
		id, okID := v["id"].(string)
		_, okMermaid := v["mermaid"].(string)
		if okID && okMermaid && id != "" {
			found = append(found, v)
		}
		for _, x := range v {
			found = append(found, diagrams(x)...)
		}
	case []any:
		for _, x := range v {
			found = append(found, diagrams(x)...)
		}
	}
	return found
}

// show prints a pull request's newest review and its threads as one JSON
// document, in which each diagram, and nothing else, holds a string id and
// mermaid.
func testShowLinkedComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, node, state, body string
		fail                    bool
	}{
		{"edited", `{"id":"PRRC_1","body":"edited in GitHub","url":"https://github.com/owner/repo/pull/12#discussion_r1","pullRequestReview":{"state":"PENDING"}}`, "pending", "edited in GitHub", false},
		{"submitted", `{"id":"PRRC_1","body":"submitted text","url":"https://github.com/owner/repo/pull/12#discussion_r1","pullRequestReview":{"state":"COMMENTED"}}`, "submitted", "submitted text", false},
		{"deleted", `null`, "deleted", "", false},
		{"unreadable", `null`, "unknown", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, rangePath, prPath := writeGoldens(t)
			r, err := record.ReadRange(rangePath)
			if err != nil {
				t.Fatal(err)
			}
			err = record.Update(prPath, func(p *record.PR) error {
				p.Threads[0].Finding = r.Base + ".." + r.Head + " F1"
				p.Threads[0].Comment = "PRRC_1"
				p.Threads[1].Finding = strings.Repeat("a", 40) + ".." + r.Head + " F2"
				p.Threads[1].Comment = "PRRC_other_range"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			f.seams = productionSeams()
			f.seams.mermaid = nil
			calls := 0
			// GitHub is external; null nodes and read errors are distinct outcomes.
			f.seams.graphQL = func(_ context.Context, _ string, vars map[string]any, out any) error {
				calls++
				ids, _ := json.Marshal(vars["ids"])
				if string(ids) != `["PRRC_1"]` {
					t.Errorf("looked up wrong links: %s", ids)
				}
				if tc.fail {
					return errors.New("GitHub read refused")
				}
				return json.Unmarshal([]byte(`{"nodes":[`+tc.node+`]}`), out)
			}
			code, stdout, stderr := f.delegateCmd(t, "show", "owner/repo#12")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			var doc struct {
				Range struct {
					Findings []struct {
						Comment *struct{ ID, State, Body, URL string }
					}
				}
			}
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatal(err)
			}
			c := doc.Range.Findings[0].Comment
			if c == nil {
				t.Fatal("linked finding has no live comment")
			}
			if c.ID != "PRRC_1" || c.State != tc.state || c.Body != tc.body {
				t.Errorf("comment: %+v", c)
			}
			if tc.body != "" && c.URL != "https://github.com/owner/repo/pull/12#discussion_r1" {
				t.Errorf("URL %q", c.URL)
			}
			if calls != 1 || doc.Range.Findings[1].Comment != nil {
				t.Errorf("calls %d; foreign range linked", calls)
			}
		})
	}
}

func TestShow(t *testing.T) {
	t.Run("linked_comment", testShowLinkedComment)
	t.Parallel()
	f, _, _ := writeGoldens(t)
	f.seams = productionSeams()
	f.seams.mermaid = func(j string) (string, error) { return "flowchart TD\n  n1[\"load\"]", nil }

	code, stdout, stderr := f.delegateCmd(t, "show", "owner/repo#12")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	var doc any
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if found := diagrams(doc); len(found) != 1 || found[0]["id"] != "D1" || found[0]["mermaid"] != "flowchart TD\n  n1[\"load\"]" {
		t.Errorf("diagrams %v", found)
	}
	var shown ShowDoc
	must(0, json.Unmarshal([]byte(stdout), &shown))
	if shown.Range == nil || shown.Range.PR != 12 || len(shown.Range.Walkthrough) != 2 || len(shown.Range.Findings) != 5 ||
		shown.Range.Counts.Open != 1 || shown.Range.Counts.Deferred != 1 || shown.Range.Counts.Operator != 1 ||
		len(shown.Range.Rounds) != 2 || shown.PR == nil || shown.PR.Number != 12 || len(shown.PR.Threads) == 0 {
		t.Errorf("document %+v", shown)
	}

	// Without a renderer, a diagram is shown without Mermaid.
	f.seams.mermaid = nil
	_, stdout, _ = f.delegateCmd(t, "show", "owner/repo#12")
	must(0, json.Unmarshal([]byte(stdout), &doc))
	if found := diagrams(doc); len(found) != 0 {
		t.Errorf("diagrams without a renderer: %v", found)
	}

	if code, _, stderr := f.delegateCmd(t, "show", "owner/repo#13"); code != 2 || !strings.Contains(stderr, "agent-review owner/repo#13") {
		t.Errorf("no review: exit %d\n%s", code, stderr)
	}
}

// settle sets a finding's keyword, target and reason in its record, the
// one hand change to a record, and refuses what the outcome cannot hold.
// A record kept under OWNER/NAME is written under ranges/, and left as it
// was.
func TestSettle(t *testing.T) {
	t.Parallel()
	f, old, _ := writeGoldens(t)
	before := must(os.ReadFile(old))
	rangeFile := filepath.Join(record.Dir(f.env), "ranges", filepath.Base(old))
	reason := filepath.Join(t.TempDir(), "reason.md")
	os.WriteFile(reason, []byte("Fixed in the next commit.\n"), 0o644)

	code, stdout, stderr := f.delegateCmd(t, "settle", "owner/repo#12", "F1", "fix", "--reason-file", reason)
	if code != 0 || !strings.Contains(stdout, `"state": "FIX"`) {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if after := must(os.ReadFile(old)); !bytes.Equal(after, before) {
		t.Errorf("the record under owner/repo changed:\n%s", after)
	}
	rec := must(record.ReadRange(rangeFile))
	if rec.Findings[0].State != record.Fix || rec.Findings[0].Reason != "Fixed in the next commit." {
		t.Errorf("F1 %+v", rec.Findings[0])
	}
	if code, _, stderr := f.delegateCmd(t, "settle", "owner/repo#12", "F3", "duplicate-of", "--target", "F1"); code != 0 {
		t.Errorf("duplicate-of F1: exit %d\n%s", code, stderr)
	}
	if rec := must(record.ReadRange(rangeFile)); rec.Findings[2].State != record.Duplicate || rec.Findings[2].OutcomeTarget != "F1" {
		t.Errorf("F3 %+v", rec.Findings[2])
	}
	for name, args := range map[string][]string{
		"an unknown outcome":            {"F1", "won't"},
		"duplicate-of without --target": {"F1", "duplicate-of"},
		"duplicate-of itself":           {"F1", "duplicate-of", "--target", "F1"},
		"--target with fix":             {"F1", "fix", "--target", "F2"},
		"an unknown finding":            {"F9", "fix"},
	} {
		code, _, stderr := f.delegateCmd(t, append([]string{"settle", "owner/repo#12"}, args...)...)
		refused(t, name, code, stderr)
	}

	// A record edited by hand is refused every write.
	data := must(os.ReadFile(rangeFile))
	os.WriteFile(rangeFile, bytes.Replace(data, []byte("*** OPERATOR F4"), []byte("*** OPERATOR F4 by hand"), 1), 0o600)
	if code, _, stderr := f.delegateCmd(t, "settle", "owner/repo#12", "F2", "rebut"); code != record.DriftExit ||
		!strings.Contains(stderr, "structure check") {
		t.Errorf("a drifted record: exit %d\n%s", code, stderr)
	}
	var drift *record.DriftError
	if _, err := record.ReadRange(rangeFile); !errors.As(err, &drift) {
		t.Errorf("the hand edit was written over: %v", err)
	}
	if code, _, _ := f.delegateCmd(t, "show", "owner/repo#12"); code != record.DriftExit {
		t.Errorf("show with a drifted range record: exit %d", code)
	}
}

// Each outcome settle takes keeps its own keyword in the record, the one
// show, counts and review-guide read the finding's outcome from.
func TestSettleOutcomeKeywords(t *testing.T) {
	t.Parallel()
	f, old, _ := writeGoldens(t)
	rangeFile := filepath.Join(record.Dir(f.env), "ranges", filepath.Base(old))
	for _, c := range []struct {
		args    []string
		keyword string
	}{
		{[]string{"fix"}, "FIX"},
		{[]string{"propose"}, "PROPOSE"},
		{[]string{"rebut"}, "REBUT"},
		{[]string{"defer"}, "DEFER"},
		{[]string{"duplicate-of", "--target", "F1"}, "DUPLICATE"},
		{[]string{"belongs-in", "--target", "other-branch"}, "BELONGS"},
		{[]string{"needs-operator"}, "OPERATOR"},
		{[]string{"open"}, "OPEN"},
	} {
		t.Run(c.args[0], func(t *testing.T) {
			if code, _, stderr := f.delegateCmd(t, append([]string{"settle", "owner/repo#12", "F2"}, c.args...)...); code != 0 {
				t.Fatalf("exit %d\n%s", code, stderr)
			}
			if got := string(must(record.ReadRange(rangeFile)).Findings[1].State); got != c.keyword {
				t.Errorf("the record keeps %s, want %s", got, c.keyword)
			}
		})
	}
}

// Settling a range with no record, as after a fixup moved its tip, is
// refused naming each record under the same base, BASE..TIP with its open
// findings, and one that fails its structure check as unreadable.
func TestSettleNoRecord(t *testing.T) {
	t.Parallel()
	t.Run("records under the base", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		earlier, drifted := strings.Repeat("1", 40), strings.Repeat("2", 40)
		writeRange(t, f.env, f.base, earlier, []record.Finding{
			{ID: "F1", State: record.Open, Title: "Guard the nil map", Reviewer: "codex", Round: 1, Kind: "bug"},
			{ID: "F2", State: record.Fix, Title: "Already fixed", Reviewer: "codex", Round: 1, Kind: "bug"},
		})

		path := writeRange(t, f.env, f.base, drifted, nil)
		os.WriteFile(path, append(must(os.ReadFile(path)), "* by hand\n"...), 0o600)
		settled := strings.Repeat("5", 40)
		writeRange(t, f.env, f.base, settled, []record.Finding{
			{ID: "F1", State: record.Rebut, Title: "Rebutted", Reviewer: "codex", Round: 1, Kind: "bug"},
		})

		writeRange(t, f.env, strings.Repeat("3", 40), strings.Repeat("4", 40), []record.Finding{
			{ID: "F1", State: record.Open, Title: "Another base", Reviewer: "codex", Round: 1, Kind: "bug"},
		})

		code, _, stderr := f.delegateCmd(t, "settle", f.base+"..HEAD", "F1", "fix")
		refused(t, "a moved tip", code, stderr)
		for _, want := range []string{
			"there is no review of " + f.base + "..HEAD to settle",
			f.base + ".." + earlier + ": F1 Guard the nil map\n",
			f.base + ".." + drifted + ": unreadable",
			f.base + ".." + settled + ": no open findings",
		} {
			if !strings.Contains(stderr, want) {
				t.Errorf("the refusal does not say %q:\n%s", want, stderr)
			}
		}
		for _, unwanted := range []string{"Already fixed", "Rebutted", "Another base"} {
			if strings.Contains(stderr, unwanted) {
				t.Errorf("the refusal names %q:\n%s", unwanted, stderr)
			}
		}
	})
	t.Run("no record under the base", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		writeRange(t, f.env, strings.Repeat("3", 40), strings.Repeat("4", 40), nil)
		code, _, stderr := f.delegateCmd(t, "settle", f.base+"..HEAD", "F1", "fix")
		refused(t, "no record", code, stderr)
		want := "there is no review of " + f.base + "..HEAD to settle; run `agent-review " + f.base + "..HEAD` first\n"
		if !strings.HasSuffix(stderr, want) {
			t.Errorf("refusal %q, want it to end %q", stderr, want)
		}
	})
	t.Run("records that cannot be listed", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		dir := filepath.Dir(writeRange(t, f.env, f.base, strings.Repeat("1", 40), nil))
		os.Chmod(dir, 0o300)
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
		code, _, stderr := f.delegateCmd(t, "settle", f.base+"..HEAD", "F1", "fix")
		refused(t, "an unlistable directory", code, stderr)
		want := "there is no review of " + f.base + "..HEAD to settle; run `agent-review " + f.base + "..HEAD` first\n"
		if !strings.HasSuffix(stderr, want) {
			t.Errorf("refusal %q, want it to end %q", stderr, want)
		}
	})
}

// writeRange writes the record of base..head in o/r, kept where e keeps
// records, holding findings, and returns its path.
func writeRange(t *testing.T, e env.Env, base, head string, findings []record.Finding) string {
	t.Helper()
	path := must(record.RangeFile(e, base, head))
	if err := record.Update(path, func(r *record.Range) error {
		*r = record.Range{Repo: "o/r", Base: base, Head: head, Title: "t", Updated: time.Now(), Findings: findings,
			Rounds: []record.Round{{ID: "R1", Reviewer: "codex", Model: "m", At: time.Now(), RedCheck: "absent"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

// replyJSON takes the structured output, else the last fenced json block,
// else the last JSON object of the result.
func TestReplyJSON(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, structured, result, want string
	}{
		{"structured", `{"a": 1}`, "```json\n{\"b\": 2}\n```", `{"a": 1}`},
		{"null structured", `null`, "```json\n{\"b\": 2}\n```", `{"b": 2}`},
		{"last fenced", ``, "```json\n{\"b\": 1}\n```\n```json\n{\"b\": 2}\n```", `{"b": 2}`},
		{"last object", ``, `x {"a": "}{"} y {"b": {"c": 2}} z {`, `{"b": {"c": 2}}`},
		{"none", ``, "no JSON", ``},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := replyJSON(json.RawMessage(c.structured), c.result)
			var bad badReply
			if got != c.want || (c.want == "") != errors.As(err, &bad) {
				t.Errorf("%q, %v; want %q", got, err, c.want)
			}
		})
	}
}
