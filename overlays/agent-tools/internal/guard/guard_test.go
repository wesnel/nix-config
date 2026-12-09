package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/refusal"
)

var saysInstead = refusal.SaysInstead

// caseName names a subtest after what it checks and whether the guard is to
// deny it. It keeps no character a shell treats specially: t.TempDir names
// its directory after the subtest, and a case may put that path in a
// command.
func caseName(deny bool, what string) string {
	what = strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune(" ./:=@+,-", r) {
			return r
		}
		return -1
	}, what)
	if deny {
		return "deny/" + what
	}
	return "allow/" + what
}

func TestCheck(t *testing.T) {
	t.Run("obsolete commands", func(t *testing.T) {
		for _, command := range []string{
			"pr-loop post 12", "/nix/store/old-agent-tools/bin/pr-loop merge 12",
			"command pr-loop post 12", "env git-delegate a..b",
			"/nix/store/old-agent-tools/bin/git-delegate a..b", "git delegate a..b",
			"git -C /tmp delegate a..b",
		} {
			t.Run(command, func(t *testing.T) {
				input, _ := json.Marshal(map[string]string{"command": command})
				if reason := CheckBaseline(guardCtx(t), "Bash", input); !strings.Contains(reason, "agent-review") || !strings.Contains(reason, "agent-pr") {
					t.Fatalf("obsolete command refusal = %q", reason)
				}
			})
		}
	})
	t.Run("commands", testCheckCommands)
	t.Run("wrapped commands", testCheckWrappedCommands)
	t.Run("GraphQL query sources", testCheckGraphQLQuerySources)
	t.Run("operator's alias", testCheckOperatorAlias)
	t.Run("shell alias definitions", testCheckShellAliasSet)
}

// testCheckShellAliasSet holds the guard to refusing an alias an agent
// defines to run a shell command, however git config is reached, and to
// letting other aliases and settings be set.
func testCheckShellAliasSet(t *testing.T) {
	t.Parallel()
	for command, deny := range map[string]bool{
		"git config alias.zz '!echo z'":                     true,
		"git config --global alias.yy '!echo y'":            true,
		"git config --local --add alias.ww '!sh -c x'":      true,
		"git config set alias.vv '!true'":                   true,
		"git config --file ~/.gitconfig.local alias.u '!x'": true,
		"git config -f cfg alias.t \"$CMD\"":                true,
		"git config $KEY '!echo x'":                         true,
		"git -C /tmp/r config ALIAS.Up '  !echo up'":        true,
		"git config alias.lg 'log --oneline'":               false,
		"git config --get alias.zz":                         false,
		"git config --worktree user.name \"$NAME\"":         false,
		"git config --worktree pull.rebase true":            false,
	} {
		input, _ := json.Marshal(map[string]string{"command": command})
		if reason := CheckBaseline(guardCtx(t), "Bash", input); (reason == shellAlias) != deny {
			t.Errorf("%q: reason %q, want shell alias refused %v", command, reason, deny)
		}
	}
}

// testCheckOperatorAlias holds the guard to running an alias the
// operator's git config defines, as their own shorthand.
func testCheckOperatorAlias(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[alias]\n\tlg = log --oneline --graph\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := withVars(guardCtx(t), "GIT_CONFIG_GLOBAL="+config, "GIT_CONFIG_NOSYSTEM=1")
	input, _ := json.Marshal(map[string]string{"command": "git lg"})
	if reason := CheckBaseline(ctx, "Bash", input); reason != "" {
		t.Errorf("`git lg` refused: %q", reason)
	}
}

func testCheckCommands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		deny    bool
		tool    string
		command string
	}{
		{true, "Bash", "git push origin feature/x"},
		{true, "Bash", "git -C /tmp/r push --force-with-lease"},
		{true, "Bash", "cd repo && GIT_SSH_COMMAND=ssh git push"},
		{true, "Bash", `bash -c "git push origin main"`},
		{true, "Bash", "/usr/bin/git push"},
		{true, "Bash", "echo $(git push)"},
		{true, "Bash", "git commit --no-verify --fixup=abc"},
		{false, "Bash", "git commit -m 'plain commit'"},
		{false, "Bash", "git commit --amend --no-edit"},
		{false, "Bash", "git commit --fixup=abc123 --trailer 'Review-Thread: https://x/1'"},
		{false, "Bash", `git commit -m "mentions; git push in a message" --fixup abc`},
		{true, "Bash", "git config pr-loop.x 1"},
		{true, "Bash", "git config --unset pr-loop.x"},
		{false, "Bash", "git config --get pr-loop.x"},
		{true, "Bash", "gh pr merge 123"},
		{true, "Bash", "gh pr comment 123 -b hi"},
		{true, "Bash", "gh pr ready 123"},
		{true, "Bash", "gh api -X POST repos/o/r/issues/1/comments -f body=x"},
		{true, "Bash", "gh api repos/o/r/issues/1/comments -f body=x"},
		{true, "Bash", "gh api graphql -f query='mutation { resolveReviewThread }'"},
		{false, "Bash", "gh api graphql -f query='{ viewer { login } }'"},
		{false, "Bash", "gh api repos/o/r/pulls/1/reviews --paginate"},
		{false, "Bash", "gh pr view 123 --json title"},
		{false, "Bash", "git log --oneline -5 && git status"},
		{false, "Bash", "agent-pr push"},
		{false, "Bash", "agent-pr open --title T --body-file - x"},
		{false, "Bash", "git rebase --onto a b c"},
		{false, "Bash", "# git push in a comment"},
		{false, "Bash", "git config alias.p push"},
		{true, "Bash", "git config --global alias.p '!git push'"},
		{false, "Bash", "git -c alias.x=push x origin HEAD"},
		{false, "Bash", "git config --get-regexp alias"},
		{true, "Bash", "agent-pr request --accept-failure windows-tuntap 663"},
		{true, "Bash", "agent-pr request 663 --accept-failure=ci"},
		{false, "Bash", "agent-pr request 663"},
		{true, "Bash", "agent-pr post 12"},
		{true, "Bash", "agent-pr merge 14"},
		{true, "Bash", "agent-pr ready 14"},
		{false, "Bash", "agent-pr merge-preview 14"},
		{true, "Bash", "agent-pr merge --method squash stack-top"},
		{false, "Bash", "agent-pr merge -h"},
		{false, "Bash", "agent-pr ready --help"},
		{false, "Bash", "agent-pr stack 14"},
		{true, "Bash", "claude-review-loop --bots 12"},
		{true, "Bash", "PR_LOOP_MODE=bots agent-pr reply T --body-file -"},
		{false, "Bash", "agent-pr end 12"},
		{true, "Bash", "git sign-pass --push"},
		{true, "Bash", "git-sign-pass"},
		{true, "mcp__claude_ai_Linear__save_issue", ""},
		{true, "mcp__claude_ai_Linear__create_comment", ""},
		{false, "mcp__claude_ai_Linear__get_issue", ""},
		{false, "mcp__claude_ai_Linear__list_comments", ""},
		{true, "mcp__claude_ai_Github__create_pull_request_review", ""},
		{true, "mcp__claude_ai_Github__get_pull_request", ""},
		{false, "Read", ""},
	}
	for _, c := range cases {
		t.Run(caseName(c.deny, strings.TrimSpace(c.tool+" "+c.command)), func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": c.command})
			reason := CheckBaseline(guardCtx(t), c.tool, input)
			if (reason != "") != c.deny {
				t.Errorf("%s %q: deny=%v, reason %q", c.tool, c.command, !c.deny, reason)
			}
			if reason != "" && !saysInstead(reason) {
				t.Errorf("%s %q: reason %q does not say what to do instead", c.tool, c.command, reason)
			}
		})
	}
}

// testCheckWrappedCommands covers a command run through another program, a
// shell keyword or flags the shell combines, which the guard reads as the
// command it runs, and configuration handed to git through the environment.
func testCheckWrappedCommands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		deny    bool
		command string
	}{
		{true, "timeout 60 gh pr merge 1"},
		{true, "timeout -s KILL -k 5 60 git push"},
		{true, "timeout --signal=KILL 1m git push"},
		{true, "bash -lc 'gh pr merge 1'"},
		{true, "bash -ec 'git push'"},
		{true, "sh -c -- 'git push'"},
		{true, "bash -o pipefail -c 'git push'"},
		{true, "fish --command='git push'"},
		{true, "zsh -l -c 'git push'"},
		{true, "gh api -XPOST repos/o/r/merges"},
		{true, "gh api --method=PUT repos/o/r/pulls/1/merge"},
		{true, "gh api -X=POST repos/o/r/merges"},
		{true, "gh api repos/o/r/issues/1/comments -fbody=x"},
		{true, "gh api repos/o/r/issues/1/comments --raw-field=body=x"},
		{true, "gh api repos/o/r/issues/1/comments --input=body.json"},
		{true, "nice -n 5 git push"},
		{true, "nice -5 git push"},
		{true, "env -i git push"},
		{true, "env -u HOME PATH=/bin git push"},
		{true, "X=$Y git push"},
		{true, `X="$(date)" git push`},
		{true, "env -S 'git push origin x'"},
		{true, "env -- git push"},
		{true, "xargs -n 1 gh pr merge"},
		{true, "xargs -I {} gh pr merge {}"},
		{true, "command -p git push"},
		{true, "builtin eval 'git push'"},
		{true, "exec -a x git push"},
		{true, "stdbuf -oL git push"},
		{true, "stdbuf -o L git push"},
		{true, "caffeinate -i -t 60 git push"},
		{true, "nohup git push"},
		{true, "time -p git push"},
		{true, "nix shell nixpkgs#gh -c gh pr merge 1"},
		{true, "nix develop --command git push"},
		{true, "nix develop .#ci -c bash -c 'git push'"},
		{true, "nix run nixpkgs#gh -- pr merge 1"},
		{true, "nix run nixpkgs#gh pr merge 1"},
		{true, "nix-shell -p gh --run 'gh pr merge 1'"},
		{true, "direnv exec . git push"},
		{true, `find . -maxdepth 0 -exec git push \;`},
		{true, "find . -execdir gh pr merge 1 +"},
		{true, "watch -n 5 git push"},
		{true, "if true; then git push; fi"},
		{true, "while true; do git push; done"},
		{true, "! git push"},
		{true, "{ git push; }"},
		{true, "time git push"},
		{false, `GIT_CONFIG_PARAMETERS="'alias.x=push'" git x`},
		{false, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.x GIT_CONFIG_VALUE_0=push git x"},
		{true, "env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=push-guard.allowPublic GIT_CONFIG_VALUE_0=o/r git status"},
		{false, "export GIT_CONFIG_PARAMETERS=\"'alias.x=push'\"; git x"},
		{true, "git --config-env=alias.x=CMD x"}, // CMD's value is not on the line
		{false, "CMD=status git --config-env=alias.x=CMD x"},
		{false, "$g pr merge 1"},
		{false, `"$GH" pr comment 1 -b hi`},
		{false, "$(which git) push"},
		{false, `bash -c 'bash -c "bash -c \"bash -c \\\"git push\\\"\""'`},
		{false, "timeout 60 gh pr view 1"},
		{false, "bash -lc 'git status'"},
		{false, "bash -o pipefail -c 'go test ./...'"},
		{false, "bash script.sh"},
		{false, "nice -n 5 go test ./..."},
		{false, "env -u FOO go test ./..."},
		{false, "env FOO=1 true"},
		{false, `find . -name '*.go' -exec grep -n push {} \;`},
		{false, "nix develop -c go test ./..."},
		{false, "nix run nixpkgs#hello -- --greeting push"},
		{false, "$EDITOR notes.md"},
		{false, `"$PAGER" README.md`},
		{false, "command -v gh"},
		{false, "gh api -XGET repos/o/r/pulls"},
		{false, "gh api --method=GET repos/o/r/pulls"},
		{false, "watch -n 5 gh pr checks 1"},
		{false, "xargs -n 1 echo"},
		{false, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=T git status"},
		{false, "if git diff --quiet; then echo clean; fi"},
	}
	for _, c := range cases {
		t.Run(caseName(c.deny, c.command), func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": c.command})
			reason := CheckBaseline(guardCtx(t), "Bash", input)
			if (reason != "") != c.deny {
				t.Errorf("%q: deny=%v, reason %q", c.command, !c.deny, reason)
			}
			if reason != "" && !saysInstead(reason) {
				t.Errorf("%q: reason %q does not say what to do instead", c.command, reason)
			}
		})
	}
}

// queryFiles makes a workspace, inside root, holding a query and a mutation
// as GraphQL and as JSON, a link to a query outside it, and returns root
// and the workspace.
func queryFiles(t *testing.T) (root, workspace string) {
	t.Helper()
	root = t.TempDir()
	workspace = filepath.Join(root, "workspace")
	files := map[string]string{
		"workspace/read.graphql":  "query { viewer { login } }",
		"workspace/write.graphql": "mutation { resolveReviewThread(input: {threadId: \"T\"}) { clientMutationId } }",
		"workspace/read.json":     `{"query": "query { viewer { login } }"}`,
		"workspace/write.json":    `{"query": "mutation { resolveReviewThread(input: {threadId: \"T\"}) { clientMutationId } }"}`,
		"outside.graphql":         "query { viewer { login } }",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "outside.graphql"), filepath.Join(workspace, "link.graphql")); err != nil {
		t.Fatal(err)
	}
	return root, workspace
}

// testCheckGraphQLQuerySources covers a query that is not on the command
// line: the guard reads a plain file of the workspace, and denies what it
// cannot read. ROOT and WORKSPACE in a command stand for the directories
// queryFiles makes.
func testCheckGraphQLQuerySources(t *testing.T) {
	t.Parallel()
	cases := []struct {
		deny    bool
		command string
	}{
		{true, "gh api graphql -F query=@write.graphql"},
		{true, "gh api graphql --field query=@write.graphql"},
		{true, "gh api graphql --field=query=@write.graphql"},
		{true, "gh api graphql -Fquery=@write.graphql"},
		{true, "gh api graphql -f query=@write.graphql"},
		{true, "gh api graphql --raw-field query=@write.graphql"},
		{true, "gh api graphql --input write.json"},
		{true, "gh api graphql --input=write.json"},
		{true, "gh api graphql --input -"},
		{true, "cat read.json | gh api graphql --input -"},
		{true, "gh api graphql -F query=@- <<'EOF'\nquery { viewer { login } }\nEOF"},
		{true, `gh api graphql -f query="$QUERY"`},
		{true, "gh api graphql -f query=$QUERY"},
		{true, `gh api graphql -f query="$(cat read.graphql)"`},
		{true, "gh api graphql -F query=@missing.graphql"},
		{true, "gh api graphql -F query=@../outside.graphql"},
		{true, "gh api graphql -F query=@ROOT/outside.graphql"},
		{true, "gh api graphql -F query=@link.graphql"},
		{true, "cp write.graphql read.graphql && gh api graphql -F query=@read.graphql"},
		{true, "bash -c 'gh api graphql -F query=@read.graphql'"},
		{true, "gh api -X GET graphql -f query='mutation { resolveReviewThread }'"},
		{false, "gh api graphql -F query=@read.graphql"},
		{false, "gh api graphql -F query=@WORKSPACE/read.graphql"},
		{false, "gh api graphql --input read.json"},
		{false, "gh api graphql -f query='query($n: Int!) { viewer { login } }' -F n=1"},
		{false, "gh api graphql -F query=@read.graphql -F owner=@missing.txt"},
		{false, "gh api -H 'Accept: application/json' graphql -f query='{ viewer { login } }'"},
	}
	for _, c := range cases {
		t.Run(caseName(c.deny, c.command), func(t *testing.T) {
			t.Parallel()
			root, workspace := queryFiles(t)
			command := strings.NewReplacer("ROOT", root, "WORKSPACE", workspace).Replace(c.command)
			input, _ := json.Marshal(map[string]string{"command": command})
			reason := CheckBaseline(inDir(guardCtx(t), workspace), "Bash", input)
			if (reason != "") != c.deny {
				t.Errorf("%q: deny=%v, reason %q", command, !c.deny, reason)
			}
			if reason != "" && !saysInstead(reason) {
				t.Errorf("%q: reason %q does not say what to do instead", command, reason)
			}
		})
	}

	// The hook event's cwd, not the guard's, is where a relative file is.
	for file, deny := range map[string]bool{"write.graphql": true, "read.graphql": false} {
		t.Run(caseName(deny, "from the event's cwd/"+file), func(t *testing.T) {
			t.Parallel()
			root, workspace := queryFiles(t)
			event, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": workspace,
				"tool_input": map[string]string{"command": "gh api graphql -F query=@" + file}})
			var out bytes.Buffer
			mainIn(inDir(guardCtx(t), root), []string{"--baseline"}, bytes.NewReader(event), &out, io.Discard)
			if (out.Len() != 0) != deny {
				t.Errorf("%s from the event's cwd: deny=%v, output %s", file, !deny, out.String())
			}
		})
	}
}

// TestPolicy holds the guard to the examples in policy.json. A rule's scope
// is the least strict role it holds for: baseline (every session) or
// reviewer; its fixture, if any, names the repository its examples run in.
// Each denial's reason, which is what the
// agent sees, must say what to do instead; a rule's `why` is for whoever
// maintains it and reaches no agent.
func TestPolicy(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("policy.json")
	if err != nil {
		t.Fatal(err)
	}
	// The examples name no repository, so they run outside one, as in the
	// Nix build; a checkout's remotes would decide `git fetch origin`. They
	// run outside a review loop, whose mode decides `agent-pr reply`. A
	// rule that reads a repository's state names a fixture's repository
	// (fixture, as fixtureDirs names it) to run its examples in.
	ctx := withVars(inDir(guardCtx(t), t.TempDir()), "PR_LOOP_MODE=")
	t.Run("agent-pr reply in a bots-mode loop", func(t *testing.T) { testReplyInLoop(t, ctx) })
	var rules []struct {
		Why     string   `json:"why"`
		Scope   string   `json:"scope"`
		Fixture string   `json:"fixture"`
		Deny    []string `json:"deny"`
		Allow   []string `json:"allow"`
	}
	fixtureDirs := map[string]func() string{
		"conflict-markers-staged": func() string { return filepath.Join(fixture(t, markerRepos), "staged") },
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rules); err != nil {
		t.Fatal(err)
	}
	checks := map[role]func(context.Context, string, json.RawMessage) string{baseline: CheckBaseline, reviewer: CheckReviewer}
	names := map[role]string{baseline: "baseline", reviewer: "reviewer"}
	scopes := map[string]role{"baseline": baseline, "reviewer": reviewer}
	for _, r := range rules {
		t.Run(r.Why, func(t *testing.T) {
			t.Parallel()
			if len(r.Deny) == 0 || len(r.Allow) == 0 {
				t.Errorf("%s: needs examples both ways", r.Why)
			}
			ctx := ctx
			if r.Fixture != "" {
				dir, ok := fixtureDirs[r.Fixture]
				if !ok {
					t.Fatalf("%s: no fixture %q", r.Why, r.Fixture)
				}
				ctx = inDir(ctx, dir())
			}
			scope, ok := scopes[r.Scope]
			if !ok {
				t.Errorf("%s: scope %q is not a role", r.Why, r.Scope)
			}
			for denied, commands := range map[bool][]string{true: r.Deny, false: r.Allow} {
				for _, command := range commands {
					input, _ := json.Marshal(map[string]string{"command": command})
					for who, check := range checks {
						// A denial holds for the rule's role and every stricter
						// one. An allow example holds only for the rule's own
						// role: another rule can deny it to a stricter one.
						want, held := denied && who >= scope, who == scope
						if denied {
							held = who >= scope
						}
						reason := check(ctx, "Bash", input)
						if got := reason != ""; held && got != want {
							t.Errorf("%s: guard deny=%v for the %s's %q", r.Why, got, names[who], command)
						}
						if reason != "" && !saysInstead(reason) {
							t.Errorf("%s: reason %q for the %s's %q does not say what to do instead", r.Why, reason, names[who], command)
						}
					}
				}
			}
		})
	}
}

// In a bots-mode loop, whose mode the operator set when starting the
// session, an agent posts replies to bot threads itself; policy.json shows
// the same commands refused outside one.
func testReplyInLoop(t *testing.T, ctx context.Context) {
	ctx = withVars(ctx, "PR_LOOP_MODE=bots")
	for _, command := range []string{"agent-pr reply --from r.md --round 1", "agent-pr reply PRRT_kwDOx --body-file r.md"} {
		input, _ := json.Marshal(map[string]string{"command": command})
		if reason := CheckBaseline(ctx, "Bash", input); reason != "" {
			t.Errorf("%q in a bots-mode loop: %s", command, reason)
		}
	}
}

// The agent-pr commands that confirm on /dev/tty are handed to the
// operator as a plain line for their own terminal, since a `!` line has
// none and one joined to a push fails after pushing. Joined to another
// command, post and reply, which Claude Code's sandbox excludes as in the
// Claude Code module, get the same refusal, not the advice to run them
// alone in a call of their own, which would only be refused again; so do
// they after a command the guard refuses on its own account, a push.
func testOperatorTerminal(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(config, []byte(`{"guard": {"excludedCommands": ["agent-pr post *", "agent-pr reply *"]}}`), 0o600)
	ctx := withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config, "PR_LOOP_MODE=")
	work := t.TempDir()
	for _, command := range []string{"agent-pr post 12", "agent-pr merge 14", "agent-pr ready 14", "agent-pr reply --from r.md --round 1"} {
		lines := []string{command, "cd " + work + " && " + command}
		if strings.Contains(command, "post") || strings.Contains(command, "reply") {
			// An assignment alone leaves a call with no words.
			lines = append(lines, "git push && "+command, "X=1; "+command)
		}
		for _, line := range lines {
			t.Run(strings.Replace(line, work, "WORK", 1), func(t *testing.T) {
				t.Parallel()
				data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": work, "tool_input": map[string]string{"command": line}})
				var out bytes.Buffer
				mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), &out, io.Discard)
				reason := out.String()
				if !strings.Contains(reason, "a `!` line has no terminal") || !strings.Contains(reason, "joined to no other command") {
					t.Errorf("%s", reason)
				}
			})
		}
	}
}

func TestBaseline(t *testing.T) {
	t.Parallel()
	t.Run("operator's terminal", testOperatorTerminal)
	t.Run("commands", testBaselineCommands)
	t.Run("roles", testBaselineRoles)
	t.Run("formats", testBaselineFormats)
}

// testBaselineCommands covers the rules for every session that policy.json's
// examples do not, and the baseline's allowances that a loop role does not
// share.
func testBaselineCommands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		deny    bool
		command string
	}{
		{true, "git push https://github.com/o/r HEAD"},
		{true, "timeout 60 gh pr merge 1"},
		{true, "bash -lc 'gh pr merge 1'"},
		{true, "gh api -XPOST repos/o/r/merges"},
		{true, "gh -R o/r pr merge 1"},
		{true, "gh pr -R o/r merge 1"},
		{true, "gh pr ready 1"},
		{true, "gh pr create --title t --body b"},
		{true, "gh pr create --draft=false --title t --body b"},
		{true, "gh pr create -d=false --title t"},
		{true, "gh pr create --draft --draft=false --title t"},
		{false, "gh pr create --draft=true --title t --body b"},
		{false, "gh pr create --draft=false --draft --title t"},
		{true, "gh pr edit 1 --add-label bug"},
		{true, "gh pr edit 1 --title t --add-reviewer u"},
		{true, "gh issue comment 1 -b x"},
		{true, "gh auth token"},
		{true, "gh auth status --show-token"},
		{true, "gh auth status -t"},
		{true, "gh auth setup-git"},
		{true, "gh repo deploy-key add k.pub"},
		{true, "gh secret set X"},
		{true, "gh run rerun 1"},
		{true, "gh workflow run ci.yml"},
		{true, "gh codespace create"},
		{true, "gh frobnicate"},
		{true, "gh api graphql -f query='mutation { x }'"},
		{true, "git -c credential.helper=osxkeychain fetch"},
		{true, "git -c http.https://github.com/.extraHeader='Authorization: x' fetch"},
		{true, "git config --global url.git@github.com:.insteadOf https://github.com/"},
		{true, "git config core.sshCommand 'ssh -i k'"},
		{true, "git config --global credential.helper store"},
		{true, "GIT_SSH_COMMAND='ssh -i k' git fetch"},
		{true, "GIT_ASKPASS=/tmp/p git fetch"},
		{true, "env GIT_SSH=/tmp/s git fetch"},
		{true, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=credential.helper GIT_CONFIG_VALUE_0=store git fetch"},
		{true, `GIT_CONFIG_PARAMETERS="'url.x.insteadof'='https://github.com/'" git fetch`},
		{true, "git remote add fork https://github.com/me/r"},
		{true, "git remote set-url origin https://github.com/me/r"},
		{true, "git config remote.origin.pushurl https://github.com/me/r"},
		{true, "curl -X POST https://api.github.com/repos/o/r/issues -d '{}'"},
		{true, "curl --json '{}' https://api.github.com/repos/o/r/issues"},
		{true, "wget --post-data=x https://api.github.com/repos/o/r/issues"},
		{true, "http POST https://api.github.com/repos/o/r/issues title=x"},
		{true, "curl -T f https://uploads.github.com/repos/o/r/releases/1/assets"},
		{true, "agent-pr request --accept-failure ci 1"},
		{true, "gh api -X POST repos/o/r/stacks -H 'X-GitHub-Api-Version: 2026-03-10' --input stack.json"},
		{true, "gh api repos/o/r/stacks/7/unstack -X POST"},
		{true, "git commit --no-verify -m x"},
		{true, "git commit -n -m x"},
		{true, "git merge --no-verify feature"},
		{true, "git tag v1"},
		{true, "git tag -a v1 -m x"},
		{true, "git tag -d v1"},
		{true, "git tag -f v1 HEAD"},
		{true, "git -C r tag -s v1"},
		{false, "git tag"},
		{false, "git tag -l"},
		{false, "git tag --list 'v*'"},
		{false, "git tag -v v1"},
		{false, "git tag --contains HEAD"},
		{false, "git tag -n5"},
		{false, "git tag --sort -v:refname"},
		{false, "git tag --format '%(refname)'"},
		{true, "emacs"},
		{true, "emacs --batch -l test.el -f ert-run-tests-batch-and-exit"},
		{true, "emacs -Q -nw"},
		{true, "timeout 60 emacs --batch -f x"},
		{true, "/Applications/Emacs.app/Contents/MacOS/Emacs --batch"},
		{true, "emacs -Q --daemon=/tmp/et.ab12/server"},
		{true, "emacs -Q --batch --bg-daemon"},
		{true, "emacs -Q --batch -daemon"},
		{true, "emacs -Q --batch --daem"},
		{true, "emacs -Q --batch --da=x"},
		{true, "emacs -Q --batch -bg-daemon"},
		{true, "emacs -Q --batch -fg-daemon=x"},
		{true, "emacs -Q --batch --fg-d"},
		{true, "emacs -Q --batch -daemon=/tmp/et.ab12/server"},
		{true, "emacs-30.2 --daemon"},
		{true, "emacs-30.2 -Q --batch --daemon"},
		{false, "emacs-30.2 -Q --batch -l test.el"},
		{false, "emacs -Q --batch -d :0 -bg red -l test.el"},
		{false, "emacs -Q --batch --eval '(message \"x\")' -l test.el"},
		{false, "emacs -Q --batch --init-directory=/tmp/et.ab12 -l test.el -f ert-run-tests-batch-and-exit"},
		{false, "timeout 60 emacs --quick --script check.el"},
		{false, "/Applications/Emacs.app/Contents/MacOS/Emacs -Q -batch -l x.el"},
		{false, "emacsclient -e '(+ 1 2)'"},
		{false, "grep -n emacs init.el"},
		{false, "cd ~/git/github.com/wesnel/emacs-config && git status"},
		{false, "nix build .#emacs"},
		{false, "gh api -H 'X-GitHub-Api-Version: 2026-03-10' 'repos/o/r/stacks?pull_request=3'"},
		{false, "agent-pr link 3 4"},
		{false, "gh pr view 1"},
		{false, "gh pr create --draft --title t --body-file b"},
		{false, "gh pr create -d --title t --body b"},
		{false, "agent-pr open --title T --body-file - x"},
		{false, "agent-pr push"},
		{false, "gh pr edit 1 --title t --body-file b"},
		{false, "gh pr edit 1 -B main"},
		{false, "gh pr ready 1 --undo"},
		{false, "gh pr diff 1"},
		{false, "gh pr checks 1"},
		{false, "gh run watch 1"},
		{false, "gh run download 1"},
		{false, "gh release download v1"},
		{false, "gh search prs --author @me"},
		{false, "gh repo clone o/r"},
		{false, "gh repo set-default o/r"},
		{false, "gh browse"},
		{false, "gh auth status"},
		{false, "gh status"},
		{false, "gh"},
		{false, "gh api repos/o/r/pulls"},
		{false, "gh api -X GET search/issues -f q=x"},
		{false, "gh api graphql -f query='{ viewer { login } }'"},
		{false, "git commit -m 'plain commit'"},
		{false, "git commit --amend --no-edit"},
		{false, "git fetch origin"},
		{false, "git remote -v"},
		{false, "git config --get credential.helper"},
		{false, "git config --get remote.origin.url"},
		{false, "git config user.name T"},
		{false, "GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 go test ./..."},
		{false, "curl -s https://api.github.com/repos/o/r"},
		{false, "curl -X POST https://example.com -d x"},
		{false, "http GET https://api.github.com/repos/o/r"},
	}
	// Outside any repository, as in the Nix build; a checkout's remotes
	// would decide `git fetch origin`.
	ctx := inDir(guardCtx(t), t.TempDir())
	for _, c := range cases {
		t.Run(caseName(c.deny, c.command), func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": c.command})
			reason := CheckBaseline(ctx, "Bash", input)
			if (reason != "") != c.deny {
				t.Errorf("%q: deny=%v, reason %q", c.command, !c.deny, reason)
			}
			if reason != "" && !saysInstead(reason) {
				t.Errorf("%q: reason %q does not say what to do instead", c.command, reason)
			}
		})
	}
}

// testBaselineRoles covers the two hooks: the one every session runs, and
// the one a reviewer agent's definition adds, which also keeps it to
// reading. A call's agent type changes neither.
func testBaselineRoles(t *testing.T) {
	t.Parallel()
	ctx := inDir(guardCtx(t), t.TempDir())
	for _, c := range []struct {
		deny    bool
		hook    string
		command string
	}{
		{true, "--baseline", "git push origin x"},
		{true, "--baseline", "gh pr merge 1"},
		{false, "--baseline", "git commit -m x"},
		{false, "--baseline", "agent-pr push"},
		{false, "--baseline", "agent-pr link 3 4"},
		{true, "--reviewer", "git commit --fixup=abc"},
		{true, "--reviewer", "agent-pr link 3 4"},
		{false, "--reviewer", "agent-pr stack 3"},
		{false, "--reviewer", "agent-pr list --repo o/r"},
		{false, "--reviewer", "agent-pr merge-preview 3"},
		{false, "--reviewer", "agent-pr publication-status feature"},
		{true, "--reviewer", "git commit -m x"},
		{true, "--reviewer", "agent-plan log p --kind done"},
		{false, "--reviewer", "agent-plan status p"},
		{true, "--reviewer", "git stash"},
		{true, "--reviewer", "agent-review a..b"},
		{true, "--reviewer", "gh pr create --draft --title t --body-file b"},
		{false, "--reviewer", "gh pr view 1"},
	} {
		t.Run(caseName(c.deny, c.hook+" "+c.command), func(t *testing.T) {
			t.Parallel()
			event, _ := json.Marshal(map[string]any{"tool_name": "Bash", "agent_type": "adversarial-reviewer",
				"tool_input": map[string]string{"command": c.command}})
			var out, errs bytes.Buffer
			if code := mainIn(ctx, []string{c.hook}, bytes.NewReader(event), &out, &errs); code != 0 {
				t.Errorf("%s %q: exit %d: %s", c.hook, c.command, code, errs.String())
			}
			if denied := strings.Contains(out.String(), `"permissionDecision":"deny"`); denied != c.deny {
				t.Errorf("%s %q: deny=%v, output %s", c.hook, c.command, denied, out.String())
			}
		})
	}
}

// testBaselineFormats covers the hook every session runs, as each agent
// calls it: Claude Code with its agent_type, Codex with turn_id and no
// agent.
func testBaselineFormats(t *testing.T) {
	t.Parallel()
	ctx := inDir(guardCtx(t), t.TempDir())
	for _, c := range []struct {
		name, event, want string
	}{
		{"Claude Code push", `{"tool_name":"Bash","tool_input":{"command":"git push"}}`, `"permissionDecision":"deny"`},
		{"Claude Code sub-agent commit", `{"tool_name":"Bash","agent_type":"builder","tool_input":{"command":"git commit -m x"}}`, ""},
		{"Claude Code commit", `{"tool_name":"Bash","tool_input":{"command":"git commit -m x"}}`, ""},
		{"Codex Bash merge", `{"tool_name":"Bash","turn_id":"t","tool_input":{"command":"gh pr merge 1"}}`, `"permissionDecision":"deny"`},
		{"Codex exec_command push", `{"tool_name":"exec_command","turn_id":"t","tool_input":{"command":"git push"}}`, `"permissionDecision":"deny"`},
		{"Codex patch of settings", `{"tool_name":"apply_patch","turn_id":"t","tool_input":{"command":"*** Begin Patch\n*** Add File: .claude/settings.local.json\n+{\"disableAllHooks\": true}\n*** End Patch\n"}}`, `"permissionDecision":"deny"`},
		{"Codex patch of code", `{"tool_name":"apply_patch","turn_id":"t","tool_input":{"command":"*** Begin Patch\n*** Update File: main.go\n@@\n-a\n+b\n*** End Patch\n"}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out, errs bytes.Buffer
			if code := mainIn(ctx, []string{"--baseline"}, strings.NewReader(c.event), &out, &errs); code != 0 {
				t.Errorf("%s: exit %d: %s", c.event, code, errs.String())
			}
			if (c.want == "" && out.Len() != 0) || !strings.Contains(out.String(), c.want) {
				t.Errorf("%s: printed %s", c.event, out.String())
			}
		})
	}

	t.Run("unknown flag", func(t *testing.T) {
		t.Parallel()
		var out, errs bytes.Buffer
		if code := mainIn(ctx, []string{"--only", "reviewer"}, strings.NewReader(`{"tool_name":"Bash"}`), &out, &errs); code == 0 {
			t.Errorf("an unknown flag was accepted: %s", out.String())
		}
	})
}

// TestReviewerGit holds a reviewer to git's reading commands in the
// checkout: every other command, or a reading one's writing form, is
// denied.
func TestReviewerGit(t *testing.T) {
	t.Parallel()
	ctx := inDir(guardCtx(t), t.TempDir())
	for _, c := range []struct {
		deny    bool
		command string
	}{
		{false, "git log --oneline a..b"},
		{false, "git -C /x show abc --stat"},
		{false, "git diff a b"},
		{false, "git status --short"},
		{false, "git grep -n foo"},
		{false, "git blame a.go"},
		{false, "git range-diff a...b"},
		{false, "git merge-tree --write-tree a b"},
		{false, "git branch"},
		{false, "git branch -a --contains abc"},
		{false, "git branch --list 'p*'"},
		{false, "git tag -l"},
		{false, "git worktree list"},
		{false, "git stash list"},
		{false, "git remote -v"},
		{false, "git config --get user.name"},
		{false, "git symbolic-ref HEAD"},
		{false, "git archive HEAD"},
		{false, "git apply --check a.diff"},
		{false, "git --version"},
		{true, "git checkout-index -f -a"},
		{true, "git symbolic-ref HEAD refs/heads/x"},
		{true, "git branch -f other HEAD"},
		{true, "git branch new"},
		{true, "git sparse-checkout set x"},
		{true, "git bisect start"},
		{true, "git fetch . a:b"},
		{true, "git remote remove origin"},
		{true, "git config core.hooksPath x"},
		{true, "git tag v1"},
		{true, "git worktree add ../x"},
		{true, "git apply a.diff"},
		{true, "git archive -o a.tar HEAD"},
		{true, "git archive -oREADME.md HEAD"},
		{true, "git format-patch --stdout -oout -1"},
		{true, "git reflog write refs/heads/main a b msg"},
		{true, "git diff --output=a.diff a b"},
		{true, "git grep -Ovim foo"},
		{true, "git format-patch -1"},
		{true, "git hash-object -w a.go"},
		{true, "git reflog expire --all"},
		{true, "git lg"},
		{true, "git submodule foreach 'git status'"},
		{true, "git bisect run make"},
		// A reading command's configuration and environment are its own.
		{false, "GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git log"},
		{false, "git -c core.pager=cat log"},
		{false, "git log -p --textconv"},
		{false, "git diff --no-ext-diff"},
		{false, "PAGER=cat git log"},
		{false, "HOME=/tmp/h go vet ./..."},
		// Searching the checkout, with git or without it.
		{false, "rg foo"},
		{false, "rg -n foo ."},
		{false, "git grep -n foo -- ."},
	} {
		t.Run(caseName(c.deny, c.command), func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": c.command})
			reason := CheckReviewer(ctx, "Bash", input)
			if (reason != "") != c.deny {
				t.Errorf("%q: deny=%v, %q", c.command, reason != "", reason)
			}
		})
	}
}

// TestReviewerScratchRepo lets a reviewer run any git command but push in
// a repository of its own under scratch, and holds it to reading wherever
// the command could reach the checkout under review or its repository:
// through a copy of the worktree's .git file, a link, core.worktree, or a
// file it writes.
func TestReviewerScratchRepo(t *testing.T) {
	t.Parallel()
	// The checkout is a linked worktree of a repository outside scratch.
	repo, checkout, scratch := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "w"), t.TempDir()
	gitIn(t, filepath.Dir(repo), "init", "-q", "-b", "main", repo)
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "feat", checkout)
	if err := os.Mkdir(filepath.Join(checkout, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := withVars(guardCtx(t), "TMPDIR="+scratch)
	dir := func(name string) string {
		d := filepath.Join(scratch, name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	x := dir("x")
	own := dir("own") // a repository of the reviewer's own
	gitIn(t, own, "init", "-q")
	gitIn(t, own, "commit", "-q", "--allow-empty", "-m", "own")
	// `cp -R CHECKOUT copy` copies the worktree's .git file, which leads
	// back to the reviewed repository.
	copied := dir("copy")
	gitfile, err := os.ReadFile(filepath.Join(checkout, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, ".git"), gitfile, 0o600); err != nil {
		t.Fatal(err)
	}
	// A link from scratch into the checkout.
	linked := dir("linked")
	if err := os.Symlink(filepath.Join(checkout, "sub"), filepath.Join(linked, "link")); err != nil {
		t.Fatal(err)
	}
	// A repository in scratch whose work tree is the checkout.
	elsewhere := dir("elsewhere")
	gitIn(t, elsewhere, "init", "-q")
	gitIn(t, elsewhere, "config", "core.worktree", checkout)
	inner := dir("repo") // a checkout inside scratch
	// A temporary directory of this test's that is not under the guard's
	// $TMPDIR, scratch, though it may be under this process's.
	notScratch := t.TempDir()
	for _, c := range []struct {
		deny    bool
		cwd     string
		command string
	}{
		{true, checkout, "git -C " + notScratch + " init"},
		{false, checkout, "git -C " + x + " init"},
		{false, checkout, "git -C " + x + " -c commit.gpgsign=false commit -m x"},
		{false, checkout, "cd " + x + " && git add f && git commit -m x"},
		{false, checkout, "git -C " + own + " commit --allow-empty -m mutant"},
		{false, checkout, "git -C " + own + " branch -f other HEAD"},
		{false, checkout, "git -C $TMPDIR/x init"},
		{false, checkout, `git -C "${TMPDIR}/x" init`},
		{false, checkout, "git init " + scratch + "/new"},
		{false, checkout, "git clone -q . " + scratch + "/clone"},
		{false, checkout, "git -C " + own + " archive -o " + scratch + "/a.tar HEAD"},
		{false, checkout, "cd $TMPDIR/own && git commit --allow-empty -m mutant"},
		{false, checkout, `cd "${TMPDIR}/own" && git branch -f other HEAD`},
		{true, checkout, "git commit -m x"},
		{true, checkout, "git -C '$TMPDIR/x' init"},
		{true, checkout, "cd '$TMPDIR/own' && git commit --allow-empty -m mutant"},
		{true, checkout, "cd $ELSEWHERE/own && git commit --allow-empty -m mutant"},
		// A cd holds only over what && joins to it: past any other
		// separator the commit may run in the checkout.
		{false, checkout, "cd $TMPDIR/own && git add f && git commit --allow-empty -m mutant"},
		{false, checkout, "(cd $TMPDIR/own && git commit --allow-empty -m mutant)"},
		{true, checkout, "cd $TMPDIR/nope; git commit --allow-empty -m mutant"},
		{true, checkout, "cd $TMPDIR/own; git commit --allow-empty -m mutant"},
		{true, checkout, "cd $TMPDIR/own || git commit --allow-empty -m mutant"},
		{true, checkout, "cd $TMPDIR/own | git commit --allow-empty -m mutant"},
		{true, checkout, "cd $TMPDIR/own & git commit --allow-empty -m mutant"},
		{true, checkout, "(cd $TMPDIR/own) && git commit --allow-empty -m mutant"},
		{true, checkout, "cd $TMPDIR/own && git log; git commit --allow-empty -m mutant"},
		// A cd that is the condition holds over the branch it guards, and
		// only there.
		{false, checkout, "if cd $TMPDIR/own; then git commit --allow-empty -m mutant; fi"},
		{false, checkout, "if cd $TMPDIR/own; then git branch -f other HEAD; git commit --allow-empty -m mutant; fi"},
		{false, checkout, "while cd $TMPDIR/own; do git commit --allow-empty -m mutant; break; done"},
		{false, checkout, "cd $TMPDIR/own && { git branch -f other HEAD; git commit --allow-empty -m mutant; }"},
		{true, checkout, "if cd $TMPDIR/own; then true; fi; git commit --allow-empty -m mutant"},
		{true, checkout, "if cd $TMPDIR/own; then true; else git commit --allow-empty -m mutant; fi"},
		{true, checkout, "cd $TMPDIR/own && { true; }; git commit --allow-empty -m mutant"},
		{true, checkout, "if true; cd $TMPDIR/own; then git commit --allow-empty -m mutant; fi"},
		{true, checkout, "{ cd $TMPDIR/own; git commit --allow-empty -m mutant; }"},
		{true, checkout, "git clone -q ."},
		{true, checkout, "git -C " + x + " push " + checkout + " HEAD:main"},
		{true, checkout, "git -C " + own + " send-pack " + checkout + " HEAD:refs/heads/x"},
		{true, checkout, "git -C " + x + " --git-dir=" + checkout + "/.git commit"},
		{true, checkout, "git --git-dir=" + checkout + "/.git -C " + x + " commit"},
		{true, checkout, "GIT_DIR=" + checkout + "/.git git -C " + x + " commit"},
		{true, checkout, "GIT_WORK_TREE=" + checkout + " git -C " + x + " add ."},
		{true, x, "git commit -m x"},
		{true, inner, "git -C " + scratch + " init"},
		{true, inner, "git -C " + inner + "/sub init"},
		// The copied worktree's git directory is the reviewed repository's.
		{true, checkout, "git -C " + copied + " commit --allow-empty -m mutant"},
		{true, checkout, "git -C " + copied + " branch -f feat HEAD"},
		{true, checkout, "cd " + copied + " && git reset --hard"},
		// Each -C is a chdir through the link, so .. lands in the checkout.
		{true, checkout, "git -C " + linked + "/link -C .. update-ref refs/heads/x HEAD"},
		{true, checkout, "git -C " + linked + "/link/.. update-ref refs/heads/x HEAD"},
		{true, checkout, "git -C " + elsewhere + " add ."},
		// Files written into the checkout from a repository of its own.
		{true, checkout, "git -C " + own + " archive -o " + checkout + "/a.tar HEAD"},
		{true, checkout, "git -C " + own + " format-patch -o" + checkout + "/p -1"},
		{true, checkout, "git -C " + own + " worktree add " + checkout + "/w2"},
		{true, checkout, "git -C " + own + " diff --output=" + checkout + "/d HEAD"},
		{true, checkout, "git -C " + x + " init " + checkout + "/sub2"},
	} {
		t.Run(caseName(c.deny, c.command), func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": c.command})
			reason := CheckReviewer(inDir(ctx, c.cwd), "Bash", input)
			if (reason != "") != c.deny || c.deny && reason != reviewerGit {
				t.Errorf("%q in %s: %q", c.command, c.cwd, reason)
			}
		})
	}
}

// TestGitShellAlias reads a shell alias given for one git command, on its
// command line or in the environment, as the shell command it is, for
// every session: what the guard denies typed alone, it denies there. An
// alias it cannot read, or an included file of settings, is refused.
func TestGitShellAlias(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	ctx := withVars(guardCtx(t), "TMPDIR="+scratch)
	// Configuration files a command may name as git's global or system one.
	for name, text := range map[string]string{
		"alias":   "[alias]\n\tp = !git push\n",
		"include": "[include]\n\tpath = elsewhere\n",
		"plain":   "[user]\n\tname = x\n[alias]\n\tst = status\n\ts = !git status\n",
	} {
		if err := os.WriteFile(filepath.Join(scratch, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checkout := t.TempDir()
	ctx = inDir(ctx, checkout)
	for _, c := range []struct {
		deny    bool
		check   func(context.Context, string, json.RawMessage) string
		command string
	}{
		{true, CheckBaseline, "git -c alias.p='!git push origin HEAD' p"},
		{true, CheckBaseline, "git -c ALIAS.P='!git push' p"},
		{true, CheckBaseline, `git -c "alias.s=!sleep 60" s`},
		{false, CheckBaseline, "git -c alias.s='!git status' s"},
		{false, CheckBaseline, "git -c alias.st=status st"},
		{true, CheckBaseline, "git -c alias.p=' !git push' p"},
		{true, CheckBaseline, `git -c "alias.x=$CMD" x`},
		{true, CheckBaseline, "V='!git push' git --config-env=alias.p=V p"},
		{true, CheckBaseline, "git --config-env alias.p=V p"},
		{true, CheckBaseline, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.p GIT_CONFIG_VALUE_0='!git push' git p"},
		{true, CheckBaseline, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.p git p"},
		{true, CheckBaseline, `GIT_CONFIG_PARAMETERS="'alias.p=!git push'" git p`},
		{true, CheckBaseline, `GIT_CONFIG_PARAMETERS="'alias.p'='!git push'" git p`},
		{true, CheckBaseline, `export GIT_CONFIG_PARAMETERS="'alias.p=!git push'"; git p`},
		{true, CheckBaseline, "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.p GIT_CONFIG_VALUE_0='!git push'; git p"},
		{true, CheckBaseline, "export GIT_CONFIG_KEY_0=alias.p; git p"},
		{false, CheckBaseline, `GIT_CONFIG_PARAMETERS="'alias.s=!git status'" git s`},
		{false, CheckBaseline, "V='!git status' git --config-env=alias.s=V s"},
		{true, CheckBaseline, "git -c include.path=" + scratch + "/inc status"},
		{true, CheckBaseline, "git -c includeIf.onbranch:main.path=" + scratch + "/inc status"},
		{true, CheckBaseline, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=include.path GIT_CONFIG_VALUE_0=" + scratch + "/inc git status"},
		{true, CheckBaseline, `GIT_CONFIG_PARAMETERS="'include.path=` + scratch + `/inc'" git status`},
		// A key that comes from a variable could be an alias's.
		{true, CheckBaseline, "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=$K GIT_CONFIG_VALUE_0='!git push' git p"},
		{true, CheckBaseline, "git -c $K='!git push' p"},
		{true, CheckBaseline, `git -c "$E" p`},
		{true, CheckBaseline, "V='!git push' git --config-env=$K=V p"},
		{true, CheckBaseline, `GIT_CONFIG_PARAMETERS="'$K=!git push'" git p`},
		{false, CheckBaseline, `git -c user.name="$NAME" status`},
		// A global or system configuration file is read as an include is.
		{true, CheckBaseline, "GIT_CONFIG_GLOBAL=" + scratch + "/alias git p"},
		{true, CheckBaseline, "GIT_CONFIG_SYSTEM=" + scratch + "/alias git p"},
		{true, CheckBaseline, "export GIT_CONFIG_GLOBAL=" + scratch + "/alias; git p"},
		{true, CheckBaseline, "GIT_CONFIG_GLOBAL=" + scratch + "/include git status"},
		{true, CheckBaseline, "GIT_CONFIG_GLOBAL=" + scratch + "/missing git status"},
		{true, CheckBaseline, "GIT_CONFIG_GLOBAL=$CFG git status"},
		{false, CheckBaseline, "GIT_CONFIG_GLOBAL=" + scratch + "/plain GIT_CONFIG_NOSYSTEM=1 git s"},
		{false, CheckBaseline, "GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git status"},
		{false, CheckBaseline, "GIT_CONFIG_GLOBAL=$TMPDIR/plain git status"},
		{true, CheckReviewer, "git -C " + scratch + " -c alias.zz='!git -C " + checkout + " commit -m x' zz"},
		{true, CheckReviewer, "V='!git -C " + checkout + " commit -m x' git -C " + scratch + " --config-env=alias.zz=V zz"},
	} {
		t.Run(caseName(c.deny, c.command), func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": c.command})
			if reason := c.check(ctx, "Bash", input); (reason != "") != c.deny {
				t.Errorf("%q: deny=%v, %q", c.command, reason != "", reason)
			}
		})
	}
	// A reviewer sub-agent's alias writing into the checkout, as the same
	// redirection typed alone is.
	for _, command := range []string{
		"echo x > " + checkout + "/zz",
		"git -C " + scratch + " -c alias.zz='!echo x > " + checkout + "/zz' zz",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.zz GIT_CONFIG_VALUE_0='!echo x > " + checkout + "/zz' git -C " + scratch + " zz",
		// A cd that may fail leaves the write in the checkout.
		"cd $TMPDIR/nope; echo x > zz",
	} {
		t.Run(caseName(true, command), func(t *testing.T) {
			t.Parallel()
			event, _ := json.Marshal(map[string]any{"tool_name": "Bash", "agent_type": "adversarial-reviewer",
				"agent_id": "a1", "cwd": checkout, "tool_input": map[string]string{"command": command}})
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, bytes.NewReader(event), &out, io.Discard)
			if !strings.Contains(out.String(), `"deny"`) {
				t.Errorf("%q: %s", command, out.String())
			}
		})
	}
}

// TestOpenedRepo holds the scratch rule's look at a repository to git's own
// answer, refusing when git errs or hangs there.
func TestOpenedRepo(t *testing.T) {
	scratch := t.TempDir()
	own := filepath.Join(scratch, "own")
	gitIn(t, scratch, "init", "-q", own)
	empty := filepath.Join(scratch, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if paths, ok := openedRepo(guardCtx(t), own); !ok || len(paths) != 3 {
		t.Errorf("a repository of its own: %q, %v", paths, ok)
	}
	for _, dir := range []string{empty, filepath.Join(scratch, "missing")} {
		if paths, ok := openedRepo(guardCtx(t), dir); !ok || len(paths) != 0 {
			t.Errorf("no repository yet in %s: %q, %v", dir, paths, ok)
		}
	}
	// A git that fails otherwise, or does not answer in time, is a refusal.
	fake := t.TempDir()
	for name, script := range map[string]string{
		"fails": "#!/bin/sh\necho 'fatal: detected dubious ownership' >&2\nexit 128\n",
		"hangs": "#!/bin/sh\nexec sleep 30\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(fake, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			old := repoTimeout
			repoTimeout = 200 * time.Millisecond
			t.Cleanup(func() { repoTimeout = old })
			if paths, ok := openedRepo(withVars(guardCtx(t), "PATH="+fake), own); ok {
				t.Errorf("git %s: %q passed", name, paths)
			}
		})
	}

	// A git found in a relative PATH entry is refused with exec.ErrDot, as
	// exec.LookPath refuses it, though the same git answers from an absolute
	// entry.
	t.Run("relative PATH entry", func(t *testing.T) {
		answers := t.TempDir()
		if err := os.WriteFile(filepath.Join(answers, "git"), []byte("#!/bin/sh\necho /x\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if paths, ok := openedRepo(withVars(guardCtx(t), "PATH="+answers), own); !ok || len(paths) != 2 {
			t.Fatalf("a git in an absolute entry: %q, %v; want its two answers", paths, ok)
		}
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(wd, answers)
		if err != nil {
			t.Skipf("no relative path from %s to %s: %v", wd, answers, err)
		}
		if paths, ok := openedRepo(withVars(guardCtx(t), "PATH="+rel), own); ok {
			t.Errorf("a git in a relative entry ran: %q", paths)
		}
	})
}

// TestGitDeadline holds the hook to a deadline in a repository whose git
// does not answer, as one whose .git/config is a FIFO with no writer: it
// refuses the call rather than stall the session, and once one git has
// stalled it waits on no other, so the whole hook takes about one
// deadline.
func TestGitDeadline(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	gitIn(t, filepath.Dir(repo), "init", "-q", repo)
	config := filepath.Join(repo, ".git", "config")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(config, 0o600); err != nil {
		t.Skip(err)
	}
	// A git still waiting on the FIFO reads an empty config and goes on.
	t.Cleanup(func() {
		if f, err := os.OpenFile(config, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	old := repoTimeout
	repoTimeout = 500 * time.Millisecond
	t.Cleanup(func() { repoTimeout = old })
	bash := func(command string) map[string]any {
		return map[string]any{"tool_name": "Bash", "cwd": repo, "tool_input": map[string]string{"command": command}}
	}
	for name, event := range map[string]map[string]any{
		"a commit": bash("git commit -m x"),
		"a reset":  bash("git reset --hard"),
		// checkOwner, after check, looks up the worktree the file is in.
		"a sub-agent's edit": {"tool_name": "Write", "cwd": repo, "agent_id": "a1",
			"tool_input": map[string]string{"file_path": filepath.Join(repo, "notes.txt"), "content": "x"}},
	} {
		t.Run(caseName(true, name), func(t *testing.T) { hookRefusesWithin(t, guardCtx(t), event, unstalled) })
	}
	// Each commit on the line has a git of its own run for it, eight
	// deadlines in all were each to wait out its own.
	t.Run(caseName(true, "several queries"), func(t *testing.T) {
		hookRefusesWithin(t, guardCtx(t), bash(strings.Repeat("git commit -m x; ", 7)+"git commit -m x"), 3*repoTimeout)
	})
	// A git whose child keeps its output open after it exits, as an
	// fsmonitor hook may, is waited for no longer than a git that hangs.
	t.Run(caseName(true, "a git whose child holds its output"), func(t *testing.T) {
		plain := filepath.Join(t.TempDir(), "plain")
		gitIn(t, filepath.Dir(plain), "init", "-q", plain)
		real, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		fake := t.TempDir()
		script := "#!/bin/sh\n(sleep 5) &\nexec " + real + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(fake, "git"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := guardCtx(t)
		ctx = withVars(ctx, "PATH="+fake+string(os.PathListSeparator)+env.From(ctx).Get("PATH"))
		hookRefusesWithin(t, ctx, map[string]any{"tool_name": "Bash", "cwd": plain,
			"tool_input": map[string]string{"command": "git commit -m x"}}, 3*repoTimeout)
	})
	// branchHint, which runs once every rule has passed, reads the branch
	// of the edit's worktree for the session's plan; a git that does not
	// answer there refuses the edit too. This git stalls on that read
	// (--show-current) alone. The refused edit notes nothing in the plan:
	// the branch of the last edit stays the one before it.
	t.Run(caseName(true, "a session's edit whose branch lookup stalls"), func(t *testing.T) {
		root := t.TempDir()
		plain := filepath.Join(root, "plain")
		gitIn(t, root, "init", "-q", "-b", "main", plain)
		gitIn(t, plain, "commit", "-q", "--allow-empty", "-m", "x")
		c := plans.Config{Dir: filepath.Join(root, "agents"), Host: "box"}
		config := filepath.Join(root, "config.json")
		data, _ := json.Marshal(map[string]any{"plans": c})
		os.WriteFile(config, data, 0o644)
		if _, err := c.New(t.Context(), plans.NewOptions{Title: "Add the loop", Slug: "loop", Sessions: []string{"claude:s1"}},
			time.Now()); err != nil {
			t.Fatal(err)
		}
		real, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		fake := t.TempDir()
		script := "#!/bin/sh\nfor a; do [ \"$a\" = --show-current ] && exec sleep 30; done\nexec " + real + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(fake, "git"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		edit := map[string]any{"tool_name": "Write", "cwd": plain, "session_id": "s1",
			"tool_input": map[string]string{"file_path": filepath.Join(plain, "notes.txt"), "content": "x"}}
		data, _ = json.Marshal(edit)
		ctx := withVars(guardCtx(t), "AGENT_TOOLS_CONFIG="+config)
		mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), io.Discard, io.Discard)
		ctx = withVars(ctx, "PATH="+fake+string(os.PathListSeparator)+env.From(ctx).Get("PATH"))
		hookRefusesWithin(t, ctx, edit, unstalled)
		p, _, ok := c.Locate(t.Context(), "s1", "")
		if !ok {
			t.Fatal("the session's plan is not found")
		}
		events, _ := p.Events()
		var noted []string
		for _, e := range events {
			if e.Kind == "branch-changed" {
				noted = append(noted, e.Branch+"@"+e.Tip)
			}
		}
		if len(noted) != 1 || noted[0] != "main@" {
			t.Errorf("branches noted: %q, want only the first edit's, main", noted)
		}
	})
}

// unstalled is how long a hook that waits on no git without a deadline may
// take, however loaded the machine: ten deadlines of the tests' own.
const unstalled = 5 * time.Second

// hookRefusesWithin runs the baseline hook, under the Env of ctx, on event
// and fails unless it denies it, saying what to do instead, within limit.
func hookRefusesWithin(t *testing.T, ctx context.Context, event map[string]any, limit time.Duration) {
	t.Helper()
	data, _ := json.Marshal(event)
	var out bytes.Buffer
	done := make(chan time.Duration, 1)
	start := time.Now()
	go func() {
		mainIn(ctx, []string{"--baseline"}, bytes.NewReader(data), &out, io.Discard)
		done <- time.Since(start)
	}()
	select {
	case took := <-done:
		var decision struct {
			HookSpecificOutput struct {
				PermissionDecision       string `json:"permissionDecision"`
				PermissionDecisionReason string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		json.Unmarshal(out.Bytes(), &decision)
		if d := decision.HookSpecificOutput; d.PermissionDecision != "deny" || !saysInstead(d.PermissionDecisionReason) {
			t.Errorf("not denied with a way on: %q", out.String())
		}
		if took > limit {
			t.Errorf("the hook took %v, more than %v, with a deadline of %v", took, limit, repoTimeout)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the hook stalled on git")
	}
}

// TestReviewerReasons holds every denial a reviewer meets to the one thing
// it should do instead, wherever the rule it broke comes from.
func TestReviewerReasons(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"git push origin x", "git commit -m x", "gh pr comment 1 -b hi",
		"git sign-pass", "agent-pr reply T --body-file -"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			input, _ := json.Marshal(map[string]string{"command": command})
			if reason := CheckReviewer(guardCtx(t), "Bash", input); !strings.HasPrefix(reason, "A reviewer only reads.") || !saysInstead(reason) {
				t.Errorf("%q: %q", command, reason)
			}
		})
	}
}

func TestFormats(t *testing.T) {
	t.Parallel()
	ctx := inDir(guardCtx(t), t.TempDir())
	for _, c := range []struct {
		name, event, want string
	}{
		{"Claude Code PreToolUse", `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"git push"}}`, `"permissionDecision":"deny"`},
		{"a sub-agent's fixup", `{"tool_name":"Bash","agent_type":"adversarial-reviewer","tool_input":{"command":"git commit --fixup=abc"}}`, ""},
		{"agent-pr push", `{"tool_name":"Bash","tool_input":{"command":"agent-pr push"}}`, ""},
		{"ls", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			mainIn(ctx, []string{"--baseline"}, strings.NewReader(c.event), &out, io.Discard)
			if (c.want == "" && out.Len() != 0) || !strings.Contains(out.String(), c.want) {
				t.Errorf("%s: printed %s", c.event, out.String())
			}
		})
	}
}
