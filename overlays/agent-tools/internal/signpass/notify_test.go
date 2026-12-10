package signpass

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// requested points agent-tools at a plans directory of the test's own,
// with a plan for session abc, and returns ctx with it, that plan and the
// ID of a sign-pass requested in it. The config goes in the config home
// ctx bakes in (bakedHome), where a baked build reads it.
func requested(t *testing.T, dir string) (context.Context, plans.Plan, string) {
	t.Helper()
	c := plans.Config{Dir: filepath.Join(dir, "agents"), Host: "box"}
	ctx := plansConfig(t, faked(t, unsynced(c)), c)
	made, err := c.New(ctx, plans.NewOptions{Title: "Add the loop", Slug: "loop", Sessions: []string{"claude:abc"},
		Harness: "claude"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := c.Open(made.Plan)
	id, err := c.RequestSign(ctx, plans.SignRequest{Session: "abc", Branches: []string{"one"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ctx, p, id
}

// last is the newest event in p's log.
func last(t *testing.T, p plans.Plan) plans.Event {
	t.Helper()
	events, err := p.Events()
	if err != nil || len(events) == 0 {
		t.Fatalf("events: %v", err)
	}
	return events[len(events)-1]
}

// A finished pass's result lands in the plan that requested it, however
// the pass ended. The results are as Run, Resume and Plan return them.
func TestNotify(t *testing.T) {
	t.Parallel()
	t.Run("signed and pushed", func(t *testing.T) {
		t.Parallel()
		ctx, p, id := requested(t, t.TempDir())
		result := map[string]any{"signed": 2, "squashed": false, "moved": map[string]string{"one": "8c1d3e5f7a9b0c2d4e6f8a1b3c5d7e9f0a2b4c6d"},
			"pushed": map[string]string{"one": "origin refs/heads/one"}}
		if file, err := Notify(ctx, id, result, nil, time.Now()); err != nil || file != p.File() {
			t.Fatalf("notify: %q %v", file, err)
		}
		if e := last(t, p); e.Kind != "signed" || e.Exit != "0" || e.Sign != id || e.Summary != "2 signed; pushed one" {
			t.Errorf("logged %+v", e)
		}
	})

	t.Run("refused before any touch", func(t *testing.T) {
		t.Parallel()
		ctx, p, id := requested(t, t.TempDir())
		err := refusal.New(`one's commit "Add a." would be signed with a message where the subject ends in a period`)
		if _, err := Notify(ctx, id, nil, err, time.Now()); err != nil {
			t.Fatal(err)
		}
		e := last(t, p)
		if e.Kind != "sign-refused" || e.Exit != "2" || !strings.HasPrefix(e.Summary, `one's commit "Add a." would be signed`) {
			t.Errorf("logged %+v", e)
		}
	})

	// The session hears what the pass's error says: which URLs have the
	// branch and the exact command that pushes the rest.
	t.Run("failed after a push", func(t *testing.T) {
		t.Parallel()
		ctx, p, id := requested(t, t.TempDir())
		err := errors.New("pushed one to /hub.git; not to /mirror.git; run `git sign-pass --resume --push --notify " + id + " one`")
		if _, err := Notify(ctx, id, map[string]any{"pushed": map[string]string{"one": "origin refs/heads/one"}}, err, time.Now()); err != nil {
			t.Fatal(err)
		}
		e := last(t, p)
		if e.Kind != "sign-failed" || e.Exit != "1" || e.Summary != err.Error() {
			t.Errorf("logged %+v", e)
		}
	})

	t.Run("several branches", func(t *testing.T) {
		t.Parallel()
		ctx, p, id := requested(t, t.TempDir())
		result := map[string]any{"branches": map[string]any{"one": map[string]any{"signed": 1}, "two": map[string]any{"signed": 2}}}
		Notify(ctx, id, result, nil, time.Now())
		if e := last(t, p); e.Kind != "signed" || e.Summary != "3 signed" {
			t.Errorf("logged %+v", e)
		}
	})

	t.Run("nothing to sign", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ctx, p, id := requested(t, dir)
		Notify(ctx, id, map[string]string{"branch": "one", "signed": "every commit since the base is already signed"}, nil, time.Now())
		if e := last(t, p); e.Kind != "signed" || e.Summary != "nothing to sign" {
			t.Errorf("logged %+v", e)
		}
	})

	t.Run("nothing to sign, one pushed and one not", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ctx, p, id := requested(t, dir)
		Notify(ctx, id, map[string]any{"branch": "one", "signed": "every commit since the base is already signed",
			"pushed": map[string]string{"one": "origin refs/heads/one", "two": "not pushed: no upstream"}}, nil, time.Now())
		if e := last(t, p); e.Kind != "signed" || e.Summary != "nothing to sign; pushed one" {
			t.Errorf("logged %+v", e)
		}
	})

	t.Run("an ID no plan holds", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ctx, p, id := requested(t, dir)
		if _, err := Notify(ctx, p.Name+".0badc0de", map[string]any{"signed": 1}, nil, time.Now()); err == nil {
			t.Error("logged a result for a sign-pass never requested")
		}
		if _, err := Notify(ctx, "not-an-id", map[string]any{"signed": 1}, nil, time.Now()); err == nil {
			t.Error("took a malformed ID")
		}
		if e := last(t, p); e.Kind != "sign-requested" || e.Sign != id {
			t.Errorf("logged %+v", e)
		}
	})
}
