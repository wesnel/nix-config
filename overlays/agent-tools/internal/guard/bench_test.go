package guard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

// benchGit names the git BenchmarkBaseline runs, by absolute path. The
// test binary bans git on its PATH (gitenv.Isolate), so a benchmark that
// times real git is given one this way, and skipped without it.
const benchGit = "GUARD_BENCH_GIT"

// BenchmarkBaseline times the baseline hook on one Bash call from Claude
// Code's shell, in a repository with real commits, with real git: each
// command in the main checkout, on branch topic, but checkout, in the
// linked worktree, on branch side: what it measures is the guard's work and
// the git processes it starts. git/op is how many it starts, counted on
// one more call after the timed ones. Run it as
//
//	GUARD_BENCH_GIT=/abs/path/to/git go test -run '^$' -bench BenchmarkBaseline ./internal/guard
func BenchmarkBaseline(b *testing.B) {
	gitPath := os.Getenv(benchGit)
	if !filepath.IsAbs(gitPath) {
		b.Skipf("%s is not an absolute path to git; run as %s=/abs/path/to/git go test -run '^$' -bench BenchmarkBaseline ./internal/guard", benchGit, benchGit)
	}
	top, linked := benchRepo(b, gitPath)
	// The guard finds git on its Env's PATH, as it does in a real run.
	bin := b.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		b.Fatal(err)
	}
	base := env.With(b.Context(), guardEnv().Set("PATH="+bin+string(os.PathListSeparator)+testBin))
	// checkout runs in the linked worktree: the guard refuses changing
	// branch in the main checkout.
	for _, p := range []struct{ command, cwd string }{
		{"git rebase main", top}, {"git merge main", top}, {"git checkout main", linked}, {"git status", top},
	} {
		command := p.command
		event, err := json.Marshal(map[string]any{"session_id": "s", "tool_name": "Bash", "cwd": p.cwd,
			"tool_input": map[string]string{"command": command}})
		if err != nil {
			b.Fatal(err)
		}
		b.Run(strings.ReplaceAll(command, " ", "_"), func(b *testing.B) {
			var out bytes.Buffer
			for b.Loop() {
				out.Reset()
				mainIn(base, []string{"--baseline"}, bytes.NewReader(event), &out, io.Discard)
			}
			if strings.Contains(out.String(), `"deny"`) {
				b.Fatalf("%s: denied: %s", command, out.String())
			}
			calls := 0
			counted := git.Fake(base, func(dir string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
				calls++
				return runGit(gitPath, dir, vars, stdin, args)
			})
			mainIn(counted, []string{"--baseline"}, bytes.NewReader(event), io.Discard, io.Discard)
			b.ReportMetric(float64(calls), "git/op")
		})
	}
}

// benchRepo makes, under b's temporary directory, a repository whose main
// and topic each have commits since they forked, none of them changing a
// path the sandbox denies, though the tree holds some; topic is checked
// out, and a linked worktree has branch side, at topic, checked out. It
// returns the repository's top and the linked worktree's.
func benchRepo(b *testing.B, gitPath string) (top, linked string) {
	b.Helper()
	root, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	top, linked = filepath.Join(root, "repo"), filepath.Join(root, "linked")
	if err := os.Mkdir(top, 0o755); err != nil {
		b.Fatal(err)
	}
	vars := gitenv.WithoutConfig(os.Environ())
	run := func(args ...string) {
		b.Helper()
		args = append([]string{"-C", top, "-c", "commit.gpgsign=false", "-c", "user.name=bench", "-c", "user.email=bench@example.com"}, args...)
		if stdout, stderr, code := runGit(gitPath, "", vars, nil, args); code != 0 {
			b.Fatalf("git %s: exit %d: %s%s", strings.Join(args, " "), code, stdout, stderr)
		}
	}
	write := func(name, content string) {
		b.Helper()
		path := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	for i := range 50 {
		write(fmt.Sprintf("src/pkg%d/file%d.go", i%5, i), fmt.Sprintf("package pkg%d\n", i%5))
	}
	write(".claude/settings.json", "{}\n")
	write(".claude/skills/demo/SKILL.md", "demo\n")
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	run("switch", "-q", "-c", "topic")
	for i := range 3 {
		write(fmt.Sprintf("src/topic%d.go", i), "package src\n")
		run("add", "-A")
		run("commit", "-q", "-m", fmt.Sprintf("topic %d", i))
	}
	run("switch", "-q", "main")
	for i := range 2 {
		write(fmt.Sprintf("src/main%d.go", i), "package src\n")
		run("add", "-A")
		run("commit", "-q", "-m", fmt.Sprintf("main %d", i))
	}
	run("switch", "-q", "topic")
	run("worktree", "add", "-q", "-b", "side", linked, "topic")
	return top, linked
}

// runGit runs gitPath with args in dir, if given, under vars, nil being
// this process's environment, fed stdin, as git.Fake's Answer reports it.
func runGit(gitPath, dir string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
	cmd := exec.Command(gitPath, args...)
	cmd.Dir, cmd.Env = dir, vars
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return stdout, stderr.String(), exit.ExitCode()
	case err != nil:
		return stdout, err.Error(), 127
	}
	return stdout, stderr.String(), 0
}
