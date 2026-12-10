package signpass

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// A pass over several tops signs first the one carrying a fold into history
// another top shares, so that one lands on the folded copy; a fold that
// both share, or into a carrier's own commits, orders nothing.
func TestOrderTops(t *testing.T) {
	t.Parallel()
	const base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	shared := chain("sha1", base, "", "Add s", "Add t")
	signed := chain("sha1", base, "gpgsig", "Add s", "Add t")
	// on is a top: shared, then messages.
	on := func(shared []commit, messages ...string) []commit {
		return append(slices.Clone(shared), chain("sha1", shared[len(shared)-1].oid, "", messages...)...)
	}
	for _, c := range []struct {
		name string
		a, z []commit
		// want is the order, or else refused is a part of the refusal.
		want    []string
		refused string
	}{
		{name: "a later carrier", a: on(shared, "Add a"), z: on(shared, "Add z", "fixup! Add s"), want: []string{"Z", "A"}},
		{name: "an earlier carrier", a: on(shared, "Add a", "fixup! Add s"), z: on(shared, "Add z"), want: []string{"A", "Z"}},
		{name: "a fold into its own tail", a: on(shared, "Add a"), z: on(shared, "Add z", "fixup! Add z"), want: []string{"A", "Z"}},
		{name: "a shared fold", a: on(on(shared, "fixup! Add s"), "Add a"), z: on(on(shared, "fixup! Add s"), "Add z"),
			want: []string{"A", "Z"}},
		{name: "the same subject on another commit", a: on(shared, "Add a"), z: on(shared, "Add s", "fixup! Add s"),
			want: []string{"A", "Z"}},
		{name: "carriers that need each other", a: on(shared, "fixup! Add t"), z: on(shared, "fixup! Add s"),
			refused: "cannot order shared folds on A, Z; their carriers require each other first"},
		{name: "an already signed sibling", a: on(signed, "Add a")[:2], z: on(signed, "Add z", "fixup! Add s"),
			refused: "A is already signed but needs Z's fold into " + signed[0].oid[:12]},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tipA, tipZ := c.a[len(c.a)-1].oid, c.z[len(c.z)-1].oid
			ctx := faked(t, slices.Concat(rangeReplies("sha1", base, tipA, c.a...), rangeReplies("sha1", base, tipZ, c.z...))...)
			got, err := orderTops(ctx, base, []string{"Z", "A"}, map[string]string{"A": tipA, "Z": tipZ})
			if c.refused != "" {
				var r refusal.Refusal
				if !errors.As(err, &r) || !strings.Contains(err.Error(), c.refused) {
					t.Errorf("orderTops = %v, %v; want a refusal saying %q", got, err, c.refused)
				}
				return
			}
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("orderTops = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

// A fork's later child whose replay onto the signed copy of its fork point
// stops at a conflict is refused before any touch, naming the commit and
// what to do, and the replay's throwaway worktree is removed.
func TestRehearseFork(t *testing.T) {
	t.Parallel()
	const (
		base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		// The rehearsed copy of P1 with its fixup folded in, and C1's commit
		// on it.
		onto = "5e4d3c2b1a0f9e8d7c6b5a49382716f5e4d3c2b1"
		c1   = "6f5e4d3c2b1a0f9e8d7c6b5a49382716f5e4d3c2"
	)
	p1 := chain("sha1", base, "", "P1")[0]
	c1a := chain("sha1", p1.oid, "", "C1a")[0]
	c2 := chain("sha1", p1.oid, "", "C2a")[0]
	common, home := t.TempDir(), t.TempDir()
	var ran []string
	script := gittest.Script(t, append(slices.Concat(rangeReplies("sha1", base, c2.oid, p1, c2), rangeReplies("sha1", p1.oid, c2.oid, c2)),
		// C2's range starts at P1, the commit C1 shares, which the pass
		// replays C2 from.
		says(base+"\n", "rev-parse", p1.oid+"^"),
		says(p1.oid+"\n", "merge-base", c2.oid, c1a.oid),
		ancestor(p1.oid, base, false),
		says("", "rev-list", "--merges", p1.oid+".."+c2.oid),
		says(home+"\n", "-C", home, "rev-parse", "--show-toplevel"),
		says(home+"/.git\n"+home+"/.git\n", "-C", home, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"),
		logged(base+".."+p1.oid, "P1"),
		says(onto+"\n"+c1+"\n", "rev-list", "--reverse", base+".."+c1),
		logged(p1.oid+".."+c2.oid, "C2a"),
		says("1\n", "rev-list", "--count", p1.oid+".."+c2.oid),
		says(common+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
		says("", "worktree", "add", "--detach", "SCRATCH", c2.oid),
		gittest.Reply{Args: []string{"-C", "SCRATCH", "-c", "commit.gpgsign=false", "-c", "rebase.updateRefs=false", "rebase",
			"--force-rebase", "--onto", onto, p1.oid}, Code: 1,
			Stderr: "Auto-merging p\nCONFLICT (content): Merge conflict in p\nerror: could not apply " + c2.oid[:7] + "... C2a\n" +
				"hint: Resolve all conflicts manually, mark them as resolved with\n"},
		says("", "-C", "SCRATCH", "rebase", "--abort"),
		says("", "worktree", "remove", "--force", "SCRATCH"))...)
	scratch := regexp.MustCompile(regexp.QuoteMeta(filepath.Join(common, "sign-pass")) + `/rehearsal-[^/]+`)
	ctx := git.Fake(env.With(passContext(t), env.New(home, "HOME="+home)), renamed(scratch, "SCRATCH",
		func(dir string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
			ran = append(ran, strings.Join(args, " "))
			return script(dir, vars, stdin, args)
		}))
	// C1, the fork's earlier child, has been rehearsed already.
	previous := []step{{Branch: "C1", From: -1, from: base, tip: c1a.oid, rehearsedFrom: base, rehearsedTip: c1}}
	_, _, err := prepareStep(ctx, "C2", base, map[string]string{"C2": c2.oid}, previous)
	want := "replaying C2 onto the signed copy of its fork point " + p1.oid[:12] + " conflicts at " + c2.oid[:7] + ` "C2a": restack it by hand`
	var r refusal.Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), want) {
		t.Errorf("prepareStep: %v; want a refusal saying %q", err, want)
	}
	if !slices.Contains(ran, "worktree remove --force SCRATCH") {
		t.Errorf("ran %q; want the worktree removed", ran)
	}
}
