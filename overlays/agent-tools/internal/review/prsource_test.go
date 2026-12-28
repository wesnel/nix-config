package review

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

// The pull request o/r#7, as GitHub reports it and as a fetch of it
// gets it: its head commit, and that head's merge base with main.
const (
	prHead = "9b3e6c1a5f0d2b7e4c8a1f6d3e0b9c2a7f5d4e18"
	prBase = startID
)

// prWorld is a pull request's GitHub and git for Fetch: what GitHub reports
// and what git answers, and what each was asked.
type prWorld struct {
	t     *testing.T
	cache string
	// pr is GitHub's pullRequest; fetched is the commit git's fetch gets.
	pr      map[string]any
	fetched string

	mu      sync.Mutex
	queries []string
	calls   []prCall
}

// prCall is one git command Fetch ran: where, with what environment and
// arguments.
type prCall struct {
	dir  string
	env  []string
	args []string
}

func newPRWorld(t *testing.T) *prWorld {
	t.Helper()
	return &prWorld{t: t, cache: t.TempDir(), fetched: prHead, pr: map[string]any{
		"url": "https://github.com/o/r/pull/7", "title": "Make A two", "body": "", "headRefOid": prHead,
		"baseRefName": "main", "author": map[string]any{"login": "author"},
		"closingIssuesReferences": map[string]any{"nodes": []any{map[string]any{"number": 3, "title": "A", "body": "b"}}},
	}}
}

// ctx is w's GitHub and git, in an Env whose user config git must not read.
func (w *prWorld) ctx() context.Context {
	e := env.New(w.t.TempDir(), "XDG_CACHE_HOME="+w.cache, "HOME="+w.t.TempDir(),
		"GIT_CONFIG_GLOBAL=/home/u/.gitconfig", "GIT_DIR=/elsewhere/.git", "GIT_ASKPASS=/bin/askpass")
	s := productionSeams()
	s.graphQL = func(_ context.Context, query string, _ map[string]any, out any) error {
		w.mu.Lock()
		w.queries = append(w.queries, query)
		w.mu.Unlock()
		data := must(json.Marshal(map[string]any{"viewer": map[string]any{"login": "reviewer"},
			"repository": map[string]any{"pullRequest": w.pr}}))
		return json.Unmarshal(data, out)
	}
	s.remoteURL = func(slug string) string { return "https://github.com/" + slug + ".git" }
	return git.Fake(withSeams(env.With(w.t.Context(), e), s), w.answer)
}

// answer is git: the fetch gets w.fetched as the head, whose merge base
// with the base branch is prBase.
func (w *prWorld) answer(dir string, env []string, _ []byte, args []string) ([]byte, string, int) {
	w.mu.Lock()
	w.calls = append(w.calls, prCall{dir, env, args})
	w.mu.Unlock()
	rest := args
	for len(rest) >= 2 && rest[0] == "-c" {
		rest = rest[2:]
	}
	switch line := strings.Join(rest, " "); {
	case strings.HasPrefix(line, "init --quiet --bare "), strings.HasPrefix(line, "fetch "):
		return nil, "", 0
	case line == "rev-parse --verify refs/pr-review/head^{commit}":
		return []byte(w.fetched + "\n"), "", 0
	case line == "rev-parse --verify refs/review-watch/default^{commit}":
		return []byte(w.fetched + "\n"), "", 0
	case line == "merge-base refs/pr-review/base "+prHead:
		return []byte(prBase + "\n"), "", 0
	}
	w.t.Errorf("git %q has no answer", args)
	return nil, "fatal: no answer\n", 128
}

// commands are the git commands Fetch ran, each without the safe
// configuration, which every one of them must carry.
func (w *prWorld) commands() []string {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, c := range w.calls {
		prefix := safe("https")
		if len(c.args) < len(prefix) || !slices.Equal(c.args[:len(prefix)], prefix) {
			w.t.Errorf("git %q runs without the safe configuration %q", c.args, prefix)
			continue
		}
		out = append(out, strings.Join(c.args[len(prefix):], " "))
	}
	return out
}

func TestFetchDefault(t *testing.T) {
	t.Parallel()
	t.Run("fetches the remote's default branch into the clone", func(t *testing.T) {
		t.Parallel()
		w := newPRWorld(t)
		clone := t.TempDir()
		got, err := FetchDefault(w.ctx(), "o/r", clone)
		if err != nil || got != prHead {
			t.Fatalf("got %q, %v, want %s", got, err, prHead)
		}
		want := []string{
			"fetch --quiet --no-tags --no-recurse-submodules --no-write-fetch-head https://github.com/o/r.git " +
				"+HEAD:refs/review-watch/default",
			"rev-parse --verify refs/review-watch/default^{commit}",
		}
		if got := w.commands(); !slices.Equal(got, want) {
			t.Errorf("git ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, c := range w.calls {
			if c.dir != clone {
				t.Errorf("git %q ran in %s, not the clone", c.args, c.dir)
			}
		}
	})
	t.Run("refuses a name that is no repository", func(t *testing.T) {
		t.Parallel()
		w := newPRWorld(t)
		if _, err := FetchDefault(w.ctx(), "o/..", t.TempDir()); err == nil || len(w.calls) != 0 {
			t.Errorf("got %v after %d git commands, want a refusal and none", err, len(w.calls))
		}
	})
}

func TestFetch(t *testing.T) {
	t.Parallel()
	top := func(w *prWorld) string { return filepath.Join(w.cache, "pr-review", "o", "r", "7") }

	t.Run("first round", func(t *testing.T) {
		t.Parallel()
		w := newPRWorld(t)
		pr, err := Fetch(w.ctx(), "o/r", 7, "")
		if err != nil {
			t.Fatal(err)
		}
		if pr.Head != prHead || pr.Base != prBase || pr.BaseRef != "main" || pr.Title != "Make A two" || pr.Own {
			t.Errorf("fetched %+v, want head %s and base %s", pr, prHead, prBase)
		}
		if pr.Clone != filepath.Join(top(w), "clone") || pr.Dir != filepath.Join(top(w), prHead[:12]) || pr.Refs != "refs/pr-review" {
			t.Errorf("clone %s, review %s, refs %s", pr.Clone, pr.Dir, pr.Refs)
		}
		if info, err := os.Stat(pr.Dir); err != nil || !info.IsDir() {
			t.Errorf("no review directory: %v", err)
		}
		if len(pr.Issues) != 1 || pr.Issues[0].Number != 3 {
			t.Errorf("issues: %+v", pr.Issues)
		}
		// Bare, so that nothing on this side checks the pull request out
		// but Checkout.
		want := []string{
			"init --quiet --bare " + pr.Clone,
			"fetch --quiet --no-tags --no-recurse-submodules --no-write-fetch-head https://github.com/o/r.git " +
				"+refs/pull/7/head:refs/pr-review/head +refs/heads/main:refs/pr-review/base",
			"rev-parse --verify refs/pr-review/head^{commit}",
			"merge-base refs/pr-review/base " + prHead,
		}
		if got := w.commands(); !slices.Equal(got, want) {
			t.Errorf("git ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, q := range w.queries {
			if strings.HasPrefix(strings.TrimSpace(q), "mutation") {
				t.Errorf("a write reached GitHub: %s", q)
			}
		}
	})

	// git reads neither the caller's config nor its repository, runs no
	// LFS filter, never prompts, and gets the gh login's credential helper
	// on the fetch alone.
	t.Run("environment", func(t *testing.T) {
		t.Parallel()
		w := newPRWorld(t)
		if _, err := Fetch(w.ctx(), "o/r", 7, ""); err != nil {
			t.Fatal(err)
		}
		for _, c := range w.calls {
			for _, kv := range []string{"GIT_CONFIG_GLOBAL=/home/u/.gitconfig", "GIT_DIR=/elsewhere/.git", "GIT_ASKPASS=/bin/askpass"} {
				if slices.Contains(c.env, kv) {
					t.Errorf("git %q runs with %s", c.args, kv)
				}
			}
			for _, kv := range append([]string{"GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1"}, gitenv.NoConfig...) {
				if !slices.Contains(c.env, kv) {
					t.Errorf("git %q runs without %s", c.args, kv)
				}
			}
			fetch := slices.Contains(c.args, "fetch")
			if helper := slices.Contains(c.env, "GIT_CONFIG_VALUE_0=!gh auth git-credential"); helper != fetch {
				t.Errorf("git %q has the credential helper: %v", c.args, helper)
			}
		}
	})

	// The next round fetches into the same clone.
	t.Run("next round", func(t *testing.T) {
		t.Parallel()
		w := newPRWorld(t)
		if err := os.MkdirAll(filepath.Join(top(w), "clone"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Fetch(w.ctx(), "o/r", 7, ""); err != nil {
			t.Fatal(err)
		}
		for _, c := range w.commands() {
			if strings.HasPrefix(c, "init ") {
				t.Errorf("the clone was made again: %s", c)
			}
		}
	})

	// A head other than the one GitHub reports, such as one pushed between
	// the query and the fetch, is refused.
	t.Run("pins the head", func(t *testing.T) {
		t.Parallel()
		w := newPRWorld(t)
		w.fetched = grownID
		_, err := Fetch(w.ctx(), "o/r", 7, "")
		if err == nil || !strings.Contains(err.Error(), grownID) {
			t.Fatalf("a head that moved was accepted: %v", err)
		}
		if _, err := os.Stat(filepath.Join(top(w), prHead[:12])); err == nil {
			t.Error("a review directory was made for an unpinned head")
		}
	})

	for _, c := range []struct {
		name  string
		field string
		value any
	}{{"head", "headRefOid", "HEAD"}, {"base branch", "baseRefName", "-x"}, {"base branch", "baseRefName", "a:b"}} {
		t.Run("refuses GitHub's "+c.name+"/"+c.value.(string), func(t *testing.T) {
			t.Parallel()
			w := newPRWorld(t)
			w.pr[c.field] = c.value
			if _, err := Fetch(w.ctx(), "o/r", 7, ""); err == nil {
				t.Errorf("%s %q was taken", c.name, c.value)
			}
			for _, cmd := range w.commands() {
				if strings.HasPrefix(cmd, "fetch ") {
					t.Errorf("fetched with %s %q", c.name, c.value)
				}
			}
		})
	}

	for _, c := range []struct {
		slug   string
		number int
	}{{"o/..", 7}, {"../r", 7}, {"o/r/x", 7}, {"o", 7}, {"o/r", 0}, {"o/r", -1}, {".git/r", 7}} {
		t.Run("refuses/"+c.slug+"#"+strconv.Itoa(c.number), func(t *testing.T) {
			t.Parallel()
			w := newPRWorld(t)
			if _, err := Fetch(w.ctx(), c.slug, c.number, ""); err == nil {
				t.Errorf("%s#%d was fetched", c.slug, c.number)
			}
			if len(w.queries) != 0 || len(w.calls) != 0 {
				t.Errorf("asked GitHub %d times and git %d times", len(w.queries), len(w.calls))
			}
		})
	}
}
