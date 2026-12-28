package plans

import "testing"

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
