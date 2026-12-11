package plans

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

func TestCommitAssociations(t *testing.T) {
	t.Parallel()
	t.Run("retry after a partial chained rewrite", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		ctx := testCtx(t)
		repo := commitRepo(ctx, t)
		p := newPlan(t, c, "partial")
		a, b, d, x, y := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
		for _, e := range []Event{
			{Kind: "committed", Repository: "o/r", Revision: a, Commit: "Original"},
			{Kind: "commit-rewritten", Repository: "o/r", OldRevision: a, Revision: b},
			{Kind: "commit-rewritten", Repository: "o/r", OldRevision: b, Revision: d},
		} {
			if _, err := p.Record("", e, day); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.RecordRewrites(ctx, "session", repo, "o/r", map[string]string{b: d, x: y}, day); err != nil {
			t.Fatal(err)
		}
		got, err := c.ResolveCommit("o/r", x)
		if err != nil || got.Revision != y {
			t.Fatalf("partial retry lost alias: %+v, %v", got, err)
		}
	})
	t.Run("rewrites go to the plan holding the commit", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		ctx := testCtx(t)
		repo := commitRepo(ctx, t)
		p := newPlan(t, c, "holder")
		a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
		if _, err := p.Record("", Event{Kind: "committed", Commit: "Original", Repository: "o/r", Revision: a}, day); err != nil {
			t.Fatal(err)
		}
		before, _, _ := c.Plans()
		if err := c.RecordRewrites(ctx, "", repo, "o/r", map[string]string{a: b}, day); err != nil {
			t.Fatal(err)
		}
		after, _, _ := c.Plans()
		if len(after) != len(before) {
			t.Errorf("made a plan for the rewrite: %d plans, had %d", len(after), len(before))
		}
		events, _ := p.Events()
		if last := events[len(events)-1]; last.Kind != "commit-rewritten" || last.OldRevision != a || last.Revision != b {
			t.Errorf("holding plan's last event: %+v", last)
		}
	})
	t.Run("each association names the session that made the commit", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		p := newPlan(t, c, "sessions")
		a, b, d := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("d", 40)
		// The commit hook logs a bare session ID; the plan's SESSIONS
		// gives its harness. newPlan's SESSIONS is claude:abc.
		for _, e := range []Event{
			{Kind: "committed", Commit: "Bare", Repository: "o/r", Revision: a, Session: "abc"},
			{Kind: "committed", Commit: "Unlisted", Repository: "o/r", Revision: b, Session: "zzz"},
			{Kind: "committed", Commit: "None", Repository: "o/r", Revision: d},
		} {
			if _, err := p.Record("", e, day); err != nil {
				t.Fatal(err)
			}
		}
		got, err := c.Commits(CommitOptions{Repository: "o/r"})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]*CommitSession{
			"Bare":     {Harness: "claude", ID: "abc"},
			"Unlisted": {Harness: "", ID: "zzz"},
			"None":     nil,
		}
		if len(got) != len(want) {
			t.Fatalf("got %d associations, want %d: %+v", len(got), len(want), got)
		}
		for _, g := range got {
			w := want[g.Subject]
			if (g.Session == nil) != (w == nil) || g.Session != nil && *g.Session != *w {
				t.Errorf("%s: session %+v, want %+v", g.Subject, g.Session, w)
			}
		}
	})
	t.Run("a part's commit takes its harness from the part's or the plan's sessions", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		p := newPlan(t, c, "part-sessions")
		// newPlan's SESSIONS is claude:abc; the part's own is codex:cdx.
		locatePart(testCtx(t), t, c, p.File(), "P1", nil, []string{"codex:cdx"})
		a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
		for _, e := range []Event{
			{Kind: "committed", Commit: "Parent's", Repository: "o/r", Revision: a, Session: "abc"},
			{Kind: "committed", Commit: "Part's", Repository: "o/r", Revision: b, Session: "cdx"},
		} {
			if _, err := p.Record("P1", e, day); err != nil {
				t.Fatal(err)
			}
		}
		got, err := c.Commits(CommitOptions{Repository: "o/r"})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]CommitSession{
			"Parent's": {Harness: "claude", ID: "abc"},
			"Part's":   {Harness: "codex", ID: "cdx"},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d associations, want %d: %+v", len(got), len(want), got)
		}
		for _, g := range got {
			if g.Item != "P1" || g.Session == nil || *g.Session != want[g.Subject] {
				t.Errorf("%s: item %s, session %+v, want P1, %+v", g.Subject, g.Item, g.Session, want[g.Subject])
			}
		}
	})
	t.Run("a live Claude session carries the name it is addressed by", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		p := newPlan(t, c, "names")
		a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
		// newPlan's SESSIONS is claude:abc; claude:def has no record, as a
		// session that has ended.
		if _, err := p.AddToProperty("", "SESSIONS", "claude:def", day); err != nil {
			t.Fatal(err)
		}
		for _, e := range []Event{
			{Kind: "committed", Commit: "Live", Repository: "o/r", Revision: a, Session: "abc"},
			{Kind: "committed", Commit: "Ended", Repository: "o/r", Revision: b, Session: "def"},
		} {
			if _, err := p.Record("", e, day); err != nil {
				t.Fatal(err)
			}
		}
		live := t.TempDir()
		// Records as Claude Code writes them, one per running process,
		// named by its pid; an unreadable one is skipped.
		os.WriteFile(filepath.Join(live, "4242.json"), []byte(`{"pid":4242,"sessionId":"abc","name":"probe","nameSource":"user"}`), 0o600)
		os.WriteFile(filepath.Join(live, "4243.json"), []byte(`{not json`), 0o600)
		got, err := c.Commits(CommitOptions{Repository: "o/r", LiveSessions: live})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]CommitSession{
			"Live":  {Harness: "claude", ID: "abc", Name: "probe"},
			"Ended": {Harness: "claude", ID: "def"},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d associations, want %d: %+v", len(got), len(want), got)
		}
		for _, g := range got {
			if g.Session == nil || *g.Session != want[g.Subject] {
				t.Errorf("%s: session %+v, want %+v", g.Subject, g.Session, want[g.Subject])
			}
		}
	})
	t.Run("an unmoved commit does not choose the plan", func(t *testing.T) {
		t.Parallel()
		a, b, d := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("d", 40)
		// Plans made on the same day sort by slug, so each order puts the
		// unmoved commit's plan first once.
		for _, slugs := range [][2]string{{"aaa-unmoved", "zzz-moved"}, {"zzz-unmoved", "aaa-moved"}} {
			c := testConfig(t)
			ctx := testCtx(t)
			repo := commitRepo(ctx, t)
			unmoved, moved := newPlan(t, c, slugs[0]), newPlan(t, c, slugs[1])
			if _, err := unmoved.Record("", Event{Kind: "committed", Commit: "Kept", Repository: "o/r", Revision: a}, day); err != nil {
				t.Fatal(err)
			}
			if _, err := moved.Record("", Event{Kind: "committed", Commit: "Signed", Repository: "o/r", Revision: b}, day); err != nil {
				t.Fatal(err)
			}
			if err := c.RecordRewrites(ctx, "", repo, "o/r", map[string]string{a: a, b: d}, day); err != nil {
				t.Fatal(err)
			}
			events, _ := moved.Events()
			if last := events[len(events)-1]; last.Kind != "commit-rewritten" || last.OldRevision != b {
				t.Errorf("%v: the moved commit's plan did not get its rewrite: %+v", slugs, last)
			}
		}
	})
	t.Run("host owned idempotent rewrites", func(t *testing.T) {
		t.Parallel()
		c := testConfig(t)
		ctx := testCtx(t)
		repo := commitRepo(ctx, t)
		remote := c
		remote.Host = "away"
		p := newPlan(t, remote, "mirrored")
		a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
		if _, err := p.Record("", Event{Kind: "committed", Commit: "Same subject", Repository: "o/r", Revision: a}, day); err != nil {
			t.Fatal(err)
		}
		before, _ := p.Events()
		for range 2 {
			if err := c.RecordRewrites(ctx, "session", repo, "o/r", map[string]string{a: b}, day); err != nil {
				t.Fatal(err)
			}
		}
		after, _ := p.Events()
		if len(before) != len(after) {
			t.Fatal("mirrored plan was written")
		}
		ps, _, err := c.Plans()
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, plan := range ps {
			events, _ := plan.Events()
			for _, e := range events {
				if e.Kind == "commit-rewritten" {
					count++
					if !plan.Own {
						t.Fatal("rewrite in mirrored plan")
					}
				}
			}
		}
		if count != 1 {
			t.Fatalf("rewrite count %d, want one", count)
		}
		got, err := c.Commits(CommitOptions{Plan: p.File()})
		if err != nil || len(got) != 1 || got[0].Revision != b {
			t.Fatalf("mirrored association: %+v, %v", got, err)
		}
	})
	t.Run("rewrite chains across hosts and plans", func(t *testing.T) {
		c := testConfig(t)
		p := newPlan(t, c, "local")
		otherHost := c
		otherHost.Host = "away"
		other := newPlan(t, otherHost, "remote")
		a, b, d := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("d", 40)
		if _, err := other.Record("", Event{Kind: "committed", Commit: "Same subject", Repository: "o/r", Revision: a}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Record("", Event{Kind: "commit-rewritten", Repository: "o/r", OldRevision: a, Revision: b}, day); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Record("", Event{Kind: "commit-rewritten", Repository: "o/r", OldRevision: b, Revision: d}, day); err != nil {
			t.Fatal(err)
		}
		got, err := c.Commits(CommitOptions{Plan: other.File(), Repository: "o/r", Revision: a})
		if err != nil || len(got) != 1 || got[0].Revision != d || got[0].OriginalRevision != a {
			t.Fatalf("old revision: %+v, %v", got, err)
		}
		got, err = c.Commits(CommitOptions{Repository: "o/r", Revision: d})
		if err != nil || len(got) != 1 || got[0].Plan != other.Name {
			t.Fatalf("resolved revision: %+v, %v", got, err)
		}
		got, err = c.Commits(CommitOptions{Repository: "o/r", Revision: b})
		if err != nil || len(got) != 1 || got[0].Revision != d {
			t.Fatalf("intermediate revision: %+v, %v", got, err)
		}
	})
	// A commit is its object ID: a rewrite applies to it whatever label
	// either event carries, an exact revision ignores --repo, and a label
	// only narrows a listing.
	t.Run("labels neither identify nor scope rewrites", func(t *testing.T) {
		c := testConfig(t)
		p := newPlan(t, c, "identity")
		a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
		for _, e := range []Event{
			{Kind: "committed", Commit: "Same subject"},
			{Kind: "committed", Commit: "Same subject", Repository: "o/r", Revision: a},
			{Kind: "committed", Commit: "Same subject", Repository: "other/r", Revision: a},
			{Kind: "committed", Commit: "Same subject", Revision: a},
			{Kind: "commit-rewritten", Repository: "o/r", OldRevision: a, Revision: b},
		} {
			if _, err := p.Record("", e, day); err != nil {
				t.Fatal(err)
			}
		}
		got, err := c.Commits(CommitOptions{})
		if err != nil || len(got) != 3 {
			t.Fatalf("associations: %+v, %v", got, err)
		}
		for _, x := range got {
			if x.Revision != b || x.OriginalRevision != a {
				t.Errorf("%q not resolved through the rewrite: %+v", x.Repository, x)
			}
		}
		got, err = c.Commits(CommitOptions{Repository: "other/r", Revision: b})
		if err != nil || len(got) != 3 {
			t.Errorf("an exact revision with --repo other/r: %+v, %v; want all three", got, err)
		}
		got, err = c.Commits(CommitOptions{Repository: "other/r"})
		if err != nil || len(got) != 2 || got[0].Repository != "other/r" || got[1].Repository != "" {
			t.Errorf("listing narrowed to other/r and the unlabelled: %+v, %v", got, err)
		}
		resolved, err := c.ResolveCommit("", a)
		if err != nil || resolved.Revision != b {
			t.Errorf("resolved without a label: %+v, %v", resolved, err)
		}
	})
	t.Run("invalid alias maps", func(t *testing.T) {
		for _, mode := range []string{"conflict", "cycle"} {
			t.Run(mode, func(t *testing.T) {
				c := testConfig(t)
				p := newPlan(t, c, "bad")
				a, b, d := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("d", 40)
				pairs := [][2]string{{a, b}}
				if mode == "cycle" {
					pairs = append(pairs, [2]string{b, a})
				} else {
					pairs = append(pairs, [2]string{a, d})
				}
				for _, pair := range pairs {
					if _, err := p.Record("", Event{Kind: "commit-rewritten", Repository: "o/r", OldRevision: pair[0], Revision: pair[1]}, day); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := c.Commits(CommitOptions{}); err == nil {
					t.Fatal("invalid alias map accepted")
				}
			})
		}
	})
}

// A commit's label is origin's GitHub owner/name, else local/ and the
// repository's directory name, made an owner/name part: an agent-plan
// that refuses an event whose label is not an owner/name reads every
// committed and commit-rewritten event this writes.
func TestCommitIdentityLabel(t *testing.T) {
	t.Parallel()
	// ownerName is the pattern an agent-plan that needs a label holds
	// REPOSITORY to, refusing the whole log read where one fails it.
	ownerName := regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	// Each repository is run in at dir, with its git common dir at
	// common, both under a directory of the test's own, and git's reply to
	// `git remote get-url origin` there is origin, or no such remote.
	for _, test := range []struct {
		name, dir, common, origin, want string
	}{
		{name: "a GitHub origin", dir: "r", common: "r/.git", origin: "git@github.com:o/r.git", want: "o/r"},
		{name: "no remote", dir: "nix-config", common: "nix-config/.git", want: "local/nix-config"},
		{name: "an origin off GitHub", dir: "r", common: "r/.git", origin: "https://git.sr.ht/~o/r", want: "local/r"},
		{name: "a directory name no owner/name holds", dir: "my repo+é", common: "my repo+é/.git", want: "local/my-repo--"},
		// Every worktree of a repository gives its commits one label, the
		// main checkout's, as an agent-plan that keys rewrites by label
		// needs.
		{name: "a linked worktree", dir: "linked", common: "nix-config/.git", want: "local/nix-config"},
		{name: "a linked worktree of a GitHub checkout", dir: "linked", common: "r/.git", origin: "git@github.com:o/r.git", want: "o/r"},
		// A bare repository has no checkout: its own directory names it.
		{name: "a bare repository", dir: "store.git", common: "store.git", origin: "/srv/work", want: "local/store.git"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testCtx(t)
			root := t.TempDir()
			repo := filepath.Join(root, test.dir)
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			origin := gittest.Reply{Args: []string{"remote", "get-url", "origin"}, Stdout: test.origin + "\n"}
			if test.origin == "" {
				origin = gittest.Reply{Args: origin.Args, Stderr: "error: No such remote 'origin'\n", Code: 2}
			}
			// The commit `git commit --allow-empty -m One` makes by T <t@e>
			// at 2026-12-10T12:00:00Z.
			answerIn(ctx, t, repo, origin,
				gittest.Reply{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"},
					Stdout: filepath.Join(root, test.common) + "\n"},
				gittest.Reply{Args: []string{"rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"},
					Stdout: "9f9d0a0e281b956f5c2d33f59fe35535ba145e3d\n"},
				gittest.Reply{Args: []string{"show", "-s", "--format=%s", "9f9d0a0e281b956f5c2d33f59fe35535ba145e3d"}, Stdout: "One\n"})
			identity, err := CommitIdentity(ctx, repo, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			c := testConfig(t)
			p := newPlan(t, c, "label")
			identity.Kind = "committed"
			if _, err := p.Record("", identity, day); err != nil {
				t.Fatal(err)
			}
			rewritten := strings.Repeat("b", 40)
			if err := c.RecordRewrites(ctx, "", repo, identity.Repository, map[string]string{identity.Revision: rewritten}, day); err != nil {
				t.Fatal(err)
			}
			events, err := p.Events()
			if err != nil {
				t.Fatal(err)
			}
			kinds := map[string]bool{}
			for _, e := range events {
				if e.Revision == "" {
					continue
				}
				kinds[e.Kind] = true
				if e.Repository != test.want || !ownerName.MatchString(e.Repository) {
					t.Errorf("%s event labelled %q; want %q, an owner/name", e.Kind, e.Repository, test.want)
				}
			}
			if !kinds["committed"] || !kinds["commit-rewritten"] {
				t.Errorf("events with a revision: %v; want committed and commit-rewritten", kinds)
			}
		})
	}
}
