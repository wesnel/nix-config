package guard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// notesPaths makes the home plansHome does, with a digest and a brag file
// in its notes repository, a work directory and a link in it to the
// digests' year directory, and returns a replacer that puts their paths
// for NOTES (the notes repository), DIGEST, BRAG and WORKDIR, and the work
// directory itself, with the context whose Env has that home.
func notesPaths(t *testing.T) (context.Context, *strings.Replacer, string) {
	t.Helper()
	ctx, _, work := planLogPaths(t)
	notes := filepath.Join(filepath.Dir(work), "git", "notes")
	digest := filepath.Join(notes, "digests", "2026", "11-06-demo.org")
	brag := filepath.Join(notes, "brag", "2026.org")
	for _, f := range []string{digest, brag} {
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, []byte("* x\n"), 0o644)
	}
	os.Symlink(filepath.Dir(digest), filepath.Join(work, "week"))
	// A directory whose contents may hold any name.
	os.MkdirAll(filepath.Join(work, "forged"), 0o755)
	return ctx, strings.NewReplacer("NOTES", notes, "DIGEST", digest, "BRAG", brag, "WORKDIR", work), work
}

// A demo digest or a brag file is written by agent-plan alone, as a plan
// file is: no file tool may change one in the notes repository, and the
// refusal names the commands to use. Files of the same names elsewhere and
// other files there pass.
func TestNotesFile(t *testing.T) {
	patch := func(header, path string) map[string]string {
		return map[string]string{"command": "*** Begin Patch\n*** " + header + ": " + path + "\n@@\n+x\n*** End Patch\n"}
	}
	files := []struct {
		name  string
		deny  bool
		tool  string
		input any
	}{
		{"a digest", true, "Write", map[string]string{"file_path": "DIGEST", "content": "* Demo\n"}},
		{"a brag file", true, "Edit", map[string]string{"file_path": "BRAG", "old_string": "a", "new_string": "b"}},
		{"a new digest", true, "Write", map[string]string{"file_path": "NOTES/digests/2026/11-13-demo.org", "content": "* Demo\n"}},
		{"a new year's brag file", true, "Write", map[string]string{"file_path": "NOTES/brag/2027.org", "content": "* x\n"}},
		{"a digest", true, "apply_patch", patch("Update File", "DIGEST")},
		{"a digest through a link", true, "Write", map[string]string{"file_path": "WORKDIR/week/11-06-demo.org", "content": "x\n"}},
		{"a digest's name outside the notes", false, "Write", map[string]string{"file_path": "WORKDIR/digests/2026/11-06-demo.org", "content": "mine\n"}},
		{"another file among the digests", false, "Write", map[string]string{"file_path": "NOTES/digests/2026/notes.org", "content": "mine\n"}},
		{"another file among the brag files", false, "Write", map[string]string{"file_path": "NOTES/brag/README.org", "content": "mine\n"}},
	}
	for _, c := range files {
		t.Run(caseName(c.deny, c.tool+" of "+c.name), func(t *testing.T) {
			ctx, paths, work := notesPaths(t)
			data, _ := json.Marshal(c.input)
			input := []byte(paths.Replace(string(data)))
			reason := check(ctx, c.tool, input, baseline, work)
			if (reason != "") != c.deny {
				t.Errorf("%s %s: deny=%v, reason %q", c.tool, input, !c.deny, reason)
			}
			// The digest's text goes inline, as the tool that runs the
			// command takes it.
			if reason != "" && (!saysInstead(reason) || !strings.Contains(reason, "`agent-plan digest") || !strings.Contains(reason, "`agent-plan brag") ||
				!strings.Contains(reason, "passed inline") || strings.Contains(reason, "--text-file")) {
				t.Errorf("%s: reason %q does not name the commands to use", c.tool, reason)
			}
		})
	}
}
