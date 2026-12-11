package review

import (
	"maps"
	"slices"
	"testing"

	"github.com/wesnel/agent-tools/internal/routes"
)

// Each known route has a focused review and a reviewer type, and each
// focused review a known route.
func TestFocusesKnown(t *testing.T) {
	t.Parallel()
	if got := slices.Sorted(maps.Keys(focuses)); !slices.Equal(got, slices.Sorted(slices.Values(routes.Known))) {
		t.Errorf("focuses %v, routes %v", got, routes.Known)
	}
	for _, route := range routes.Known {
		if reviewerTypes[route].focus != route {
			t.Errorf("no reviewer type runs the %s focus", route)
		}
	}
}
