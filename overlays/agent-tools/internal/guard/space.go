package guard

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/env"
)

// spaceState is why a write to the Space publisher's state is refused: it
// names the block plan-dash refresh replaces, and a session that rewrote it
// could aim the publish at another block.
const spaceState = "The publisher's state binds pages, blocks and session ownership, so only plan-dash publication commands, native receipt hooks and the operator write it. " +
	"Put what should change in your report for the operator."

// spaceStateFile reports whether path is the Space publisher's state, as
// written, through its links or, where names fold, in any case, or a
// link to it, there yet or not, or a mirror's file. The state is where the
// Env of ctx puts it.
func spaceStateFile(ctx context.Context, path string) bool {
	e := env.From(ctx)
	state := agentplans.SpaceStateFile(e)
	mirrors := fold(physical(filepath.Join(agentplans.Dir(e), "mirrors")))
	resolved := fold(physical(path))
	return fold(filepath.Clean(path)) == fold(filepath.Clean(state)) || fold(physical(path)) == fold(physical(state)) ||
		Reaches(path, state, false) || resolved == mirrors || strings.HasPrefix(resolved, mirrors+string(filepath.Separator)) ||
		Reaches(path, filepath.Join(agentplans.Dir(e), "mirrors"), true)
}

// checkSpaceStateShell is spaceState for a command that writes the state:
// by a redirection or a tool's output, or by writing a directory that
// holds it, such as an archive's extraction.
func checkSpaceStateShell(ctx context.Context, name string, args, redirected []string, dir string) string {
	if name == "plan-dash" && len(args) > 0 && args[0] == "record" {
		return "Mirror receipts come only from the native PostToolUse hook. Run plan-dash snapshot to prepare a mirror; put an uncertain publication in your report for the operator."
	}
	isState := func(path string) bool { return spaceStateFile(ctx, path) }
	if shellWrites(ctx, name, args, redirected, dir, isState) {
		return spaceState
	}
	state := agentplans.SpaceStateFile(env.From(ctx))
	for _, value := range changedFiles(ctx, name, args, redirected) {
		path := expandPath(ctx, value, dir)
		if isState(path) || Reaches(state, path, true) || Reaches(filepath.Join(agentplans.Dir(env.From(ctx)), "mirrors"), path, true) {
			return spaceState
		}
	}
	return ""
}
