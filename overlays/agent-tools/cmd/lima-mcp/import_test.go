package main

import (
	"strings"
	"testing"
)

// TestManagedImport holds the import refusals that come before any git
// runs. Importing a bundle has no test here: it is git's work.
func TestManagedImport(t *testing.T) {
	// Its Lima home is under the test's directory, whose path the
	// configuration takes only of letters, digits and ._/+-, so the test's
	// name holds no other.
	t.Run("refuses a bad name", func(t *testing.T) {
		v := newVM(t)
		for _, args := range []string{`{"name":"../work"}`, `{"name":"Work"}`, `{}`, `{"name":"work","extra":1}`} {
			text, failed := v.tool(t, "lima_dev_import", args)
			if !failed || !strings.Contains(text, "invalid arguments") {
				t.Errorf("lima_dev_import %s: %q, failed=%v; want invalid arguments", args, text, failed)
			}
		}
	})

	t.Run("refuses a guest command beside an import", func(t *testing.T) {
		v := newVM(t)
		if r := v.run(t, "lima_dev_start", `{}`); r.Status != "succeeded" {
			t.Fatalf("start: %+v", r)
		}
		v.s.managed.workdir.Lock()
		r := v.run(t, "lima_dev_exec_start", `{"script":"echo hi"}`)
		v.s.managed.workdir.Unlock()
		if r.Status != "failed" || !strings.Contains(r.Error, "import is running") {
			t.Fatalf("exec: %+v, want a failure saying an import runs", r)
		}
	})
}
