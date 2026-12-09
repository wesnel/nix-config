package repos

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/redcheck"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// These tests start no git: git.Fake answers it in this process. Each
// test states what git 2.56.0 says in each directory it names, as
// literals; in any other directory git answers as it does outside a
// repository.

// answers are a test's replies, by the directory git runs in.
type answers struct {
	t     *testing.T
	mu    sync.Mutex
	byDir map[string]git.Answer
}

func newAnswers(t *testing.T) *answers {
	return &answers{t: t, byDir: map[string]git.Answer{}}
}

// in has git answer each command run in dir with answer.
func (a *answers) in(dir string, answer git.Answer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byDir[dir] = answer
}

// at is a context with git aimed at dir (git.At).
func (a *answers) at(dir string) context.Context {
	return git.At(git.Fake(a.t.Context(), a.answer), dir)
}

// unaimed is a context whose Env is the process's in dir, with set set,
// and git not aimed.
func (a *answers) unaimed(dir string, set ...string) context.Context {
	return env.With(git.Fake(a.t.Context(), a.answer), env.Process().In(dir).Set(set...))
}

// answer reads the directory and the command out of the -C and -c options
// a command begins with, as git does.
func (a *answers) answer(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
	for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c") {
		if args[0] == "-C" {
			dir = args[1]
		}
		args = args[2:]
	}
	a.mu.Lock()
	answer, ok := a.byDir[dir]
	a.mu.Unlock()
	if !ok {
		return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
	}
	return answer(dir, environ, stdin, args)
}

// where are git's replies, in a worktree whose top is top, of where its
// repository is, and of the worktrees list names.
func where(top, gitDir, common, list string) []gittest.Reply {
	return []gittest.Reply{
		{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: top + "\n"},
		{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: gitDir + "\n"},
		{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: common + "\n"},
		{Args: []string{"worktree", "list", "--porcelain"}, Stdout: list},
	}
}

// worktreeList is `git worktree list --porcelain` in a repository whose
// main worktree, on main, is top, and whose linked worktrees are each on a
// branch of its directory's name, every one at one commit.
func worktreeList(top string, linked ...string) string {
	const head = "HEAD d0576aa1b8db0b64bfbf58981f1cc1fcd818b31c\n"
	list := "worktree " + top + "\n" + head + "branch refs/heads/main\n\n"
	for _, wt := range linked {
		list += "worktree " + wt + "\n" + head + "branch refs/heads/" + filepath.Base(wt) + "\n\n"
	}
	return list
}

// clone makes a repository with linked worktrees at linked, which git
// answers for in its main worktree, and returns a context with git aimed
// at it, the repository, and the path of its settings, which do not exist
// until the test writes them. Its git directory is apart from it, as
// `git clone --separate-git-dir` makes one, since Claude Code's sandbox
// refuses to write .git/info/agents.json; gitDirOf names it.
func (a *answers) clone(t *testing.T, linked ...string) (ctx context.Context, dir, settings string) {
	t.Helper()
	dir = realTempDir(t)
	gitDir := filepath.Join(realTempDir(t), "repo.git")
	mkdir(t, gitDir)
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.in(dir, gittest.Script(t, where(dir, gitDir, gitDir, worktreeList(dir, linked...))...))
	return a.at(dir), dir, filepath.Join(gitDir, "info", "agents.json")
}

// gitDirOf is the git directory of the clone whose settings are settings.
func gitDirOf(settings string) string { return filepath.Dir(filepath.Dir(settings)) }

// realTempDir is a temporary directory without symbolic links on its path,
// as git names directories.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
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

// clone is a repository with answers of its own, as answers.clone returns
// it.
func clone(t *testing.T) (ctx context.Context, dir, settings string) {
	t.Helper()
	return newAnswers(t).clone(t)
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
	a := newAnswers(t)
	_, dir, settings := a.clone(t)
	ctx := a.unaimed(dir)
	if got, err := SettingsFile(ctx); err != nil || got != settings {
		t.Errorf("SettingsFile of a plain clone = %q, %v; want %q", got, err, settings)
	}
	// core.worktree in dir's config names other, another clone.
	_, other, _ := a.clone(t)
	gitDir := gitDirOf(settings)
	a.in(dir, gittest.Script(t, where(other, gitDir, gitDir, worktreeList(other))...))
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
	other := filepath.Join(realTempDir(t), "wt")
	mkdir(t, other)
	ctx, dir, settings := newAnswers(t).clone(t, other)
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
		"in another worktree": filepath.Join(other, "THREATS.md"), "in the git directory": filepath.Join(gitDirOf(settings), "notes"),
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

// Settings holding test, build, testFiles or rustTestFiles in place of
// "suites" load as the suite --test, --build, --test-files and
// --inline-test-files make, named flags, and say what to paste in their
// place, shell commands as written.
// decode is what Lookup reads the file's bytes with: a sandboxed test run
// may not write the settings file, which TestLookup's cases put.
func TestOldSuiteKeys(t *testing.T) {
	const file = "/repo/.git/info/agents.json"
	for _, c := range []struct{ name, data, migration string }{
		{"a shell command", `{"test": "cd x && go test ./... > /dev/null", "build": "a < b", "testFiles": ["x/*_test.go"]}`,
			`"suites": [{"name":"flags","test":"cd x && go test ./... > /dev/null","build":"a < b","testFiles":["x/*_test.go"]}]`},
		{"Rust test files", `{"test": "cargo test", "rustTestFiles": ["src/**/*.rs"], "checks": [{"name": "fmt", "command": "true"}]}`,
			`"suites": [{"name":"flags","test":"cargo test","inlineTestFiles":["src/**/*.rs"]}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, err := decode(file, []byte(c.data))
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			var flags struct{ Suites []redcheck.Suite }
			if err := json.Unmarshal([]byte("{"+c.migration+"}"), &flags); err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(s.Suites, flags.Suites, redcheck.Suite.Equal) {
				t.Errorf("suites %+v, want %+v", s.Suites, flags.Suites)
			}
			if got := s.Migration(); got != c.migration {
				t.Errorf("migration\ngot  %s\nwant %s", got, c.migration)
			}
		})
	}

	t.Run("none of the keys", func(t *testing.T) {
		t.Parallel()
		s, err := decode(file, []byte(`{"suites": [{"name": "sh", "test": "true", "testFiles": ["*.sh"]}]}`))
		if err != nil || len(s.Suites) != 1 || s.Suites[0].Name != "sh" || s.Migration() != "" {
			t.Errorf("settings of suites alone: %+v, %v", s, err)
		}
	})

	// The suite the old keys make is refused as any suite is where it
	// cannot run, and so are the old keys beside "suites", which they
	// would replace. A key counts where it is present, whatever its value.
	const sh = `"suites": [{"name": "sh", "test": "true", "testFiles": ["*.sh"]}]`
	const both = `both "suites" and test, build, testFiles`
	for _, c := range []struct {
		name, data string
		says       []string
	}{
		{"the old test key alone", `{"test": "go test ./..."}`, []string{`"flags"`, "has no test file globs"}},
		{"an empty test key alone", `{"test": ""}`, []string{`"flags"`, "has no test command"}},
		{"an empty testFiles key alone", `{"testFiles": []}`, []string{`"flags"`, "has no test command"}},
		{"a test key that is not a string", `{"test": 5, "testFiles": ["*_test.go"]}`, []string{"do not read as"}},
		{"the old keys beside suites", `{"test": "go test ./...", "testFiles": ["*_test.go"], ` + sh + `}`, []string{both}},
		{"an empty test key beside suites", `{"test": "", ` + sh + `}`, []string{both}},
		{"an empty build key beside suites", `{"build": "", ` + sh + `}`, []string{both}},
		{"a null testFiles key beside suites", `{"testFiles": null, ` + sh + `}`, []string{both}},
		{"the old keys beside no suites", `{"test": "true", "testFiles": ["*.sh"], "suites": []}`, []string{both}},
		{"the old keys beside null suites", `{"test": "true", "testFiles": ["*.sh"], "suites": null}`, []string{both}},
	} {
		t.Run("refused: "+c.name, func(t *testing.T) {
			t.Parallel()
			s, err := decode(file, []byte(c.data))
			var r refusal.Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), file) || !refusal.SaysInstead(err.Error()) {
				t.Fatalf("%+v, %v", s, err)
			}
			for _, want := range c.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %s: %v", want, err)
				}
			}
		})
	}
}

// The settings file holds one JSON object and nothing after it, whichever
// keys it holds.
func TestTrailingJSON(t *testing.T) {
	t.Parallel()
	const file = "/repo/.git/info/agents.json"
	for name, object := range map[string]string{
		"the old keys": `{"test": "true", "testFiles": ["*.sh"]}`,
		"suites":       `{"suites": [{"name": "sh", "test": "true", "testFiles": ["*.sh"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := decode(file, []byte(object+"\n")); err != nil {
				t.Fatalf("the object alone is refused: %v", err)
			}
			for _, after := range []string{` {}`, ` ]`, ` x`} {
				s, err := decode(file, []byte(object+after))
				var r refusal.Refusal
				if !errors.As(err, &r) || !strings.Contains(err.Error(), file) || !refusal.SaysInstead(err.Error()) {
					t.Errorf("followed by %q: %+v, %v", after, s, err)
				}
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
		a := newAnswers(t)
		wt := filepath.Join(realTempDir(t), "wt")
		_, dir, settings := a.clone(t, wt)
		put(t, settings, full)
		mkdir(t, filepath.Join(wt, "sub"))
		common := gitDirOf(settings)
		for _, d := range []string{wt, filepath.Join(wt, "sub")} {
			a.in(d, gittest.Script(t, where(wt, filepath.Join(common, "worktrees", "wt"), common, worktreeList(dir, wt))...))
		}
		for _, d := range []string{wt, filepath.Join(wt, "sub")} {
			if s, err := Lookup(a.at(d)); err != nil || !configured(s) {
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
		a := newAnswers(t)
		_, dir, settings := a.clone(t)
		_, _, otherSettings := a.clone(t)
		put(t, otherSettings, full)
		own, others := gitDirOf(settings), gitDirOf(otherSettings)
		// What git says in dir with each variable naming other's git
		// directory; git drops both where it is aimed with -C.
		named := map[string]git.Answer{
			"GIT_DIR": gittest.Script(t,
				gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: dir + "\n"},
				gittest.Reply{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: others + "\n"}),
			"GIT_COMMON_DIR": gittest.Script(t,
				gittest.Reply{Args: []string{"rev-parse", "--show-toplevel"}, Stdout: dir + "\n"},
				gittest.Reply{Args: []string{"rev-parse", "--absolute-git-dir"}, Stdout: own + "\n"}),
		}
		plain := gittest.Script(t, where(dir, own, own, worktreeList(dir))...)
		a.in(dir, func(d string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
			for name, answer := range named {
				if slices.ContainsFunc(environ, func(kv string) bool { return strings.HasPrefix(kv, name+"=") }) {
					return answer(d, environ, stdin, args)
				}
			}
			return plain(d, environ, stdin, args)
		})
		for _, name := range []string{"GIT_DIR", "GIT_COMMON_DIR"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := a.unaimed(dir, name+"="+others)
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
	// suite and what it lacks.
	for _, c := range []struct {
		name, settings string
		says           []string
	}{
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
		a := newAnswers(t)
		bare := realTempDir(t)
		a.in(bare, gittest.Script(t,
			gittest.Reply{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Stdout: bare + "\n"}))
		ctx := a.at(bare)
		if s, err := Lookup(ctx); err != nil || len(s.Suites) != 0 {
			t.Errorf("a bare clone without the file: %+v, %v", s, err)
		}
		put(t, filepath.Join(bare, "info", "agents.json"), full)
		if s, err := Lookup(ctx); err != nil || !configured(s) {
			t.Errorf("a bare clone's settings: %+v, %v", s, err)
		}
	})
}
