package agentspawn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// checkout is a work tree and what git reports there: its top, its git
// directory and its repository's, all absolute.
type checkout struct{ top, gitDir, common string }

// answerIn answers git as git 2.56.0 answers in checkouts, and outside any
// repository elsewhere, so that these tests start no git process. A
// command it was not written for fails t.
func answerIn(t *testing.T, checkouts ...checkout) git.Answer {
	return func(dir string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		if len(args) > 2 && args[0] == "-C" {
			dir, args = args[1], args[2:]
		}
		var in *checkout
		for i, c := range checkouts {
			if dir == c.top || strings.HasPrefix(dir, c.top+"/") {
				in = &checkouts[i]
			}
		}
		if in == nil {
			return nil, "fatal: not a git repository (or any of the parent directories): .git\n", 128
		}
		inGitDir := dir == in.common || strings.HasPrefix(dir, in.common+"/")
		line := func(s string) ([]byte, string, int) { return []byte(s + "\n"), "", 0 }
		switch strings.Join(args, " ") {
		case "rev-parse --show-toplevel":
			if inGitDir {
				return nil, "fatal: this operation must be run in a work tree\n", 128
			}
			return line(in.top)
		case "rev-parse --absolute-git-dir":
			return line(in.gitDir)
		case "rev-parse --path-format=absolute --git-common-dir":
			return line(in.common)
		case "rev-parse --is-inside-work-tree":
			return line(strconv.FormatBool(!inGitDir))
		}
		t.Errorf("git %q in %s has no answer", args, dir)
		return nil, "fatal: unscripted\n", 128
	}
}

// fixture is a repository with a linked worktree, another repository, and
// a fake emacsclient. The fake stands in for the operator's Emacs daemon,
// which a test must never reach: it writes each argument it was given to
// args, each ended by a NUL, and its $PATH to path, and prints what a
// server's -e prints for a string, the printed form of the buffer name.
type fixture struct {
	main, linked, other, args, path string
	cfg                             Config
	// answer is git's, in the three checkouts.
	answer git.Answer
}

// in is ctx for a command run as e describes, with git answered in f.
func (f fixture) in(t *testing.T, e env.Env) context.Context {
	return env.With(git.Fake(t.Context(), f.answer), e)
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{
		main:   filepath.Join(dir, "repo"),
		linked: filepath.Join(dir, "linked"),
		other:  filepath.Join(dir, "other"),
		args:   filepath.Join(dir, "args"),
		path:   filepath.Join(dir, "path"),
	}
	// The directories are on disk, as Run checks they are; git's answers
	// for them are as `git worktree add -b topic linked` leaves them.
	for _, d := range []string{filepath.Join(f.main, ".git"), filepath.Join(f.other, ".git"), f.linked} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.answer = answerIn(t,
		checkout{f.main, filepath.Join(f.main, ".git"), filepath.Join(f.main, ".git")},
		checkout{f.linked, filepath.Join(f.main, ".git", "worktrees", "linked"), filepath.Join(f.main, ".git")},
		checkout{f.other, filepath.Join(f.other, ".git"), filepath.Join(f.other, ".git")})
	fake := filepath.Join(dir, "emacsclient")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done > " + f.args +
		"\nprintf '%s' \"$PATH\" > " + f.path +
		"\nprintf '\"*agent-spawn: claude \\\\\"linked\\\\\"*\"\\n'\n"
	if err := exefile.Write(fake, script); err != nil {
		t.Fatal(err)
	}
	f.cfg = Config{Socket: filepath.Join(dir, "server"), Emacsclient: fake, Claude: "/opt/bin/claude", Codex: "/opt/bin/codex"}
	return f
}

// run is Run from caller, with the environment vars.
func (f fixture) run(t *testing.T, caller string, req Request, vars ...string) (Result, error) {
	t.Helper()
	return Run(f.in(t, env.New(caller, append([]string{"PATH=" + os.Getenv("PATH")}, vars...)...)), f.cfg, req)
}

// sent is the arguments the fake emacsclient got, or nil where it never ran.
func (f fixture) sent(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.args)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func TestRun(t *testing.T) {
	t.Parallel()
	t.Run("starts claude in a linked worktree of the caller's repository", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		got, err := f.run(t, f.main, Request{Harness: "claude", Dir: f.linked, Prompt: "Review it"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Buffer != `*agent-spawn: claude "linked"*` || got.Dir != f.linked || got.Depth != 1 || got.Harness != "claude" {
			t.Errorf("result %+v", got)
		}
		args := f.sent(t)
		if len(args) < 4 || args[0] != "--socket-name="+f.cfg.Socket || args[len(args)-2] != "--eval" {
			t.Fatalf("emacsclient args %q", args)
		}
		form := args[len(args)-1]
		for _, want := range []string{`"/opt/bin/claude"`, `"--" "Review it"`, `"` + f.linked + `/"`, `"AGENT_SPAWN_DEPTH=1"`} {
			if !strings.Contains(form, want) {
				t.Errorf("form lacks %s:\n%s", want, form)
			}
		}
		if strings.Contains(form, "/opt/bin/codex") {
			t.Errorf("form names codex:\n%s", form)
		}
	})
	// The caller gets the child's address with no lookup: the id and name
	// the child was started with, which SendMessage and ListAgents use.
	t.Run("names the claude session it starts", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		got, err := f.run(t, f.main, Request{Harness: "claude", Dir: f.linked, Prompt: "Review it"})
		if err != nil {
			t.Fatal(err)
		}
		s := got.Session
		if s == nil || s.Harness != "claude" || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(s.ID) ||
			s.Name != "spawn-linked-"+s.ID[:8] {
			t.Fatalf("session %+v", s)
		}
		form := f.sent(t)[len(f.sent(t))-1]
		if want := `(list "--session-id" "` + s.ID + `" "--name" "` + s.Name + `" "--" "Review it")`; !strings.Contains(form, want) {
			t.Errorf("form lacks %s:\n%s", want, form)
		}
		other, err := f.run(t, f.main, Request{Harness: "claude", Dir: f.linked, Prompt: "Review it"})
		if err != nil || other.Session == nil || other.Session.ID == s.ID {
			t.Errorf("a second spawn reuses the id: %+v %v", other.Session, err)
		}
	})
	// The caller confines the session it starts, and knows its ID before
	// it starts; the prompt stays the one argument after "--".
	t.Run("starts claude with the caller's ID, arguments and environment", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		got, err := f.run(t, f.main, Request{Harness: "claude", Dir: f.linked, Prompt: "Go",
			ID: "0d5c1f0a-0000-4000-8000-000000000001", Args: []string{"--permission-mode", "dontAsk"}, Env: []string{"A=1", "B=2"}})
		if err != nil {
			t.Fatal(err)
		}
		if got.Session == nil || got.Session.ID != "0d5c1f0a-0000-4000-8000-000000000001" {
			t.Errorf("session %+v", got.Session)
		}
		form := f.sent(t)[len(f.sent(t))-1]
		for _, want := range []string{
			`(list "--session-id" "0d5c1f0a-0000-4000-8000-000000000001" "--name" "spawn-linked-0d5c1f0a" "--permission-mode" "dontAsk" "--" "Go")`,
			// The first entry of a name wins, so Env cannot reset the depth.
			`(append (list "AGENT_SPAWN_DEPTH=1" "A=1" "B=2") process-environment)`,
		} {
			if !strings.Contains(form, want) {
				t.Errorf("form lacks %s:\n%s", want, form)
			}
		}
	})
	// Codex takes no session ID at start: its caller finds it in the SESSIONS
	// of the plan its prompt names.
	t.Run("names no codex session", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		got, err := f.run(t, f.main, Request{Harness: "codex", Dir: f.linked, Prompt: "Go"})
		if err != nil {
			t.Fatal(err)
		}
		form := f.sent(t)[len(f.sent(t))-1]
		if got.Session != nil || !strings.Contains(form, `(list "--" "Go")`) {
			t.Errorf("session %+v, form:\n%s", got.Session, form)
		}
	})
	t.Run("starts codex at the next depth", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		got, err := f.run(t, f.linked, Request{Harness: "codex", Dir: f.main, Prompt: "Go"}, DepthEnv+"=1")
		if err != nil {
			t.Fatal(err)
		}
		form := f.sent(t)[len(f.sent(t))-1]
		if got.Depth != 2 || !strings.Contains(form, `"/opt/bin/codex"`) || !strings.Contains(form, `"AGENT_SPAWN_DEPTH=2"`) {
			t.Errorf("depth %d, form:\n%s", got.Depth, form)
		}
	})
	// The caller names a directory through a symbolic link: the session
	// starts in the directory it resolves to.
	t.Run("resolves a symbolic link", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		link := filepath.Join(filepath.Dir(f.main), "link")
		if err := os.Symlink(f.linked, link); err != nil {
			t.Fatal(err)
		}
		got, err := f.run(t, f.main, Request{Harness: "claude", Dir: link, Prompt: "Go"})
		if err != nil || got.Dir != f.linked {
			t.Fatalf("%+v %v", got, err)
		}
	})

	refused := []struct {
		name   string
		caller func(fixture) string
		req    func(fixture) Request
		vars   []string
		says   string
	}{
		{"a harness outside the list", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "/bin/sh", Dir: f.linked, Prompt: "Go"} }, nil, "harness"},
		{"another repository", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.other, Prompt: "Go"} }, nil, "repository"},
		{"a caller in no repository", func(f fixture) string { return filepath.Dir(f.main) },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.linked, Prompt: "Go"} }, nil, "repository"},
		{"a directory in no work tree", func(f fixture) string { return f.main },
			func(f fixture) Request {
				return Request{Harness: "claude", Dir: filepath.Join(f.main, ".git"), Prompt: "Go"}
			}, nil, "work tree"},
		{"a relative directory", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: "../linked", Prompt: "Go"} }, nil, "absolute"},
		{"a missing directory", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.main + "/gone", Prompt: "Go"} }, nil, "directory"},
		{"an empty prompt", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.linked, Prompt: " \n"} }, nil, "empty"},
		{"a prompt holding NUL", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.linked, Prompt: "a\x00b"} }, nil, "NUL"},
		{"a prompt that is not UTF-8", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.linked, Prompt: "a\xffb"} }, nil, "UTF-8"},
		{"a session ID for codex, which takes none", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "codex", Dir: f.linked, Prompt: "Go", ID: "x"} }, nil, "session ID"},
		{"an argument holding NUL", func(f fixture) string { return f.main },
			func(f fixture) Request {
				return Request{Harness: "claude", Dir: f.linked, Prompt: "Go", Args: []string{"a\x00b"}}
			}, nil, "NUL"},
		{"an environment entry with no name", func(f fixture) string { return f.main },
			func(f fixture) Request {
				return Request{Harness: "claude", Dir: f.linked, Prompt: "Go", Env: []string{"=1"}}
			}, nil, "NAME=value"},
		{"a caller at the depth limit", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.linked, Prompt: "Go"} }, []string{DepthEnv + "=2"}, "depth"},
		{"an unreadable depth", func(f fixture) string { return f.main },
			func(f fixture) Request { return Request{Harness: "claude", Dir: f.linked, Prompt: "Go"} }, []string{DepthEnv + "=x"}, "depth"},
	}
	for _, c := range refused {
		t.Run("refuses "+c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			_, err := f.run(t, c.caller(f), c.req(f), c.vars...)
			var r refusal.Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("got %v, want a refusal saying %q", err, c.says)
			}
			if args := f.sent(t); args != nil {
				t.Errorf("emacsclient ran: %q", args)
			}
		})
	}
	// The refusals above show emacsclient never ran; this shows the fixture
	// would have seen it run, from the same caller and directory.
	t.Run("the refusal fixture sees emacsclient run", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		if _, err := f.run(t, f.main, Request{Harness: "claude", Dir: f.linked, Prompt: "Go"}); err != nil || f.sent(t) == nil {
			t.Fatalf("%v, sent %q", err, f.sent(t))
		}
	})
	// emacsclient runs outside the sandbox, and with no server it runs its
	// alternate editor, false, from $PATH: never from the caller's.
	t.Run("gives emacsclient none of the caller's PATH", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		bin := filepath.Join(filepath.Dir(f.main), "caller-bin")
		ctx := f.in(t, env.New(f.main, "PATH="+bin+":"+os.Getenv("PATH")))
		if _, err := Run(ctx, f.cfg, Request{Harness: "claude", Dir: f.linked, Prompt: "Go"}); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), bin) {
			t.Errorf("emacsclient's PATH holds the caller's %s: %s", bin, got)
		}
	})
	t.Run("reports emacsclient's failure", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.cfg.Emacsclient = "/usr/bin/false"
		if _, err := f.run(t, f.main, Request{Harness: "claude", Dir: f.linked, Prompt: "Go"}); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestLispString(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ in, want string }{
		"plain":                     {"Review it", `"Review it"`},
		"a quote and a backslash":   {`say "hi" \ there`, `"say \"hi\" \\ there"`},
		"a newline and a tab":       {"a\nb\tc", `"a\N{U+A}b\N{U+9}c"`},
		"parentheses and a dash":    {"- (car x)", `"- (car x)"`},
		"non-ASCII":                 {"café ✓", `"caf\N{U+E9} \N{U+2713}"`},
		"a hex digit after escapes": {"\nA", `"\N{U+A}A"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := lispString(c.in); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// TestReadLispString reads what the server prints for a string: pp, which
// escapes a newline and a form feed, and prints a tab and UTF-8 as
// themselves, as Emacs 31.1's pp printed this string.
func TestReadLispString(t *testing.T) {
	t.Parallel()
	got, err := readLispString("\"a\\nb\\fc\td\\\"\\\\é\"")
	if want := "a\nb\fc\td\"\\é"; err != nil || got != want {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
}

// TestPromptRoots: a prompt file may be in the caller's work tree, besides
// the scratch area. A file outside them all is checkedfile's refusal, which
// its own tests show; here every temporary directory is under /tmp, a
// scratch root, so no fixture file is outside them.
func TestPromptRoots(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.in(t, env.New(f.linked, "PATH="+os.Getenv("PATH"), "TMPDIR=/scratch"))
	got := promptRoots(ctx)
	if !slices.Contains(got, f.linked) || !slices.Contains(got, "/scratch") || slices.Contains(got, f.main) {
		t.Errorf("roots %q, want the caller's work tree %s and /scratch", got, f.linked)
	}
}

// TestReadPrompt: the prompt file is read outside the sandbox and its
// text sent to a model, so a file the sandbox hides from the agent must
// not be read. Every temporary directory is under /tmp, a scratch root, so
// the cases outside every root are the ones checkedfile refuses whatever
// the root: a credential and a file that is not regular.
func TestReadPrompt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// With no agent-tools config, the guard counts all of $HOME a
	// credential: a home of the fixture's own keeps that off the files.
	home := filepath.Join(filepath.Dir(f.main), "home")
	ctx := f.in(t, env.New(f.main, "TMPDIR="+filepath.Dir(f.main), "HOME="+home))
	write := func(t *testing.T, path, text string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Run("reads a file in the caller's work tree", func(t *testing.T) {
		got, err := ReadPrompt(ctx, write(t, filepath.Join(f.main, "prompt.md"), "Review it\n"))
		if err != nil || got != "Review it\n" {
			t.Fatalf("%q %v", got, err)
		}
	})
	t.Run("refuses a credential", func(t *testing.T) {
		_, err := ReadPrompt(ctx, write(t, filepath.Join(f.main, ".env"), "TOKEN=x"))
		var r refusal.Refusal
		if !errors.As(err, &r) || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("refuses a FIFO without waiting for a writer", func(t *testing.T) {
		fifo := filepath.Join(f.main, "fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPrompt(ctx, fifo); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestLoad(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("reads agentSpawn", func(t *testing.T) {
		t.Parallel()
		got, err := Load(write(t, `{"agentSpawn": {"socket": "/s/server", "emacsclient": "/b/emacsclient", "claude": "/b/claude", "codex": "/b/codex"}}`))
		if err != nil || got != (Config{Socket: "/s/server", Emacsclient: "/b/emacsclient", Claude: "/b/claude", Codex: "/b/codex"}) {
			t.Fatalf("%+v %v", got, err)
		}
	})
	for name, body := range map[string]string{
		"no agentSpawn":   `{"guard": {}}`,
		"a null one":      `{"agentSpawn": null}`,
		"a relative path": `{"agentSpawn": {"socket": "server", "emacsclient": "/b/emacsclient", "claude": "/b/claude", "codex": "/b/codex"}}`,
		"a missing path":  `{"agentSpawn": {"socket": "/s/server", "claude": "/b/claude", "codex": "/b/codex"}}`,
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			if _, err := Load(write(t, body)); err == nil {
				t.Fatal("no error")
			}
		})
	}
}
