package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/plans"
)

func TestSessionEdits(t *testing.T) {
	for _, tc := range []struct {
		name, session, target, branch, command, association, file, reason string
		// rebase stops a rebase of the linked worktree onto base on a
		// conflict in a.go: "merge" or "apply" names its backend; the
		// branch field, applied first, says what it rebases.
		rebase                                            string
		noPlan, newer, sessionOnly, fixture, reclaim, mcp bool
		deny                                              bool

		// A part of the reason that must not appear.
		without string
		// More parts of the reason that must appear.
		reasons []string
	}{
		{name: "own task worktree", session: "s1"},
		{name: "remove requires absolute worktree path", session: "s1", command: "git worktree remove linked", deny: true},
		{name: "suffix precedes local symlink", session: "s1", command: "git worktree remove parked", deny: true},
		{name: "remove another session worktree by basename", session: "s1", command: "git worktree remove parked", deny: true},
		{name: "move another session worktree", session: "s1", command: "git worktree move PARKED SCRATCH/moved", deny: true},
		{name: "move own worktree", session: "s1", command: "git worktree move LINKED SCRATCH/moved"},
		{name: "move requires absolute worktree path", session: "s1", command: "git worktree move linked SCRATCH/moved", deny: true},
		{name: "move into another session worktree", session: "s1", command: "git worktree move LINKED PARKED/moved", deny: true},
		{name: "unknown worktree target", session: "s1", command: "git worktree remove absent", deny: true},
		{name: "remove through symlink parent", session: "s1", command: "git worktree remove MAIN/../hop/../linked", deny: true},
		{name: "file edit through symlink parent", session: "s1", file: "MAIN/../hop/../linked/a.go", deny: true},
		{name: "move into symlink parent", session: "s1", command: "git worktree move LINKED MAIN/../hop/../linked/moved", deny: true},
		{name: "create inside another worktree", session: "s1", command: "git worktree add PARKED/nested -b nested", deny: true},
		{name: "create orphan inside another worktree", session: "s1", command: "git worktree add --orphan PARKED/nested", deny: true},
		{name: "create named orphan inside another worktree", session: "s1", command: "git worktree add --orphan -b fresh PARKED/nested", deny: true},
		{name: "metadata without worktree", session: "s1", file: "MAIN/.git/info/exclude", deny: true, reason: "outside a working tree"},
		{name: "trash the shared git directory", session: "s1", command: "trash MAIN/.git", deny: true, reason: "outside a working tree"},
		{name: "move the shared git directory", session: "s1", command: "mv MAIN/.git MAIN/old", deny: true, reason: "outside a working tree"},
		{name: "create with PWD inside another worktree", session: "s1", command: "git worktree add $PWD/../scratch/parked/nested -b nested", deny: true},
		{name: "stage with PWD in another worktree", session: "s1", command: "git -C $PWD/../scratch/parked add a.go", deny: true},
		// The refusal names the command that associates the session with
		// the worktree: the newest plan naming the worktree is another
		// session's, so an intentional continuation adds this session to it.
		{name: "another session", session: "s2", deny: true,
			reasons: []string{"`agent-plan set 'PLANS/", "task.box.org' SESSIONS CURRENT... claude:s2`", "replaces"}},
		{name: "missing session", deny: true},
		{name: "no plan", session: "s1", noPlan: true, deny: true,
			reasons: []string{"`agent-plan new --title TITLE --slug SLUG --worktree 'LINKED' --session claude:s1`"}},
		// The session's plan names another worktree, so the worktree goes
		// into that plan's WORKTREES.
		{name: "worktree missing from the session's plan", session: "s1", association: "MAIN", deny: true,
			reasons: []string{"`agent-plan set 'PLANS/", "task.box.org' WORKTREES CURRENT... 'LINKED'`", "replaces"}},
		{name: "newest worktree association wins", session: "s1", newer: true, deny: true},
		{name: "newer session-only association is ignored", session: "s1", newer: true, sessionOnly: true},
		{name: "reclaimed worktree", session: "s1", reclaim: true},
		{name: "main owner is not every session", session: "s2", reclaim: true, deny: true},
		{name: "main checkout", session: "s1", target: "MAIN", deny: true},
		{name: "default branch", session: "s1", branch: "main", deny: true, reason: "Create a task worktree with the `agent_ops` server's `git_task_worktree` tool", without: "git task-worktree"},
		{name: "remote default branch", session: "s1", branch: "trunk", deny: true},
		{name: "detached head", session: "s1", branch: "detached", deny: true},
		{name: "conflicted file mid-rebase of a task branch", session: "s1", rebase: "merge"},
		{name: "conflicted file mid-apply-rebase of a task branch", session: "s1", rebase: "apply"},
		{name: "mid-rebase of main", session: "s1", branch: "main", rebase: "merge", deny: true},
		{name: "mid-rebase of a detached head", session: "s1", branch: "detached", rebase: "merge", deny: true},
		{name: "mid-rebase of a task branch in another session", session: "s2", rebase: "merge", deny: true},
		{name: "rebase abort while detached", session: "s1", branch: "detached", command: "git rebase --abort"},
		{name: "rebase abort mid-rebase of main", session: "s1", branch: "main", rebase: "merge", command: "git rebase --abort"},
		{name: "rebase continue mid-rebase of main", session: "s1", branch: "main", rebase: "merge", command: "git -c commit.gpgsign=false rebase --continue"},
		{name: "rebase skip mid-rebase of main", session: "s1", branch: "main", rebase: "merge", command: "git -c commit.gpgsign=false rebase --skip"},
		{name: "cherry-pick abort on a default branch", session: "s1", branch: "main", command: "git cherry-pick --abort"},
		{name: "rebase abort in another session worktree", session: "s2", branch: "detached", command: "git rebase --abort"},
		{name: "rebase abort in the main checkout", session: "s1", target: "MAIN", command: "git rebase --abort"},
		{name: "abort does not allow what follows it", session: "s1", branch: "detached", command: "git rebase --abort && git add a.go", deny: true},
		{name: "rebase onto while detached", session: "s1", branch: "detached", command: "git -c commit.gpgsign=false rebase base", deny: true},
		{name: "rebase abort with another argument", session: "s1", branch: "detached", command: "git rebase --abort a.go", deny: true},
		{name: "scratch linked worktree still needs a plan", session: "s1", target: "PARKED", noPlan: true, deny: true},
		{name: "scratch repository fixture", target: "FIXTURE", fixture: true, noPlan: true},
		{name: "scratch fixture with a plan is protected", session: "s2", target: "FIXTURE", fixture: true, deny: true},
		{name: "create worktree from main", target: "MAIN", command: "git worktree add --no-track SCRATCH/new -b new"},
		{name: "creation does not allow staging in main", target: "MAIN", command: "git worktree add --no-track SCRATCH/new -b new && git add a.go", deny: true},
		{name: "creation does not allow redirection into main", target: "MAIN", command: "git worktree add --no-track SCRATCH/new -b new > MAIN/out", deny: true},
		{name: "stage in own worktree", session: "s1", command: "git add a.go"},
		{name: "repository flags require explicit cwd", session: "s1", command: "git --git-dir=MAIN/.git --work-tree=MAIN checkout -- a.go", deny: true},
		{name: "repository environment requires explicit cwd", session: "s1", command: "GIT_DIR=MAIN/.git GIT_WORK_TREE=MAIN git checkout -- a.go", deny: true},
		{name: "stage in another session worktree", session: "s2", command: "git add a.go", deny: true},
		{name: "MCP stage in own worktree", session: "s1", mcp: true},
		{name: "MCP stage in another session worktree", session: "s2", mcp: true, deny: true},
		{name: "remove own worktree from main", session: "s1", target: "MAIN", association: "LINKED", command: "git worktree remove LINKED"},
		{name: "remove another session worktree from main", session: "s2", target: "MAIN", association: "LINKED", command: "git worktree remove LINKED", deny: true},
		// env -C to a directory the shell decides is judged where the line
		// is too, as a call env runs without -C is.
		{name: "commit through env -C to a variable from the main checkout", session: "s1", target: "MAIN", association: "LINKED", command: `env -C "$D" git commit -m x`, deny: true, reason: "This edits the repository's main checkout"},
		{name: "commit in an inline script through env -C to a variable from the main checkout", session: "s1", target: "MAIN", association: "LINKED", command: `env -C "$D" bash -c 'git commit -m x'`, deny: true, reason: "This edits the repository's main checkout"},
		// The guard judges a git command after a command substitution in
		// the directory the line started in as well as where the cd took
		// it, so it still refuses; the refusal names the form it accepts.
		{name: "commit after cd into own worktree and a substitution points at git -C", session: "s1", target: "MAIN", association: "LINKED", command: `cd LINKED && before=$(git rev-parse HEAD) && git -c commit.gpgsign=false commit --allow-empty -m x`, deny: true, reason: "`git -C 'LINKED' ...`", without: "Create a task worktree"},
		{name: "commit after cd into the main checkout and a substitution keeps the worktree advice", session: "s1", command: `cd MAIN && before=$(git rev-parse HEAD) && git commit --allow-empty -m x`, deny: true, reason: "This edits the repository's main checkout. Create a task worktree", without: "git -C"},
		{name: "commit in the main checkout keeps the worktree advice", session: "s1", target: "MAIN", association: "LINKED", command: "git commit --allow-empty -m x", deny: true, reason: "This edits the repository's main checkout. Create a task worktree with the `agent_ops` server's `git_task_worktree` tool", without: "git -C"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mcp {
				// The grant directory refuses a state home through a
				// symlink, as $TMPDIR may be. gitgrant reads it from the
				// process, so these cases cannot run in parallel.
				state, _ := filepath.EvalSymlinks(t.TempDir())
				t.Setenv(hostpaths.TestStateHomeEnv, state)
			}
			root, _ := filepath.EvalSymlinks(t.TempDir())
			main, linked, scratch := filepath.Join(root, "main"), filepath.Join(root, "linked"), filepath.Join(root, "scratch")
			os.MkdirAll(scratch, 0o755)
			os.Mkdir(main, 0o755)
			r := newRepo(t, main, "base")
			task := r.add(linked, "task")
			parked, fixture := filepath.Join(scratch, "parked"), filepath.Join(scratch, "fixture")
			linkParent := strings.Contains(tc.command, "hop") || strings.Contains(tc.file, "hop")
			other := strings.Contains(tc.command, "PARKED") || strings.Contains(tc.command, "parked") || linkParent
			if linkParent {
				parked = filepath.Join(scratch, "linked")
				if err := os.Mkdir(filepath.Join(scratch, "sub"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(scratch, "sub"), filepath.Join(root, "hop")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.target == "PARKED" || other {
				r.add(parked, "parked")
			}
			if tc.name == "suffix precedes local symlink" {
				if err := os.Symlink(linked, filepath.Join(linked, "parked")); err != nil {
					t.Fatal(err)
				}
			}
			repos := []*repo{r}
			if tc.fixture {
				repos = append(repos, newRepo(t, fixture, "main"))
			}
			if tc.branch == "detached" {
				task.detach()
			} else if tc.branch != "" {
				task.rename(tc.branch)
				if tc.branch == "trunk" {
					r.remoteHeads = "refs/remotes/upstream/trunk\n"
				}
			}
			if tc.rebase != "" {
				write(t, filepath.Join(linked, "a.go"), "<<<<<<< HEAD\nbase\n=======\ntask\n>>>>>>> 5e1c309 (task)\n")
				task.rebase(tc.rebase)
			}
			ctx := withVars(withRepos(t, guardCtx(t), repos), "TMPDIR="+scratch)
			paths := strings.NewReplacer("MAIN", main, "LINKED", linked, "PARKED", parked, "FIXTURE", fixture, "SCRATCH", scratch,
				"PLANS", filepath.Join(root, "plans"))
			target := linked
			if tc.target != "" {
				target = paths.Replace(tc.target)
			}
			c := plans.Config{Dir: filepath.Join(root, "plans"), Host: "box"}
			config := filepath.Join(root, "config.json")
			data, _ := json.Marshal(map[string]any{"plans": c})
			os.WriteFile(config, data, 0o600)
			ctx = withVars(ctx, "AGENT_TOOLS_CONFIG="+config)
			now := time.Now()
			if other {
				if _, err := c.New(ctx, plans.NewOptions{Title: "Other", Slug: "other", Worktrees: []string{parked}, Sessions: []string{"codex:s2"}}, now.Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.noPlan {
				association := target
				if tc.association != "" {
					association = paths.Replace(tc.association)
				}
				made, err := c.New(ctx, plans.NewOptions{Title: "Task", Slug: "task", Worktrees: []string{association}, Sessions: []string{"codex:s1"}}, now)
				if err != nil {
					t.Fatal(err)
				}
				if tc.reclaim {
					p, err := c.Open(made.Plan)
					if err != nil {
						t.Fatal(err)
					}
					for _, owner := range []string{"worker", "main"} {
						if _, err := p.SetOwner(target, owner, now); err != nil {
							t.Fatal(err)
						}
					}
				}
				if tc.newer {
					o := plans.NewOptions{Title: "Newer", Slug: "newer", Worktrees: []string{target}, Sessions: []string{"codex:s2"}}
					if tc.sessionOnly {
						o.Worktrees, o.Sessions = []string{main}, []string{"codex:s1"}
					}
					if _, err := c.New(ctx, o, now.Add(time.Second)); err != nil {
						t.Fatal(err)
					}
				}
			}
			event := map[string]any{"tool_name": "Edit", "session_id": tc.session, "cwd": target,
				"tool_input": map[string]any{"file_path": filepath.Join(target, "a.go")}}
			if tc.file != "" {
				event["tool_input"] = map[string]any{"file_path": paths.Replace(tc.file)}
			}
			if tc.command != "" {
				event["tool_name"], event["tool_input"] = "Bash", map[string]any{"command": paths.Replace(tc.command)}
			}
			if tc.mcp {
				event["tool_name"] = "mcp__agent_ops__git_stage"
				event["turn_id"] = "turn"
				event["tool_use_id"] = "call"
				event["tool_input"] = map[string]any{"worktree": target, "paths": []string{"a.go"}}
			}
			data, _ = json.Marshal(event)
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), &out, io.Discard)
			if denied := strings.Contains(out.String(), `"deny"`); denied != tc.deny {
				t.Fatalf("deny=%v, want %v: %s", denied, tc.deny, out.String())
			}
			if tc.mcp && !tc.deny {
				var response struct {
					Output struct {
						Input struct {
							Authorization string `json:"authorization"`
						} `json:"updatedInput"`
					} `json:"hookSpecificOutput"`
				}
				if err := json.Unmarshal(out.Bytes(), &response); err != nil || response.Output.Input.Authorization == "" {
					t.Fatalf("authorized MCP call did not receive a grant: %s (%v)", out.String(), err)
				}
			}
			for _, reason := range append([]string{tc.reason}, tc.reasons...) {
				if reason = paths.Replace(reason); reason != "" && !strings.Contains(out.String(), reason) {
					t.Errorf("want reason containing %q: %s", reason, out.String())
				}
			}
			if without := paths.Replace(tc.without); without != "" && strings.Contains(out.String(), without) {
				t.Fatalf("want reason without %q: %s", without, out.String())
			}
		})
	}
}

func TestLinkedWorktreeOf(t *testing.T) {
	// A repository, main, with linked worktrees linked and second, and
	// another repository, other, with its own linked worktree, otherlinked.
	root, _ := filepath.EvalSymlinks(t.TempDir())
	dir := func(name string) string { return filepath.Join(root, name) }
	main, other := newRepo(t, dir("main"), "base"), newRepo(t, dir("other"), "base")
	main.add(dir("linked"), "linked")
	main.add(dir("second"), "second")
	other.add(dir("otherlinked"), "otherlinked")
	os.Mkdir(dir("plain"), 0o755)
	ctx := withRepos(t, guardCtx(t), []*repo{main, other})
	opened, ok := openedRepo(ctx, dir("main"))
	if !ok {
		t.Fatal("openedRepo(main) failed")
	}
	for _, tc := range []struct {
		name string
		dirs []string
		want string
	}{
		{"a linked worktree of the same repository", []string{"linked"}, "linked"},
		{"the main checkout itself", []string{"main"}, ""},
		{"a linked worktree of another repository", []string{"otherlinked"}, ""},
		{"two linked worktrees", []string{"linked", "second"}, ""},
		{"no repository beside one linked worktree", []string{"plain", "linked"}, "linked"},
		{"nothing", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dirs []string
			for _, d := range tc.dirs {
				dirs = append(dirs, dir(d))
			}
			want := ""
			if tc.want != "" {
				want = dir(tc.want)
			}
			if got := linkedWorktreeOf(ctx, dirs, opened); got != want {
				t.Fatalf("linkedWorktreeOf(%v) = %q, want %q", tc.dirs, got, want)
			}
		})
	}
}

func TestOwners(t *testing.T) {
	t.Parallel()
	// owned makes a repository, main, with linked worktrees: linked, which a
	// plan in a plans directory of the test's own gives to agent a1, and
	// sibling, which it gives to a3. Scratch is a directory beside them that
	// stands for the session's temporary directories, $TMPDIR in the Env of
	// the context it returns.
	owned := func(t *testing.T) (context.Context, *strings.Replacer) {
		t.Helper()
		root, _ := filepath.EvalSymlinks(t.TempDir())
		c := plans.Config{Dir: filepath.Join(root, "agents"), Host: "box"}
		config := filepath.Join(root, "config.json")
		data, _ := json.Marshal(map[string]any{"plans": c})
		os.WriteFile(config, data, 0o644)
		scratch := filepath.Join(root, "scratch")
		os.Mkdir(scratch, 0o755)

		main, linked, sibling := filepath.Join(root, "main"), filepath.Join(root, "linked"), filepath.Join(root, "sibling")
		os.Mkdir(filepath.Join(root, "loose"), 0o755)
		r := newRepo(t, main, "main")
		r.add(linked, "feature")
		r.add(sibling, "other")
		// parked is a worktree in scratch that a plan gives to a3, and
		// throwaway a repository in scratch that no plan names.
		parked, throwaway := filepath.Join(scratch, "parked"), filepath.Join(scratch, "throwaway")
		r.add(parked, "parked")
		repos := []*repo{r, newRepo(t, throwaway, "main")}
		// Links in scratch into the sibling's worktree and the main checkout.
		os.Symlink(sibling, filepath.Join(scratch, "to-sibling"))
		os.Symlink(main, filepath.Join(scratch, "to-main"))
		ctx := withVars(withRepos(t, guardCtx(t), repos), "TMPDIR="+scratch, "AGENT_TOOLS_CONFIG="+config)
		made, err := c.New(ctx, plans.NewOptions{Title: "X", Slug: "x"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		p, _ := c.Open(made.Plan)
		for wt, agent := range map[string]string{linked: "a1", sibling: "a3", parked: "a3"} {
			if _, err := p.SetOwner(wt, agent, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return ctx, strings.NewReplacer("MAIN", main, "LINKED", linked, "SIBLING", sibling, "PARKED", parked,
			"THROWAWAY", throwaway, "SCRATCH", scratch, "PLANS", c.Dir, "LOOSE", filepath.Join(root, "loose"))
	}

	// MAIN, LINKED, SIBLING, SCRATCH, PLANS and LOOSE (a directory in no
	// repository) in an event or a reason stand for the paths owned makes.
	for _, e := range []struct {
		name string
		deny bool
		json string
		says []string // what a denial's reason names
	}{
		{"owner's Edit", false, `{"tool_name":"Edit","agent_id":"a1","tool_input":{"file_path":"LINKED/a.go"}}`, nil},
		{"owner's shell write", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo x > new.txt"}}`, nil},
		{"owner's Edit in a sibling's worktree", true, `{"tool_name":"Edit","agent_id":"a1","tool_input":{"file_path":"SIBLING/a.go"}}`, []string{"LINKED"}},
		{"owner's Edit in the main checkout", true, `{"tool_name":"Edit","agent_id":"a1","tool_input":{"file_path":"MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's Write outside any repository", true, `{"tool_name":"Write","agent_id":"a1","tool_input":{"file_path":"LOOSE/a.txt"}}`, []string{"LINKED"}},
		{"owner's shell edit by cd into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cd ../main && sed -i '' s/a/b/ a.go"}}`, []string{"LINKED"}},
		{"owner's Write in scratch", false, `{"tool_name":"Write","agent_id":"a1","tool_input":{"file_path":"SCRATCH/notes.md"}}`, nil},
		{"owner's shell write in scratch", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"git log > SCRATCH/log.txt"}}`, nil},
		{"owner's Write in the plans directory", false, `{"tool_name":"Write","agent_id":"a1","tool_input":{"file_path":"PLANS/notes.org"}}`, nil},
		{"owner's Write of a plan file", true, `{"tool_name":"Write","agent_id":"a1","tool_input":{"file_path":"PLANS/2026-10-15-x.box.P1.org"}}`, []string{"agent-plan step"}},
		{"owner's shell read in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cat a.go > /dev/null"}}`, nil},
		{"unowned agent's Edit in the main checkout", true, `{"tool_name":"Edit","agent_id":"a2","tool_input":{"file_path":"MAIN/a.go"}}`, []string{"a2", "agent-plan own"}},
		{"unowned agent's Edit in an owned worktree", true, `{"tool_name":"Edit","agent_id":"a2","tool_input":{"file_path":"LINKED/a.go"}}`, []string{"a2", "agent-plan own"}},
		{"unowned agent's shell write", true, `{"tool_name":"Bash","agent_id":"a2","cwd":"MAIN","tool_input":{"command":"echo x > new.txt"}}`, []string{"a2", "agent-plan own"}},
		{"unowned agent's patch", true, `{"tool_name":"apply_patch","turn_id":"t","agent_id":"a2","cwd":"LINKED","tool_input":{"command":"*** Begin Patch\n*** Add File: b.go\n+x\n*** End Patch\n"}}`, []string{"a2", "agent-plan own"}},
		{"unowned agent's shell read", false, `{"tool_name":"Bash","agent_id":"a2","cwd":"LINKED","tool_input":{"command":"cat a.go > /dev/null"}}`, nil},
		{"unowned agent's Write in scratch", false, `{"tool_name":"Write","agent_id":"a2","tool_input":{"file_path":"SCRATCH/notes.md"}}`, nil},
		{"main thread's Edit in the main checkout", true, `{"tool_name":"Edit","tool_input":{"file_path":"MAIN/a.go"}}`, []string{"worktree"}},
		{"main thread's shell write in the main checkout", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"echo x > new.txt"}}`, []string{"worktree"}},
		{"main thread's Write in an owned worktree", true, `{"tool_name":"Write","tool_input":{"file_path":"LINKED/sub/new.go"}}`, []string{"a1", "agent-plan own PLAN --worktree LINKED --agent main", "has stopped", "main thread"}},
		{"main thread's removal of a delegated worktree", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"git worktree remove LINKED"}}`, []string{"a1", "agent-plan own"}},
		// A worktree a plan names is judged by its owner wherever it is, and
		// a path by where its links lead.
		{"owner's Edit in another's worktree in scratch", true, `{"tool_name":"Edit","agent_id":"a1","tool_input":{"file_path":"PARKED/a.go"}}`, []string{"LINKED"}},
		{"owner's shell write in another's worktree in scratch", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"PARKED","tool_input":{"command":"echo x > new.txt"}}`, []string{"LINKED"}},
		{"owner's Write in a repository in scratch no plan names", false, `{"tool_name":"Write","agent_id":"a1","tool_input":{"file_path":"THROWAWAY/a.go"}}`, nil},
		{"owner's Write through a link into another's worktree", true, `{"tool_name":"Write","agent_id":"a1","tool_input":{"file_path":"SCRATCH/to-sibling/a.go"}}`, []string{"LINKED"}},
		{"owner's shell write through a link into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo x > SCRATCH/to-main/a.go"}}`, []string{"LINKED"}},
		{"unowned agent's Write through a link into the main checkout", true, `{"tool_name":"Write","agent_id":"a2","tool_input":{"file_path":"SCRATCH/to-main/a.go"}}`, []string{"a2"}},
		// Every program that writes, moves or removes a file is read for its
		// targets, as is a git command that writes where it runs. Another
		// rule may refuse mv, trash and rm first (trash on PATH, or a path
		// under /nix, where the build sandbox keeps its temporary files), so
		// their reasons are not checked.
		{"owner's cp into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp f MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's cp out of the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp MAIN/a.go SCRATCH/a.go"}}`, nil},
		{"owner's mv into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"mv a.go MAIN/"}}`, nil},
		{"owner's install into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"install -m 644 a.go MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's rsync into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"rsync -a ./ MAIN/"}}`, []string{"LINKED"}},
		{"owner's touch in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"touch MAIN/new.txt"}}`, []string{"LINKED"}},
		{"owner's trash in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"trash MAIN/a.go"}}`, nil},
		{"owner's trash-scratch in main", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"trash-scratch new"}}`, nil},
		{"owner's trash-scratch sibling", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"trash-scratch SIBLING/new"}}`, nil},
		{"owner's trash-scratch own file", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"trash-scratch new"}}`, nil},
		// The trash_scratch tool's paths are fenced as the command's are.
		{"owner's trash_scratch tool in main", true, `{"tool_name":"mcp__agent_ops__trash_scratch","agent_id":"a1","cwd":"MAIN","tool_input":{"worktree":"MAIN","paths":["new"]}}`, nil},
		{"owner's trash_scratch tool on a sibling's file", true, `{"tool_name":"mcp__agent_ops__trash_scratch","agent_id":"a1","cwd":"LINKED","tool_input":{"worktree":"LINKED","paths":["new","SIBLING/new"]}}`, nil},
		// One path, whatever quotes it holds: read as words, it would name
		// the sibling's file.
		{"owner's trash_scratch tool on its own file", false, `{"tool_name":"mcp__agent_ops__trash_scratch","agent_id":"a1","cwd":"LINKED","tool_input":{"worktree":"LINKED","paths":["new","x' SIBLING/new '"]}}`, nil},
		{"owner's rm in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"rm -f MAIN/a.go"}}`, nil},
		{"owner's dd into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"dd if=/dev/zero of=MAIN/a.go count=1"}}`, []string{"LINKED"}},
		{"owner's tee into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo x | tee MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's awk in place in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gawk -i inplace '{print}' MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's git -C commit in another's worktree", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING commit -m x"}}`, []string{"LINKED"}},
		{"owner's relative git -C commit in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C ../main add a.go"}}`, []string{"LINKED"}},
		{"owner's git commit after cd into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cd MAIN && git commit -m x"}}`, []string{"LINKED"}},
		{"owner's git commit run in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"git commit -m x"}}`, []string{"LINKED"}},
		{"owner's git commit in its worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"git -C LINKED commit -m x"}}`, nil},
		{"owner's git -C log in another's worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING log -1"}}`, nil},
		// Programs that write into a directory they are given, or the one
		// they run in.
		{"owner's cp -t into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp -t MAIN a.go b.go"}}`, []string{"LINKED"}},
		{"owner's cp --target-directory into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp --target-directory=MAIN a.go SCRATCH/b.go"}}`, []string{"LINKED"}},
		{"owner's install -t into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"install -t MAIN a.go"}}`, []string{"LINKED"}},
		{"owner's tar -x -C into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"tar -x -C MAIN -f SCRATCH/a.tar"}}`, []string{"LINKED"}},
		{"owner's tar xf run in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"tar xf SCRATCH/a.tar"}}`, []string{"LINKED"}},
		{"owner's tar -x into scratch", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"git archive HEAD | tar -x -C SCRATCH"}}`, nil},
		{"owner's tar listing in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"tar -tf SCRATCH/a.tar"}}`, nil},
		{"owner's unzip in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"unzip -o SCRATCH/a.zip"}}`, []string{"LINKED"}},
		{"owner's patch in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"patch -d MAIN -p1 < SCRATCH/a.diff"}}`, []string{"LINKED"}},
		{"owner's gofmt -w in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -w MAIN/a.go"}}`, []string{"LINKED"}},
		// gofmt's and goimports' option values are no files, but for the
		// profile and trace they write.
		{"owner's gofmt -r -w in its worktree, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"gofmt -r 'gh.GraphQL -> graphQL' -w LINKED/a.go"}}`, nil},
		{"owner's goimports -local -w in its worktree, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"goimports -local github.com/x -w LINKED/a.go"}}`, nil},
		{"owner's gofmt --r -w in its worktree, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"gofmt --r 'a -> b' -w LINKED/a.go"}}`, nil},
		{"owner's gofmt with -w after its file, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"gofmt -l LINKED/a.go -w"}}`, nil},
		{"owner's gofmt -w -r missing its value, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"gofmt -w -r"}}`, nil},
		{"owner's gofmt -r -w in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -r 'a -> b' -w MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's gofmt -w profile into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -w -cpuprofile MAIN/cpu.out a.go"}}`, []string{"LINKED"}},
		{"owner's gofmt profile into the main checkout without -w", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -cpuprofile MAIN/cpu.out a.go"}}`, []string{"LINKED"}},
		{"owner's gofmt -l without -w in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -l MAIN/a.go"}}`, nil},
		{"owner's goimports -w trace into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"goimports -w -trace MAIN/t.out a.go"}}`, []string{"LINKED"}},
		{"owner's gofmt -w memory profile into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -w --memprofile=MAIN/m.out a.go"}}`, []string{"LINKED"}},
		{"owner's gofmt -r of a channel rule in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -w -r '<-a -> <-b' MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's goimports -local of a redirection-like prefix, quiet", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"goimports -w -local '>x' MAIN/a.go 2>/dev/null"}}`, []string{"LINKED"}},
		{"owner's gofmt -l in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"gofmt -l MAIN"}}`, nil},
		// Refused first under /nix, as mv and rm are.
		{"owner's chmod in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"chmod +x MAIN/a.sh"}}`, nil},
		{"owner's mkdir in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"mkdir -p MAIN/new"}}`, []string{"LINKED"}},
		{"owner's go generate in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"go generate ./..."}}`, []string{"LINKED"}},
		// Options before the subcommand, read by the program's grammar: go
		// writes in the directory -C names, not where it runs.
		{"owner's go -C generate in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"go -C MAIN generate ./..."}}`, []string{"LINKED"}},
		{"owner's go -C build in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"go -C MAIN build ./cmd/x"}}`, []string{"LINKED"}},
		{"owner's go -C fmt in its worktree, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"go -C LINKED fmt ./..."}}`, nil},
		{"owner's cargo +nightly fmt in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cargo +nightly fmt"}}`, []string{"LINKED"}},
		{"owner's cargo --color fmt in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cargo --color never fmt"}}`, []string{"LINKED"}},
		// Every tool that runs a command line is fenced as Bash is.
		{"owner's Monitor write into the main checkout", true, `{"tool_name":"Monitor","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo x > MAIN/a.go","description":"d"}}`, []string{"LINKED"}},
		{"owner's local_shell touch in the main checkout", true, `{"tool_name":"local_shell","turn_id":"t","agent_id":"a1","cwd":"LINKED","tool_input":{"command":["touch","MAIN/a.go"]}}`, []string{"LINKED"}},
		{"owner's local_shell touch in its working directory, the main checkout", true, `{"tool_name":"local_shell","turn_id":"t","agent_id":"a1","cwd":"LINKED","tool_input":{"command":["touch","a.go"],"working_directory":"MAIN"}}`, []string{"LINKED"}},
		{"owner's local_shell touch in its worktree", false, `{"tool_name":"local_shell","turn_id":"t","agent_id":"a1","cwd":"MAIN","tool_input":{"command":["touch","a.go"],"working_directory":"LINKED"}}`, nil},
		{"owner's write_stdin touch in the main checkout", true, `{"tool_name":"write_stdin","turn_id":"t","agent_id":"a1","cwd":"LINKED","tool_input":{"session_id":1,"chars":"touch MAIN/a.go\n"}}`, []string{"LINKED"}},
		{"owner's write_stdin touch in its worktree", false, `{"tool_name":"write_stdin","turn_id":"t","agent_id":"a1","cwd":"LINKED","tool_input":{"session_id":1,"chars":"touch a.go\n"}}`, nil},
		{"owner's env -C touch in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"env -C MAIN touch a.go"}}`, []string{"LINKED"}},
		// The case's name, in its directories' paths, holds no =, which
		// OWNERS reads as its separator.
		{"owner's env --chdir touch, its value attached, in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"env --chdir=../main touch a.go"}}`, []string{"LINKED"}},
		{"owner's env -C touch in its worktree, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"env -C LINKED touch a.go"}}`, nil},
		// The shell opens a redirection where the line is, before env -C
		// moves the command.
		{"owner's env -C into its worktree, redirected in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"env -C LINKED true > new-file"}}`, []string{"LINKED"}},
		{"owner's env -C into the main checkout, redirected in its worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"env -C MAIN true > new-file"}}`, nil},
		{"owner's cargo +nightly fmt --check in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cargo +nightly fmt --check"}}`, nil},
		{"owner's go test profile in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"go test -coverprofile=MAIN/c.out ./..."}}`, []string{"LINKED"}},
		{"owner's go test in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"go test -count=1 ./..."}}`, nil},
		{"owner's nix build in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"nix build .#x"}}`, []string{"LINKED"}},
		{"owner's nix build --no-link in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"nix build --no-link .#x"}}`, nil},
		{"owner's make in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"make -C MAIN"}}`, []string{"LINKED"}},
		{"owner's make in its worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"make test"}}`, nil},
		{"unowned agent's mutant copy in scratch", false, `{"tool_name":"Bash","agent_id":"a2","cwd":"SCRATCH","tool_input":{"command":"git -C MAIN archive HEAD | tar -x -C SCRATCH/copy"}}`, nil},
		{"unowned agent's mutant copy over the main checkout", true, `{"tool_name":"Bash","agent_id":"a2","cwd":"SCRATCH","tool_input":{"command":"git -C MAIN archive HEAD | tar -x -C MAIN"}}`, []string{"a2"}},
		{"owner's cp -rt into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp -rt MAIN dir"}}`, []string{"LINKED"}},
		{"owner's ln -s run in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"ln -s SCRATCH/x"}}`, []string{"LINKED"}},
		{"owner's go build run in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"go build ./cmd/x"}}`, []string{"LINKED"}},
		{"owner's go build -o into scratch", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"go build -o SCRATCH/x ./..."}}`, nil},
		{"owner's go work init in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"go work init ."}}`, []string{"LINKED"}},
		{"owner's go install", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"go install ./cmd/x"}}`, []string{"LINKED"}},
		{"owner's go clean -cache", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"go clean -cache"}}`, []string{"LINKED"}},
		{"owner's nix fmt in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"nix fmt"}}`, []string{"LINKED"}},
		{"owner's nix run .#fmt in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"nix run .#fmt"}}`, []string{"LINKED"}},
		{"owner's coreutils fmt in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"fmt README.md"}}`, nil},
		{"owner's treefmt in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"treefmt"}}`, []string{"LINKED"}},
		{"owner's alejandra on the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"alejandra MAIN"}}`, []string{"LINKED"}},
		{"owner's alejandra --check on the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"alejandra --check MAIN"}}`, nil},
		{"owner's prettier -w in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"prettier -w MAIN/a.js"}}`, []string{"LINKED"}},
		{"owner's prettier without -w", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"prettier MAIN/a.js"}}`, nil},
		{"owner's black in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"black ."}}`, []string{"LINKED"}},
		{"owner's shfmt -w in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"shfmt -w MAIN/a.sh"}}`, []string{"LINKED"}},
		{"owner's ruff format in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"ruff format"}}`, []string{"LINKED"}},
		{"owner's ruff check", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"ruff check ."}}`, nil},
		{"owner's rustfmt in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"rustfmt MAIN/a.rs"}}`, []string{"LINKED"}},
		{"owner's sops -i in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"sops -i MAIN/s.yaml"}}`, []string{"LINKED"}},
		// A redirection is no operand, and an operand is read as the shell
		// expands it: $TMPDIR and $HOME are known, any other variable is
		// the shell's to decide.
		{"owner's mkdir in scratch, quiet, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"bash -c 'mkdir SCRATCH/lock 2>/dev/null'"}}`, nil},
		{"owner's cp into the main checkout, quiet", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp a.go MAIN/a.go 2>/dev/null"}}`, []string{"LINKED"}},
		// A quoted operator is no redirection: it neither takes the real
		// redirection's target nor hides the operand after it.
		{"owner's write of a quoted > into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo '>' > MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's write of a quoted 2> into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo '2>' > MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's tr of a quoted < into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"tr , '<' > MAIN/out.csv"}}`, []string{"LINKED"}},
		{"owner's write of a quoted > into the main checkout under bash -c", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"bash -c 'echo '\\''>'\\'' > MAIN/a.go'"}}`, []string{"LINKED"}},
		{"owner's cp of a file named < into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp '<' MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's touch after a file named < in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"touch '<' MAIN/a.go"}}`, []string{"LINKED"}},
		{"main thread's write of a quoted > into an owned worktree", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"echo '>' > LINKED/a.go"}}`, []string{"a1", "agent-plan own"}},
		// $PWD and $(pwd) are where the command runs; a path is judged up to
		// its first part the shell decides, whole where a .. follows that
		// part, and where it starts with a variable, as the directory the
		// command runs in.
		{"owner's cp to $PWD in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cp a.go $PWD/a.go"}}`, []string{"LINKED"}},
		{"owner's write to $PWD in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"echo x > $PWD/a.go"}}`, []string{"LINKED"}},
		{"owner's cp to $(pwd) in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cp a.go $(pwd)/a.go"}}`, []string{"LINKED"}},
		{"owner's cp to the top of the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"cp a.go $(git rev-parse --show-toplevel)/a.go"}}`, []string{"LINKED"}},
		{"owner's cp to a variable's name in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp a.go MAIN/$x.go"}}`, []string{"LINKED"}},
		{"owner's cp to a braced variable's name in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp a.go MAIN/${name}.go"}}`, []string{"LINKED"}},
		{"owner's cp in a loop into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"for f in a b; do cp $f.go MAIN/$f.go; done"}}`, []string{"LINKED"}},
		{"owner's cp to $PWD in its worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp a.go $PWD/b.go"}}`, nil},
		{"owner's cp out of a variable's directory into its worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp a.go MAIN/$x/../../linked/a.go"}}`, nil},
		{"owner's cp out of a variable's directory into another's worktree", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cp a.go MAIN/$x/../../sibling/a.go"}}`, []string{"LINKED"}},
		{"owner's touch in a loop in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"for f in a b; do touch $f.go; done"}}`, []string{"LINKED"}},
		{"owner's cp in a loop into directories of the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"for d in x y; do cp a.go $d/a.go; done"}}`, []string{"LINKED"}},
		{"owner's touch of a variable's file in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"touch $f"}}`, []string{"LINKED"}},
		{"owner's touch -- of a variable's file in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"touch -- $f"}}`, []string{"LINKED"}},
		{"owner's write to a variable's file in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"echo x > $out"}}`, []string{"LINKED"}},
		{"owner's write to a quoted variable's file in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"echo x > \"$out\""}}`, []string{"LINKED"}},
		{"owner's : > of a variable's file in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":": > $f"}}`, []string{"LINKED"}},
		{"owner's bare > of a variable's file in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"> $f"}}`, []string{"LINKED"}},
		{"owner's touch under $OLDPWD in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"touch $OLDPWD/a.go"}}`, []string{"LINKED"}},
		{"owner's touch of a variable's file after cd into the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"cd MAIN && touch $f"}}`, []string{"LINKED"}},
		{"main thread's touch of a variable's file in an owned worktree", true, `{"tool_name":"Bash","cwd":"LINKED","tool_input":{"command":"touch $f"}}`, []string{"a1", "agent-plan own"}},
		{"owner's mkdir under $TMPDIR, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"mkdir \"$TMPDIR/lock\""}}`, nil},
		{"owner's log under $TMPDIR, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"bash -c 'go vet ./... 2>\"$TMPDIR/vet.log\"'"}}`, nil},
		{"owner's mkdir of a variable's path, run in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"mkdir \"$L\""}}`, []string{"LINKED"}},
		// From the main checkout, writes that all land in scratch pass and
		// any that may land in the checkout are refused. A variable is
		// followed only where the line starts by assigning it a value the
		// guard can read, and binds it nowhere else, the shell does not set
		// it, and its reference ends a word or a path's part, leaving no
		// other expansion in the word.
		{"main thread's printf into $TMPDIR, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"printf x > $TMPDIR/out.sh"}}`, nil},
		// The guard does not read the script; only the redirection is judged.
		{"main thread's scratch script redirected into scratch, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"bash SCRATCH/gen > SCRATCH/out"}}`, nil},
		{"main thread's cp into a variable's scratch directory, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; cp a.go $D/a.go"}}`, nil},
		{"main thread's loop redirecting into scratch through a variable and a loop variable, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in bash zsh; do bash $D/gen-$s > \"$D/out-$s\"; done"}}`, nil},
		{"main thread's write through a variable and another expansion", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf x > $D/$x"}}`, []string{"worktree"}},
		{"main thread's write through OLDPWD, which cd sets", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"OLDPWD=SCRATCH; cd .; printf x > $OLDPWD/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through PWD, which the shell sets", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"PWD=SCRATCH; printf x > $PWD/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a zsh modifier", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH/flake.nix; printf x > $D:t"}}`, []string{"worktree"}},
		{"main thread's write through a zsh subscript", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf x > $D[1]"}}`, []string{"worktree"}},
		{"main thread's write through a variable after eval", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; eval \"$(cat SCRATCH/s)\"; printf x > $D/a.sh"}}`, []string{"worktree"}},
		{"main thread's write through a variable after a sourced script", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; . SCRATCH/s.sh; printf x > $D/a.sh"}}`, []string{"worktree"}},
		{"main thread's sed -i in the main checkout", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"sed -i s/a/b/ flake.nix"}}`, []string{"worktree"}},
		{"main thread's shell loop writing scratch by absolute paths, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"for s in bash zsh fish; do sed \"s#OUT#SCRATCH/out-$s.sh#\" SCRATCH/gen.txt > SCRATCH/g-$s; $s SCRATCH/g-$s; done; cmp SCRATCH/out-bash.sh SCRATCH/out-zsh.sh"}}`, nil},
		{"main thread's shell loop writing scratch through a variable and a loop variable", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in bash zsh fish; do sed \"s#OUT#$D/out-$s.sh#\" $D/gen.txt > $D/g-$s; $s $D/g-$s; done; cmp $D/out-bash.sh $D/out-zsh.sh"}}`, nil},
		// A loop variable is followed only over a list of literal names,
		// none a path, in the last part of the target, and each name is
		// judged.
		{"main thread's loop over a parent directory", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in a ..; do cp a.go $D/$s; done"}}`, []string{"worktree"}},
		{"main thread's loop over a path", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in a ../main/b; do printf x > $D/$s; done"}}`, []string{"worktree"}},
		{"main thread's loop over a variable's words", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in $X; do printf x > $D/$s; done"}}`, []string{"worktree"}},
		{"main thread's loop variable before the last part of the target", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in a b; do printf x > $D/$s/x; done"}}`, []string{"worktree"}},
		{"main thread's loop variable bound again", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in a b; do read s; printf x > $D/$s; done"}}`, []string{"worktree"}},
		{"main thread's loop variable used before its loop", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf x > $D/$s; for s in a; do :; done"}}`, []string{"worktree"}},
		{"main thread's loop over a name linked into the main checkout", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in a to-main; do cp a.go $D/$s; done"}}`, []string{"worktree"}},
		{"main thread's loop in a subshell", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; (for s in a; do :; done); printf x > $D/$s"}}`, []string{"worktree"}},
		{"main thread's loop variable after its loop", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for s in a; do :; done; printf x > $D/$s"}}`, []string{"worktree"}},
		{"main thread's loop in a pipeline", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; true | for s in a; do :; done; printf x > $D/$s"}}`, []string{"worktree"}},
		// A line with a word that may bind a variable the guard does not
		// see resolves none.
		{"main thread's write through a variable after a sourced script in braces", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; { . SCRATCH/s.sh; }; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable after a sourced script as a condition", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; if . SCRATCH/s.sh; then :; fi; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable printf -v binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf -vD %s MAIN; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable read -ra binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; read -raD < /dev/null; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a quoted assignment, which runs a command", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"\"D\"=SCRATCH; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's touch through a variable and a glob", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; touch $D/*/new"}}`, []string{"worktree"}},
		{"main thread's write through zsh's USERNAME, which the shell keeps", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"USERNAME=SCRATCH; printf x > $USERNAME/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through zsh's histchars, which the shell cuts short", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"histchars=SCRATCH; printf x > $histchars/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through zsh's HISTCHARS, which the shell cuts short", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"HISTCHARS=SCRATCH; printf x > $HISTCHARS/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through bash's DIRSTACK, which the shell keeps", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"DIRSTACK=SCRATCH; printf x > $DIRSTACK/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through bash's BASH_SUBSHELL, which the shell sets", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"BASH_SUBSHELL=SCRATCH; printf x > $BASH_SUBSHELL/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through bash's BASH_MONOSECONDS, which the shell reads as a number", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"BASH_MONOSECONDS=SCRATCH; printf x > $BASH_MONOSECONDS/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through zsh's HISTSIZE, which the shell reads as a number", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"HISTSIZE=SCRATCH; printf x > $HISTSIZE/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through zsh's match, which =~ sets", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"match=SCRATCH; [[ $PWD =~ '(.*)' ]]; printf x > $match/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable print -v binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; print -vD MAIN; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable wait -p binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; wait -pD; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable after a script emulate runs", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; emulate sh -c '. SCRATCH/s.sh'; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable after a trap's script", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; trap '. SCRATCH/s.sh' DEBUG; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable strftime -s binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; strftime -sD %s 0; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable zparseopts -a binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; zparseopts -aD x; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable zstat -A binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; zstat -AD +mode a.go; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable compgen -V binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; compgen -VD -W x x; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable zsystem flock -f binds", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; zsystem flock -fD a.go; printf x > $D/flake.nix"}}`, []string{"worktree"}},
		{"main thread's write through a variable after an alias", true, "{\"tool_name\":\"Bash\",\"cwd\":\"MAIN\",\"tool_input\":{\"command\":\"D=SCRATCH; alias x='. SCRATCH/s.sh'\\nx; printf x > $D/flake.nix\"}}", []string{"worktree"}},
		{"owner's write into scratch through a variable, run in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf x > $D/out.sh"}}`, nil},
		{"main thread's write through a variable under $TMPDIR, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=\"$TMPDIR/gen\" && printf x > \"$D/out.sh\""}}`, nil},
		{"main thread's heredoc and loop in $TMPDIR by absolute paths, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"cat > $TMPDIR/gen.txt <<'X'\necho hi\nX\nfor s in bash zsh fish; do sed \"s#OUT#$TMPDIR/out-$s.sh#\" $TMPDIR/gen.txt > $TMPDIR/g-$s; $s $TMPDIR/g-$s; done; cmp $TMPDIR/out-bash.sh $TMPDIR/out-zsh.sh"}}`, nil},
		// Past the cd's && chain the line runs in the main checkout if the cd
		// failed, so a relative write there may land in it.
		{"main thread's relative writes after cd to $TMPDIR and a newline", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"cd \"$TMPDIR\" && cat > gen.txt <<'X'\necho hi\nX\nfor s in bash zsh fish; do sed \"s#OUT#out-$s.sh#\" gen.txt > g-$s; $s g-$s; done; cmp out-bash.sh out-zsh.sh"}}`, []string{"worktree"}},
		{"main thread's relative writes in cd's && chain to $TMPDIR", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"cd \"$TMPDIR\" && printf x > gen.txt && bash gen.txt > out.txt"}}`, nil},
		{"main thread's write through an unassigned variable, run in the main checkout", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"printf x > $OUT/a.sh"}}`, []string{"worktree"}},
		{"main thread's write through a variable assigned the main checkout", true, `{"tool_name":"Bash","cwd":"SCRATCH","tool_input":{"command":"D=MAIN; printf x > $D/a.go"}}`, []string{"worktree"}},
		{"main thread's write through a variable assigned only if a test fails", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"test -d SCRATCH || D=SCRATCH; printf x > $D/a.sh"}}`, []string{"worktree"}},
		{"main thread's write through a variable assigned in a subshell", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"(D=SCRATCH); printf x > $D/a.sh"}}`, []string{"worktree"}},
		{"main thread's write through a variable assigned in a pipeline", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH | cat; printf x > $D/a.sh"}}`, []string{"worktree"}},
		{"main thread's write through a variable assigned again", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; D=$(pwd); printf x > $D/a.go"}}`, []string{"worktree"}},
		{"main thread's write through a variable a loop binds again", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; for D in . ..; do printf x > $D/a.go; done"}}`, []string{"worktree"}},
		{"main thread's write to an escaped variable's name", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf x > \\$D/$s"}}`, []string{"worktree"}},
		{"main thread's write to a single-quoted variable's name", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH; printf x > '$D'/\"$s\""}}`, []string{"worktree"}},
		{"main thread's write through a variable assigned for one command alone", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D=SCRATCH printf x > $D/a.sh"}}`, []string{"worktree"}},
		{"main thread's write through a variable whose value names TMPDIR the line changed", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"TMPDIR=.; D=\"$TMPDIR\"; printf x > \"$D/flake.nix\""}}`, []string{"worktree"}},
		{"main thread's write through a variable holding a quoted tilde", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D='~/..'; mkdir -p \"$D\"; printf x > \"$D/flake.nix\""}}`, []string{"worktree"}},
		{"main thread's write through a variable whose value holds its own name, run in the main checkout", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"out=\"$TMPDIR/out\"; printf x > \"$out/a.sh\""}}`, nil},
		{"main thread's cp through a variable split at a changed IFS", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"IFS=/; D=SCRATCH; cp a.go $D/a.go"}}`, []string{"worktree"}},
		{"main thread's cp through a variable the shell splits", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"D='SCRATCH x'; cp a.go $D/a.go"}}`, []string{"worktree"}},
		// The outer shell expands a double-quoted script's variables before
		// the script runs, so the script's own assignments are not followed.
		{"main thread's write through a variable a double-quoted bash -c script assigns", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"bash -c \"D=SCRATCH; printf x > $D/flake.nix\""}}`, []string{"worktree"}},
		{"main thread's write through a variable a double-quoted eval assigns", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"eval \"D=SCRATCH; printf x > $D/flake.nix\""}}`, []string{"worktree"}},
		{"main thread's write through a variable a double-quoted xargs sh -c script assigns", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"echo | xargs sh -c \"D=SCRATCH; printf x > $D/flake.nix\""}}`, []string{"worktree"}},
		{"main thread's write through a variable a double-quoted nix develop script assigns", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"nix develop -c bash -c \"D=SCRATCH; printf x > $D/flake.nix\""}}`, []string{"worktree"}},
		{"main thread's loop writing through a variable a double-quoted bash -c script assigns", true, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"bash -c \"D=SCRATCH; for s in a; do printf x > $D/$s; done\""}}`, []string{"worktree"}},
		// A redirection before the program is judged where it is, and the
		// program after it by its name.
		{"owner's write into the main checkout, redirected first", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":">MAIN/a.go echo x"}}`, []string{"LINKED"}},
		{"owner's write into the main checkout, redirected before env", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"> MAIN/a.go env X=1 echo x"}}`, []string{"LINKED"}},
		{"owner's write into the main checkout, redirected before bash -c", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"> MAIN/a.go bash -c true"}}`, []string{"LINKED"}},
		{"owner's write into the main checkout, redirected before eval", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"> MAIN/a.go eval true"}}`, []string{"LINKED"}},
		{"owner's write into the main checkout, redirected before a variable's program", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":">MAIN/a.go \"$X\""}}`, []string{"LINKED"}},
		{"owner's write into the main checkout, redirected before command -v", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":">MAIN/go-path.txt command -v go"}}`, []string{"LINKED"}},
		{"owner's write into the main checkout, redirected last", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"echo x >MAIN/a.go"}}`, []string{"LINKED"}},
		{"owner's mkdir in the main checkout after a redirection", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"2>/dev/null mkdir MAIN/new"}}`, []string{"LINKED"}},
		{"owner's mkdir in the main checkout after a redirection to a variable", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"2>\"$TMPDIR/e\" mkdir MAIN/new"}}`, []string{"LINKED"}},
		{"owner's redirection into the main checkout before cd", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"2>MAIN/cd.err cd LINKED"}}`, []string{"LINKED"}},
		{"owner's git commit run in the main checkout after a redirection", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"< /dev/null git commit -m x"}}`, []string{"LINKED"}},
		{"owner's touch under $HOME", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"touch \"$HOME/x\""}}`, []string{"LINKED"}},
		{"owner's make -n in the main checkout", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"make -n -C MAIN"}}`, nil},
		// Git's reading forms of its writing commands, anywhere.
		{"owner's tag -l in another's worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING tag -l"}}`, nil},
		{"owner's bare tag in another's worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING tag"}}`, nil},
		{"owner's notes list in another's worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING notes list"}}`, nil},
		{"owner's apply --check in another's worktree", false, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING apply --check SCRATCH/a.diff"}}`, nil},
		{"owner's apply in another's worktree", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git -C SIBLING apply SCRATCH/a.diff"}}`, []string{"LINKED"}},
		{"main thread's tag --list in an owned worktree", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"git -C LINKED tag --list"}}`, nil},
		{"main thread's stash show in an owned worktree", false, `{"tool_name":"Bash","cwd":"MAIN","tool_input":{"command":"git -C LINKED stash show"}}`, nil},
		// The commands git runs for itself are read as the shell's.
		{"owner's write in rebase --exec in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"git rebase --exec 'touch MAIN/x' HEAD~1"}}`, []string{"LINKED"}},
		{"owner's write in bisect run in the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"git bisect run sh -c 'echo x > a.go'"}}`, []string{"LINKED"}},
		{"owner's touch in submodule foreach from the main checkout", true, `{"tool_name":"Bash","agent_id":"a1","cwd":"MAIN","tool_input":{"command":"git submodule foreach 'touch a.go'"}}`, []string{"LINKED"}},
	} {
		t.Run(caseName(e.deny, e.name), func(t *testing.T) {
			t.Parallel()
			ctx, paths := owned(t)
			event := paths.Replace(e.json)
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, strings.NewReader(event), &out, io.Discard)
			denied := strings.Contains(out.String(), `"deny"`)
			if denied != e.deny {
				t.Fatalf("%s: deny=%v, output %s", event, denied, out.String())
			}
			if !denied {
				return
			}
			var printed struct {
				Hook struct {
					Reason string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			json.Unmarshal(out.Bytes(), &printed)
			reason := printed.Hook.Reason
			for _, s := range e.says {
				if !strings.Contains(reason, paths.Replace(s)) {
					t.Errorf("%s: the reason does not name %s: %s", event, paths.Replace(s), reason)
				}
			}
			if !saysInstead(reason) {
				t.Errorf("%s: the reason does not say what to do instead: %s", event, reason)
			}
		})
	}
	// go install writes where the guard's own $GOBIN names: in scratch, the
	// owner may run it.
	t.Run(caseName(false, "owner's go install with GOBIN in scratch"), func(t *testing.T) {
		t.Parallel()
		ctx, paths := owned(t)
		ctx = withVars(ctx, "GOBIN="+paths.Replace("SCRATCH/bin"))
		event := paths.Replace(`{"tool_name":"Bash","agent_id":"a1","cwd":"LINKED","tool_input":{"command":"go install ./cmd/x"}}`)
		var out bytes.Buffer
		mainIn(ctx, []string{"--baseline"}, strings.NewReader(event), &out, io.Discard)
		if out.Len() != 0 {
			t.Errorf("%s: %s", event, out.String())
		}
	})
}

// TestSubagentStash covers a sub-agent's stash commands: every one that
// writes or restores an entry is denied, where the main thread is held to
// tagged entries alone. Its cases share a repository with a linked
// worktree, as the guard only reads it.
func TestSubagentStash(t *testing.T) {
	t.Parallel()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	linked := filepath.Join(root, "linked")
	r := newRepo(t, filepath.Join(root, "main"), "main")
	r.add(linked, "feature")

	claude := func(command string) string {
		data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "agent_id": "a1", "cwd": linked,
			"tool_input": map[string]string{"command": command}})
		return string(data)
	}
	codex := func(command string) string {
		data, _ := json.Marshal(map[string]any{"tool_name": "exec_command", "turn_id": "t", "agent_id": "a1", "cwd": linked,
			"tool_input": map[string]string{"command": command}})
		return string(data)
	}
	mainThread := func(command string) string {
		data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": linked,
			"tool_input": map[string]string{"command": command}})
		return string(data)
	}
	for _, e := range []struct {
		name string
		deny bool
		json string
	}{
		{"git stash", true, claude("git stash")},
		{"git stash -m agent-x-1", true, claude("git stash -m agent-x-1")},
		{"git stash push -u -m agent-x-1", true, claude("git stash push -u -m agent-x-1")},
		{"git stash save agent-x-1", true, claude("git stash save agent-x-1")},
		{"git stash pop 3f2a9c1", true, claude("git stash pop 3f2a9c1")},
		{"git stash apply 3f2a9c1", true, claude("git stash apply 3f2a9c1")},
		{"git stash branch b 3f2a9c1", true, claude("git stash branch b 3f2a9c1")},
		{"git stash drop stash@{1}", true, claude("git stash drop stash@{1}")},
		{"git stash clear", true, claude("git stash clear")},
		{"git stash create", true, claude("git stash create")},
		{"git stash store 3f2a9c1", true, claude("git stash store 3f2a9c1")},
		{"git -C ../main stash push -m agent-x-1", true, claude("git -C ../main stash push -m agent-x-1")},
		{"stash in bash -c", true, claude("git status && bash -c 'git stash push -m agent-x-1'")},
		{"Codex's git stash push -m agent-x-1", true, codex("git stash push -m agent-x-1")},
		{"git stash list", false, claude("git stash list")},
		{"git stash show -p 3f2a9c1", false, claude("git stash show -p 3f2a9c1")},
		{"git status", false, claude("git status")},
		{"main thread's git stash push -u -m agent-x-1", false, mainThread("git stash push -u -m agent-x-1")},
		{"main thread's git stash apply 3f2a9c1", false, mainThread("git stash apply 3f2a9c1")},
	} {
		t.Run(caseName(e.deny, e.name), func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			mainIn(withRepos(t, guardCtx(t), []*repo{r}), []string{"--baseline"}, strings.NewReader(e.json), &out, io.Discard)
			denied := strings.Contains(out.String(), `"deny"`)
			if denied != e.deny {
				t.Errorf("%s: deny=%v, output %s", e.json, denied, out.String())
			}
			if denied && !strings.Contains(out.String(), "WIP commit") {
				t.Errorf("%s: the reason does not say to commit the work as a WIP commit: %s", e.json, out.String())
			}
		})
	}
}

// TestEnterWorktree covers Claude Code's EnterWorktree, whose sandbox grant
// lets the session write the worktree's git directory: it is refused for a
// worktree another session's plan names or another agent owns.
func TestEnterWorktree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, agent string
		// plans are the plans written, oldest first, each as its session
		// and, where it gives the worktree an owner, that owner.
		plans []struct{ session, owner string }
		// via enters through a symlink to the worktree, and byName by
		// its name under the repository's .claude/worktrees. slashed
		// calls the worktree me/task, whose directory is me+task.
		via, byName, slashed bool
		// removed deletes the worktree's directory after the plans name
		// it; separate gives the repository a git directory outside its
		// main checkout; outside calls from a directory in no repository.
		removed, separate, outside bool
		deny                       bool
	}{
		{name: "another session's worktree by name", session: "s1", byName: true, plans: []struct{ session, owner string }{{"claude:s2", ""}}, deny: true},
		{name: "another session's worktree by a name with a slash", session: "s1", byName: true, slashed: true, plans: []struct{ session, owner string }{{"claude:s2", ""}}, deny: true},
		{name: "own plan's worktree by a name with a slash", session: "s1", byName: true, slashed: true, plans: []struct{ session, owner string }{{"claude:s1", ""}}},
		{name: "another session's removed worktree by name", session: "s1", byName: true, removed: true, plans: []struct{ session, owner string }{{"claude:s2", ""}}, deny: true},
		{name: "another session's worktree by name, git directory apart", session: "s1", byName: true, separate: true, plans: []struct{ session, owner string }{{"claude:s2", ""}}, deny: true},
		{name: "own plan's worktree by name, git directory apart", session: "s1", byName: true, separate: true, plans: []struct{ session, owner string }{{"claude:s1", ""}}},
		{name: "by name outside a repository", session: "s1", byName: true, outside: true, deny: true},
		{name: "own plan's worktree by name", session: "s1", byName: true, plans: []struct{ session, owner string }{{"claude:s1", ""}}},
		{name: "a worktree no plan names, by name", session: "s1", byName: true},
		{name: "a new worktree no plan names, by name", session: "s1", byName: true, removed: true},
		{name: "a worktree no plan names", session: "s1"},
		{name: "own plan's worktree", session: "s1", plans: []struct{ session, owner string }{{"claude:s1", ""}}},
		{name: "own plan's worktree through a symlink", session: "s1", via: true, plans: []struct{ session, owner string }{{"claude:s1", ""}}},
		{name: "another session's worktree", session: "s1", plans: []struct{ session, owner string }{{"claude:s2", ""}}, deny: true},
		{name: "another session's worktree through a symlink", session: "s1", via: true, plans: []struct{ session, owner string }{{"claude:s2", ""}}, deny: true},
		{name: "a newer plan of another session", session: "s1", plans: []struct{ session, owner string }{{"claude:s1", ""}, {"claude:s2", ""}}, deny: true},
		{name: "a newer plan of this session", session: "s1", plans: []struct{ session, owner string }{{"claude:s2", ""}, {"claude:s1", ""}}},
		{name: "without a session, a named worktree", plans: []struct{ session, owner string }{{"claude:s1", ""}}, deny: true},
		{name: "own plan's worktree owned by a sub-agent", session: "s1", plans: []struct{ session, owner string }{{"claude:s1", "worker"}}, deny: true},
		{name: "own plan's worktree owned by main", session: "s1", plans: []struct{ session, owner string }{{"claude:s1", "main"}}},
		{name: "the owning sub-agent", session: "s1", agent: "worker", plans: []struct{ session, owner string }{{"claude:s1", "worker"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, _ := filepath.EvalSymlinks(t.TempDir())
			main := newRepo
			if tc.separate {
				main = func(t *testing.T, top, branch string) *repo {
					return separate(t, top, filepath.Join(root, "meta", ".git"), branch)
				}
			}
			r := main(t, filepath.Join(root, "main"), "main")
			name, dir := "task", "task"
			if tc.slashed {
				name, dir = "me/task", "me+task"
			}
			target := filepath.Join(root, "main", ".claude", "worktrees", dir)
			r.add(target, "task")
			entered := target
			if tc.via {
				entered = filepath.Join(root, "via")
				if err := os.Symlink(target, entered); err != nil {
					t.Fatal(err)
				}
			}
			c := plans.Config{Dir: filepath.Join(root, "plans"), Host: "box"}
			config := filepath.Join(root, "config.json")
			data, _ := json.Marshal(map[string]any{"plans": c})
			if err := os.WriteFile(config, data, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx := withRepos(t, withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config), []*repo{r})
			now := time.Now()
			for i, p := range tc.plans {
				at := now.Add(time.Duration(i) * time.Second)
				made, err := c.New(ctx, plans.NewOptions{Title: "Task", Slug: fmt.Sprintf("task-%d", i),
					Worktrees: []string{target}, Sessions: []string{p.session}}, at)
				if err != nil {
					t.Fatal(err)
				}
				if p.owner == "" {
					continue
				}
				opened, err := c.Open(made.Plan)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := opened.SetOwner(target, p.owner, at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.removed {
				if err := os.RemoveAll(target); err != nil {
					t.Fatal(err)
				}
			}
			toolInput := map[string]any{"path": entered}
			if tc.byName {
				toolInput = map[string]any{"name": name}
			}
			cwd := filepath.Join(root, "main")
			if tc.outside {
				cwd = filepath.Join(root, "elsewhere")
				mkdir(t, cwd)
				target = "task"
			}
			event, _ := json.Marshal(map[string]any{"tool_name": "EnterWorktree", "session_id": tc.session,
				"agent_id": tc.agent, "cwd": cwd, "tool_input": toolInput})
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, bytes.NewReader(event), &out, io.Discard)
			if denied := strings.Contains(out.String(), `"deny"`); denied != tc.deny {
				t.Fatalf("deny=%v, want %v: %s", denied, tc.deny, out.String())
			}
			if tc.deny && !strings.Contains(out.String(), target) {
				t.Errorf("the refusal does not name the worktree %s: %s", target, out.String())
			}
		})
	}
}
