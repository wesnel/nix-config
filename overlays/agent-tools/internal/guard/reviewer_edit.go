package guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/wesnel/agent-tools/internal/env"
)

// checkReviewerEdit judges a reviewer's file-tool call, which writes only
// in the checkout ReviewCheckoutVar names: agent-review's own, thrown away
// with the review, where a mutant changes nothing anyone keeps. Each path
// is judged where the file system leads it, so a link out of the
// checkout, a .. that climbs out, its git directory or a nested one, and a
// file with a second name elsewhere are refused. Without the variable,
// as in an interactive reviewer sub-agent, every edit is refused.
func checkReviewerEdit(ctx context.Context, in input) string {
	checkout := env.From(ctx).Get(ReviewCheckoutVar)
	if !filepath.IsAbs(checkout) {
		return reviewerReport
	}
	changes, err := fileChanges(in.ToolName, in.ToolInput)
	if err != nil || len(changes) == 0 {
		return reviewerReport
	}
	root := physical(filepath.Clean(checkout))
	for _, c := range changes {
		if !reviewerMayWrite(physical(rawPath(ctx, c.path, in.Cwd)), root) {
			return fmt.Sprintf("A reviewer edits only files inside its own checkout, %s, and not its .git or a file linked from "+
				"elsewhere: try a mutant there and report what the tests show; whoever started the review acts on it.", checkout)
		}
	}
	return ""
}

// reviewerMayWrite reports whether path, resolved, is a file inside root
// that the reviewer may create or overwrite.
func reviewerMayWrite(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	info, err := os.Lstat(path) //nolint:gosec // the guard looks at a path it judges, to tell what it is, and opens nothing
	if err != nil {
		return os.IsNotExist(err)
	}
	if !info.Mode().IsRegular() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
