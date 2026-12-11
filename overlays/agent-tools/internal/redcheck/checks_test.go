package redcheck

import (
	"strings"
	"testing"
)

func TestRunRedactsBeforeBounds(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		lines         int
	}{
		{"private key before line cut", "printf '%s\\n' '-----BEGIN PRIVATE KEY-----' 'short-sensitive-body' '-----END PRIVATE KEY-----'", 1},
		{"secret before byte cut", "printf 'password='; awk 'BEGIN {for(i=0;i<20000;i++) printf \"x\"}'", 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := run(t.Context(), t.TempDir(), tc.command, tc.lines)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Output) > 16384 || strings.Contains(r.Output, "short-sensitive-body") || strings.Contains(r.Output, strings.Repeat("x", 100)) || !strings.Contains(r.Output, "REDACTED") {
				t.Fatalf("unredacted or unbounded output: %.100s (length %d)", r.Output, len(r.Output))
			}
		})
	}
	r, err := run(t.Context(), t.TempDir(), "awk 'BEGIN {for(i=0;i<20000;i++) printf \".\"}'", 40)
	if err != nil || len(r.Output) > 16384 || len(r.Output) == 0 {
		t.Fatalf("byte cap: length %d, %v", len(r.Output), err)
	}
}
