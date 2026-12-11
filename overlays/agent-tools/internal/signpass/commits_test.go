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

// rewritesOf pairs each commit a pass rewrote with the one it became, a
// fold with the commit it folded into, for record to log in the plans that
// logged the commit; and refuses when the two do not pair up. A pass keeps
// a fold as a commit of its own; after a squash, the commits rewritten are
// the ones reviewers saw, up to the unsquashed tip, less a lower branch's
// that an earlier step signed.
func TestRewritesOf(t *testing.T) {
	t.Parallel()
	const (
		start = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		lower = "1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f"
	)
	folds := []string{"Add a", "Add b", "fixup! Add a", "amend! Add b\n\nAdd B"}
	for _, c := range []struct {
		name   string
		old    []string
		fixups bool
		// unsquashed is pending.Unsquashed, and revs the revisions that
		// select the commits rewritten, when not start..the old tip; extra
		// are git's further answers.
		unsquashed map[string]string
		revs       []string
		extra      []gittest.Reply
		// fork is pending.Fork, for a fork's later child.
		fork string
		kept int
		// became is, for each old commit, the index of the new one it
		// became; nil when the rewrite is refused with err.
		became []int
		err    string
	}{
		{name: "one for one", old: []string{"Add a", "Add b"}, kept: 2, became: []int{0, 1}},
		{name: "kept folds", old: folds, kept: 4, became: []int{0, 1, 2, 3}},
		{name: "folds an earlier build squashed", old: folds, fixups: true, kept: 2, became: []int{0, 1, 0, 1}},
		{name: "a squash's chunks", old: folds, unsquashed: map[string]string{"one": unsquashedRef + "one"},
			revs: []string{unsquashedRef + "one", "^" + start}, kept: 2, became: []int{0, 1, 0, 1}},
		{name: "a squash above a lower branch a step signed", old: folds,
			unsquashed: map[string]string{"one": unsquashedRef + "one", "low": unsquashedRef + "low"},
			revs:       []string{unsquashedRef + "one", "^" + start, "^" + unsquashedRef + "low"},
			extra:      []gittest.Reply{ancestor("refs/heads/low", start, true)}, kept: 2, became: []int{0, 1, 0, 1}},
		// A sibling a step signed holds start, the signed copy of the fork.
		{name: "a fork's later child beside a sibling a step signed", old: folds, fork: lower,
			unsquashed: map[string]string{"one": unsquashedRef + "one", "two": unsquashedRef + "two"},
			revs:       []string{unsquashedRef + "one", "^" + start, "^" + unsquashedRef + "two"},
			extra:      []gittest.Reply{ancestor("refs/heads/two", start, false), ancestor(start, "refs/heads/two", true)},
			kept:       2, became: []int{0, 1, 0, 1}},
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
			revs := c.revs
			if revs == nil {
				revs = []string{start + ".." + tip.oid}
			}
			log := logged(revs[0], c.old...)
			log.Args = append(log.Args[:len(log.Args)-1], revs...)
			cfg := plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
			ctx := faked(t, append([]gittest.Reply{
				unsynced(cfg),
				says("git@github.com:o/r.git\n", "-C", dir, "remote", "get-url", "origin"),
				says(tip.oid+"\n", "-C", dir, "rev-parse", "--verify", "--end-of-options", tip.oid+"^{commit}"),
				says(tip.subject+"\n", "-C", dir, "show", "-s", "--format=%s", tip.oid),
				// Only the whole revisions are answered, so a rewrite that
				// leaves one out fails the test.
				says(ids(old), append([]string{"rev-list", "--reverse"}, revs...)...),
				says(ids(kept), "rev-list", "--reverse", start+".."+kept[len(kept)-1].oid),
				log,
			}, c.extra...)...)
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

			r, err := rewritesOf(ctx, &pending{Branch: "one", Start: start, Before: map[string]string{"one": tip.oid},
				Dir: dir, Fixups: c.fixups, Unsquashed: c.unsquashed, Fork: c.fork}, kept[len(kept)-1].oid)
			if c.err != "" && (err == nil || err.Error() != c.err) {
				t.Errorf("rewritesOf: %v; want %q", err, c.err)
			} else if c.err == "" && err != nil {
				t.Fatal(err)
			}
			if r != nil {
				if err := r.record(ctx); err != nil {
					t.Fatal(err)
				}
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

// A squash's push can still be refused and the squash undone (unsquash), so
// finishing its pass leaves the plans naming the commits reviewers saw: the
// push records the rewrites once every URL has the branches, and a pass
// that pushes nothing, which nothing can undo, records them as it ends.
func TestDeferredRewrites(t *testing.T) {
	t.Parallel()
	const (
		start = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		url   = "git@github.com:o/r.git"
	)
	msgs := []string{"Add a", "Add b", "fixup! Add a", "amend! Add b\n\nAdd B"}
	old := chain("sha1", start, "", msgs...)
	kept := chain("sha1", start, "gpgsig", "Add a", "Add B")
	tip, signed := old[len(old)-1], kept[len(kept)-1].oid
	shape := []string{"t\x00T <t@e> 1\x00Add a", "t\x00T <t@e> 1\x00Add B"}
	// squashed is the pending state of a pass that squashed one into kept,
	// saved in common's sign-pass directory at path, with a plan that logged
	// old, and a context answering git's questions as finish and then the
	// push ask them, with extra as well.
	squashed := func(t *testing.T, extra ...gittest.Reply) (ctx context.Context, cfg plans.Config, p *pending, path string) {
		t.Helper()
		dir, common := t.TempDir(), t.TempDir()
		log := logged(unsquashedRef+"one", msgs...)
		log.Args = append(log.Args, "^"+start)
		cfg = plans.Config{Dir: filepath.Join(t.TempDir(), "agents"), Host: "box"}
		ctx = faked(t, append([]gittest.Reply{
			unsynced(cfg),
			says(url+"\n", "-C", dir, "remote", "get-url", "origin"),
			says(tip.oid+"\n", "-C", dir, "rev-parse", "--verify", "--end-of-options", tip.oid+"^{commit}"),
			says(tip.subject+"\n", "-C", dir, "show", "-s", "--format=%s", tip.oid),
			says(old[0].oid+"\n"+old[1].oid+"\n"+old[2].oid+"\n"+old[3].oid+"\n", "rev-list", "--reverse", unsquashedRef+"one", "^"+start),
			says(kept[0].oid+"\n"+signed+"\n", "rev-list", "--reverse", start+".."+signed),
			log,
			says(signed+"\n", "rev-parse", "-q", "--verify", "refs/heads/one"),
			says(shape[0]+"\n\x01\n"+shape[1]+"\n\x01\n", "log", "--reverse", "--format=%T%x00%an <%ae> %at%x00%B%x01", start+".."+signed),
			says(kept[0].oid[:7]+" G\n"+kept[1].oid[:7]+" G\n", "log", "--format=%h %G?", start+".."+signed),
			says("one "+signed+"\n", "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/"),
			says(common+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
		}, extra...)...)
		// No SSH login is shared, as for a command other than OpenSSH.
		ctx = plansConfig(t, under(ctx, "GIT_SSH_COMMAND=plink", "GIT_SSH_VARIANT=plink"), cfg)
		made, err := cfg.New(ctx, plans.NewOptions{Title: "Link commits", Slug: "links"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		pl, err := cfg.Open(made.Plan)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range old {
			e := plans.Event{Kind: "committed", Repository: "o/r", Revision: o.oid, Commit: o.subject, Worktree: dir}
			if _, err := pl.Record("", e, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		path = filepath.Join(common, "sign-pass", "pending", "one.json")
		p = &pending{Branch: "one", Start: start, Shape: shape, Before: map[string]string{"one": tip.oid}, Dir: dir,
			Unsquashed: map[string]string{"one": unsquashedRef + "one"}}
		if err := writeJSON(path, p); err != nil {
			t.Fatal(err)
		}
		return ctx, cfg, p, path
	}
	// resolved fails t unless each old commit resolves to want[i], and to
	// nothing else.
	resolved := func(t *testing.T, cfg plans.Config, when string, want ...commit) {
		t.Helper()
		for i, o := range old {
			got, err := cfg.Commits(plans.CommitOptions{Repository: "o/r", Revision: o.oid})
			if err != nil || !slices.ContainsFunc(got, func(a plans.CommitAssociation) bool { return a.OriginalRevision == o.oid }) ||
				slices.ContainsFunc(got, func(a plans.CommitAssociation) bool { return a.Revision != want[i].oid }) {
				t.Errorf("%s, %q resolves to %+v, %v; want %s", when, o.subject, got, err, want[i].oid)
			}
		}
	}
	// pushed is the push of one, signed, to url, done unless left.
	pushed := func(left bool) pushes {
		return pushes{Branches: []string{"one"}, Squash: true, URLs: []urlPush{{Remote: "origin", URL: url,
			Refs: []refPush{{Branch: "one", New: signed, Done: !left}}, Done: !left}}}
	}
	t.Run("recorded once every URL has the branches", func(t *testing.T) {
		t.Parallel()
		ctx, cfg, p, path := squashed(t, says("", "update-ref", "refs/remotes/origin/one", signed))
		if _, _, err := finish(ctx, p, path); err != nil {
			t.Fatal(err)
		}
		resolved(t, cfg, "after the pass", old...)
		todo := pushed(false)
		todo.Rewrites = p.rewrites
		if _, err := pushAll(ctx, "one", todo); err != nil {
			t.Fatal(err)
		}
		resolved(t, cfg, "after the push", kept[0], kept[1], kept[0], kept[1])
	})
	t.Run("kept while a URL lacks the branches", func(t *testing.T) {
		t.Parallel()
		ctx, cfg, p, path := squashed(t, says("remote."+pushName+".url\n", "config", "--name-only", "--get-regexp"))
		if _, _, err := finish(ctx, p, path); err != nil {
			t.Fatal(err)
		}
		todo := pushed(true)
		todo.Rewrites = p.rewrites
		_, err := pushAll(ctx, "one", todo)
		refusedWith(t, err, "already configures one (remote.git-sign-pass.url)")
		resolved(t, cfg, "after the refused push", old...)
	})
	t.Run("recorded by a resume that pushes nothing", func(t *testing.T) {
		t.Parallel()
		ctx, cfg, _, _ := squashed(t,
			says("one\n", "rev-parse", "--abbrev-ref", "HEAD"),
			says(filepath.Join(t.TempDir(), "rebase-merge")+"\n", "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge"),
			says(signed+"\n", "rev-parse", "refs/heads/one"))
		if _, err := Run(ctx, "", true, false, false); err != nil {
			t.Fatal(err)
		}
		resolved(t, cfg, "after the pass", kept[0], kept[1], kept[0], kept[1])
	})
}
