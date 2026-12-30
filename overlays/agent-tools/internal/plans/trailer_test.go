package plans

import (
	"strings"
	"testing"
)

func TestTrailerSteps(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, value, want string }{
		{"one step", "S2", "S2"},
		{"a part's step", "P1.S2", "P1.S2"},
		{"spaces and commas", "S2, P1.S2,S10\tS3", "S2 P1.S2 S10 S3"},
		{"a step named twice", "S2 S3 S2", "S2 S3"},
		{"nothing", " ", "refused"},
		{"a question", "S2 Q3", "refused"},
		{"a part alone", "P1", "refused"},
		{"prose after a step", "S2 as planned", "refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ids, ok := TrailerSteps(c.value)
			got := strings.Join(ids, " ")
			if !ok {
				got = "refused"
			}
			if got != c.want {
				t.Errorf("TrailerSteps(%q) = %q, want %q", c.value, got, c.want)
			}
		})
	}
}
