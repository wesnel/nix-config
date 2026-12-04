package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestNamedChecks(t *testing.T) {
	t.Parallel()
	ctx, _, settings := clone(t)
	for _, tc := range []struct{ name, checks, want string }{
		{"accepted", `[{"name":"lint","command":"make lint"}]`, ""},
		{"empty", `[]`, ""},
		{"missing name", `[{"command":"true"}]`, "name"},
		{"blank name", `[{"name":" ","command":"true"}]`, "name"},
		{"missing command", `[{"name":"lint"}]`, "command"},
		{"blank command", `[{"name":"lint","command":" "}]`, "command"},
		{"duplicate", `[{"name":"lint","command":"true"},{"name":"lint","command":"false"}]`, "duplicate"},
		{"unknown key", `[{"name":"lint","command":"true","other":true}]`, "unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			put(t, settings, `{"checks":`+tc.checks+`}`)
			s, err := Lookup(ctx)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want refusal containing %q, got %v", tc.want, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "accepted" {
				data, _ := json.Marshal(s)
				if !strings.Contains(string(data), `"command":"make lint"`) {
					t.Fatalf("lost configured check: %s", data)
				}
			}
		})
	}
}

// clone makes a repository with one commit, and returns a context with git
// aimed at it, the repository, and the path of its settings, which do not
// exist until the test writes them. git reads no global or system config:
// TestMain's gitenv.Isolate sees to that.
func clone(t *testing.T) (ctx context.Context, dir, settings string) {
	t.Helper()
	dir, _ = filepath.EvalSymlinks(t.TempDir())
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	gitIn(t, dir, "-c", "user.name=T", "-c", "user.email=t@e", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x")
	return git.At(t.Context(), dir), dir, filepath.Join(dir, ".git", "info", "agents.json")
}

// put writes the settings file as the operator does, mode 0644: v as it
// is where it is a string, else as JSON.
func put(t *testing.T, settings string, v any) {
	t.Helper()
	data, ok := v.(string)
	if !ok {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		data = string(b)
	}
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(settings, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The config file is the Env's $AGENT_TOOLS_CONFIG, an absolute path,
// unless a config directory is baked in, and agent-tools/config.json under
// the config directory otherwise.
func TestPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		env  env.Env
		want string
	}{
		{"the override", env.New("/work", "AGENT_TOOLS_CONFIG=/elsewhere/config.json", "XDG_CONFIG_HOME=/config"), "/elsewhere/config.json"},
		{"a relative override", env.New("/work", "AGENT_TOOLS_CONFIG=config.json", "XDG_CONFIG_HOME=/config"), "/config/agent-tools/config.json"},
		{"no override", env.New("/work", "XDG_CONFIG_HOME=/config"), "/config/agent-tools/config.json"},
		{"a baked config directory", env.New("/work", append(hostpaths.TestBaked("/baked", "/state"),
			"AGENT_TOOLS_CONFIG=/elsewhere/config.json")...), "/baked/agent-tools/config.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := Path(c.env); got != c.want {
				t.Errorf("Path = %s, want %s", got, c.want)
			}
		})
	}
}

// A caller that has not aimed git at a directory gets the settings file of the
// clone its Env's directory is in, unless the repository's own config puts
// its worktree elsewhere: the clone, and so whose settings apply, is then
// ambiguous, and it is refused. This test only reads.
func TestSettingsFileUnaimed(t *testing.T) {
	t.Parallel()
	_, dir, settings := clone(t)
	ctx := env.With(t.Context(), env.Process().In(dir))
	if got, err := SettingsFile(ctx); err != nil || got != settings {
		t.Errorf("SettingsFile of a plain clone = %q, %v; want %q", got, err, settings)
	}
	_, other, _ := clone(t)
	cfg, err := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(cfg, "[core]\n\tworktree = %s\n", other)
	cfg.Close()
	got, err := SettingsFile(ctx)
	if _, ok := err.(refusal.Refusal); !ok {
		t.Errorf("SettingsFile with a config naming %s = %q, %v; want a refusal", other, got, err)
	}
}

// TestThreatNotes: threat notes are the operator's, inline or in a file
// outside the repository; a file the repository holds, in any of its
// worktrees or its git directory, would let a change write its own, and is
// refused when the settings are looked up for it.
func TestThreatNotes(t *testing.T) {
	t.Parallel()
	ctx, dir, settings := clone(t)
	other := filepath.Join(t.TempDir(), "wt")
	gitIn(t, dir, "worktree", "add", "-q", "-b", "side", other)
	outside := filepath.Join(t.TempDir(), "notes.md")
	os.WriteFile(outside, []byte("T1: the token never leaves the host\n"), 0o644)
	link := filepath.Join(t.TempDir(), "link.md")
	os.Symlink(filepath.Join(dir, "THREATS.md"), link)

	for _, c := range []struct{ name, notes, want string }{
		{"inline", "T1: tokens stay on the host", "T1: tokens stay on the host"},
		{"inline, starting with a path", "/etc/agent must stay root's", "/etc/agent must stay root's"},
		{"a file outside", outside, "T1: the token never leaves the host\n"},
		{"none", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			put(t, settings, map[string]any{"threatNotes": c.notes})
			s, err := Lookup(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := s.Notes(); err != nil || got != c.want {
				t.Errorf("notes %q, %v; want %q", got, err, c.want)
			}
		})
	}
	for name, path := range map[string]string{"in the worktree": filepath.Join(dir, "THREATS.md"),
		"in another worktree": filepath.Join(other, "THREATS.md"), "in the git directory": filepath.Join(dir, ".git", "notes"),
		"through a link": link} {
		t.Run("refused "+name, func(t *testing.T) {
			put(t, settings, map[string]any{"threatNotes": path})
			var r refusal.Refusal
			if s, err := Lookup(ctx); !errors.As(err, &r) || !refusal.SaysInstead(err.Error()) {
				t.Errorf("%s: %+v, %v", path, s, err)
			}
		})
	}

	// A notes file that cannot be read refuses, saying what to fix.
	t.Run("unreadable", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "gone.md")
		put(t, settings, map[string]any{"threatNotes": missing})
		s, err := Lookup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var r refusal.Refusal
		if _, err := s.Notes(); !errors.As(err, &r) || !refusal.SaysInstead(err.Error()) || !strings.Contains(err.Error(), missing) {
			t.Errorf("unreadable: %v", err)
		}
	})
}

// The old single-suite keys come back as the "suites" key to paste in
// their place, their shell commands as written, with what that suite lacks
// to load where it lacks anything.
func TestOneSuite(t *testing.T) {
	for _, c := range []struct{ name, data, want, lacks string }{
		{"a shell command", `{"test": "cd x && go test ./... > /dev/null", "build": "a < b", "testFiles": ["x/*_test.go"]}`,
			`"suites": [{"name":"NAME","test":"cd x && go test ./... > /dev/null","build":"a < b","testFiles":["x/*_test.go"]}]`, ""},
		{"Rust test files", `{"test": "cargo test", "rustTestFiles": ["src/**/*.rs"]}`,
			`"suites": [{"name":"NAME","test":"cargo test","inlineTestFiles":["src/**/*.rs"]}]`, ""},
		{"no test file globs", `{"test": "go test ./..."}`, `"suites": [{"name":"NAME","test":"go test ./..."}]`,
			`give it "testFiles" or "inlineTestFiles"`},
		{"no test command", `{"testFiles": ["*_test.go"]}`, `"suites": [{"name":"NAME","test":"","testFiles":["*_test.go"]}]`,
			`give it "test"`},
		{"none of the keys", `{"setup": "make"}`, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, lacks := oneSuite([]byte(c.data))
			if got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
			switch {
			case c.lacks == "" && lacks != nil:
				t.Errorf("a suite that loads is refused: %v", lacks)
			case c.lacks != "" && (lacks == nil || !strings.Contains(lacks.Error(), c.lacks)):
				t.Errorf("does not say to %s: %v", c.lacks, lacks)
			}
		})
	}
}

func TestLookup(t *testing.T) {
	// A Go suite, a flake check's and a Rust suite of inline tests.
	const full = `{"setup": "make gen", "suites": [
 {"name": "go", "test": "go test ./...", "build": "go vet ./...", "testFiles": ["**/*_test.go"]},
 {"name": "agent-plan-sync", "test": "nix build --no-link .#checks.aarch64-darwin.agent-plan-sync",
  "testFiles": ["modules/home-manager/llm/plan-activation-tests.sh"]},
 {"name": "rust", "test": "cargo test", "inlineTestFiles": ["src/**/*.rs"]}]}`
	configured := func(s *Settings) bool {
		if s == nil || s.Setup != "make gen" || len(s.Suites) != 3 {
			return false
		}
		g, f, r := s.Suites[0], s.Suites[1], s.Suites[2]
		return g.Name == "go" && g.Test == "go test ./..." && g.Build == "go vet ./..." &&
			slices.Equal(g.TestFiles, []string{"**/*_test.go"}) && f.Name == "agent-plan-sync" &&
			f.Test == "nix build --no-link .#checks.aarch64-darwin.agent-plan-sync" && f.Build == "" &&
			slices.Equal(f.TestFiles, []string{"modules/home-manager/llm/plan-activation-tests.sh"}) &&
			r.Name == "rust" && len(r.TestFiles) == 0 && slices.Equal(r.InlineTestFiles, []string{"src/**/*.rs"})
	}

	t.Run("without the file", func(t *testing.T) {
		t.Parallel()
		ctx, _, _ := clone(t)
		if s, err := Lookup(ctx); err != nil || len(s.Suites) != 0 || s.Setup != "" || len(s.Routes) != 0 {
			t.Errorf("without the file: %+v, %v", s, err)
		}
	})

	t.Run("the clone's", func(t *testing.T) {
		t.Parallel()
		ctx, _, settings := clone(t)
		put(t, settings, full)
		if s, err := Lookup(ctx); err != nil || !configured(s) || s.File() != settings {
			t.Errorf("the clone's settings: %+v, %v", s, err)
		}
	})

	// Every worktree of a clone reads the one file in its common git
	// directory, from the top or from below it.
	t.Run("from a linked worktree", func(t *testing.T) {
		t.Parallel()
		_, dir, settings := clone(t)
		put(t, settings, full)
		wt := filepath.Join(t.TempDir(), "wt")
		gitIn(t, dir, "worktree", "add", "-q", "-b", "side", wt)
		os.MkdirAll(filepath.Join(wt, "sub"), 0o755)
		for _, d := range []string{wt, filepath.Join(wt, "sub")} {
			if s, err := Lookup(git.At(t.Context(), d)); err != nil || !configured(s) {
				t.Errorf("from %s: %+v, %v", d, s, err)
			}
		}
	})

	// A file in the worktree is the repository's, and is never read.
	t.Run("not from the worktree", func(t *testing.T) {
		t.Parallel()
		ctx, dir, _ := clone(t)
		put(t, filepath.Join(dir, "info", "agents.json"), full)
		put(t, filepath.Join(dir, ".agents.json"), full)
		if s, err := Lookup(ctx); err != nil || len(s.Suites) != 0 {
			t.Errorf("a worktree's file was read: %+v, %v", s, err)
		}
	})

	// The environment's git directory names another repository, whose
	// settings are never read: the lookup reads the one it runs in, or
	// refuses.
	t.Run("not from the environment's repository", func(t *testing.T) {
		t.Parallel()
		_, dir, _ := clone(t)
		_, other, otherSettings := clone(t)
		put(t, otherSettings, full)
		for _, name := range []string{"GIT_DIR", "GIT_COMMON_DIR"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := env.With(t.Context(), env.Process().In(dir).Set(name+"="+filepath.Join(other, ".git")))
				if s, err := Lookup(ctx); err == nil && len(s.Suites) != 0 {
					t.Errorf("with %s naming another repository, its settings: %+v", name, s)
				}
			})
		}
	})

	// The operator's route rules come with the settings, and one that
	// cannot route anything is refused with the file as a whole.
	t.Run("routes", func(t *testing.T) {
		t.Parallel()
		ctx, _, settings := clone(t)
		put(t, settings, `{"routes": [{"route": "security", "paths": ["internal/auth/**"], "why": "authentication"}]}`)
		s, err := Lookup(ctx)
		if err != nil || len(s.Routes) != 1 || s.Routes[0].Paths[0] != "internal/auth/**" || s.Routes[0].Why != "authentication" {
			t.Errorf("routes: %+v, %v", s, err)
		}
		put(t, settings, `{"routes": [{"route": "style", "paths": ["x"], "why": "x"}]}`)
		var r refusal.Refusal
		if s, err := Lookup(ctx); !errors.As(err, &r) || !strings.Contains(err.Error(), settings) || !refusal.SaysInstead(err.Error()) {
			t.Errorf("an unknown route: %+v, %v", s, err)
		}
	})

	// A file the operator cannot have meant, or that someone else could
	// have written, is refused, saying what to fix.
	for _, c := range []struct {
		name string
		make func(t *testing.T, settings string)
	}{
		{"a key Settings does not have", func(t *testing.T, settings string) {
			put(t, settings, `{"repo": "o/r"}`)
		}},
		{"not JSON", func(t *testing.T, settings string) { put(t, settings, `test = true`) }},
		{"a symbolic link", func(t *testing.T, settings string) {
			target := filepath.Join(t.TempDir(), "agents.json")
			put(t, target, full)
			os.Symlink(target, settings)
		}},
		{"a directory", func(t *testing.T, settings string) { os.MkdirAll(settings, 0o755) }},
		{"a FIFO", func(t *testing.T, settings string) {
			if err := exec.Command("mkfifo", settings).Run(); err != nil {
				t.Skip("no mkfifo:", err)
			}
		}},
		{"writable by its group", func(t *testing.T, settings string) {
			put(t, settings, full)
			os.Chmod(settings, 0o664)
		}},
		{"writable by others", func(t *testing.T, settings string) {
			put(t, settings, full)
			os.Chmod(settings, 0o646)
		}},
	} {
		t.Run("refused: "+c.name, func(t *testing.T) {
			t.Parallel()
			ctx, _, settings := clone(t)
			os.MkdirAll(filepath.Dir(settings), 0o755)
			c.make(t, settings)
			var r refusal.Refusal
			if s, err := Lookup(ctx); !errors.As(err, &r) || !strings.Contains(err.Error(), settings) || !refusal.SaysInstead(err.Error()) {
				t.Errorf("%s: %+v, %v", c.name, s, err)
			}
		})
	}

	// A suite red-check could not run is refused with the file, naming the
	// suite and what it lacks; so are the keys of the one suite the
	// settings held before they held a list, saying how to move them.
	for _, c := range []struct {
		name, settings string
		says           []string
	}{
		{"the old single-suite keys", `{"test": "go test ./...", "build": "go vet ./...", "testFiles": ["**/*_test.go"]}`,
			[]string{`"suites"`, `"test":"go test ./..."`, `"build":"go vet ./..."`, `"testFiles":["**/*_test.go"]`}},
		{"the old test key alone", `{"test": "go test ./..."}`,
			[]string{`"suites"`, `as printed, test suite 1, "NAME", has no test file globs; give it "testFiles" or "inlineTestFiles"`}},
		{"a suite without a name", `{"suites": [{"test": "true", "testFiles": ["*.sh"]}]}`,
			[]string{"suite 1", "no name"}},
		{"a suite without a test command", `{"suites": [{"name": "sh", "testFiles": ["*.sh"]}]}`,
			[]string{`"sh"`, "no test command"}},
		{"a suite without test files", `{"suites": [{"name": "sh", "test": "true"}]}`,
			[]string{`"sh"`, "no test file globs"}},
		{"two suites of one name", `{"suites": [{"name": "sh", "test": "true", "testFiles": ["*.sh"]},
 {"name": "sh", "test": "false", "testFiles": ["*.bash"]}]}`, []string{"suite 2", `"sh"`, "suite 1"}},
		{"a suite key Suite does not have", `{"suites": [{"name": "sh", "test": "true", "testFiles": ["*.sh"], "env": "x"}]}`,
			[]string{"env"}},
	} {
		t.Run("refused: "+c.name, func(t *testing.T) {
			t.Parallel()
			ctx, _, settings := clone(t)
			put(t, settings, c.settings)
			var r refusal.Refusal
			s, err := Lookup(ctx)
			if !errors.As(err, &r) || !strings.Contains(err.Error(), settings) || !refusal.SaysInstead(err.Error()) {
				t.Fatalf("%s: %+v, %v", c.name, s, err)
			}
			for _, want := range c.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %s: %v", want, err)
				}
			}
		})
	}

	// A pull request's clone is bare, and its settings are its own.
	t.Run("a bare clone", func(t *testing.T) {
		t.Parallel()
		_, dir, _ := clone(t)
		bare := filepath.Join(t.TempDir(), "clone")
		gitIn(t, dir, "clone", "-q", "--bare", dir, bare)
		ctx := git.At(t.Context(), bare)
		if s, err := Lookup(ctx); err != nil || len(s.Suites) != 0 {
			t.Errorf("a bare clone without the file: %+v, %v", s, err)
		}
		put(t, filepath.Join(bare, "info", "agents.json"), full)
		if s, err := Lookup(ctx); err != nil || !configured(s) {
			t.Errorf("a bare clone's settings: %+v, %v", s, err)
		}
	})
}
