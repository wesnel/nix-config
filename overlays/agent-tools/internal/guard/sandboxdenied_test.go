package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// TestSandboxDenied covers git commands in Claude Code's shell that rewrite
// the working tree: one whose change from HEAD touches a path Claude
// Code's sandbox denies writing is refused, naming the path and handing the
// operator the command; one touching none, one whose target git cannot
// resolve, one that writes nothing, and any in Codex, which has no such
// sandbox, pass.
func TestSandboxDenied(t *testing.T) {
	t.Parallel()
	ctx, h := fakeHome(t)
	r := newRepo(t, filepath.Join(h, "work", "repo"), "main")
	top := r.add(filepath.Join(h, "work", "task"), "task").top
	const skill = ".claude/skills/e2e-case/SKILL.md"
	// The scripted diff is answered only when the guard limits it to the
	// paths the sandbox denies, written out here; a diff of every path
	// would also name what the sandbox lets git write.
	diff := func(stdout string, code int, revs ...string) gittest.Reply {
		args := append([]string{"diff", "--name-only", "-z"}, revs...)
		args = append(args, "--", ":(top).claude/settings.json", ":(top).claude/settings.local.json",
			":(top).claude/skills", ":(top).claude/hooks", ":(top).claude/.cc-writes")
		reply := gittest.Reply{Args: args, Stdout: stdout, Code: code}
		if code != 0 {
			reply.Stderr = "fatal: bad revision '" + revs[len(revs)-1] + "'\n"
		}
		return reply
	}
	ctx = withRepos(t, ctx, []*repo{r},
		diff(skill+"\x00", 0, "HEAD", "main"),
		diff(skill+"\x00", 0, "HEAD...main"),
		diff(skill+"\x00", 0, "HEAD", "@{upstream}"),
		// lone shares no history with HEAD, so HEAD...lone has no merge
		// base, as git says of one; lone's tree adds the denied path.
		diff(skill+"\x00", 0, "--diff-filter=d", "HEAD", "lone"),
		gittest.Reply{Args: []string{"diff", "--name-only", "-z", "HEAD...lone"}, Code: 128,
			Stderr: "fatal: HEAD...lone: no merge base\n"},
		// rel descends from HEAD and deletes the denied path, which a diff
		// leaving out the paths only HEAD has does not show.
		diff(skill+"\x00", 0, "HEAD...rel"),
		diff("", 0, "--diff-filter=d", "HEAD", "rel"),
		// HEAD has moved on from kept, its merge base with HEAD, since
		// changing the denied path, which a diff of their tips misses.
		diff("", 0, "HEAD", "kept"),
		diff(skill+"\x00", 0, "kept...HEAD"),
		diff(skill+"\x00", 0, "HEAD", "refs/remotes/origin/main"),
		diff("", 0, "HEAD", "refs/remotes/origin/clean"),
		diff(".claude/hooks/later\x00", 0, "HEAD...later"),
		// What git says of an option's value read as the target.
		diff("", 128, "HEAD", "merge"),
		diff("", 0, "HEAD", "clean"),
		diff("", 128, "HEAD", "nosuch"),
		// What git says of an option's value read as the upstream.
		diff("", 128, "HEAD", "fix"),
		diff("", 128, "HEAD", "1"),
		diff("", 128, "HEAD", "drop"),
		diff("", 128, "HEAD", "Signed-off-by: x"),
		// A word shaped like an option, read as a revision, reaches git
		// diff as that option: --output writes the file it names. Its
		// reply names a denied path, so a guard that runs it refuses.
		diff(skill+"\x00", 0, "HEAD", "--output=x"),
		gittest.Reply{Args: []string{"rev-parse", "--verify", "-q", "clean^{commit}"}, Stdout: commitID + "\n"},
		gittest.Reply{Args: []string{"rev-parse", "--verify", "-q", "main^{commit}"}, Stdout: commitID + "\n"},
	)
	for _, c := range []struct {
		name, command string
		codex, deny   bool
		// dir is where the command runs, top where empty.
		dir string
		// want is what the reason says; where nil, the denied path and the
		// command as the operator runs it in top.
		want []string
		// not is what the reason must not say, where set.
		not string
	}{
		{name: "rebase onto a change to a denied path", command: "git rebase main", deny: true},
		{name: "rebase with options onto a change to a denied path", command: "git -c commit.gpgsign=false rebase --autosquash main", deny: true},
		{name: "rebase with --whitespace and its value onto a change to a denied path", command: "git rebase --whitespace fix main", deny: true},
		{name: "rebase with -C and its value onto a change to a denied path", command: "git rebase -C 1 main", deny: true},
		{name: "rebase with --empty and its value onto a change to a denied path", command: "git rebase --empty drop main", deny: true},
		{name: "rebase with --trailer and its value onto a change to a denied path", command: "git rebase --trailer 'Signed-off-by: x' main", deny: true},
		{name: "rebase with an exec script onto a change to a denied path", command: "git rebase -x 'make check' main", deny: true},
		{name: "rebase with an exec script the guard refuses, for the script", command: "git rebase -x 'git tag v1' main", deny: true,
			want: []string{"Tags are published history"}, not: "sandbox denies"},
		{name: "rebase in a directory -C gives through $HOME, handed over spelled out", command: "git -C $HOME/work/task rebase main", deny: true, dir: h,
			want: []string{skill, "`! git -C " + top + " rebase main`"}},
		{name: "rebase with a word the guard cannot spell out, handed over without a line", command: `git -c user.name="$NAME" rebase main`, deny: true,
			want: []string{skill, "spelled out"}, not: "$NAME"},
		{name: "reset --hard to a change to a denied path", command: "git reset --hard main", deny: true},
		{name: "switch to a change to a denied path", command: "git switch main", deny: true},
		{name: "checkout --orphan from a change to a denied path", command: "git checkout --orphan fresh main", deny: true},
		{name: "merge of a change to a denied path", command: "git merge main", deny: true},
		{name: "merge of an unrelated history changing a denied path", command: "git merge --allow-unrelated-histories lone", deny: true},
		{name: "pull of a change to a denied path", command: "git pull", deny: true},
		{name: "pull dry run of a change to a denied path", command: "git pull --dry-run"},
		{name: "switch --orphan", command: "git switch --orphan fresh"},
		{name: "rebase onto a change to no denied path", command: "git rebase clean"},
		{name: "checkout of a change to no denied path", command: "git checkout clean"},
		{name: "rebase onto a target git cannot resolve", command: "git rebase nosuch"},
		{name: "reset --hard to a target git cannot resolve", command: "git reset --hard nosuch"},
		{name: "rebase --keep-base, from a merge base whose change to HEAD touches a denied path", command: "git rebase --keep-base kept", deny: true},
		{name: "rebase with an attached exec script the guard refuses, for the script", command: "git rebase -x'git tag v1' main", deny: true,
			want: []string{"Tags are published history"}, not: "sandbox denies"},
		{name: "rebase with an exec script attached in a bundle of short options, for the script", command: "git rebase -fx'git tag v1' main", deny: true,
			want: []string{"Tags are published history"}, not: "sandbox denies"},
		{name: "rebase with an exec script after a bundle ending in x, for the script", command: "git rebase -ix 'git tag v1' main", deny: true,
			want: []string{"Tags are published history"}, not: "sandbox denies"},
		{name: "rebase whose bundle gives x as a strategy option's value, handed over", command: "git rebase -Xx main", deny: true,
			want: []string{"sandbox denies"}},
		{name: "rebase with a backslash fish reads otherwise, handed over without a line", command: `git rebase -x 'echo a\\b' main`, deny: true,
			want: []string{skill, "spelled out"}, not: "`! git"},
		{name: "checkout --conflict with its value as a word, to a change to a denied path", command: "git checkout --conflict merge main", deny: true},
		{name: "switch --conflict with its value as a word, to a change to a denied path", command: "git switch --conflict merge main", deny: true},
		{name: "merge of a descendant deleting a denied path, unrelated histories allowed", command: "git merge --allow-unrelated-histories rel", deny: true},
		// A guard that went on diffing after the first head would name
		// the second's path too.
		{name: "merge of several heads, judged by the first that changes a denied path", command: "git merge main later", deny: true,
			not: ".claude/hooks/later"},
		{name: "pull of a named remote and branch changing a denied path", command: "git pull origin main", deny: true},
		// Its upstream changes a denied path; a guard that judged the
		// upstream would refuse.
		{name: "pull of a named remote and branch changing no denied path", command: "git pull origin clean"},
		{name: "rebase onto a word shaped like an option, never given to diff", command: "git rebase --onto=--output=x main"},
		{name: "rebase onto a separate word shaped like an option, never given to diff", command: "git rebase --onto --output=x main"},
		{name: "reset --hard to a word after -- shaped like an option, never given to diff", command: "git reset --hard -- --output=x"},
		{name: "status", command: "git status"},
		{name: "rebase continued", command: "git rebase --continue"},
		{name: "rebase onto a change to a denied path in Codex", command: "git rebase main", codex: true},
	} {
		t.Run(caseName(c.deny, c.name), func(t *testing.T) {
			t.Parallel()
			dir := c.dir
			if dir == "" {
				dir = top
			}
			event := map[string]any{"session_id": "s", "tool_name": "Bash", "cwd": dir,
				"tool_input": map[string]string{"command": c.command}}
			if c.codex {
				event["turn_id"] = "t"
			}
			data, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), &out, io.Discard)
			var decision struct {
				HookSpecificOutput struct{ PermissionDecision, PermissionDecisionReason string }
			}
			json.Unmarshal(out.Bytes(), &decision)
			reason := decision.HookSpecificOutput.PermissionDecisionReason
			if denied := decision.HookSpecificOutput.PermissionDecision == "deny"; denied != c.deny {
				t.Fatalf("%s: deny=%v, reason %q", c.command, denied, reason)
			}
			if !c.deny {
				return
			}
			want := c.want
			if want == nil {
				want = []string{skill, "`! git -C " + top + " " + strings.TrimPrefix(c.command, "git ") + "`"}
			}
			for _, w := range want {
				if !strings.Contains(reason, w) {
					t.Errorf("%s: reason %q does not say %q", c.command, reason, w)
				}
			}
			if c.not != "" && strings.Contains(reason, c.not) {
				t.Errorf("%s: reason %q says %q", c.command, reason, c.not)
			}
		})
	}
}
