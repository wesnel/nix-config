package guard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	// The scratch roots are $TMPDIR alone, as in the Nix build, whose
	// TMPDIR is not under /tmp. Under a sandbox whose TMPDIR is, /tmp would
	// make every test's temporary directory scratch; a test that needs
	// scratch elsewhere sets TMPDIR in its Env.
	scratchRoots = func(e env.Env) []string { return []string{e.Get("TMPDIR")} }
	// The credentials the cases name, standing in for the list the Nix
	// build gives the guard; TestCredentialPaths sets its own.
	builtCredentialPaths = []string{"~/.ssh/id_", "~/.gnupg/private-keys", "~/.codex/auth.json",
		"~/.claude/.credentials.json", "~/.local/state/mcp-proxy/token", "~/.config/sops/age", "~/.config/ngrok"}
	// Plans, and the worktree owners they record, come from a directory of
	// the tests' own unless a test names another. Every test shares it, and
	// none writes there: a test that makes plans names a directory of its
	// own.
	dir, err := os.MkdirTemp("", "guard-plans")
	if err != nil {
		panic(err)
	}
	testConfig = filepath.Join(dir, "config.json")
	os.WriteFile(testConfig, []byte(`{"plans": {"dir": "`+filepath.Join(dir, "agents")+`", "host": "box"}}`), 0o600)
	testBin = filepath.Join(dir, "bin")
	if err := os.Mkdir(testBin, 0o700); err != nil {
		panic(err)
	}
	testHome = filepath.Join(dir, "home")
	if err := os.Mkdir(testHome, 0o700); err != nil {
		panic(err)
	}
	for _, name := range []string{"ssh", "sleep"} {
		if path, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(path, filepath.Join(testBin, name)); err != nil {
				panic(err)
			}
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// testBin holds links to the programs the guard runs, as this process's
// PATH finds them, but git, which withRepos answers. It is the whole PATH
// of guardEnv, so whether trash is on it, which differs between hosts and
// the Nix build, is each test's to say.
var testBin string

// testConfig is the agent-tools config every test shares unless it names
// its own in its Env: plans in a directory of the tests' own, and no
// settings of the guard's.
var testConfig string

// testHome is the HOME every test shares unless it names its own in its
// Env. It is empty, and no test writes there.
var testHome string

// guardEnv is the Env a test runs the guard under: this process's, with
// PATH testBin alone, AGENT_TOOLS_CONFIG testConfig, HOME testHome, and no
// ReviewCheckoutVar, which a headless reviewer running these tests has set.
// A sandbox may mask the credentials under the real HOME with /dev/null,
// which the guard would then refuse as the same file.
func guardEnv() env.Env {
	return env.Process().Without(ReviewCheckoutVar).Set("PATH="+testBin, "AGENT_TOOLS_CONFIG="+testConfig, "HOME="+testHome)
}

// guardCtx is t's context, carrying guardEnv, with git answering as it does
// where no repository is (withRepos); a test that needs a repository lays
// it out and calls withRepos itself.
func guardCtx(t *testing.T) context.Context {
	return withRepos(t, env.With(t.Context(), guardEnv()), nil)
}

// withVars is ctx with each "NAME=value" of vars set in its Env.
func withVars(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

// withTrash is ctx with a trash program on its Env's PATH, ahead of the
// rest.
func withTrash(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	dir := t.TempDir()
	if err := exefile.Write(filepath.Join(dir, "trash"), "#!/bin/sh\n"); err != nil {
		t.Fatal(err)
	}
	return withVars(ctx, "PATH="+dir+string(os.PathListSeparator)+env.From(ctx).Get("PATH"))
}

// inDir is ctx with the working directory of its Env dir.
func inDir(ctx context.Context, dir string) context.Context {
	return env.With(ctx, env.From(ctx).In(dir))
}
