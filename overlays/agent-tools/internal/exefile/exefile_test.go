package exefile_test

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/wesnel/agent-tools/internal/exefile"
)

// A program runs as soon as it is written, whatever other goroutines start
// meanwhile. Only Linux refuses to run a file open for writing, so only
// there can a Write that lets a child inherit the file fail this.
func TestWrite(t *testing.T) {
	t.Parallel()
	for i := range 8 {
		t.Run("runs at once beside other children/"+strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for n := range 50 {
				path := filepath.Join(dir, strconv.Itoa(n))
				if err := exefile.Write(path, "#!/bin/sh\necho ran\n"); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.CommandContext(t.Context(), path).Output(); err != nil || string(out) != "ran\n" {
					t.Fatalf("program %d printed %q, %v", n, out, err)
				}
			}
		})
	}
}
