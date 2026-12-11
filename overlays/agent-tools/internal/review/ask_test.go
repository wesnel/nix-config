package review

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// askFiles adds a design note in docs and a question in the git directory
// to f's repository.
func askFiles(f *fixture) *fixture {
	os.MkdirAll(filepath.Join(f.repo, "docs"), 0o755)
	os.WriteFile(filepath.Join(f.repo, "docs", "design.md"), []byte("Two ways to add the flag.\n"), 0o644)
	os.WriteFile(filepath.Join(f.repo, ".git", "question.md"), []byte("Which way keeps the flag in one place?\n"), 0o644)
	return f
}

// askCodex runs `agent-review ask` with args, and returns its exit
// status, its answer and stderr, in f's Env.
func (f *fixture) askCodex(t *testing.T, args ...string) (int, map[string]any, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(f.ctx(t), append([]string{"ask"}, args...), strings.NewReader(""), &stdout, &stderr)
	var out map[string]any
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
		}
	}
	return code, out, stderr.String()
}
