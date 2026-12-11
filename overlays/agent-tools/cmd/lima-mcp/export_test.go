package main

import (
	"os"
	"strings"
	"testing"
)

// TestExport holds the refusals that come before git runs, so the
// directory needs no repository. Writing a bundle has no test here: it is
// git's work.
func TestExport(t *testing.T) {
	t.Run("refuses a bad name", func(t *testing.T) {
		outbox := t.TempDir()
		err := exportMain(t.Context(), []string{"--outbox", outbox, "../work"}, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "bundle name") {
			t.Errorf("export ../work = %v, want a refusal of the name", err)
		}
		if entries, _ := os.ReadDir(outbox); len(entries) != 0 {
			t.Errorf("the outbox holds %v", entries)
		}
	})

	t.Run("needs the outbox", func(t *testing.T) {
		if err := exportMain(t.Context(), []string{"work"}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("export without --outbox = %v, want its usage", err)
		}
	})
}
