package redcheck

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestRustSuffixBoundary(t *testing.T) {
	rustOptions(t)
	for _, atom := range []string{"1r", "1br", "1cr", "1.0r", "1e+2r", "0x1r", "0b1r", `"x"r`, `r"x"r`, `'x'r`, `b'x'r`, `b"x"r`, `br"x"r`, `c"x"r`, `cr"x"r`, "r#r", "'r#r"} {
		t.Run(atom, func(t *testing.T) {
			source := fmt.Sprintf(`macro_rules! m { ($($t:tt)*) => {} }
m!{ %s"\" }
#[cfg(test)] mod fake {
" }
pub mod wrap { pub fn prod() -> i32 { 2 } // "
#[cfg(test)] mod tests { #[test] fn checks() { assert_eq!(super::prod(), 2); } }
}

`, atom)
			dir := t.TempDir()
			write(t, dir, "session.rs", source)
			binary := filepath.Join(dir, "checks")
			cmd := exec.CommandContext(t.Context(), "rustc", "--edition=2021", "--test", filepath.Join(dir, "session.rs"), "-o", binary)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("compiler rejected reproduction: %v\n%s", err, out)
			}
			if out, err := exec.CommandContext(t.Context(), binary).CombinedOutput(); err != nil {
				t.Fatalf("compiled reproduction failed: %v\n%s", err, out)
			}
			module, err := RustTestContent([]byte(source))
			if err == nil {
				t.Fatalf("accepted candidate inside a string, copying production into tests: %s", module)
			}
			changed := strings.ReplaceAll(source, "{ 2 }", "{ 3 }")
			if projected, _, _, err := projectRust([]byte(source), []byte(changed)); err == nil || projected != nil {
				t.Fatalf("unsafe projection returned bytes: %q, %v", projected, err)
			}
		})
	}
}

const rustBug = "fn add(a: i32, b: i32) -> i32 { a - b }\n"
const rustFix = "fn add(a: i32, b: i32) -> i32 { a + b }\n"
const rustTests = "#[cfg(test)]\nmod test { #[test] fn adds() { assert_eq!(super::add(2, 3), 5); } }\n"

func rustOptions(t *testing.T) Options {
	t.Helper()
	compiler, err := exec.LookPath("rustc")
	if err != nil {
		t.Skip("real Rust tests require rustc on PATH; the Nix package supplies it")
	}
	build := "'" + strings.ReplaceAll(compiler, "'", "'\\''") + "' --test session.rs -o checks"
	return Options{Suites: []Suite{{Name: "rust", Test: build + " && ./checks", Build: build, InlineTestFiles: []string{"*.rs"}}}}
}

func TestRustProjection(t *testing.T) {
	prefix := "// café #[cfg(test)] mod fake {}\n/* nested /* } */ } #[cfg(test)] mod fake {} */\n" +
		"const UNICODE: &str = \"é🦀\"; const CHAR: char = 'é';\n" +
		"const S: &str = r###\"a\" } #[cfg(test)] mod fake {} \"b\"###;\n" +
		"const B: &[u8] = br#\"} #\"#;\nconst C: char = '\\u{7d}';\n" +
		"const Q: &str = \"\\\" }\"; const BC: u8 = b'}';\n" +
		"fn borrow<'a>(v: &'a str) -> &'a str { v }\n" + rustBug
	old := prefix + "#[cfg(test)] mod test {}\n// old suffix\n"
	new := strings.Replace(prefix, "a - b", "a + b", 1) + rustTests + "// new suffix\n"
	projected, tests, code, err := projectRust([]byte(old), []byte(new))
	if err != nil || !tests || !code || string(projected) != prefix+strings.TrimSuffix(rustTests, "\n")+"\n// old suffix\n" {
		t.Fatalf("projection %q, tests=%v code=%v err=%v", projected, tests, code, err)
	}
}

func TestRustRefusal(t *testing.T) {
	t.Run("parent line comment without newline", func(t *testing.T) {
		if _, _, _, err := projectRust([]byte(rustBug+"// note"), []byte(rustFix+"\n"+rustTests)); err == nil {
			t.Fatal("appended the test gate to the parent's line comment")
		}
	})
	for name, source := range map[string]string{
		"nested":                 "mod outer { " + rustTests + " }",
		"macro candidate":        "macro_rules! fake { () => { " + rustTests + " } }",
		"multiple":               rustTests + rustTests,
		"followed by production": rustTests + rustFix,
		"out of line":            "#[cfg(test)] mod test;",
		"extra attribute":        "#[allow(dead_code)]\n" + rustTests,
		"doc attribute":          "/// Test module docs\n" + rustTests,
		"trailing doc attribute": rustTests + "/// dangling\n",
		"Unicode identifier":     "fn café() {}\n" + rustTests,
		"Unicode whitespace":     "fn value() {}\u0085" + rustTests,
		"BOM":                    "\ufeff" + rustTests,
		"shebang":                "#!/usr/bin/rust-script\n" + rustTests,
		"control":                "\x00" + rustTests,
		"cfg attr":               "#[cfg_attr(test, allow(dead_code))]\n" + rustTests,
		"attribute after cfg":    "#[cfg(test)] #[allow(dead_code)] mod test {}",
		"raw module name":        "#[cfg(test)] mod r#test {}",
		"unclosed comment":       "/* bad " + rustTests,
		"unclosed string":        "const S: &str = \"bad " + rustTests,
		"unclosed raw string":    "const S: &str = r#\"bad " + rustTests,
		"unbalanced":             "fn bad() {]\n" + rustTests,
		"character":              "const C: char = '\\q;\n" + rustTests,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, err := projectRust([]byte(rustBug), []byte(source)); err == nil {
				t.Fatal("accepted an unsupported module boundary")
			}
		})
	}
}

// An inline test file red-check cannot split is refused before anything is
// checked out: one a suite also takes whole, one of a language it cannot
// split, and one the commit adds, deletes or changes the mode of. git
// answers as 2.56.0 did a repository whose HEAD changes the file; any other
// command, such as adding a worktree, is unanswered and fails the test.
func TestRustSelectionRefusal(t *testing.T) {
	const (
		repo   = "/repo"
		parent = "65466ef3987feacd87816cacc0b4860d5e7572f5"
		commit = "7fe69db7736739fb1a5898367c264a3b490eb5ad"
	)
	for _, c := range []struct {
		kind, path string
		// modes are the file's mode at parent and at commit, "" where the
		// tree has no such file.
		modes [2]string
		says  string
	}{
		{"overlap", "session.rs", [2]string{"100644", "100644"}, "in both testFiles and inlineTestFiles"},
		{"new", "session.rs", [2]string{"", "100644"}, "must be an existing regular file"},
		{"deleted", "session.rs", [2]string{"100644", ""}, "must be an existing regular file"},
		{"mode", "session.rs", [2]string{"100644", "100755"}, "must be an existing regular file"},
		{"non-Rust", "session.txt", [2]string{"100644", "100644"}, "no way to split"},
	} {
		t.Run(c.kind, func(t *testing.T) {
			line := func(s string) string {
				if s == "" {
					return ""
				}
				return s + "\n"
			}
			ctx := git.Fake(t.Context(), gittest.Script(t,
				gittest.Reply{Args: []string{"-C", repo, "rev-parse", "--show-toplevel"}, Stdout: repo + "\n"},
				gittest.Reply{Args: []string{"-C", repo, "rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: repo + "/.git\n"},
				gittest.Reply{Args: []string{"-C", repo, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: commit + "\n"},
				gittest.Reply{Args: []string{"-C", repo, "log", "-1", "--format=%P%n%s", commit}, Stdout: parent + "\nChange source\n"},
				gittest.Reply{Args: []string{"-C", repo, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", parent, commit}, Stdout: c.path + "\x00"},
				// The overlap's test files, of which the commit deletes none.
				gittest.Reply{Args: []string{"-C", repo, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--diff-filter=D", parent, commit}},
				gittest.Reply{Args: []string{"-C", repo, "ls-tree", "--format=%(objectmode)", parent}, Stdout: line(c.modes[0])},
				gittest.Reply{Args: []string{"-C", repo, "ls-tree", "--format=%(objectmode)", commit}, Stdout: line(c.modes[1])},
				gittest.Reply{Args: []string{"-C", repo, "cat-file", "blob", parent + ":" + c.path}, Stdout: rustBug},
				gittest.Reply{Args: []string{"-C", repo, "cat-file", "blob", commit + ":" + c.path}, Stdout: rustFix + rustTests},
			))
			opts := Options{Dir: repo, Suites: []Suite{{Name: "rust", Test: "true", InlineTestFiles: []string{c.path}}}}
			if c.kind == "overlap" {
				opts.Suites[0].TestFiles = []string{c.path}
			}
			_, err := Do(ctx, "HEAD", opts)
			if r := (refusal.Refusal{}); !errors.As(err, &r) || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("accepted an unsafe source selection, or refused it for another reason: %v", err)
			}
		})
	}
}
