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

// A credential stays out of an ask's prompt: a file the guard counts one
// by its name, by a configured path or by where a link to it leads is
// refused with nothing of it printed, and an ordinary file is printed.
func TestAskCredential(t *testing.T) {
	t.Parallel()
	f := askFiles(setUpFake(t, true))
	top, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(top, "keys")
	if err := os.Mkdir(keys, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{".env": "TOKEN=made-up\n", "keys/token": "made-up-key\n"} {
		if err := os.WriteFile(filepath.Join(top, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(keys, "token"), filepath.Join(top, "aside.md")); err != nil {
		t.Fatal(err)
	}
	f.config(t, map[string]any{"guard": map[string]any{"credentialPaths": []string{keys + "/"}}})
	ask := func(paths ...string) (int, string, string) {
		return f.delegateCmd(t, append([]string{"ask", "--print-prompt", "--question", ".git/question.md"}, paths...)...)
	}
	if code, prompt, errs := ask("docs/design.md"); code != 0 || !strings.Contains(prompt, "Two ways to add the flag.") {
		t.Fatalf("an ordinary file: %d %s\n%s", code, errs, prompt)
	}
	for name, path := range map[string]string{
		"a .env file":                    ".env",
		"a file under a credential path": "keys/token",
		"a link to a credential":         "aside.md",
	} {
		t.Run(name, func(t *testing.T) {
			code, prompt, errs := ask("docs/design.md", path)
			if code == 0 || !strings.Contains(prompt+errs, "credential") || strings.Contains(prompt+errs, "made-up") {
				t.Errorf("ask naming %s = %d, want a refusal naming a credential and nothing of the file\n%s\n%s", path, code, errs, prompt)
			}
		})
	}
}

// TestAskOutside covers the files ask is given: one outside the repository
// is refused, however its path is spelled, and none of it is printed.
func TestAskOutside(t *testing.T) {
	t.Parallel()
	f := askFiles(setUpFake(t, true))
	top, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	beside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(beside, "note.txt")
	if err := os.WriteFile(note, []byte("made-up-note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	climbing, err := filepath.Rel(top, note)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(note, filepath.Join(top, "away.md")); err != nil {
		t.Fatal(err)
	}
	ask := func(paths ...string) (int, string, string) {
		return f.delegateCmd(t, append([]string{"ask", "--print-prompt", "--question", ".git/question.md"}, paths...)...)
	}
	if code, prompt, errs := ask("docs/design.md"); code != 0 || !strings.Contains(prompt, "Two ways to add the flag.") {
		t.Fatalf("an ordinary file: %d %s\n%s", code, errs, prompt)
	}
	for name, path := range map[string]string{
		"an absolute path":       note,
		"a path that climbs out": climbing,
		"a link that leads out":  "away.md",
	} {
		t.Run(name, func(t *testing.T) {
			code, prompt, errs := ask("docs/design.md", path)
			if code == 0 || !strings.Contains(prompt+errs, "outside the repository") || strings.Contains(prompt+errs, "made-up") {
				t.Errorf("ask naming %s = %d, want a refusal naming a file outside the repository and nothing of it\n%s\n%s", path, code, errs, prompt)
			}
		})
	}
}
