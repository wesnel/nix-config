package gitenv

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
)

// isolatedChild, set in a child of this test binary, has TestIsolate print
// the environment its TestMain's Isolate left, one "env: NAME=value" line
// each.
const isolatedChild = "GITENV_TEST_ISOLATED_CHILD"

// TestIsolate starts this test binary as a child, since Isolate changes the
// whole process's environment, with what a caller can leave in it: git
// sets Location for the commands it starts (`rebase --exec`, hooks), `git
// -c` hands its pairs down, the user's global configuration signs commits,
// and git init and clone copy a template directory's hooks.
func TestIsolate(t *testing.T) {
	t.Parallel()
	if os.Getenv(isolatedChild) != "" {
		for _, kv := range os.Environ() {
			fmt.Println("env: " + kv)
		}
		return
	}
	caller := []string{isolatedChild + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"GIT_DIR=/caller/.git", "GIT_WORK_TREE=/caller", "GIT_INDEX_FILE=/caller/.git/index",
		"GIT_CONFIG_PARAMETERS='core.pager'='x'", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path",
		"GIT_CONFIG_VALUE_0=/secret", "GIT_CONFIG=/caller/config", "GIT_TEMPLATE_DIR=/caller/templates",
		"GIT_CONFIG_GLOBAL=/home/u/.gitconfig", "GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIGURED=kept"}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestIsolate$")
	cmd.Env = caller
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child test binary: %v\n%s", err, out)
	}
	isolated := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if kv, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "env: "); ok {
			name, value, _ := strings.Cut(kv, "=")
			isolated[name] = value
		}
	}
	if isolated[isolatedChild] != "1" {
		t.Fatalf("the child printed no environment:\n%s", out)
	}
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
		"GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG", "GIT_TEMPLATE_DIR"} {
		if value, ok := isolated[name]; ok {
			t.Errorf("%s survived Isolate: %q", name, value)
		}
	}
	for name, want := range map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIGURED": "kept"} {
		if got := isolated[name]; got != want {
			t.Errorf("after Isolate %s = %q, want %q", name, got, want)
		}
	}
}

// noTestMain names the packages whose tests run no git, and so need no
// TestMain. A package that gains one that isolates must leave this list.
var noTestMain = map[string]bool{
	"internal/env":       true,
	"internal/goproxy":   true,
	"internal/hostpaths": true,
}

// Packages must be isolated by their own TestMain, not by setup helpers
// that remember to be careful: every package of the module with tests has a
// TestMain that calls Isolate before m.Run. TestIsolate shows what Isolate
// keeps out of the caller's repository; this reads the source alone.
func TestEveryTestMainIsolates(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tested := map[string]bool{}   // package directory: has test files
	isolated := map[string]bool{} // package directory: its TestMain isolates
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir, _ := filepath.Rel(root, filepath.Dir(path))
		tested[dir] = true
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "TestMain" && isolatesFirst(fn) {
				isolated[dir] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tested["internal/gitenv"] {
		t.Fatalf("found no tests under %s: %v", root, tested)
	}
	for dir := range tested {
		switch {
		case noTestMain[dir] && isolated[dir]:
			t.Errorf("%s isolates in its TestMain: remove it from noTestMain", dir)
		case !noTestMain[dir] && !isolated[dir]:
			t.Errorf("%s has no TestMain that calls gitenv.Isolate() before m.Run()", dir)
		}
	}
}

// isolatesFirst reports whether the TestMain fn calls Isolate, as
// gitenv.Isolate or in this package, before it calls Run on its argument.
// A call deferred or started in a goroutine runs later than it is written,
// so it does not count.
func isolatesFirst(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) != 1 {
		return false
	}
	m := params[0].Names[0].Name
	var isolate, run token.Pos
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.DeferStmt, *ast.GoStmt:
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch f := call.Fun.(type) {
		case *ast.Ident:
			if f.Name == "Isolate" && !isolate.IsValid() {
				isolate = call.Pos()
			}
		case *ast.SelectorExpr:
			x, _ := f.X.(*ast.Ident)
			switch {
			case x != nil && x.Name == "gitenv" && f.Sel.Name == "Isolate" && !isolate.IsValid():
				isolate = call.Pos()
			case x != nil && x.Name == m && f.Sel.Name == "Run" && !run.IsValid():
				run = call.Pos()
			}
		}
		return true
	})
	return isolate.IsValid() && run.IsValid() && isolate < run
}

// A TestMain isolates first only where Isolate runs before m.Run: a
// deferred or concurrent Isolate written above m.Run runs after it, or
// beside it.
func TestIsolatesFirst(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		"gitenv.Isolate(); os.Exit(m.Run())":       true,
		"Isolate(); os.Exit(m.Run())":              true,
		"os.Exit(m.Run()); gitenv.Isolate()":       false,
		"defer gitenv.Isolate(); os.Exit(m.Run())": false,
		"go gitenv.Isolate(); os.Exit(m.Run())":    false,
		"os.Exit(m.Run())":                         false,
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "main_test.go",
			"package p\nfunc TestMain(m *testing.M) { "+body+" }\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := isolatesFirst(file.Decls[0].(*ast.FuncDecl)); got != want {
			t.Errorf("%s: isolatesFirst = %v, want %v", body, got, want)
		}
	}
}

// After Isolate in TestMain, a request that escapes the test's own servers
// fails rather than reaching the internet, by HTTP and HTTPS alike, while
// a server the test starts on localhost still answers.
func TestIsolateRefusesTheNetwork(t *testing.T) {
	for _, url := range []string{"http://example.com/", "https://example.com/"} {
		t.Run(url, func(t *testing.T) {
			resp, err := http.Get(url)
			if err == nil {
				resp.Body.Close()
				t.Fatalf("GET %s reached the network: %s", url, resp.Status)
			}
			if proxy := os.Getenv("HTTPS_PROXY"); !strings.HasPrefix(proxy, "http://127.0.0.1:") {
				t.Errorf("GET %s failed (%v), but HTTPS_PROXY is %q", url, err, proxy)
			}
		})
	}
	t.Run("a local server", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "local")
		}))
		defer server.Close()
		resp, err := http.Get(server.URL)
		if err != nil {
			t.Fatalf("GET %s: %v", server.URL, err)
		}
		defer resp.Body.Close()
		if body, _ := io.ReadAll(resp.Body); string(body) != "local" {
			t.Errorf("GET %s: %q", server.URL, body)
		}
	})
}

// TestWithNoConfig covers an Env that reads no git configuration but the
// repository's, as SetNoConfig leaves this process's: the variables that
// give configuration are gone, NoConfig is set, and the rest, its location
// and directory too, is kept.
func TestWithNoConfig(t *testing.T) {
	t.Parallel()
	before := env.New("/work", "GIT_DIR=/r/.git", "PATH=/bin", "GIT_CONFIG_GLOBAL=/home/u/.gitconfig", "GIT_CONFIG=/c",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=/secret",
		"GIT_CONFIG_PARAMETERS='core.pager'='x'", "GIT_CONFIGURED=kept", "GIT_CONFIG_NOSYSTEM=0")
	got := WithNoConfig(before)
	if s := strings.Join(got.Environ(), " "); s != "GIT_DIR=/r/.git PATH=/bin GIT_CONFIGURED=kept "+
		"GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1" {
		t.Errorf("WithNoConfig: %s", s)
	}
	if got.Dir() != "/work" {
		t.Errorf("WithNoConfig moved to %q", got.Dir())
	}
	if before.Get("GIT_CONFIG") != "/c" {
		t.Error("WithNoConfig changed the Env it was given")
	}
}

func TestWithout(t *testing.T) {
	t.Parallel()
	env := []string{"GIT_DIR=/r/.git", "PATH=/bin", "GIT_WORK_TREE=/r", "GIT_DIRECTORY=x", "GIT_CONFIG_GLOBAL=/dev/null"}
	if got := strings.Join(Without(env), " "); got != "PATH=/bin GIT_DIRECTORY=x GIT_CONFIG_GLOBAL=/dev/null" {
		t.Errorf("Without: %s", got)
	}
}

// TestWithoutConfig covers the environment of git that reads no
// configuration but the repository's: the caller's own global file, its
// `git -c` pairs and its location are gone, and nothing else is.
func TestWithoutConfig(t *testing.T) {
	t.Parallel()
	env := []string{"GIT_DIR=/r/.git", "PATH=/bin", "GIT_CONFIG_GLOBAL=/home/u/.gitconfig", "GIT_CONFIG=/c",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=/secret",
		"GIT_CONFIG_PARAMETERS='core.pager'='x'", "GIT_CONFIGURED=kept", "GIT_ATTR_NOSYSTEM=1"}
	got := strings.Join(WithoutConfig(env), " ")
	if got != "PATH=/bin GIT_CONFIGURED=kept GIT_ATTR_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1" {
		t.Errorf("WithoutConfig: %s", got)
	}
}
