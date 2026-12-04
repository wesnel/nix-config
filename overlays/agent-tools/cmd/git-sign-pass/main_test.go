package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/gitenv/gitenvtest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// TestMain runs main instead of the tests when asked to, so a test can run
// this program as the test binary, which is what the commands it prints for
// resuming name.
func TestMain(m *testing.M) {
	// Command subprocesses inherit isolated user paths and the fixture's
	// signing config, and the directories it bakes in through
	// hostpaths.TestConfigHomeEnv and TestStateHomeEnv.
	if os.Getenv("GIT_SIGN_PASS_RUN_MAIN") == "1" {
		main()
	}
	gitenv.Isolate()
	cleanup := gitenvtest.IsolateUser()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@e", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(gitenv.Without(os.Environ()), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// run runs this program in dir with args and vars added to its environment,
// and returns its exit status and stderr.
func run(t *testing.T, dir string, vars []string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(append(gitenv.Without(os.Environ()), "GIT_SIGN_PASS_RUN_MAIN=1"), vars...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stderr.String()
}

// operatorHome makes a protected operator profile in a config home of the
// test's own, whose key is the SSH public key line pub, checked by the
// system's ssh-keygen, and returns the environment that bakes it into this
// program as run, as an installed build has one baked in.
func operatorHome(t *testing.T, pub string) []string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configHome, state := filepath.Join(home, ".config"), filepath.Join(home, ".local", "state")
	for _, d := range []string{filepath.Join(configHome, "git"), state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program, err := exec.LookPath("ssh-keygen")
	if err == nil {
		program, err = filepath.EvalSymlinks(program)
	}
	if err != nil {
		t.Fatal(err)
	}
	config := "[user]\n\tsigningkey = key::" + strings.TrimSpace(pub) + "\n[gpg]\n\tformat = ssh\n[gpg \"ssh\"]\n\tprogram = " + program + "\n"
	if err := os.WriteFile(filepath.Join(configHome, "git", "config"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return hostpaths.TestBaked(configHome, state)
}

// signingFixture returns a scratch directory and the variables this program
// runs with there: the test's operator profile, baked in, and a global git
// config that signs with a fresh SSH key the profile trusts.
func signingFixture(t *testing.T) (dir string, vars []string) {
	t.Helper()
	dir = t.TempDir()
	key := filepath.Join(dir, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Skipf("no ssh-keygen: %v %s", err, out)
	}
	pub, _ := os.ReadFile(key + ".pub")
	baked := operatorHome(t, string(pub))
	signers := filepath.Join(dir, "signers")
	os.WriteFile(signers, []byte("t@e namespaces=\"git\" "+string(pub)), 0o644)
	global := filepath.Join(dir, "gitconfig")
	os.WriteFile(global, []byte("[user]\n\tname = T\n\temail = t@e\n\tsigningkey = "+key+
		"\n[gpg]\n\tformat = ssh\n[gpg \"ssh\"]\n\tallowedSignersFile = "+signers+"\n"), 0o644)

	return dir, append(baked, "GIT_CONFIG_GLOBAL="+global)
}

// The command a failed push prints for resuming is one this program
// accepts, and it pushes what is left.
func TestPrintedResume(t *testing.T) {
	dir, vars := signingFixture(t)
	hub := filepath.Join(dir, "hub.git")
	gitIn(t, dir, "init", "-q", "--bare", hub)
	repo := filepath.Join(dir, "repo")
	os.Mkdir(repo, 0o755)
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, repo, "remote", "add", "origin", hub)
	gitIn(t, repo, "push", "-q", "-u", "origin", "main")
	gitIn(t, repo, "switch", "-qc", "one")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "O1")
	gitIn(t, repo, "push", "-q", "-u", "origin", "one")
	// The hub's branch moves away from what the push leases on, and back,
	// without this repository seeing it.
	leased := gitIn(t, hub, "rev-parse", "one")
	gitIn(t, hub, "update-ref", "refs/heads/one", gitIn(t, repo, "rev-parse", "main"))

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	code, stderr := run(t, repo, vars, exe, "--push")
	m := regexp.MustCompile("run `([^`]*)`").FindStringSubmatch(stderr)
	if code == 0 || m == nil {
		t.Fatalf("a failed push: exit %d\n%s", code, stderr)
	}
	gitIn(t, hub, "update-ref", "refs/heads/one", leased)
	if code, stderr := run(t, repo, vars, strings.Fields(m[1])...); code != 0 {
		t.Fatalf("%s: exit %d\n%s", m[1], code, stderr)
	}
	if got, want := gitIn(t, hub, "rev-parse", "one"), gitIn(t, repo, "rev-parse", "one"); got != want {
		t.Errorf("the hub has one at %s, want %s", got, want)
	}
}

// -C DIR runs the pass in DIR, as git's own -C does, from any directory.
func TestDirFlag(t *testing.T) {
	dir, vars := signingFixture(t)
	repo := filepath.Join(dir, "repo")
	os.Mkdir(repo, 0o755)
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, repo, "switch", "-qc", "one")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "O1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()

	t.Run("signs the repository it names", func(t *testing.T) {
		if code, stderr := run(t, elsewhere, vars, exe, "-C", repo); code != 0 {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if out := gitIn(t, repo, "log", "-1", "--format=%G?", "one"); out == "N" {
			t.Errorf("one's tip is still unsigned")
		}
	})

	t.Run("a directory that does not exist is refused", func(t *testing.T) {
		code, stderr := run(t, elsewhere, vars, exe, "-C", filepath.Join(dir, "missing"))
		if code == 0 || !strings.Contains(stderr, "missing") {
			t.Errorf("exit %d\n%s", code, stderr)
		}
	})
}
