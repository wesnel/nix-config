package signpass

import (
	"testing"
	"time"
)

// By default a retry ends RetryTimeout after it starts.
func TestRetryContext(t *testing.T) {
	t.Parallel()
	o := DefaultOptions()
	o.RetryTimeout = time.Hour
	before := time.Now()
	ctx, cancel := o.retry(t.Context())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || deadline.Before(before.Add(time.Hour)) || deadline.After(time.Now().Add(time.Hour)) {
		t.Errorf("a retry's deadline is %v (set %v), want an hour after %v", deadline, ok, before)
	}
}
