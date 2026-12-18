package review

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	shared "github.com/wesnel/agent-tools/internal/availability"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/record"
	"github.com/wesnel/agent-tools/internal/redact"
	"github.com/wesnel/agent-tools/internal/repos"
)

// claudeMaxTurns bounds a headless reviewer's turns, so that a reviewer
// that never replies ends.
const claudeMaxTurns = 60

// delegateConfig is what the Claude Code module writes into agent-tools'
// config for the headless reviewers: the store paths of review-agents.json,
// their --agents file, and reviewer-settings.json, their only settings;
// wgn.home.claude.quotaStop, the quota stop's threshold in percent, or
// null where it is off; and, from the llm module, the commands a reviewer
// that runs the change's code may run with any arguments, and where agents
// go through an AI gateway, the provider Codex runs reach their model
// through.
type delegateConfig struct {
	Agents    string       `json:"agents"`
	Settings  string       `json:"settings"`
	Commands  []string     `json:"commands"`
	QuotaStop *int         `json:"quotaStop"`
	Codex     *codexConfig `json:"codex"`
}

// loadDelegateConfig reads the delegate settings of the config e names.
func loadDelegateConfig(e env.Env) (delegateConfig, error) {
	var config struct {
		Delegate delegateConfig `json:"delegate"`
	}
	data, err := os.ReadFile(repos.Path(e))
	if errors.Is(err, fs.ErrNotExist) {
		return config.Delegate, nil
	}
	if err != nil {
		return config.Delegate, err
	}
	err = json.Unmarshal(data, &config)
	return config.Delegate, err
}

// claudeMissing says why no Claude reviewer can run in e, or "".
func claudeMissing(e env.Env) string {
	if _, err := e.LookPath("claude"); err != nil {
		return "claude is not on PATH"
	}
	c, err := loadDelegateConfig(e)
	switch {
	case err != nil:
		return fmt.Sprintf("agent-tools' config %s cannot be read: %v", repos.Path(e), err)
	case c.Agents == "" || c.Settings == "":
		return fmt.Sprintf("agent-tools' config %s names no delegate.agents and delegate.settings, which the Claude Code "+
			"module writes", repos.Path(e))
	}
	return ""
}

// Claude is one headless Claude Code reviewer's run.
type Claude struct {
	availability *availability
	// Checkout is the worktree of TIP the reviewer reads, its working
	// directory.
	Checkout string
	// GitDir is the git directory Checkout's worktrees share, which a run
	// with RunsCode may not write: its refs and config are the operator's.
	GitDir string
	// Agent is its agent in review-agents.json.
	Agent   string
	Prompt  string
	Schema  []byte
	Timeout time.Duration
	// Log receives Claude Code's stderr.
	Log io.Writer
	// RunsCode lets the agent run the change's code and edit its checkout
	// to try to break it, with Commands, the clone's reviewer commands,
	// beside the delegate config's.
	RunsCode bool
	Commands []string
}

// ClaudeRun runs c's agent headless and returns its reply's JSON, from the
// first of: the structured output --json-schema asks for, the last fenced
// json block of its result, and the last JSON object in that result. The
// reply comes back beside an error too, wherever claude printed one,
// holding the calls Claude Code refused the agent.
//
// Nothing of the user's or the reviewed project's reaches it: no settings
// file (--setting-sources "", with reviewer-settings.json as --settings, so
// its sandbox holds and no project can loosen it), no MCP server, no
// CLAUDE.md, and its agent from --agents, which outranks a project's own.
// The agent's frontmatter hook keeps it to reading, apart from what
// codePermissions allows a run with c.RunsCode. claude is the one the PATH
// of ctx's Env finds, run in that Env as claudeEnv says.
func ClaudeRun(ctx context.Context, c Claude) (*CodexReply, error) {
	e := env.From(ctx)
	a := c.availability
	if a == nil {
		a = newAvailability(e)
	}
	if err := a.check(shared.Claude); err != nil {
		return nil, err
	}
	config, err := loadDelegateConfig(e)
	if err != nil {
		return nil, err
	}
	permissions := []string{"--settings", config.Settings}
	var vars []string
	if c.RunsCode {
		var cleanup func()
		if permissions, vars, cleanup, err = c.codePermissions(e, config); err != nil {
			return nil, err
		}
		defer cleanup()
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	args := slices.Concat([]string{"-p", "--setting-sources", "",
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--agents", config.Agents, "--agent", c.Agent},
		permissions,
		[]string{"--permission-mode", "dontAsk",
			"--output-format", "json", "--json-schema", string(c.Schema),
			"--no-session-persistence", "--max-turns", strconv.Itoa(claudeMaxTurns),
			c.Prompt})
	cmd := env.Command(ctx, "claude", args...)
	cmd.Dir = c.Checkout
	cmd.Env = claudeEnv(cmd.Env, vars...)
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, c.Log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		stopGroup(cmd.Process.Pid, 5*time.Second)
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("claude stopped: %w", ctx.Err())
	}
	var result claudeResponse
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		if runErr != nil {
			return nil, fmt.Errorf("claude: %w", runErr)
		}
		return nil, fmt.Errorf("claude printed no JSON result: %v", err)
	}
	reply := &CodexReply{}
	if models := slices.Sorted(maps.Keys(result.ModelUsage)); len(models) > 0 {
		reply.Model = strings.Join(models, ", ")
	}
	for _, d := range result.Denials {
		reply.Refused = append(reply.Refused, refusalLine(d.Tool, d.Input))
	}
	if err := result.check(runErr, a); err != nil {
		return reply, err
	}
	reply.Text, err = replyJSON(result.Structured, result.Result)
	return reply, err
}

// codePermissions are the --settings and --allowedTools flags of a run that
// runs the change's code, and the variables its environment adds.
//
// It may run each of the delegate config's commands and c.Commands, with
// any arguments, and edit inside its checkout alone, which the guard is
// told through guard.ReviewCheckoutVar. Its Go build and module caches are
// its own, gocache and gomod beside the checkout, which worktree removes
// with it, and the only paths the settings add to what
// reviewer-settings.json's sandbox lets it write, with, on Linux, its
// TMPDIR, a directory of its own that cleanup removes once the run ends.
// runSandbox says what else its sandbox adds. --allowedTools takes one
// comma-separated value, followed by another flag so that it cannot take
// the prompt as a rule too.
func (c Claude) codePermissions(e env.Env, config delegateConfig) (flags, vars []string, cleanup func(), err error) {
	rules := make([]string, 0, len(config.Commands)+len(c.Commands)+1)
	for _, command := range slices.Concat(config.Commands, c.Commands) {
		if strings.TrimSpace(command) == "" || strings.ContainsAny(command, ",()*") {
			return nil, nil, nil, fmt.Errorf("the reviewer command %q is empty or holds one of , ( ) *, "+
				"which Claude Code's allow rules cannot hold", command)
		}
		rules = append(rules, "Bash("+command+":*)")
	}
	if c.GitDir == "" {
		return nil, nil, nil, errors.New("a reviewer that runs code needs its checkout's git directory, to deny it writes")
	}
	rules = append(rules, "Edit(/"+c.Checkout+"/**)")
	run := filepath.Dir(c.Checkout)
	gocache := filepath.Join(run, "gocache")
	gomod := filepath.Join(run, "gomod")
	for _, dir := range []string{gocache, gomod} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, nil, err
		}
	}
	vars = append(reviewerGoVars(e, gocache, gomod), guard.ReviewCheckoutVar+"="+c.Checkout)
	var tmp string
	cleanup = func() {}
	if runtime.GOOS == "linux" {
		// Claude Code's proxy sockets go in TMPDIR, and a unix socket's
		// path holds at most 107 bytes, which a directory beside the
		// checkout can leave too few of: hence a short one in TMPDIR.
		if tmp, err = os.MkdirTemp(cmp.Or(e.Get("TMPDIR"), "/tmp"), "ar-"); err != nil {
			return nil, nil, nil, err
		}
		cleanup = func() { _ = os.RemoveAll(tmp) }
		vars = append(vars, "TMPDIR="+tmp)
	}
	settings, err := sandboxSettings(config.Settings, runSandbox(runtime.GOOS, run, c.GitDir, tmp))
	if err != nil {
		cleanup()
		return nil, nil, nil, err
	}
	return []string{"--settings", settings, "--allowedTools", strings.Join(rules, ",")}, vars, cleanup, nil
}

// reviewerGoVars point a reviewer's go at the caches gocache and gomod.
// Modules come first from the download cache of e's module cache, which
// the sandbox lets it read but not write, then from e's proxy, so a
// module the host never fetched still builds. -modcacherw leaves gomod
// writable, which its removal needs.
func reviewerGoVars(e env.Env, gocache, gomod string) []string {
	host := e.Get("GOMODCACHE")
	if host == "" {
		gopath, _, _ := strings.Cut(e.Get("GOPATH"), string(os.PathListSeparator))
		if gopath == "" {
			gopath = filepath.Join(e.Get("HOME"), "go")
		}
		host = filepath.Join(gopath, "pkg", "mod")
	}
	proxy := e.Get("GOPROXY")
	if proxy == "" {
		proxy = "https://proxy.golang.org,direct"
	}
	return []string{"GOCACHE=" + gocache, "GOMODCACHE=" + gomod,
		"GOPROXY=file://" + filepath.Join(host, "cache", "download") + "," + proxy,
		"GOFLAGS=" + strings.TrimSpace(e.Get("GOFLAGS")+" -modcacherw")}
}

// runSandbox is what a code-running reviewer's sandbox adds, by
// sandbox.filesystem key, on goos: its caches in run to write, gitDir
// never to write.
//
// On Linux, where reviewer-settings.json lets commands reach every unix
// socket they can see, it also hides /tmp and /run, which hold other
// Claude Code sessions' proxy sockets, whose allow lists are wider than
// the reviewer's, and the host's control sockets, under names no deny
// list can know in advance. It sees there only tmp, its TMPDIR, where
// Claude Code puts its own proxy sockets, which its commands need; run
// and gitDir, wherever they are; and the NixOS system profile and setuid
// wrappers, which NixOS puts on PATH.
func runSandbox(goos, run, gitDir, tmp string) map[string][]string {
	add := map[string][]string{
		"allowWrite": {filepath.Join(run, "gocache"), filepath.Join(run, "gomod")},
		"denyWrite":  {gitDir},
	}
	if goos == "linux" {
		add["allowWrite"] = append(add["allowWrite"], tmp)
		add["denyRead"] = []string{"/tmp", "/run"}
		add["allowRead"] = []string{tmp, run, gitDir, "/run/current-system", "/run/wrappers"}
	}
	return add
}

// sandboxSettings is the JSON of the settings file path with each list of
// add appended to the sandbox.filesystem list of its key.
func sandboxSettings(path string, add map[string][]string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	filesystem := settings
	for _, key := range []string{"sandbox", "filesystem"} {
		next, ok := filesystem[key].(map[string]any)
		if !ok {
			if filesystem[key] != nil {
				return "", fmt.Errorf("%s: %s is no object", path, key)
			}
			next = map[string]any{}
			filesystem[key] = next
		}
		filesystem = next
	}
	for key, paths := range add {
		list, _ := filesystem[key].([]any)
		for _, path := range paths {
			list = append(list, path)
		}
		filesystem[key] = list
	}
	out, err := json.Marshal(settings)
	return string(out), err
}

// refusalMax bounds a refusal's line in the record.
const refusalMax = 512

// refusalLine says Claude Code refused tool given input: a command or file
// path where the input has one, else the input's JSON, redacted and capped.
func refusalLine(tool string, input json.RawMessage) string {
	var fields struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
	}
	said := strings.TrimSpace(string(input))
	if json.Unmarshal(input, &fields) == nil {
		switch {
		case fields.Command != "":
			said = fields.Command
		case fields.FilePath != "":
			said = fields.FilePath
		}
	}
	return record.Cap("Claude Code refused "+tool+": "+redact.Secrets(said), refusalMax)
}

type claudeResponse struct {
	APIError       string                     `json:"api_error"`
	APIErrorStatus int                        `json:"api_error_status"`
	Errors         []string                   `json:"errors"`
	Result         string                     `json:"result"`
	Structured     json.RawMessage            `json:"structured_output"`
	IsError        bool                       `json:"is_error"`
	Subtype        string                     `json:"subtype"`
	ModelUsage     map[string]json.RawMessage `json:"modelUsage"`
	Denials        []struct {
		Tool  string          `json:"tool_name"`
		Input json.RawMessage `json:"tool_input"`
	} `json:"permission_denials"`
}

// claudeMaxTurnsEnd is the subtype of a run claudeMaxTurns stopped, whose
// reply asking again would only stop the same way.
const claudeMaxTurnsEnd = "error_max_turns"

func (result claudeResponse) check(runErr error, a *availability) error {
	if result.IsError || runErr != nil {
		if result.IsError {
			var why shared.Reason
			if result.APIError == "usage_limit_reached" {
				why = shared.Quota
			}
			for _, message := range append(result.Errors, result.Result) {
				why = worse(why, failure(message))
			}
			if result.APIErrorStatus == 429 {
				why = worse(why, shared.RateLimit)
			}
			if why != "" {
				return a.failed(shared.Claude, why)
			}
			if result.Subtype == claudeMaxTurnsEnd {
				return fmt.Errorf("the reviewer ran out of turns: %s", strings.Join(result.Errors, "; "))
			}
		}
		return badReply(fmt.Sprintf("the reviewer ended with %q (%v): %s", result.Subtype, runErr,
			strings.TrimSpace(result.Result)))
	}
	return nil
}

// claudeEnv is the reviewer's environment: the caller's, without what
// points git at a repository or gives it configuration, with git reading
// neither the user's configuration nor the system's (the user's includes
// a file the reviewer's sandbox denies, which stops every git command),
// without the mark of a Claude Code session, which a session started from
// one would take as nested, and with every CLAUDE.md kept out of context,
// the reviewed project's and the operator's alike. vars, NAME=value each,
// replace any the caller set, and guard.ReviewCheckoutVar is never the
// caller's.
func claudeEnv(env []string, vars ...string) []string {
	vars = append(vars, "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1")
	dropped := []string{"CLAUDECODE", guard.ReviewCheckoutVar}
	for _, kv := range vars {
		name, _, _ := strings.Cut(kv, "=")
		dropped = append(dropped, name)
	}
	var out []string
	for _, kv := range gitenv.WithoutConfig(env) {
		if name, _, _ := strings.Cut(kv, "="); !slices.Contains(dropped, name) {
			out = append(out, kv)
		}
	}
	return append(out, vars...)
}

// badReply is a reply that holds nothing delegate can use, which it asks
// for again once.
type badReply string

func (e badReply) Error() string { return string(e) }

var fencedJSON = regexp.MustCompile("(?s)```json[ \t]*\n(.*?)\n[ \t]*```")

// replyJSON is a reply's JSON: the structured output where there is one,
// else the last fenced json block in the result, else its last top-level
// JSON object.
func replyJSON(structured json.RawMessage, result string) (string, error) {
	if s := bytes.TrimSpace(structured); len(s) > 0 && string(s) != "null" {
		return string(s), nil
	}
	if blocks := fencedJSON.FindAllStringSubmatch(result, -1); len(blocks) > 0 {
		return blocks[len(blocks)-1][1], nil
	}
	if obj := lastObject(result); obj != "" {
		return obj, nil
	}
	return "", badReply("the reply holds no structured output, no fenced json block and no JSON object")
}

// lastObject is the last top-level JSON object in text that parses, or "".
func lastObject(text string) string {
	var found string
	depth, start, inString, escaped := 0, -1, false, false
	for i, c := range text {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"' && depth > 0:
			inString = true
		case c == '{':
			if depth == 0 {
				start = i
			}
			depth++
		case c == '}' && depth > 0:
			depth--
			if depth == 0 && json.Valid([]byte(text[start:i+1])) {
				found = text[start : i+1]
			}
		}
	}
	return found
}
