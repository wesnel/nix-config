package loop

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
)

// The commits of pushStack's and TestCheckPatches's checkouts, from real git.
const (
	// stackMainID is main: "Start", adding f.
	stackMainID = "2c7ecd8bfda7e58ab7ade4ce77aea8adae435717"
	// oldLowerID is lower on GitHub, "Add a" on main, and oldUpperID upper
	// on GitHub, "Add c" on it.
	oldLowerID = "bac91371d0edffa98e89282bba38167d8d1c924f"
	oldUpperID = "e082f7550db52234bace0810c4480039f70bef85"
	// lowerID is lower here, "fixup! Add a" on oldLowerID, and upperID
	// upper here, "Add c" rebased onto it.
	lowerID = "a3c263410a7a0fb1f4b10e8966af140d28b5ca8e"
	upperID = "8b488693e23f4a64e07dc88a138c1d52e090fc7a"
	// moreID is "Add more", a plain empty commit on lowerID.
	moreID = "3e9c693a39ccce429cff920842c1e51d253b5763"
	// subdirID is "Add d/e/x" on lowerID.
	subdirID = "6a2612a1801dfc62f6dc5e242d8a9ff7198fa9e0"
	// amendedID is oldLowerID amended to make a "a rewritten", and
	// reindentedID amended to indent it.
	amendedID    = "df3fda057af0f31b929cac8a38239982b8a20eba"
	reindentedID = "9a95d3d7c53bda221922dbf912c9d28e8784e04b"

	// TestCheckPatches's commits on stackMainID: sideID "Side" and prID
	// "PR" each change f; mergedID merges them, and remergedID is it
	// amended with another resolution; emptyID is an empty "Note" on
	// remergedID, and reemptyID it with another date; pointedID adds an
	// ignored submodule, and repointedID points it elsewhere; relativeID
	// changes f and adds sub/s, and rerelativeID changes f again.
	sideID       = "bc2ee786c2ec9c206c03c45a20ac29440cf59a64"
	prID         = "95ffcbe79d7df767ccb83ab042c0c429563b615b"
	mergedID     = "dd3766f4683cf6a782a2ca5209f24f9d010a074a"
	remergedID   = "a951f582d0a8037f81b1d8837139acf966bb450b"
	emptyID      = "2eae32b294136a42f668ad764e454a9dd197d5e9"
	reemptyID    = "e6426f8a4da98628216083b7b4633f5e0040f543"
	pointedID    = "b1d3b88ed0694230e838f4e6b3f9fb6efe61f4bd"
	repointedID  = "cdf9f4d752bd159d30745637a593d29e382469ae"
	relativeID   = "eff307551577d8e26e12172632236452d0eda37b"
	rerelativeID = "5054c1d19a4ca2c180b653fb028dd1c6a4d5316d"
)

// fakeRefs answers what Push asks GitHub, for the viewer "me" in o/r: the
// open PRs, with their heads; Git objects, named by the SHA they hash to,
// as GitHub does; and updateRefs, which like GitHub moves each ref only
// from its beforeOid and only to a commit it has. It is a fake because a
// test must not reach GitHub.
type fakeRefs struct {
	// heads are each branch's head on GitHub.
	heads map[string]string
	// uploaded are the commits Push created on GitHub.
	uploaded map[string]bool
	prs      map[string]int // head branch to PR number
	bases    map[string]string
	drafts   map[string]bool
	authors  map[string]string // a PR's author, "me" when unset
	// calls is each updateRefs call's refs, in the order given.
	calls [][]string
	// failCall, when not 0, is the updateRefs call that fails.
	failCall int
	// repo is the checkout Push runs in, and ctx the Env it runs in, in
	// no loop mode.
	repo *checkout
	ctx  context.Context
}

func (f *fakeRefs) graphQL(_ context.Context, query string, vars map[string]any, out any) error {
	var data any
	switch {
	case strings.Contains(query, "viewer { login }"):
		data = map[string]any{"viewer": map[string]any{"login": "me"},
			"repository": map[string]any{"id": "R", "nameWithOwner": "o/r", "defaultBranchRef": map[string]any{"name": "main"}}}
	case strings.Contains(query, "search(query"):
		nodes := []any{}
		for head, n := range f.prs {
			author := f.authors[head]
			if author == "" {
				author = "me"
			}
			nodes = append(nodes, map[string]any{"id": fmt.Sprint("PR", n), "number": n, "headRefName": head,
				"headRefOid": f.heads[head], "baseRefName": f.bases[head], "isDraft": f.drafts[head], "author": map[string]any{"login": author}})
		}
		data = map[string]any{"search": map[string]any{"nodes": nodes}}
	case strings.Contains(query, "updateRefs"):
		f.calls = append(f.calls, nil)
		if len(f.calls) == f.failCall {
			return errors.New("GraphQL: something broke")
		}
		updates := vars["input"].(map[string]any)["refUpdates"].([]map[string]any)
		for _, u := range updates {
			f.calls[len(f.calls)-1] = append(f.calls[len(f.calls)-1], u["name"].(string))
		}
		for _, u := range updates {
			branch := strings.TrimPrefix(u["name"].(string), "refs/heads/")
			if f.heads[branch] != u["beforeOid"].(string) {
				return fmt.Errorf("GraphQL: %s is at %s, not %s", branch, f.heads[branch], u["beforeOid"])
			}
			after := u["afterOid"].(string)
			if !f.uploaded[after] && !slices.Contains(slices.Collect(maps.Values(f.heads)), after) {
				return fmt.Errorf("GraphQL: GitHub has no commit %s for %s", after, branch)
			}
			f.heads[branch] = after
		}
	default:
		return errors.New("unexpected query: " + query)
	}
	if out == nil {
		return nil
	}
	encoded, _ := json.Marshal(data)
	return json.Unmarshal(encoded, out)
}

// objectID is the SHA-1 git names an object of kind with content by.
func objectID(kind string, content []byte) string {
	sum := sha1.Sum(append(fmt.Appendf(nil, "%s %d\x00", kind, len(content)), content...))
	return hex.EncodeToString(sum[:])
}

func (f *fakeRefs) rest(_ context.Context, method, path string, body, out any) error {
	kind, ok := strings.CutPrefix(path, "repos/o/r/git/")
	if method != "POST" || !ok {
		return errors.New("unexpected call: " + method + " " + path)
	}
	var sha string
	switch kind {
	case "blobs":
		content, _ := base64.StdEncoding.DecodeString(body.(map[string]string)["content"])
		sha = objectID("blob", content)
	case "trees":
		// git sorts a tree's entries by name, a tree's as if it ended in
		// "/", and writes a mode without its leading zero.
		entries := slices.Clone(body.(map[string]any)["tree"].([]map[string]string))
		key := func(e map[string]string) string {
			if e["type"] == "tree" {
				return e["path"] + "/"
			}
			return e["path"]
		}
		slices.SortFunc(entries, func(a, b map[string]string) int { return strings.Compare(key(a), key(b)) })
		var tree bytes.Buffer
		for _, e := range entries {
			id, err := hex.DecodeString(e["sha"])
			if err != nil {
				return err
			}
			fmt.Fprintf(&tree, "%s %s\x00%s", strings.TrimPrefix(e["mode"], "0"), e["path"], id)
		}
		sha = objectID("tree", tree.Bytes())
	case "commits":
		c := body.(map[string]any)
		raw := "tree " + c["tree"].(string) + "\n"
		for _, p := range c["parents"].([]string) {
			raw += "parent " + p + "\n"
		}
		for _, role := range []string{"author", "committer"} {
			who := c[role].(map[string]string)
			at, err := time.Parse(time.RFC3339, who["date"])
			if err != nil {
				return err
			}
			raw += fmt.Sprintf("%s %s <%s> %d %s\n", role, who["name"], who["email"], at.Unix(), at.Format("-0700"))
		}
		if sig, ok := c["signature"].(string); ok {
			raw += "gpgsig " + strings.ReplaceAll(sig, "\n", "\n ") + "\n"
		}
		sha = objectID("commit", []byte(raw+"\n"+c["message"].(string)))
		if f.uploaded == nil {
			f.uploaded = map[string]bool{}
		}
		f.uploaded[sha] = true
	default:
		return errors.New("unexpected call: " + method + " " + path)
	}
	encoded, _ := json.Marshal(map[string]string{"sha": sha})
	return json.Unmarshal(encoded, out)
}

// pushStack makes a checkout of o/r over a two-branch stack, lower (PR 1,
// on main) and upper (PR 2, on lower), both ready, which GitHub has as last
// fetched; then a fixup on lower with upper rebased onto it, so both
// branches have moved, and upper no longer contains its head on GitHub,
// oldUpperID. upper is checked out.
func pushStack(t *testing.T) *fakeRefs {
	t.Helper()
	c := newCheckout(t, "upper")
	c.remote("origin", "https://github.com/o/r.git")
	for ref, id := range map[string]string{
		"refs/heads/main": stackMainID, "refs/heads/lower": lowerID, "refs/heads/upper": upperID,
		"refs/remotes/origin/main": stackMainID, "refs/remotes/origin/lower": oldLowerID, "refs/remotes/origin/upper": oldUpperID,
	} {
		c.ref(ref, id)
	}
	c.reply(pushStackHistory...)
	c.reading(pushStackReads...)
	f := &fakeRefs{heads: map[string]string{"main": stackMainID, "lower": oldLowerID, "upper": oldUpperID},
		prs: map[string]int{"lower": 1, "upper": 2}, bases: map[string]string{"lower": "main", "upper": "lower"},
		drafts: map[string]bool{}, authors: map[string]string{}, repo: c}
	f.ctx = withOutside(inRepo(t, c, SessionEnv+"=1", PushEnv+"=1"), outside{graphQL: f.graphQL, objectsREST: f.rest})
	return f
}

// onGitHub reports whether GitHub has branch b where the checkout has it.
func (f *fakeRefs) onGitHub(b string) bool {
	return f.heads[b] == f.repo.at("refs/heads/"+b)
}

// TestPush checks that Push moves a stack's branches one updateRefs call
// each, bottom up, as separate pushes would, so GitHub starts each pull
// request's workflows once, and only from the heads it expects.
func TestPush(t *testing.T) {
	t.Parallel()

	t.Run("one ref per call, bottom up", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		if _, err := Push(f.ctx, []string{"upper", "lower"}, map[string]string{"upper": oldUpperID}, false); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(f.calls); got != "[[refs/heads/lower] [refs/heads/upper]]" {
			t.Errorf("updateRefs calls: %s", got)
		}
		for _, b := range []string{"lower", "upper"} {
			if !f.onGitHub(b) {
				t.Errorf("GitHub has %s at %s", b, f.heads[b])
			}
			if got, want := f.repo.at("refs/remotes/origin/"+b), f.repo.at("refs/heads/"+b); got != want {
				t.Errorf("origin/%s is at %s, want %s", b, got, want)
			}
		}
	})

	t.Run("HEAD's branch alone by default", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		f.repo.switchTo("lower", "")
		if _, err := Push(f.ctx, nil, nil, false); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(f.calls); got != "[[refs/heads/lower]]" {
			t.Errorf("updateRefs calls: %s", got)
		}
	})

	// A call that fails leaves the branches below it pushed, with their
	// tracking refs moved, so the next push carries on from the branch that
	// failed.
	t.Run("failure partway", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		f.failCall = 2
		leases := map[string]string{"upper": oldUpperID}
		if _, err := Push(f.ctx, []string{"lower", "upper"}, leases, false); err == nil {
			t.Fatal("a failed updateRefs call reported no error")
		}
		if !f.onGitHub("lower") {
			t.Error("lower was not pushed")
		}
		if got := f.heads["upper"]; got != oldUpperID {
			t.Errorf("GitHub has upper at %s, want it unmoved at %s", got, oldUpperID)
		}
		f.failCall, f.calls = 0, nil
		if _, err := Push(f.ctx, []string{"lower", "upper"}, leases, false); err != nil {
			t.Fatalf("pushing again after a failure: %v", err)
		}
		if got := fmt.Sprint(f.calls); got != "[[refs/heads/upper]]" || !f.onGitHub("upper") {
			t.Errorf("updateRefs calls on pushing again: %s", got)
		}
	})

	t.Run("a rebased branch needs a lease", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		if _, err := Push(f.ctx, []string{"lower", "upper"}, nil, false); !refusedWell(err) || !strings.Contains(err.Error(), "--lease upper=") {
			t.Errorf("a rebased branch without a lease: %v", err)
		}
		if len(f.calls) != 0 {
			t.Errorf("pushed: %v", f.calls)
		}
		if _, err := Push(f.ctx, []string{"upper"}, map[string]string{"upper": oldUpperID}, false); err != nil || !f.onGitHub("upper") {
			t.Errorf("with a lease: %v", err)
		}
	})

	// Someone pushed to GitHub since the last fetch: nothing moves, with a
	// lease or without.
	t.Run("the remote moved", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		f.heads["upper"] = lowerID
		_, err := Push(f.ctx, []string{"upper"}, map[string]string{"upper": oldUpperID}, false)
		if !refusedWell(err) || !strings.Contains(err.Error(), "someone else pushed") || len(f.calls) != 0 {
			t.Errorf("a moved remote: %v, %v", err, f.calls)
		}
	})

	t.Run("a plain commit on a ready PR", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		f.repo.switchTo("lower", moreID)
		if _, err := Push(f.ctx, []string{"lower"}, nil, false); !refusedWell(err) || len(f.calls) != 0 {
			t.Errorf("a plain commit on a ready PR: %v, %v", err, f.calls)
		}
		f.drafts["lower"] = true
		if _, err := Push(f.ctx, []string{"lower"}, nil, false); err != nil || !f.onGitHub("lower") {
			t.Errorf("a plain commit on a draft: %v", err)
		}
	})

	// git lists a tree, run in a subdirectory, as only the entries under
	// that directory, unless told to list it whole.
	t.Run("run from a subdirectory", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		f.drafts["lower"] = true
		f.repo.switchTo("lower", subdirID)
		sub := filepath.Join(f.repo.dir, "d")
		if err := os.MkdirAll(filepath.Join(sub, "e"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Push(git.At(f.ctx, sub), []string{"lower"}, nil, false); err != nil || !f.onGitHub("lower") {
			t.Errorf("pushing from a subdirectory: %v", err)
		}
	})

	// An amend keeps the message, so the lease the first refusal names
	// must not carry the changed commit onto a ready PR.
	// Whitespace counts: an indent is a change in Python, YAML or a Makefile.
	for name, amended := range map[string]string{"content": amendedID, "whitespace alone": reindentedID} {
		t.Run("an amended own commit, with a lease/"+name, func(t *testing.T) {
			t.Parallel()
			f := pushStack(t)
			f.repo.switchTo("lower", amended)
			if _, err := Push(f.ctx, []string{"lower"}, nil, false); !refusedWell(err) || !strings.Contains(err.Error(), "--lease lower=") {
				t.Errorf("without a lease: %v", err)
			}
			_, err := Push(f.ctx, []string{"lower"}, map[string]string{"lower": oldLowerID}, false)
			if !refusedWell(err) || !strings.Contains(err.Error(), "--fixup=<commit>") || len(f.calls) != 0 {
				t.Errorf("an amended own commit on a ready PR: %v, %v", err, f.calls)
			}
			if got := f.heads["lower"]; got != oldLowerID {
				t.Errorf("GitHub's lower moved to %s", got)
			}
		})
	}

	for name, edit := range map[string]func(f *fakeRefs){
		"a default branch":   func(f *fakeRefs) { f.prs["main"] = 3 },
		"another user's PR":  func(f *fakeRefs) { f.authors["lower"] = "josh" },
		"a branch with none": func(f *fakeRefs) { delete(f.prs, "lower") },
	} {
		t.Run("refused/"+name, func(t *testing.T) {
			t.Parallel()
			f := pushStack(t)
			edit(f)
			branch := "lower"
			if name == "a default branch" {
				branch = "main"
			}
			if _, err := Push(f.ctx, []string{branch}, nil, false); !refused(err) || len(f.calls) != 0 {
				t.Errorf("%s: %v, %v", name, err, f.calls)
			}
		})
	}

	t.Run("without push opt in", func(t *testing.T) {
		t.Parallel()
		f := pushStack(t)
		if _, err := Push(withEnv(f.ctx, "PR_LOOP_SESSION=1", "PR_LOOP_PUSH=0"), []string{"lower"}, nil, false); !refusedWell(err) || !strings.Contains(err.Error(), "git sign-pass --push") || len(f.calls) != 0 {
			t.Errorf("without --push: %v", err)
		}
	})
}

// checkPatches compares a merge by its resolution, and an empty change
// matches only the same commit.
func TestCheckPatches(t *testing.T) {
	t.Parallel()
	patches := func(t *testing.T) (context.Context, *checkout) {
		t.Helper()
		c := newCheckout(t, "sm")
		c.reply(patchesHistory...)
		c.reading(patchesReads...)
		return inRepo(t, c), c
	}
	for _, tc := range []struct {
		name        string
		before, now string
		refuse      bool
	}{
		{"the same merge", mergedID, mergedID, false},
		{"a merge resolved again", mergedID, remergedID, true},
		{"the same empty commit", emptyID, emptyID, false},
		{"an empty commit remade", emptyID, reemptyID, true},
		{"an ignored submodule re-pointed", pointedID, repointedID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, _ := patches(t)
			err := checkPatches(ctx, "pr", stackMainID, tc.before, stackMainID, tc.now)
			if tc.refuse != (err != nil) || err != nil && !refusedWell(err) {
				t.Errorf("refuse %t: %v", tc.refuse, err)
			}
		})
	}
	// A change outside the directory the command runs in, where
	// diff.relative is set. Its answers were recorded there, so this checks
	// that checkPatches still passes the flags that keep the diff whole.
	t.Run("a change outside the directory, with diff.relative", func(t *testing.T) {
		t.Parallel()
		ctx, c := patches(t)
		sub := filepath.Join(c.dir, "sub")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := checkPatches(git.At(ctx, sub), "rel", stackMainID, relativeID, stackMainID, rerelativeID); !refusedWell(err) {
			t.Errorf("want a refusal: %v", err)
		}
	})
}
