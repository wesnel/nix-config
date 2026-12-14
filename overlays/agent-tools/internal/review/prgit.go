package review

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

// safe is the configuration every git command on a review clone, or a
// checkout or copy of it, runs with. The pull request chooses what is in
// them, so nothing it names may run on this side: no hook or fsmonitor, no
// link that a reader would follow out of the checkout, no submodule and no
// transport but transport, with every object checked as it arrives.
func safe(transport string) []string {
	return []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.symlinks=false",
		"-c", "submodule.recurse=false",
		"-c", "protocol.allow=never",
		"-c", "protocol." + transport + ".allow=always",
		"-c", "transfer.fsckObjects=true",
	}
}

// environment is vars, the caller's environment, without anything that
// points git at a repository or at configuration, and with neither the
// user's nor the system's config or attributes: the user's defines filters,
// such as Git LFS's, which a pull request's .gitattributes would otherwise
// run here, and includes a secret. extra is added last.
func environment(vars, extra []string) []string {
	var out []string
	for _, kv := range gitenv.WithoutConfig(vars) {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "GIT_ATTR") ||
			name == "GIT_TERMINAL_PROMPT" || name == "GIT_ASKPASS" || name == "SSH_ASKPASS" || name == "GIT_EXEC_PATH" {
			continue
		}
		out = append(out, kv)
	}
	return append(append(out, "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1"), extra...)
}

// gitCommand is git in dir with the safe configuration, found and run in
// ctx's Env as environment says, fetching only over the transport of ctx's
// seams. extra is added to environment's, and is where a credential helper
// goes, never argv.
func gitCommand(ctx context.Context, dir string, extra []string, args ...string) *git.Cmd {
	cmd := git.Command(ctx, append(safe(seamsOf(ctx).transport), args...)...)
	cmd.Dir = dir
	cmd.Env = environment(cmd.Env, extra)
	return cmd
}

// gitOut runs git as gitCommand does and returns its stdout.
func gitOut(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, dir, env, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// gitRun is gitOut without surrounding whitespace.
func gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitOut(ctx, dir, nil, args...)
	return strings.TrimSpace(string(out)), err
}

// Checkout makes a detached worktree of the clone at rev in dir, with the
// safe configuration: the pull request's attributes find no filter to run,
// and its links become files holding their targets. It returns the clone's
// record of the checkout, for RemoveCheckout.
func Checkout(ctx context.Context, clone, dir, rev string) (string, error) {
	if _, err := gitRun(ctx, clone, "worktree", "add", "--quiet", "--detach", dir, rev+"^{commit}"); err != nil {
		return "", err
	}
	return checkoutRecord(ctx, dir)
}

// checkoutRecord is the clone's record of the worktree at dir, read as soon
// as git makes it: a reviewer may later rewrite the worktree's .git file to
// name any directory.
func checkoutRecord(ctx context.Context, dir string) (string, error) {
	return gitRun(ctx, dir, "rev-parse", "--absolute-git-dir")
}

// RemoveCheckout removes a checkout Checkout made, and admin, the clone's
// record of it that Checkout returned. Where git cannot, it removes the two
// itself, and prunes nothing else: the clone may be the operator's, whose
// other worktrees' records are not the review's to drop. git runs in ctx's
// Env, and runs to the end though ctx is done.
func RemoveCheckout(ctx context.Context, clone, dir, admin string) {
	ctx = context.WithoutCancel(ctx)
	if _, err := gitRun(ctx, clone, "worktree", "remove", "--force", "--force", dir); err == nil {
		return
	}
	os.RemoveAll(dir)
	if common, err := gitRun(ctx, clone, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil &&
		filepath.IsAbs(admin) && filepath.Dir(filepath.Clean(admin)) == filepath.Join(common, "worktrees") {
		os.RemoveAll(admin) //nolint:gosec // only a directory directly under the clone's own worktrees/, checked above
	}
}
