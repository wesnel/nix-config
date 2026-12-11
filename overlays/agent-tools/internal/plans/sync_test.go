package plans

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Outside any repository, sync and pull skip and change nothing. Sync and
// pull between repositories have no test here: what they do is git's
// fetch, merge and push, which a test would have to run real git for.
func TestSyncOutsideRepository(t *testing.T) {
	t.Parallel()
	c := testConfig(t)
	newPlan(t, c, "x")
	got, err := c.Sync(testCtx(t), SyncOptions{})
	if err != nil || got.Skipped == "" || got.Pushed {
		t.Errorf("sync outside a repository: %+v, %v", got, err)
	}
	c.Pull(testCtx(t))
}

// Reseal accepts a log edited outside agent-plan, and records that it did.
func TestReseal(t *testing.T) {
	t.Parallel()
	withStep := func(t *testing.T) (Config, Plan) {
		t.Helper()
		c := testConfig(t)
		p := newPlan(t, c, "x")
		addItems(t, p.file(""), "** Steps", "S1")
		return c, p
	}

	t.Run("intact log", func(t *testing.T) {
		_, p := withStep(t)
		_, err := p.Reseal(day)
		isRefusal(t, "resealing an intact log", err)
	})

	t.Run("edited log", func(t *testing.T) {
		_, p := withStep(t)
		data, _ := os.ReadFile(p.log())
		os.WriteFile(p.log(), append(data, "a note by hand\n"...), 0o644)
		_, err := p.Log(Event{Kind: "started", Item: "S1"}, day)
		isRefusal(t, "logging to an edited log", err)
		e, err := p.Reseal(day.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind != "resealed" || e.Item != p.Name || !strings.Contains(e.Evidence, "recorded ") {
			t.Errorf("event %+v", e)
		}
		if _, err := p.Log(Event{Kind: "started", Item: "S1"}, day); err != nil {
			t.Errorf("after resealing: %v", err)
		}
		after, _ := os.ReadFile(p.log())
		if !strings.Contains(string(after), "a note by hand\n* resealed "+p.Name+" — ") {
			t.Errorf("log:\n%s", after)
		}
	})

	t.Run("another host's log", func(t *testing.T) {
		c, _ := withStep(t)
		theirs := newPlan(t, Config{Dir: c.Dir, Host: "other"}, "y")
		other, _ := c.Open(theirs.file(""))
		_, err := other.Reseal(day)
		isRefusal(t, "resealing another host's log", err)
	})
}
