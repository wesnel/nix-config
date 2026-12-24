package loop

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
)

// TestWorkflowGap runs workflowGap with the real git in a repository of its
// own, for histories and environments the fake cannot hold: what git
// prunes from a history and how it reads a pathspec. Each case's tip
// changes .github/workflows/ somewhere past base, and the token lacks the
// workflow scope, so each must give a reason.
func TestWorkflowGap(t *testing.T) {
	t.Parallel()
	workflow := filepath.Join(".github", "workflows", "x.yml")

	t.Run("a merged side line that adds a workflow and reverts it", func(t *testing.T) {
		t.Parallel()
		// The merge is TREESAME to its first parent, so git's default
		// history simplification follows that parent alone and never
		// walks the side line.
		ctx, dir := realGitRepo(t)
		gitRun(ctx, t, "checkout", "-q", "-b", "side")
		writeFile(t, filepath.Join(dir, workflow), "on: push\n")
		gitRun(ctx, t, "add", workflow)
		gitRun(ctx, t, "commit", "-q", "-m", "add a workflow")
		gitRun(ctx, t, "rm", "-q", workflow)
		gitRun(ctx, t, "commit", "-q", "-m", "revert it")
		gitRun(ctx, t, "checkout", "-q", "main")
		gitRun(ctx, t, "merge", "-q", "--no-ff", "-m", "merge side", "side")
		if gap := workflowGap(ctx, &opening{local: "main", known: []string{"base"}}); !strings.Contains(gap, "changes .github/workflows/") {
			t.Errorf("workflowGap = %q, want the side line's workflow change", gap)
		}
	})

	t.Run("a caller that sets GIT_LITERAL_PATHSPECS=1", func(t *testing.T) {
		t.Parallel()
		// git would read :(top) as part of a literal path, which matches
		// nothing.
		ctx, dir := realGitRepo(t, "GIT_LITERAL_PATHSPECS=1")
		writeFile(t, filepath.Join(dir, workflow), "on: push\n")
		gitRun(ctx, t, "add", workflow)
		gitRun(ctx, t, "commit", "-q", "-m", "add a workflow")
		if gap := workflowGap(ctx, &opening{local: "main", known: []string{"base"}}); !strings.Contains(gap, "changes .github/workflows/") {
			t.Errorf("workflowGap = %q, want the tip's workflow change", gap)
		}
	})
}

// realGitRepo is a context aimed at a new repository on branch main whose
// one commit is tagged base, run by the real git on PATH with vars, and a
// token without the workflow scope. It skips where no git is on PATH but
// the one gitenv.Isolate bans: the Nix check gives tests none.
func realGitRepo(t *testing.T, vars ...string) (context.Context, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ban := filepath.Join(filepath.Dir(exe), "nogit")
	path := slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool { return dir == ban })
	home, dir := t.TempDir(), t.TempDir()
	e := env.New(dir, append([]string{"PATH=" + strings.Join(path, string(os.PathListSeparator)),
		"GIT_CONFIG_NOSYSTEM=1", "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e"}, vars...)...)
	if _, err := e.LookPath("git"); err != nil {
		t.Skipf("no git on PATH but the banned one: %v", err)
	}
	ctx := git.At(env.With(t.Context(), e), dir)
	ctx = withOutside(ctx, outside{scopes: func(context.Context) ([]string, bool, error) { return []string{"repo"}, true, nil }})
	gitRun(ctx, t, "init", "-q", "-b", "main")
	gitRun(ctx, t, "commit", "-q", "--allow-empty", "-m", "base")
	gitRun(ctx, t, "tag", "base")
	return ctx, dir
}

// gitRun runs git with args under ctx, failing t if it fails.
func gitRun(ctx context.Context, t *testing.T, args ...string) {
	t.Helper()
	if out, err := git.In(ctx).Run(args...); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// writeFile writes content to path, making its directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
