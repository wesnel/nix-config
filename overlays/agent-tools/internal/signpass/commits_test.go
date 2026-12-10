package signpass

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/plans"
)

// bakedHome is the config home baked in for the code under test, as an
// installed build has one: the one ctx's Env bakes in already, or else a
// new one, with a state home beside it, which the context it returns bakes
// in.
func bakedHome(t *testing.T, ctx context.Context) (context.Context, string) {
	t.Helper()
	if home := hostpaths.BakedConfigHome(env.From(ctx)); home != "" {
		return ctx, home
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configHome, state := filepath.Join(home, ".config"), filepath.Join(home, ".local", "state")
	for _, d := range []string{configHome, state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return under(ctx, hostpaths.TestBaked(configHome, state)...), configHome
}

// plansConfig points agent-tools at c, through the config file in the
// config home ctx bakes in (bakedHome), where a baked build reads it, and
// returns ctx with that home, and a HOME, which writing a plan reads.
func plansConfig(t *testing.T, ctx context.Context, c plans.Config) context.Context {
	t.Helper()
	ctx, home := bakedHome(t, under(ctx, "HOME="+t.TempDir()))
	config := filepath.Join(home, "agent-tools", "config.json")
	data, _ := json.Marshal(map[string]any{"plans": c})
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// unsynced is git's answer to plans asking whether c's plans directory is
// in a notes repository it syncs: no, so writing a plan commits nothing.
func unsynced(c plans.Config) gittest.Reply {
	return gittest.Reply{Args: []string{"-C", filepath.Dir(c.Dir), "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"rev-parse", "--show-toplevel"}, Stderr: "fatal: not a git repository (or any of the parent directories): .git\n", Code: 128}
}

// recordCommitRewrites pairs each commit a pass rewrote with the one it
// became, a fold with the commit it folded into, in the plans that logged
// the commit; and records nothing when the two do not pair up.
func TestRecordCommitRewrites(t *testing.T) {
	t.Parallel()
	const start = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	for _, c := range []struct {
		name   string
		old    []string
		fixups bool
		kept   int
		// became is, for each old commit, the index of the new one it
		// became; nil when the rewrite is refused with err.
		became []int
		err    string
	}{
		{name: "one for one", old: []string{"Add a", "Add b"}, kept: 2, became: []int{0, 1}},
		{name: "folds", old: []string{"Add a", "Add b", "fixup! Add a", "amend! Add b\n\nAdd B"}, fixups: true, kept: 2,
			became: []int{0, 1, 0, 1}},
		{name: "a commit more than the signed branch", old: []string{"Add a", "Add b", "Add c"}, kept: 2,
			err: "cannot map signing rewrite: surviving commit count differs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			old := chain("sha1", start, "", c.old...)
			kept := chain("sha1", start, "gpgsig", c.old[:c.kept]...)
			tip := old[len(old)-1]
			ids := func(cs []commit) string {
				var s []string
				for _, c := range cs {
					s = append(s, c.oid)
				}
				return strings.Join(s, "\n") + "\n"
			}
			cfg := plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
			ctx := faked(t,
				unsynced(cfg),
				says("git@github.com:o/r.git\n", "-C", dir, "remote", "get-url", "origin"),
				says(tip.oid+"\n", "-C", dir, "rev-parse", "--verify", "--end-of-options", tip.oid+"^{commit}"),
				says(tip.subject+"\n", "-C", dir, "show", "-s", "--format=%s", tip.oid),
				says(ids(old), "rev-list", "--reverse", start+".."+tip.oid),
				says(ids(kept), "rev-list", "--reverse", start+"..refs/heads/one"),
				logged(start+".."+tip.oid, c.old...),
			)
			ctx = plansConfig(t, ctx, cfg)
			made, err := cfg.New(ctx, plans.NewOptions{Title: "Link commits", Slug: "links"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			p, err := cfg.Open(made.Plan)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range old {
				e := plans.Event{Kind: "committed", Repository: "o/r", Revision: o.oid, Commit: o.subject, Worktree: dir}
				if _, err := p.Record("", e, time.Now()); err != nil {
					t.Fatal(err)
				}
			}

			err = recordCommitRewrites(ctx, &pending{Branch: "one", Start: start, Before: map[string]string{"one": tip.oid},
				Dir: dir, Fixups: c.fixups})
			if c.err != "" && (err == nil || err.Error() != c.err) {
				t.Errorf("recordCommitRewrites: %v; want %q", err, c.err)
			} else if c.err == "" && err != nil {
				t.Fatal(err)
			}
			for i, o := range old {
				want := o.oid
				if c.became != nil {
					want = kept[c.became[i]].oid
				}
				// A fold and its target resolve to one commit, which
				// names both.
				got, err := cfg.Commits(plans.CommitOptions{Repository: "o/r", Revision: o.oid})
				if err != nil || !slices.ContainsFunc(got, func(a plans.CommitAssociation) bool { return a.OriginalRevision == o.oid }) ||
					slices.ContainsFunc(got, func(a plans.CommitAssociation) bool { return a.Revision != want }) {
					t.Errorf("%q resolves to %+v, %v; want %s", o.subject, got, err, want)
				}
			}
		})
	}
}
