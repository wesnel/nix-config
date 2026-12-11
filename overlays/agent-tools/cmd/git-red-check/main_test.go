package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/redcheck"
	"github.com/wesnel/agent-tools/internal/refusal"
	"github.com/wesnel/agent-tools/internal/repos"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// configured stands in for repos.Lookup, whose settings file a sandboxed
// test run may not write; internal/repos's tests read the real file.
var configured = []redcheck.Suite{{Name: "go", Test: "go test ./...", TestFiles: []string{"**/*_test.go"}}}

func lookup() (*repos.Settings, error) { return &repos.Settings{Suites: configured}, nil }

// broken is a lookup whose settings do not load.
func broken() (*repos.Settings, error) { return nil, errors.New("the settings do not load") }

func TestSuites(t *testing.T) {
	t.Run("the configured suites without flags", func(t *testing.T) {
		got, err := args{}.suites(lookup)
		if err != nil || !reflect.DeepEqual(got, configured) {
			t.Errorf("%+v, %v", got, err)
		}
	})

	t.Run("the settings' error without flags", func(t *testing.T) {
		if got, err := (args{}).suites(broken); err == nil {
			t.Errorf("settings that do not load gave %+v", got)
		}
	})

	// The flags' suite replaces the configured ones, and needs no settings.
	t.Run("the flags' suite in place of the configured ones", func(t *testing.T) {
		for _, c := range []struct {
			name string
			a    args
			want redcheck.Suite
		}{
			{"test files", args{test: "sh t.sh", build: "sh -n t.sh", testFiles: globs{"t.sh"}},
				redcheck.Suite{Name: "flags", Test: "sh t.sh", Build: "sh -n t.sh", TestFiles: []string{"t.sh"}}},
			{"inline test files", args{test: "cargo test", inlineFiles: globs{"src/*.rs"}},
				redcheck.Suite{Name: "flags", Test: "cargo test", InlineTestFiles: []string{"src/*.rs"}}},
		} {
			for name, l := range map[string]func() (*repos.Settings, error){"with settings": lookup, "without": broken} {
				got, err := c.a.suites(l)
				if err != nil || len(got) != 1 || !got[0].Equal(c.want) {
					t.Errorf("%s, %s: %+v, %v", c.name, name, got, err)
				}
			}
		}
	})

	for _, c := range []struct {
		name string
		a    args
	}{
		{"--test alone", args{test: "go test ./..."}},
		{"--test-files alone", args{testFiles: globs{"*_test.go"}}},
		{"--inline-test-files alone", args{inlineFiles: globs{"src/*.rs"}}},
		{"--build alone", args{build: "go vet ./..."}},
		{"--test and --build", args{test: "go test ./...", build: "go vet ./..."}},
	} {
		t.Run("refused: "+c.name, func(t *testing.T) {
			got, err := c.a.suites(lookup)
			var r refusal.Refusal
			if !errors.As(err, &r) || !refusal.SaysInstead(err.Error()) {
				t.Errorf("%+v, %v", got, err)
			}
		})
	}
}

// Settings holding test and testFiles in place of "suites" run as the suite
// named flags, with or without suite flags, and say what to put in their
// place. git.Fake answers as git 2.56.0 does in a clone at /repo whose git
// directory, which holds the settings, the test makes.
func TestOldSuiteKeys(t *testing.T) {
	t.Parallel()
	gitDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(gitDir, "info", "agents.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"test": "true", "testFiles": ["*.test"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := gittest.Script(t,
		gittest.Reply{Args: []string{"config", "--list", "--show-scope", "-z"}, Stdout: "global\x00user.name\nT\x00local\x00core.bare\nfalse\x00"},
		gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: "/repo\n"},
		gittest.Reply{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: gitDir + "\n"},
		gittest.Reply{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: gitDir + "\n"},
	)
	// git reads the directory it runs in from -C; the script answers for
	// /repo, as git does there.
	answer := func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
		if len(args) > 1 && args[0] == "-C" {
			dir, args = args[1], args[2:]
		}
		if dir != "/repo" {
			return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
		}
		return script(dir, environ, stdin, args)
	}
	ctx := git.At(git.Fake(t.Context(), answer), "/repo")

	var stderr strings.Builder
	s, err := loadSettings(ctx, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	want := `git-red-check: ` + settings + ` holds test, build, testFiles or rustTestFiles in place of "suites"; ` +
		`ask the operator to replace them with "suites": [{"name":"flags","test":"true","testFiles":["*.test"]}]` + "\n"
	if stderr.String() != want {
		t.Errorf("stderr says %q, want %q", stderr.String(), want)
	}
	flags := redcheck.Suite{Name: "flags", Test: "true", TestFiles: []string{"*.test"}}
	for name, a := range map[string]args{
		"without suite flags": {},
		"with them":           {test: "true", testFiles: globs{"*.test"}},
	} {
		got, err := a.suites(func() (*repos.Settings, error) { return s, nil })
		if err != nil || len(got) != 1 || !got[0].Equal(flags) {
			t.Errorf("%s: suites %+v, %v, want %+v", name, got, err, flags)
		}
	}
}
