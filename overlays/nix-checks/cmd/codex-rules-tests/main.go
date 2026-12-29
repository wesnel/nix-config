// Command codex-rules-tests checks that the codexRules activation installs
// Codex's prompt rules as a regular nix.rules, from a symlink, a regular
// file or none, the same when run again, beside the saved approvals it
// leaves alone, and changes nothing in a dry run; and, given the installed
// Codex, that Codex's own loader discovers the file and prompts over a
// saved allow:
//
//	codex-rules-tests -activation FILE [-codex CODEX]
//
// FILE holds the activation's text. All activation and Codex state stays in
// a temporary home. Without -codex it skips the native loader, saying so.
// The codex-rules flake check runs it without; to check the native loader,
// from the repository root:
//
//	nix eval --raw .#darwinConfigurations.ngrok.config.home-manager.users.wgn.home.activation.codexRules.data > /private/tmp/codex-rules-activation
//	nix shell .#nix-checks --command codex-rules-tests -activation /private/tmp/codex-rules-activation -codex "$(command -v codex)"
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	activation := flag.String("activation", "", "a file holding the codexRules activation's text")
	codex := flag.String("codex", "", "the installed Codex executable, to check its native rule loader")
	flag.Parse()
	if *activation == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-rules-tests -activation FILE [-codex CODEX]")
		os.Exit(2)
	}
	c := &check.Checker{}
	t := newTests(c, *activation)
	t.install()
	fmt.Println("PASS: activation installs repeatable regular Codex prompt rules")
	if *codex == "" {
		c.Exit("SKIP native loader: pass the installed Codex executable as -codex")
	}
	t.native(*codex)
	c.Exit("PASS: native Codex discovers installed rules and prompts over saved allow")
}

type tests struct {
	c          *check.Checker
	activation string
	root       string
	target     string
	generated  string
	saved      string
	savedText  string
	env        []string
}

func newTests(c *check.Checker, activation string) *tests {
	root := c.TempDir("", "codex-rules-test-")
	home := filepath.Join(root, "home")
	codexHome := filepath.Join(home, ".codex")
	rules := filepath.Join(codexHome, "rules")
	c.Must(os.MkdirAll(rules, 0o755), "making the rules directory")
	t := &tests{
		c:          c,
		activation: activation,
		root:       root,
		target:     filepath.Join(rules, "nix.rules"),
		generated:  filepath.Join(root, "old.rules"),
		saved:      filepath.Join(rules, "default.rules"),
		savedText:  "prefix_rule(pattern=[\"agent-plan\"], decision=\"allow\")\n",
		env: []string{
			"HOME=" + home,
			"CODEX_HOME=" + codexHome,
			"TMPDIR=" + root,
			"PATH=" + os.Getenv("PATH"),
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
			"XDG_STATE_HOME=" + filepath.Join(home, ".state"),
		},
	}
	c.WriteFile(t.generated, "prefix_rule(pattern=[\"old-command\"], decision=\"prompt\")\n", 0o644)
	c.WriteFile(t.saved, t.savedText, 0o644)
	return t
}

func (t *tests) activate(env []string) {
	cmd := exec.Command("bash", t.activation)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	t.c.Must(cmd.Run(), "running the activation")
}

// install runs the activation over a nix.rules that is a symlink, a
// regular file and none.
func (t *tests) install() {
	c := t.c
	for _, state := range []string{"symlink", "regular", "absent"} {
		if _, err := os.Stat(t.target); err == nil {
			c.Must(os.Rename(t.target, filepath.Join(t.root, "previous-"+state)), "moving the previous nix.rules")
		}
		switch state {
		case "symlink":
			c.Must(os.Symlink(t.generated, t.target), "linking nix.rules")
		case "regular":
			c.WriteFile(t.target, c.ReadFile(t.generated), 0o644)
		}
		t.activate(append(slices.Clone(t.env), "DRY_RUN=1"))
		_, err := os.Stat(t.target)
		if exists := err == nil; exists != (state != "absent") {
			c.Fatalf("a dry run over a %s nix.rules left it existing: %v", state, exists)
		}
		if state != "absent" {
			if c.ReadFile(t.target) != c.ReadFile(t.generated) {
				c.Fatalf("a dry run changed a %s nix.rules", state)
			}
			info, err := os.Lstat(t.target)
			c.Must(err, "reading nix.rules")
			if symlink := info.Mode()&os.ModeSymlink != 0; symlink != (state == "symlink") {
				c.Fatalf("a dry run over a %s nix.rules left it a symlink: %v", state, symlink)
			}
		}
		for range 2 {
			t.activate(t.env)
			t.installed(state)
		}
	}
}

// wantPromptRules returns, sorted, the rules that make Codex ask before a
// shell command: the commands an approved run completes outside its
// sandbox, and no command that agent-ops mcp's tools run instead.
func wantPromptRules() []string {
	rules := []string{
		`prefix_rule(pattern=["codex","queue"], decision="prompt")`,
		`prefix_rule(pattern=["git","task-worktree"], decision="prompt")`,
		`prefix_rule(pattern=["git-task-worktree"], decision="prompt")`,
	}
	for _, write := range []string{
		"after", "ask", "brag", "carry", "decide", "digest", "edit", "followup", "link", "log", "new", "own",
		"part", "pickup", "postpone", "reference", "section", "set", "sign-id", "sign-result", "step", "unfile",
		"visual", "withdraw",
	} {
		rules = append(rules, `prefix_rule(pattern=["agent-plan","`+write+`"], decision="prompt")`)
	}
	slices.Sort(rules)
	return rules
}

// installed checks the nix.rules the activation installed over one that
// was state.
func (t *tests) installed(state string) {
	c := t.c
	info, err := os.Lstat(t.target)
	if err != nil || !info.Mode().IsRegular() {
		c.Fatalf("over a %s nix.rules: Codex skips symlinked rule files; activation must install a regular nix.rules", state)
	}
	text := c.ReadFile(t.target)
	var promptRules, mirrorRules []string
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.Contains(line, `pattern=["plan-dash"`):
			mirrorRules = append(mirrorRules, line)
		case strings.HasSuffix(line, `decision="prompt")`):
			promptRules = append(promptRules, line)
		}
	}
	slices.Sort(promptRules)
	if !slices.Equal(promptRules, wantPromptRules()) {
		c.Fatalf("over a %s nix.rules: nix.rules must prompt for a task worktree, codex queue and each agent-plan write, and nothing else: %q",
			state, promptRules)
	}
	slices.Sort(mirrorRules)
	want := []string{
		`prefix_rule(pattern=["plan-dash","claim"], decision="allow")`,
		`prefix_rule(pattern=["plan-dash","release"], decision="allow")`,
		`prefix_rule(pattern=["plan-dash","snapshot"], decision="allow")`,
	}
	if !slices.Equal(mirrorRules, want) {
		c.Fatalf("over a %s nix.rules: only snapshot, claim and release may bypass the command sandbox: %q", state, mirrorRules)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		c.Fatalf("over a %s nix.rules: nix.rules has mode %o, not 600", state, mode)
	}
	if c.ReadFile(t.saved) != t.savedText {
		c.Fatalf("over a %s nix.rules: activation changed saved approvals", state)
	}
	if !strings.HasPrefix(c.ReadFile(t.generated), `prefix_rule(pattern=["old-command"]`) {
		c.Fatalf("over a %s nix.rules: activation wrote through the old symlink to its target", state)
	}
}

// decision is what codex execpolicy check decides for command, nil where
// no rule matches it: its output has no decision, or a null one. Any
// string, the empty one included, is a decision.
func (t *tests) decision(codex string, command ...string) *string {
	args := append([]string{"execpolicy", "check", "--rules", t.saved, "--rules", t.target, "--"}, command...)
	cmd := exec.Command(codex, args...)
	cmd.Env = t.env
	out := t.c.Run(cmd)
	var result struct {
		Decision *string `json:"decision"`
	}
	t.c.Must(json.Unmarshal([]byte(out), &result), "reading codex execpolicy check's output "+out)
	return result.Decision
}

// describe is decision as a failure names it.
func describe(decision *string) string {
	if decision == nil {
		return "no decision"
	}
	return fmt.Sprintf("%q", *decision)
}

// native checks Codex's own rule loader against the installed rules.
func (t *tests) native(codex string) {
	c := t.c
	if got := t.decision(codex, "agent-plan", "log", "fixture.org", "--item", "S1", "--kind", "started"); got == nil || *got != "prompt" {
		c.Fatalf("codex decides %s for agent-plan log over a saved allow, not prompt", describe(got))
	}
	allow := "allow"
	for _, tc := range []struct {
		args []string
		// expected is nil where no rule may match.
		expected *string
	}{
		{[]string{"snapshot"}, &allow},
		{[]string{"snapshot", "--open"}, &allow},
		{[]string{"snapshot", "/fixture/plan.org"}, &allow},
		{[]string{"claim"}, &allow},
		{[]string{"release"}, &allow},
		{[]string{"record"}, nil},
		{[]string{"refresh"}, nil},
		{[]string{"remind"}, nil},
		{[]string{"snapshot-other"}, nil},
		{[]string{}, nil},
	} {
		got := t.decision(codex, append([]string{"plan-dash"}, tc.args...)...)
		if (got == nil) != (tc.expected == nil) || got != nil && *got != *tc.expected {
			c.Errorf("codex decides %s for plan-dash %v, not %s", describe(got), tc.args, describe(tc.expected))
		}
	}
	// A parse warning proves the real directory loader discovered this file.
	c.WriteFile(t.target, "prefix_rule(", 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, codex, "app-server")
	cmd.Dir = t.root
	cmd.Env = t.env
	cmd.Stdin = strings.NewReader(`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"rules-fixture","version":"1"}}}` + "\n" +
		`{"method":"initialized"}` + "\n" +
		`{"id":2,"method":"config/read","params":{}}` + "\n")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// Its exit status says nothing here: the warning is the evidence.
	err := cmd.Run()
	if ctx.Err() != nil {
		c.Fatalf("codex app-server did not exit within 15 seconds of its input ending")
	}
	if check.ExitCode(err) < 0 {
		c.Fatalf("running codex app-server: %v", err)
	}
	for line := range strings.Lines(stdout.String()) {
		var message struct {
			Method string `json:"method"`
			Params struct {
				Summary string `json:"summary"`
			} `json:"params"`
		}
		c.Must(json.Unmarshal([]byte(line), &message), "reading codex app-server's message "+line)
		if message.Method == "configWarning" && strings.Contains(message.Params.Summary, "Error parsing rules") {
			return
		}
	}
	c.Fatalf("codex app-server gave no configWarning for the broken nix.rules:\n%s", stdout.String())
}
