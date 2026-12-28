// Package guard is a PreToolUse hook for Claude Code and Codex. With
// `--baseline`, in every session, it denies what is the operator's to do:
// publishing, merging, GitHub's settings and credentials. With
// `--reviewer`, the hook each reviewer agent's own definition runs, it also
// keeps that agent to reading.
//
// It inspects commands as the agent typed them, so it catches a forgotten rule
// but not a command built at run time. In a sandbox without credentials the
// sandbox is the boundary; without one, this is a reminder that cannot be
// forgotten, not a wall.
package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/gitgrant"
	"github.com/wesnel/agent-tools/internal/plans"
)

var (
	ghReadOnly = map[string]bool{"pr view": true, "pr diff": true, "pr list": true, "pr checks": true, "pr status": true,
		"issue view": true, "issue list": true, "repo view": true, "run view": true, "run list": true, "auth status": true}
	gitValueFlags = map[string]bool{"-c": true, "-C": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
		"--config-env": true}
	// ghAPIValueFlags are the `gh api` flags whose value is the next word,
	// which is therefore not the endpoint.
	ghAPIValueFlags = map[string]bool{"-X": true, "--method": true, "-H": true, "--header": true,
		"-f": true, "--raw-field": true, "-F": true, "--field": true, "--input": true, "-q": true, "--jq": true,
		"-t": true, "--template": true, "--hostname": true, "-p": true, "--preview": true, "--cache": true}
)

type input struct {
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	// The directory the command runs in, which bounds the files the guard
	// reads. Without it, the guard's own working directory stands in.
	Cwd string `json:"cwd"`
	// Set by Codex alone, whose hooks cannot ask the user.
	TurnID    string `json:"turn_id"`
	SessionID string `json:"session_id"`
	// Set by Claude Code and Codex for a sub-agent's call alone.
	AgentID    string `json:"agent_id"`
	ToolUseID  string `json:"tool_use_id"`
	ToolCallID string `json:"tool_call_id"`
}

// ReviewCheckoutVar names, in a headless reviewer's environment, the
// checkout agent-review made for it: the one place its file tools may
// write, so it can try a mutant against the change's tests. The reviewer
// cannot change the environment its hooks run in.
const ReviewCheckoutVar = "AGENT_REVIEW_CHECKOUT"

// fileToolEdit reports whether tool is one of the agents' file-writing
// tools, whose input fileChanges reads.
func fileToolEdit(tool string) bool {
	switch tool {
	case "Edit", "Write", "MultiEdit", "NotebookEdit", "apply_patch":
		return true
	}
	return false
}

// role is who makes a call. Each role is denied everything the one before it
// is, and more.
type role int

const (
	baseline role = iota // every session: denied what is the operator's to do
	reviewer             // reviewer: also kept to git's reading commands and denied every change to GitHub
)

// Main reads one hook event and writes a denial in the caller's format, or
// nothing to let the call through. `--baseline` is the hook every session
// runs; `--reviewer` the one a reviewer agent's definition adds beside it,
// which also keeps the agent to reading. An event it cannot read, or a
// denial it cannot write, goes to stderr with exit 2, Claude Code's status
// for a blocked call, and a tool input it cannot read is denied. The Env
// of ctx, its variables and working directory, stands for the guard's own.
func Main(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return mainIn(ctx, args, stdin, stdout, stderr)
}

// mainIn is Main, which the tests call by this name.
func mainIn(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	who := baseline
	switch {
	case len(args) == 1 && args[0] == "--baseline":
	case len(args) == 1 && args[0] == "--reviewer":
		who = reviewer
	case len(args) == 1 && args[0] == "--post":
		return post(withStallRecord(ctx), stdin, stdout)
	default:
		fmt.Fprintf(stderr, "agent-ops guard: takes --baseline, --reviewer or --post; got %q\n", args)
		return 1
	}
	var in input
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		fmt.Fprintln(stderr, unreadable)
		return 2
	}
	if in.Cwd == "" {
		in.Cwd = env.From(ctx).Dir()
	}
	var updatedInput map[string]any
	reason := judged(ctx, func(ctx context.Context) string {
		var reason string
		reason, updatedInput = judgeCall(ctx, in, who)
		return reason
	})
	if in.TurnID != "" && who == baseline && (nativeMCPApproval(ctx, in.ToolName, reason) || in.AgentID == "" && codexTaskOperation(in.ToolName, reason)) {
		// Proxy calls use native approvals; built-in task operations are allowed.
		reason = ""
	}
	if reason == "" {
		writeAllowed(stdout, updatedInput)
		return 0
	}
	if reason == sleeping && in.TurnID == "" {
		reason = sleepingClaude
	}
	decision := "deny"
	if asks[reason] && who == baseline {
		// Claude Code can ask from a hook; Codex needs native tool policy.
		switch in.TurnID {
		case "":
			decision = "ask"
		default:
			reason = cannotAsk(reason)
		}
	}
	if err := json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason}}); err != nil {
		fmt.Fprintln(stderr, reason)
		return 2
	}
	return 0
}

// writeAllowed answers an allowed call: with updatedInput, the input it
// runs with, where the guard changed it; else with nothing.
func writeAllowed(stdout io.Writer, updatedInput map[string]any) {
	if updatedInput != nil {
		json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse", "permissionDecision": "allow", "updatedInput": updatedInput}})
	}
}

// judgeCall is judgeInput's reason, and for a Codex git_stage call it
// allows, the input the call runs with, which carries its grant.
func judgeCall(ctx context.Context, in input, who role) (string, map[string]any) {
	reason := judgeInput(ctx, in, who)
	if reason != "" || !codexGitStage(in) {
		return reason, nil
	}
	updatedInput, reason := grantGitStage(in)
	return reason, updatedInput
}

func judgeInput(ctx context.Context, in input, who role) string {
	if handled, reason := checkMirror(ctx, in, who); handled {
		return reason
	}
	if reason := checkSubagentStash(ctx, in); reason != "" {
		return reason
	}
	if in.ToolName == "EnterWorktree" {
		return checkEnterWorktree(ctx, in)
	}
	// Claude Code's shell, where its sandbox's exclusions apply; Codex
	// sets TurnID, and has none, nor has a headless reviewer, whose
	// hook is --reviewer.
	claudeShell := in.ToolName == "Bash" && in.TurnID == "" && who == baseline
	shell, _, _ := shellCommand(in.ToolName, in.ToolInput, in.Cwd)
	if claudeShell {
		ctx = context.WithValue(ctx, claudeSandboxKey{}, true)
		if reason := checkExcludedAlone(ctx, shell.text); reason != "" {
			// Run alone, a command confirming on the operator's
			// terminal would be refused all the same, so that refusal
			// comes first.
			if terminal := operatorTerminal(ctx, shell.text, who); terminal != "" {
				return terminal
			}
			return reason
		}
	}
	if reason := check(ctx, in.ToolName, in.ToolInput, who, in.Cwd); reason != "" {
		return reason
	}
	if claudeShell {
		if reason := checkPlainGh(ctx, shell.text); reason != "" {
			return reason
		}
	}
	// Codex alone keeps a command's terminal for write_stdin.
	if in.TurnID != "" && (in.ToolName == "Bash" || in.ToolName == "exec_command") && terminalReader(ctx, shell.text) {
		return readsTerminal
	}
	return judgeEdits(ctx, in, who)
}

// judgeEdits is judgeInput's checks of a call's edits, which share its
// paths and this host's plans: why the call is denied, or "".
func judgeEdits(ctx context.Context, in input, who role) string {
	// A reviewer's file-tool edits are held to its review checkout, which
	// is detached and owned by no plan, in place of the worktree checks.
	if who == reviewer && fileToolEdit(in.ToolName) {
		return checkReviewerEdit(ctx, in)
	}
	edits, runs, reason := editPaths(ctx, in)
	if reason != "" {
		return reason
	}
	if !reviewHolds(in) {
		runs = nil
	}
	// nil where the plans cannot be loaded, confErr saying why.
	var conf *plans.Config
	var confErr error
	if len(edits)+len(runs) > 0 {
		conf, confErr = loadPlans(ctx)
	}
	if reason := checkOwner(ctx, in, edits, conf, confErr); reason != "" {
		return reason
	}
	return checkPlanReview(ctx, in, edits, runs, conf)
}

// sessionDirTools are agent_ops' tools that take their worktree argument
// as the caller's own directory, so it must be the directory the session
// itself runs in, which the hook is told. Each has the rest of its
// refusal: why, and what to pass.
var sessionDirTools = map[string]string{
	// Starts a session in a directory of its caller's repository
	// (internal/agentspawn).
	"agent_spawn": "agent-spawn takes it for the caller's. Pass `worktree` as that directory and the new session's directory as `dir`.",
	// Makes a worktree of its caller's repository (internal/taskworktree).
	"git_task_worktree": "the new worktree is made in that directory's repository. Pass `worktree` as that directory.",
	// Trashes untracked files of its caller's worktree (cmd/trash-scratch).
	"trash_scratch": "trash-scratch takes that directory's untracked files for this session's scratch. " +
		"Pass `worktree` as that directory, and each path absolute or relative to it.",
}

// checkSessionDir returns why a call of agent_ops' tool name whose session
// runs in dir may not run, or "".
func checkSessionDir(name string, toolInput json.RawMessage, dir string) string {
	advice, held := sessionDirTools[name]
	if !held {
		return ""
	}
	var args struct {
		Worktree string `json:"worktree"`
	}
	if json.Unmarshal(toolInput, &args) != nil || args.Worktree == "" || dir == "" ||
		physical(args.Worktree) != physical(dir) {
		return fmt.Sprintf("%s's worktree must be the directory this session runs in, %s, since %s", name, dir, advice)
	}
	return ""
}

// trashScratchTool is agent_ops' trash_scratch, which the guard reads as
// the trash-scratch command line it runs (shellCommand).
const trashScratchTool = "mcp__" + OpsServer + "__trash_scratch"

// gitStageTool is agent_ops' git_stage, which stages files in a worktree
// only with a grant this hook issues (gitgrant).
const gitStageTool = "mcp__" + OpsServer + "__git_stage"

// codexGitStage reports whether in is a Codex call of gitStageTool.
func codexGitStage(in input) bool {
	return in.TurnID != "" && in.ToolName == gitStageTool
}

// grantGitStage returns in's arguments with the authorization agent-ops mcp
// consumes: a one-use grant bound to the call's session, agent, call ID and
// exact other arguments. It returns why none was issued instead.
func grantGitStage(in input) (map[string]any, string) {
	var args map[string]any
	if json.Unmarshal(in.ToolInput, &args) != nil || args == nil {
		return nil, "The Git stage arguments could not be read."
	}
	delete(args, "authorization")
	data, err := json.Marshal(args)
	if err != nil {
		return nil, "The Git stage arguments could not be authorized."
	}
	token, err := gitgrant.Issue(gitgrant.Record{Tool: in.ToolName, Session: in.SessionID,
		Agent: in.AgentID, Call: in.ToolUseID, Arguments: data})
	if err != nil {
		return nil, "The Git stage authorization could not be issued."
	}
	args["authorization"] = token
	return args, ""
}

// unreadable is why a call is denied whose event or tool input the guard
// cannot decode: it would otherwise judge it as if empty and let it
// through.
const unreadable = "The guard cannot read this call's input, so it cannot check it. Make the call again with each " +
	"argument under its documented name and type, or put the command in your report for the operator."

// CheckBaseline returns why a tool call by an ordinary session, run in the
// working directory of ctx's Env, is denied, or "" to allow it.
func CheckBaseline(ctx context.Context, tool string, toolInput json.RawMessage) string {
	dir := env.From(ctx).Dir()
	return judged(ctx, func(ctx context.Context) string { return check(ctx, tool, toolInput, baseline, dir) })
}

// CheckReviewer is CheckBaseline for a reviewer, which only reads: it is also
// denied git commands that change the repository and every agent-pr command
// but the reading ones, and is told so whichever rule a call breaks.
func CheckReviewer(ctx context.Context, tool string, toolInput json.RawMessage) string {
	dir := env.From(ctx).Dir()
	return judged(ctx, func(ctx context.Context) string { return check(ctx, tool, toolInput, reviewer, dir) })
}

// check returns a denial's reason, which reaches the agent verbatim: a first
// sentence saying why, then what to do instead, naming the command in
// backticks or handing the step to the operator. A reason that only says no
// sends the agent looking for another way through. TestCheck and TestPolicy
// hold every reason to this.
func check(ctx context.Context, tool string, toolInput json.RawMessage, who role, dir string) string {
	if tool == "Artifact" {
		protected, err := artifactMirrorScope(ctx, toolInput, dir)
		if err != nil {
			return unreadable
		}
		if protected {
			return mirrorDenied
		}
		return ""
	}
	if reason := checkMCPCall(ctx, tool, toolInput, who, dir); reason != "" {
		return reason
	}
	checkout := dir // the hook's directory, wherever a command then runs
	if line, ok, err := shellCommand(tool, toolInput, dir); ok {
		if err != nil {
			return unreadable
		}
		reason := command(ctx, line.text, 0, who, line.dir, checkout, line.background)
		if reason != "" && line.typed {
			return typed + reason
		}
		return reason
	}
	switch {
	case tool == "ExitWorktree":
		return checkExitWorktree(ctx, toolInput, dir)
	case fileToolEdit(tool):
		if reason := checkLoopSettings(ctx, tool, toolInput, dir); reason != "" {
			return reason
		}
		return checkFileTool(ctx, tool, toolInput, dir)
	}
	return ""
}

// checkMCPCall returns why a call of tool is refused as an MCP tool's, or
// "" for another tool and for a call the MCP rules pass: agent-ops mcp's
// held to the session's directory (checkSessionDir), then checkMCP.
func checkMCPCall(ctx context.Context, tool string, toolInput json.RawMessage, who role, dir string) string {
	server, name, mcp := mcpTool(tool)
	if !mcp {
		return ""
	}
	if server.name == OpsServer {
		if reason := checkSessionDir(name, toolInput, dir); reason != "" {
			return reason
		}
	}
	return checkMCP(ctx, server, name, who)
}

// shellLine is the command line a shell tool's call runs: text, run in dir,
// in the background when background is set. typed marks text written into
// a running session (write_stdin), which may be a shell anywhere: dir is
// then the call's own, the guard knowing no better.
type shellLine struct {
	text, dir         string
	background, typed bool
}

// shellCommand is the command line tool's call runs, from a call made in
// dir, for every check that reads one: Claude Code's Bash, in the
// background with run_in_background, and Monitor, which runs a command as
// Bash does in the background; Codex's exec_command, local_shell
// (localShellLine), and write_stdin, which types chars into a session
// exec_command started, where a sleep holds nothing; and agent_ops'
// trash_scratch (trashScratchLine). ok is false for
// another tool; err says the input could not be read.
func shellCommand(tool string, toolInput json.RawMessage, dir string) (line shellLine, ok bool, err error) {
	switch tool {
	case "Bash", "exec_command":
		var args struct {
			Command         string `json:"command"`
			RunInBackground bool   `json:"run_in_background"`
		}
		err = json.Unmarshal(toolInput, &args)
		return shellLine{text: args.Command, dir: dir, background: args.RunInBackground}, true, err
	case "Monitor":
		var args struct {
			Command string `json:"command"`
		}
		err = json.Unmarshal(toolInput, &args)
		return shellLine{text: args.Command, dir: dir, background: true}, true, err
	case "local_shell":
		line, err = localShellLine(toolInput, dir)
		return line, true, err
	case trashScratchTool:
		line, err = trashScratchLine(toolInput, dir)
		return line, true, err
	case "write_stdin":
		var args struct {
			Chars string `json:"chars"`
		}
		err = json.Unmarshal(toolInput, &args)
		return shellLine{text: args.Chars, dir: dir, background: true, typed: true}, true, err
	}
	return shellLine{}, false, nil
}

// localShellLine is the command line Codex's local_shell runs: its argv,
// which the guard reads as the command line that would run it, in its
// working_directory.
func localShellLine(toolInput json.RawMessage, dir string) (shellLine, error) {
	var args struct {
		Command          json.RawMessage `json:"command"`
		WorkingDirectory string          `json:"working_directory"`
	}
	if err := json.Unmarshal(toolInput, &args); err != nil {
		return shellLine{}, err
	}
	if filepath.IsAbs(args.WorkingDirectory) {
		dir = args.WorkingDirectory
	}
	var argv []string
	if json.Unmarshal(args.Command, &argv) != nil {
		var text string
		err := json.Unmarshal(args.Command, &text)
		return shellLine{text: text, dir: dir}, err
	}
	return shellLine{text: quotedLine(argv), dir: dir}, nil
}

// trashScratchLine is the command line agent_ops' trash_scratch runs:
// trash-scratch with its paths as its arguments, in its worktree.
func trashScratchLine(toolInput json.RawMessage, dir string) (shellLine, error) {
	var args struct {
		Worktree string   `json:"worktree"`
		Paths    []string `json:"paths"`
	}
	if err := json.Unmarshal(toolInput, &args); err != nil {
		return shellLine{}, err
	}
	if filepath.IsAbs(args.Worktree) {
		dir = args.Worktree
	}
	return shellLine{text: quotedLine(append([]string{"trash-scratch"}, args.Paths...)), dir: dir}, nil
}

// quotedLine is the command line that runs argv, each argument quoted
// whole.
func quotedLine(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// typed prefixes the reason a command line typed into a running session is
// denied for.
const typed = "This text goes to a running session, which may be a shell, so the guard reads it as a command line. "

// maxDepth is how many shells, evals and watches deep the guard reads a
// command.
const maxDepth = 3

// command judges a command line run in dir, from a call made in checkout,
// in the background when background is set.
func command(ctx context.Context, text string, depth int, who role, dir, checkout string, background bool) string {
	if depth > maxDepth {
		return ""
	}
	var calls []call
	var backgrounds []bool
	var ends []string
	var tops []bool
	texts, inBackground, segmentEnds, nested := backgroundSegments(text)
	segmentTops := topLevel(texts, inBackground, segmentEnds, nested)
	for i, segment := range texts {
		if words, expands := split(segment); len(words) > 0 {
			calls = append(calls, call{words: words, expands: expands})
			backgrounds = append(backgrounds, background || inBackground[i])
			ends = append(ends, segmentEnds[i])
			tops = append(tops, segmentTops[i])
		}
	}
	// The dump in `env | grep PATTERN` is checked with its search.
	if envSearch(ctx, text, calls) {
		calls, backgrounds, ends, tops = calls[1:], backgrounds[1:], ends[1:], tops[1:]
	}
	files := readableFiles(depth, len(calls), dir)
	// Where each command may run, as cd moves it; a command is judged in
	// each of those directories.
	w := cwds{here: []string{dir}}
	// Whether the call being judged runs in the background, and what ends
	// it.
	bg, end := false, ""
	// The assignments made so far by commands of their own at the line's
	// top level (topLevel), and whether the call being judged is there.
	var assigned []string
	top := false
	// The paths a git add earlier on the line stages (stagedPaths), and
	// whether a call earlier on the line assigned a variable that sends
	// git elsewhere (gitLocated), in any form: VAR=, export, declare -x.
	var staged []string
	moved := false
	v := visitor{
		script: func(text string) string {
			return commandsInDirs(ctx, text, depth+1, who, w.here, checkout, bg)
		},
		call: func(c call) string {
			if changed, reason := checkDirectoryChange(ctx, c, &w, who, files, checkout, end); changed {
				return reason
			}
			if !bg && longSleep(c.named()) {
				return sleeping
			}
			c.assigned, c.staged = assigned, staged
			if top {
				assigned = commandAssignments(c, assigned)
			}
			if reason := programInDirs(ctx, c, who, files, w.here, checkout); reason != "" {
				return reason
			}
			staged = append(staged, stagedPaths(ctx, c, w.here, moved)...)
			moved = movesGit(c, moved)
			return ""
		},
	}
	for i, c := range calls {
		bg, end, top = backgrounds[i], ends[i], tops[i]
		w.begin(ctx, c)
		if reason := unwrap(ctx, c, v); reason != "" {
			return reason
		}
		w.next(end)
	}
	return ""
}

// readableFiles is the directory whose files a gh call on a line of
// calls commands, nested depth deep, may read, or "" for none: a file is
// what the guard sees only when nothing else on the line can have written
// it first.
func readableFiles(depth, calls int, dir string) string {
	if depth == 0 && calls == 1 {
		return dir
	}
	return ""
}

func commandsInDirs(ctx context.Context, text string, depth int, who role, dirs []string, checkout string, background bool) string {
	for _, cwd := range dirs {
		if reason := command(ctx, text, depth, who, cwd, checkout, background); reason != "" {
			return reason
		}
	}
	return ""
}

func commandAssignments(c call, assigned []string) []string {
	if len(c.words) == 0 {
		return append(assigned, c.env...)
	}
	if !c.expands[0] && c.words[0] == "unset" {
		return unset(assigned, c.words[1:])
	}
	return assigned
}

func checkDirectoryChange(ctx context.Context, c call, w *cwds, who role, files, checkout, end string) (bool, string) {
	p := c.named()
	if len(p.words) > 0 && !p.expands[0] && (p.words[0] == "cd" || p.words[0] == "pushd") {
		// Redirections before cd open their files where the
		// command starts, before it changes directory.
		if len(p.words) < len(c.words) {
			if reason := programInDirs(ctx, c, who, files, w.here, checkout); reason != "" {
				return true, reason
			}
		}
		w.cd(ctx, p, end)
		return true, ""
	}
	return false, ""
}

func programInDirs(ctx context.Context, c call, who role, files string, dirs []string, checkout string) string {
	for _, cwd := range dirs {
		if reason := program(ctx, c, who, files, cwd, checkout); reason != "" {
			return reason
		}
	}
	return ""
}

// unset is assigned less the variables `unset ARGS` removes: every name
// it is given, unless -f makes them functions.
func unset(assigned, args []string) []string {
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		if strings.Contains(args[i], "f") {
			return assigned
		}
	}
	return slices.DeleteFunc(slices.Clone(assigned), func(a string) bool {
		name, _, _ := strings.Cut(a, "=")
		return slices.Contains(args[i:], name)
	})
}

// cdTarget is where cd moves from cwd: "" when the shell decides, or cwd
// is unknown and the target relative. Of what the shell expands, the guard
// takes $TMPDIR and $HOME, which it knows, and leaves the rest to the
// shell.
func cdTarget(ctx context.Context, c call, cwd string) string {
	args, expands := c.words[1:], c.expands[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		args, expands = args[1:], expands[1:]
	}
	if len(args) == 0 {
		return homeDir(ctx)
	}
	word := args[0]
	if expands[0] {
		if word = shellPath(ctx, word, true); strings.ContainsAny(word, "$`") {
			return ""
		}
	}
	if word == "-" {
		return ""
	}
	path := expandPath(ctx, word, cwd)
	// A .. after a link climbs from where the link leads, which cleaning
	// the spelling would not.
	if strings.Contains("/"+word+"/", "/../") {
		path = physical(rawPath(ctx, word, cwd))
	}
	if !filepath.IsAbs(path) {
		return ""
	}
	return path
}

// program judges a call once unwrap has found the program it runs, in dir,
// from a call made in checkout. The rules after checkSession go by the
// program, which follows any redirections before it (call.named).
func program(ctx context.Context, c call, who role, files, dir, checkout string) string {
	if reason := checkCallEnvironment(ctx, c, dir); reason != "" {
		return reason
	}
	if len(c.words) == 0 || c.expands[0] && c.named().expands[0] {
		return ""
	}
	if reason := checkSession(ctx, c, dir); reason != "" {
		return reason
	}
	staged := c.staged
	if c = c.named(); c.expands[0] {
		return ""
	}
	words := c.words
	switch name := base(words[0]); {
	case name == "pr-loop" || name == "git-delegate":
		return obsoleteCommand
	case name == "git":
		return checkGit(ctx, words, c.expands, c.env, who, dir, checkout, c.fed, staged)
	case name == "gh":
		return checkGhCall(ctx, c, who, files, dir)
	case name == "agent-pr":
		return checkPrLoop(ctx, words[1:], c.expands[1:], who)
	case name == "agent-ops" && who == reviewer && (len(words) < 2 || words[1] != "setup-command"):
		return reviewerReport
	case name == "agent-review" && who == reviewer:
		return nestedReview
	case name == "agent-plan" && len(words) > 1 && words[1] == "sync":
		return planSync
	case name == "agent-plan" && len(words) > 1 && words[1] == "reseal":
		return planReseal
	case name == "agent-plan" && who == reviewer && (len(words) < 2 || !planReads[words[1]]):
		return reviewerReport
	case name == "git-sign-pass" && who == reviewer:
		return reviewerReport
	case name == "git-sign-pass":
		return keyTouch
	case name == "codex" && len(words) > 1 && words[1] == "queue" && !queueOnly(words[2:]):
		return codexQueueOptions
	case name == "curl" || name == "wget" || name == "http" || name == "https" || name == "xh" || name == "xhs":
		if githubAPIWrite(name, words[1:]) {
			return githubAPI
		}
	}
	return ""
}

func checkGhCall(ctx context.Context, c call, who role, files, dir string) string {
	if reason := checkGh(c.words[1:], c.expands[1:], files, who); reason != "" {
		if who == reviewer {
			return reviewerReport
		}
		return reason
	}
	return checkPublicGh(ctx, c.words[1:], c.expands[1:], dir)
}

func checkCallEnvironment(ctx context.Context, c call, dir string) string {
	if reason := checkMirrorEnvironment(c); reason != "" {
		return reason
	}
	if reason := checkEnv(c.env); reason != "" {
		return reason
	}
	if reason := checkNgrokEnv(c); reason != "" {
		return reason
	}
	if reason := checkLoopStart(ctx, c.named(), dir); reason != "" {
		return reason
	}
	return ""
}

const githubAPI = "Writes to GitHub's API go through gh or agent-pr, which the guard can check. Use `agent-pr` or a `gh` command, or put the call in your report for the operator."

const obsoleteCommand = "This command is obsolete. Use agent-review for reviews, agent-pr for pull requests, or agent-ops for harness infrastructure."

// githubAPIWrite reports whether an HTTP client's arguments send something
// to GitHub's API or upload host.
func githubAPIWrite(name string, args []string) bool {
	github := false
	for _, a := range args {
		github = github || strings.Contains(a, "api.github.com") || strings.Contains(a, "uploads.github.com")
	}
	if !github {
		return false
	}
	switch name {
	case "curl":
		return curlWrites(args)
	case "wget":
		return wgetWrites(args)
	default:
		return httpieWrites(args)
	}
}

func readMethod(method string) bool {
	method = strings.ToUpper(method)
	return method == "GET" || method == "HEAD" || method == "OPTIONS"
}

func curlWrites(args []string) bool {
	for i, a := range args {
		switch {
		case a == "-X" || a == "--request":
			if i+1 < len(args) && !readMethod(args[i+1]) {
				return true
			}
		case strings.HasPrefix(a, "--request="):
			if !readMethod(strings.TrimPrefix(a, "--request=")) {
				return true
			}
		case strings.HasPrefix(a, "-X"):
			if !readMethod(a[2:]) {
				return true
			}
		case strings.HasPrefix(a, "--data"), strings.HasPrefix(a, "--form"), strings.HasPrefix(a, "--json"),
			strings.HasPrefix(a, "--upload-file"), strings.HasPrefix(a, "-d"), strings.HasPrefix(a, "-F"),
			strings.HasPrefix(a, "-T"):
			return true
		}
	}

	return false
}

func wgetWrites(args []string) bool {
	for i, a := range args {
		switch {
		case strings.HasPrefix(a, "--post-"), strings.HasPrefix(a, "--body-"):
			return true
		case a == "--method":
			if i+1 < len(args) && !readMethod(args[i+1]) {
				return true
			}
		case strings.HasPrefix(a, "--method="):
			if !readMethod(strings.TrimPrefix(a, "--method=")) {
				return true
			}
		}
	}

	return false
}

func httpieWrites(args []string) bool {
	positional := 0
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		positional++
		if positional == 1 && httpMethod.MatchString(a) {
			if !readMethod(a) {
				return true
			}
			continue
		}
		// A data or file item; `==` is a query parameter.
		if dataItem.MatchString(a) {
			return true
		}
	}
	return false
}

var (
	httpMethod = regexp.MustCompile(`^[A-Za-z]+$`)
	dataItem   = regexp.MustCompile(`^[^=:@/]+(:=@?|=@?|@)([^=]|$)`)
)

// configKey matches each key in GIT_CONFIG_PARAMETERS, whose entries are
// 'key=value' or 'key'='value'.
var configKey = regexp.MustCompile(`'([^'=]+)'?=`)

// checkEnv checks the assignments made for a command, which reach every git
// it runs, however deep.
func checkEnv(env []string) string {
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case name == "GIT_CONFIG_PARAMETERS":
			for _, m := range configKey.FindAllStringSubmatch(value, -1) {
				if reason := checkOneCommandKey(m[1]); reason != "" {
					return reason
				}
			}
		case strings.HasPrefix(name, "GIT_CONFIG_KEY_"):
			if reason := checkOneCommandKey(value); reason != "" {
				return reason
			}
		case name == "GIT_SSH" || name == "GIT_SSH_COMMAND" || name == "GIT_ASKPASS":
			return transport
		}
	}
	return ""
}

// transportKeys are the git config keys that choose credentials or where
// and how git connects.
var transportKeys = regexp.MustCompile(`^(credential(\..*)?|http\..*extraheader|url\..*\.(push)?insteadof|core\.sshcommand)$`)

const transport = "Credentials and the transport git uses are the operator's configuration. Leave them as they are, and put the change you need in your report for the operator."

// checkConfigKey checks a key set for one git command, by `-c`,
// `--config-env` or the environment, or written with `git config`.
func checkConfigKey(key string) string {
	key = strings.ToLower(key)
	switch {
	case strings.HasPrefix(key, "push-guard."):
		return pushGuard
	case transportKeys.MatchString(key):
		return transport
	}
	return ""
}

// checkOneCommandKey is checkConfigKey for a key set for one git command,
// by -c, --config-env or the environment, where an include names a file
// of settings, such as a shell alias, that the guard does not read.
func checkOneCommandKey(key string) string {
	if k := strings.ToLower(key); strings.HasPrefix(k, "include.") || strings.HasPrefix(k, "includeif.") {
		return configInclude
	}
	return checkConfigKey(key)
}

const configInclude = "A configuration file included for one git command can define anything, such as an alias that runs shell, " +
	"and the guard does not read it. Give the settings themselves with `-c KEY=VALUE`, or leave them out."

// shellAlias is why an agent may not define a git alias that runs a shell
// command: the guard reads `git NAME` as git, not as the command the
// alias holds. The operator's own aliases run.
const shellAlias = "A git alias whose value starts with `!` runs a shell command the guard cannot see when the alias is used. Run the command itself, or put the alias in your report for the operator to add."

// anyRedirect is a word's leading redirection, of input or output.
var anyRedirect = regexp.MustCompile(`^([0-9&]?>>?\|?|[0-9]?<{1,3})`)

// shellAliasSet reports whether `git config` arguments set an alias, or a
// key the shell fills in, to a value starting with `!`, or to one the
// shell fills in: any later word. An alias key with no value after it is
// a read, unless xargs runs the call (fed) or its input is redirected,
// either of which may supply the value the guard does not see.
func shellAliasSet(args []string, expands []bool, fed bool) bool {
	unsets := slices.ContainsFunc(args, func(a string) bool {
		return a == "unset" || a == "--unset" || a == "--unset-all" || a == "--remove-section" || a == "--rename-section"
	})
	for i, w := range args {
		alias := strings.HasPrefix(strings.ToLower(w), "alias.")
		if !alias && !(i < len(expands) && expands[i]) {
			continue
		}
		if shellAliasValue(args[i+1:], expands[min(i+1, len(expands)):], alias, unsets, fed) {
			return true
		}
	}
	return false
}

func shellAliasValue(args []string, expands []bool, alias, unsets, fed bool) bool {
	valued, input := false, false
	for j := 0; j < len(args); j++ {
		if strings.HasPrefix(strings.TrimSpace(args[j]), "!") || j < len(expands) && expands[j] {
			return true
		}
		// A redirection, and the file a bare one names, is no value.
		if m := anyRedirect.FindString(args[j]); m != "" {
			input = input || strings.Contains(m, "<")
			if m == args[j] {
				j++
			}
			continue
		}
		valued = valued || !strings.HasPrefix(args[j], "-")
	}
	if alias && !valued && !unsets && (fed || input) {
		return true
	}
	return false
}

// includeConfig is why an agent may not add a git config include: it makes
// git read a file the session can write, and so any alias that file holds.
const includeConfig = "A git config include makes git read a file this session can write, which may define an alias that runs a shell command. Put the include in your report for the operator to add."

// gitConfigAlias is why a file tool's write to git config, or to a file
// holding an [alias] section, is refused, or "". A git config file, by its
// name as written or through its links and, where names fold case, in any
// case, may gain no `!` and no include, and one already holding a `!`
// value is not edited: git reads a value as shell after quotes, `""`
// and backslash-newlines, which no line of the edit need show. Any other
// file with an [alias] section, in the text written or already there, as
// an included file may hold, gains no `!`. dir is the session's, as
// gitConfigFile takes it.
func gitConfigAlias(ctx context.Context, path, dir, text string) string {
	existing := ""
	if f, err := os.Open(path); err == nil {
		data, _ := io.ReadAll(io.LimitReader(f, 1<<20))
		f.Close()
		existing = string(data)
	}
	if !gitConfigFile(ctx, path, dir) {
		if (aliasSection.MatchString(text) || aliasSection.MatchString(existing)) && strings.Contains(text, "!") {
			return shellAlias
		}
		return ""
	}
	switch {
	case includeSection.MatchString(text):
		return includeConfig
	case strings.Contains(text, "!"), bangValue.MatchString(existing):
		return shellAlias
	}
	return ""
}

// gitConfigFile reports whether path, written from a session in dir, is a
// git config file. It is one where it reaches, as Reaches judges by file
// identity, ~/.gitconfig, git's XDG config, or a config file (gitDirConfigs)
// of a git directory gitDirsFor finds: so a case or Unicode variant the
// volume folds, in the file's name or a directory's, a link and a hard
// link all count, and so does a new name outside ASCII in one of their
// directories. A name holding gitconfig, or config, config.worktree or
// any name outside ASCII in a .git, git or worktrees directory, or in a
// submodule's git directory (inModules), counts too, as written or with
// its links resolved, in any case where names fold it, for files and
// directories that are not there yet.
func gitConfigFile(ctx context.Context, path, dir string) bool {
	if filepath.IsAbs(path) && knownGitConfig(ctx, path, dir) {
		return true
	}
	for _, p := range []string{filepath.Clean(path), physical(path)} {
		if foldsCase {
			p = strings.ToLower(p)
		}
		base, parent := filepath.Base(p), filepath.Base(filepath.Dir(p))
		if strings.Contains(base, "gitconfig") ||
			(base == "config" || base == "config.worktree" || !ascii(base)) && (parent == ".git" || parent == "git" ||
				filepath.Base(filepath.Dir(filepath.Dir(p))) == "worktrees" || inModules(filepath.Dir(p))) {
			return true
		}
	}
	return false
}

func knownGitConfig(ctx context.Context, path, dir string) bool {
	home := homeDir(ctx)
	config := env.From(ctx).Get("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) {
		config = filepath.Join(home, ".config")
	}
	known := []string{filepath.Join(home, ".gitconfig"), filepath.Join(config, "git", "config")}
	dirs, complete := gitDirsFor(ctx, path, dir)
	if !complete {
		return true // a git directory the guard did not look at may hold it
	}
	for _, g := range dirs {
		known = append(known, gitDirConfigs(g)...)
	}
	for _, k := range known {
		if Reaches(path, k, false) {
			return true
		}
	}
	return false
}

// sharedConfigFile reports whether path, written from a session in dir, is
// a repository's config, which every worktree shares: the config of a git
// directory gitDirsFor finds, as Reaches judges it by file identity, or,
// for a file not there yet, config or a name outside ASCII in a .git
// directory or a submodule's git directory (inModules), as written or
// with its links resolved, in any case where names fold it.
func sharedConfigFile(ctx context.Context, path, dir string) bool {
	if filepath.IsAbs(path) {
		dirs, complete := gitDirsFor(ctx, path, dir)
		if !complete {
			return true // a git directory the guard did not look at may hold it
		}
		for _, g := range dirs {
			if Reaches(path, filepath.Join(g, "config"), false) {
				return true
			}
		}
	}
	for _, p := range []string{filepath.Clean(path), physical(path)} {
		if foldsCase {
			p = strings.ToLower(p)
		}
		if base := filepath.Base(p); (base == "config" || !ascii(base)) &&
			(filepath.Base(filepath.Dir(p)) == ".git" || inModules(filepath.Dir(p))) {
			return true
		}
	}
	return false
}

// inModules reports whether dir lies under a modules directory inside a
// .git directory, where git keeps submodules' git directories: under the
// repository's .git/modules or a linked worktree's
// .git/worktrees/ID/modules, at any depth, since a submodule's name may
// hold slashes and its own submodules nest under its modules. Where names
// fold, they match as the volume matches them, Unicode's folds included
// (moduleſ is modules).
func inModules(dir string) bool {
	is := func(name, want string) bool {
		if foldsCase {
			return strings.EqualFold(name, want)
		}
		return name == want
	}
	modules := false
	for d := filepath.Dir(dir); d != filepath.Dir(d); d = filepath.Dir(d) {
		switch name := filepath.Base(d); {
		case is(name, "modules"):
			modules = true
		case is(name, ".git"):
			return modules
		}
	}
	return false
}

// gitDirsFor are the git directories whose config files path, absolute and
// written from a session in dir, may be: the .git directory of each
// directory above it and each submodule's git directory it is in
// (inModules, holding HEAD), with their links resolved, and, where path is
// a hard link, which may stand anywhere, the git directory and common
// directory of dir's repository and every submodule's git directory under
// them (submoduleGitDirs). complete is false when there were more of those
// than the guard looks at.
func gitDirsFor(ctx context.Context, path, dir string) (dirs []string, complete bool) {
	complete = true
	for d := filepath.Dir(physical(path)); ; d = filepath.Dir(d) {
		if info, err := os.Stat(filepath.Join(d, ".git")); err == nil && info.IsDir() {
			dirs = append(dirs, filepath.Join(d, ".git"))
		}
		if info, err := os.Stat(filepath.Join(d, "HEAD")); err == nil && info.Mode().IsRegular() && inModules(d) {
			dirs = append(dirs, d)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return dirs, complete
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink <= 1 {
		return dirs, complete
	}
	out, ok := (gitState{dir: dir}).run(ctx, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if !ok {
		return dirs, complete
	}
	for _, g := range strings.Split(out, "\n") {
		subs, all := submoduleGitDirs(g)
		dirs, complete = append(append(dirs, g), subs...), complete && all
	}
	return dirs, complete
}

// submoduleGitDirs are the submodules' git directories under gitDir: in
// its modules directory and each linked worktree's, at any depth, since a
// submodule's name may hold slashes, and their own submodules' in turn.
// A directory holding HEAD is a git directory. It looks at no more than
// submoduleScanLimit directories; complete is false when there were more.
func submoduleGitDirs(gitDir string) (found []string, complete bool) {
	complete = true
	budget := submoduleScanLimit
	var walk func(d string)
	walk = func(d string) {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if budget == 0 {
				complete = false
				return
			}
			budget--
			p := filepath.Join(d, e.Name())
			if info, err := os.Stat(filepath.Join(p, "HEAD")); err == nil && info.Mode().IsRegular() {
				found = append(found, p)
				walk(filepath.Join(p, "modules"))
			} else {
				walk(p)
			}
		}
	}
	walk(filepath.Join(gitDir, "modules"))
	worktrees, _ := os.ReadDir(filepath.Join(gitDir, "worktrees"))
	for _, w := range worktrees {
		if w.IsDir() {
			walk(filepath.Join(gitDir, "worktrees", w.Name(), "modules"))
		}
	}
	return found, complete
}

// submoduleScanLimit is how many directories submoduleGitDirs looks at.
var submoduleScanLimit = 1000

// unscanned reports whether path, written from a session in dir, is a hard
// link the guard cannot rule out being a git config, since there are more
// submodule git directories than it looks at (gitDirsFor).
func unscanned(ctx context.Context, path, dir string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	_, complete := gitDirsFor(ctx, path, dir)
	return !complete
}

// configUnscanned is why a hard link is not written where the guard could
// not look at every submodule's git directory to rule out that it is one's
// config.
const configUnscanned = "This file has other hard links, and the repository has more submodule git directories than " +
	"the guard looks at, so it cannot rule out that this is the git config of one of them. Write a new file with " +
	"a single link instead, or put the change in your report for the operator."

// gitDirConfigs are the config files git reads in the git directory
// gitDir: its config and config.worktree, and the config.worktree of each
// linked worktree, at most 1000 of them.
func gitDirConfigs(gitDir string) []string {
	configs := []string{filepath.Join(gitDir, "config"), filepath.Join(gitDir, "config.worktree")}
	entries, _ := os.ReadDir(filepath.Join(gitDir, "worktrees"))
	for i, e := range entries {
		if i == 1000 {
			break
		}
		if e.IsDir() {
			configs = append(configs, filepath.Join(gitDir, "worktrees", e.Name(), "config.worktree"))
		}
	}
	return configs
}

// foldsCase is whether this host's file systems match names without regard
// to case, as macOS's do by default.
var foldsCase = runtime.GOOS == "darwin"

// includeKey reports whether a git config key, lowercase, is an include's.
func includeKey(key string) bool {
	return key == "include.path" || strings.HasPrefix(key, "includeif.") && strings.HasSuffix(key, ".path")
}

var (
	// Each reads a line of a file or of apply_patch's hunks, whose lines
	// start with +, - or a space.
	aliasSection   = regexp.MustCompile(`(?im)^[-+ ]?\s*\[\s*alias(\s+"[^"]*")?\s*\]`)
	includeSection = regexp.MustCompile(`(?im)^[-+ ]?\s*\[\s*include(if)?\b`)
	// bangValue is a config value starting with `!`, after any quotes,
	// spaces and backslash-newlines.
	bangValue = regexp.MustCompile(`=[\s"\\]*!`)
)

const pushGuard = "Publishing unsigned commits, or private history in a public repository, is the operator's decision. Leave push-guard.* alone, and name the repository and the commits in the report for the operator."

// reviewerReads are the agent-pr commands a reviewer may run, besides
// `wait ci`.
var reviewerReads = map[string]bool{"list": true, "publication-status": true, "merge-preview": true, "stack": true, "threads": true, "status": true, "ci": true, "logs": true}

// planSync is why no agent syncs plans: the sync pushes with a deploy key,
// which is the watcher's, outside every session.
const planSync = "Plans are synced by a watcher outside every session, which alone pushes them. Leave it to the watcher; if another host's plans look stale, say so in your report for the operator."

// planReseal is why no agent reseals a log: it accepts the edits made to
// the log outside agent-plan.
const planReseal = "Resealing a plan's log accepts edits made to it outside agent-plan, which is the operator's call. Hand the operator the command, `agent-plan reseal PLAN`, in your report."

// planReads are the agent-plan commands a reviewer may run.
var planReads = set("status", "goal", "find", "questions", "open", "-h", "--help", "help")

// reviewerReport is why a reviewer may not make a change.
const reviewerReport = "A reviewer only reads. Report the finding with its evidence; whoever started the review acts on it."

// reviewerGit is why a reviewer may not run a git command gitRead does not
// pass, outside a repository scratchRepo passes.
const reviewerGit = "A reviewer only reads. It runs git's reading commands (`log`, `show`, `diff`, `status`, " +
	"`grep`, `blame`, `rev-parse` and the like, and the list forms of `branch`, `tag`, `worktree`, `stash`, " +
	"`remote` and `config`), never an alias, and any command in a repository of its own under `$TMPDIR` or " +
	"/tmp; report the finding with its evidence, and whoever started the review acts on it."

// nestedReview is why a reviewer may not start a review.
const nestedReview = "A reviewer does not start a review of its own. Report your findings; whoever started you decides on another round."

// ownTerminal ends the reason of each agent-pr command that confirms on
// /dev/tty: a `!` line has none, and one joined to a push with && pushes
// and then fails at the confirmation.
const ownTerminal = " as a plain line for their own terminal, since a `!` line has no terminal, joined to no other command."

// operatorTerminal is the refusal of the first agent-pr command in text
// that confirms on the operator's terminal, or "". It reads text as
// checkExcludedAlone does, and nothing more: no other rule of check, so
// another command's refusal, such as a push's, does not hide it, and it
// reads no file the exclusion check did not.
func operatorTerminal(ctx context.Context, text string, who role) string {
	reason := firstCall(ctx, text, 0, func(c call) []string {
		if len(c.words) == 0 || c.expands[0] || base(c.words[0]) != "agent-pr" {
			return nil
		}
		if r := checkPrLoop(ctx, c.words[1:], c.expands[1:], who); strings.HasSuffix(r, ownTerminal) {
			return []string{r}
		}
		return nil
	})
	if reason == nil {
		return ""
	}
	return reason[0]
}

// mergeByOperator is why no agent runs `agent-pr merge`, which merges a
// pull request and every open one below it in its GitHub stack.
const mergeByOperator = "Merging is the operator's, confirmed on their terminal, and cannot be undone. " +
	"Name the pull request that tops the stack to merge, and hand the operator `agent-pr merge PR`" + ownTerminal

const replyRequiresLoop = "Posting bot replies requires a review-loop session. Run `agent-pr draft-comment PR --thread THREAD --body-file FILE` for a pending reply."

const readyByOperator = "Marking pull requests ready notifies reviewers and is the operator's decision. " +
	"After inspecting `agent-pr merge-preview PR`, hand the operator `agent-pr ready PR`" + ownTerminal

// asksUsage reports whether agent-pr's arguments, which split says the
// shell expands where expands does, only print its usage: `-h`, `--help`
// or `help` first, or `-h` or `--help` anywhere after the subcommand,
// among arguments none of which is another flag. prcli.Run moves flags
// ahead of the other arguments and parses them before it acts, so with no
// other flag nothing can take the help flag as its value or put it after
// `--`; with one, it does not count. Nor does it with an argument the
// guard cannot read as agent-pr will: one the shell expands, globs or
// brace-expands, which may become a flag, or one holding < or >, which
// may be a redirection (`x< --help` too), whose target agent-pr never sees.
func asksUsage(args []string, expands []bool) bool {
	for i, a := range args {
		if expands[i] || strings.ContainsAny(a, "*?[{<>") {
			return false
		}
	}
	help := func(a string) bool { return a == "-h" || a == "--help" }
	if len(args) > 0 && (help(args[0]) || args[0] == "help") {
		return true
	}
	if len(args) < 2 {
		return false
	}
	helps := 0
	for _, a := range args[1:] {
		switch {
		case help(a):
			helps++
		case strings.HasPrefix(a, "-") && a != "-":
			return false
		}
	}
	return helps > 0
}

// checkPrLoop reserves merging, readiness and waiving CI failures for
// the operator, and publishing bot replies for a loop session. It reads
// the session's own environment, which agents cannot set.
// A request for usage passes in any role.
func checkPrLoop(ctx context.Context, args []string, expands []bool, who role) string {
	if len(args) == 0 || asksUsage(args, expands) {
		return ""
	}
	// The loop's broad allowance also matches operator-only commands.
	switch args[0] {
	case "merge":
		return mergeByOperator
	case "ready":
		return readyByOperator
	}
	waitCI := args[0] == "wait" && len(args) > 1 && args[1] == "ci"
	if who == reviewer && !reviewerReads[args[0]] && !waitCI {
		return reviewerReport
	}
	if args[0] == "reply" && env.From(ctx).Get("PR_LOOP_SESSION") != "1" {
		return replyRequiresLoop
	}
	for _, a := range args[1:] {
		if args[0] == "request" && (a == "--accept-failure" || strings.HasPrefix(a, "--accept-failure=")) {
			return "Whether a CI failure is not this PR's doing is the operator's call. Put the evidence in the report, with `agent-pr request --accept-failure CHECK PR` for the operator to run if they agree."
		}
	}
	return ""
}

// gitWrites are the git commands that change a worktree, the index, refs,
// stashes or a remote, which a reviewer may not run, and which a sub-agent
// runs only where it may edit (checkOwner).
var gitWrites = map[string]bool{"commit": true, "rebase": true, "reset": true, "checkout": true, "switch": true,
	"restore": true, "merge": true, "cherry-pick": true, "revert": true, "am": true, "apply": true, "stash": true,
	"add": true, "rm": true, "mv": true, "clean": true, "tag": true, "update-ref": true, "notes": true, "worktree": true,
	"push": true, "sign-pass": true, "pull": true}

// gitReads are the git commands a reviewer may run in any form: they write
// nothing but their output, and merge-tree only objects nothing refers to.
// A command not here, an alias or one gitReadForms does not pass is
// denied to a reviewer.
var gitReads = set("log", "show", "diff", "status", "rev-parse", "ls-files", "ls-tree", "grep", "blame",
	"annotate", "cat-file", "merge-base", "for-each-ref", "show-ref", "show-branch", "range-diff", "describe",
	"shortlog", "rev-list", "name-rev", "diff-tree", "diff-files", "diff-index", "cherry", "whatchanged",
	"check-ignore", "check-attr", "count-objects", "var", "version", "help", "verify-commit", "verify-tag",
	"merge-tree")

// gitReadForms are the git commands that read in some forms and write in
// others, each with whether these arguments only read.
var gitReadForms = map[string]func(args []string) bool{
	"branch":   func(a []string) bool { return !branchWrites(a) },
	"tag":      func(a []string) bool { return !tagWrites(a) },
	"config":   configRead,
	"worktree": func(a []string) bool { return len(a) > 0 && a[0] == "list" },
	"stash":    func(a []string) bool { return len(a) > 0 && (a[0] == "list" || a[0] == "show") },
	"notes":    func(a []string) bool { return len(a) > 0 && (a[0] == "list" || a[0] == "show") },
	"submodule": func(a []string) bool {
		return len(a) > 0 && (a[0] == "status" || a[0] == "summary")
	},
	"remote": func(a []string) bool {
		return len(a) == 0 || a[0] == "-v" || a[0] == "--verbose" || a[0] == "get-url"
	},
	"reflog": func(a []string) bool {
		return len(a) == 0 || a[0] != "expire" && a[0] != "delete" && a[0] != "drop" && a[0] != "write"
	},
	"symbolic-ref": func(a []string) bool {
		positional := 0
		for _, w := range a {
			if w == "-d" || w == "--delete" {
				return false
			}
			if !strings.HasPrefix(w, "-") {
				positional++
			}
		}
		return positional <= 1
	},
	"hash-object":  func(a []string) bool { return !contains(a, "-w") },
	"format-patch": func(a []string) bool { return contains(a, "--stdout") && !shortOption(a, "-o") },
	"archive": func(a []string) bool {
		return !shortOption(a, "-o") && !slices.ContainsFunc(a, func(w string) bool { return strings.HasPrefix(w, "--remote") })
	},
	"apply": func(a []string) bool {
		return !contains(a, "--apply") &&
			slices.ContainsFunc(a, func(w string) bool { return set("--check", "--stat", "--numstat", "--summary")[w] })
	},
}

// gitRead reports whether git's command sub, with these arguments, only
// reads: it is in gitReads or passes gitReadForms, and writes no file of
// its output (--output) or opens files in a program of its choosing (grep
// -O).
func gitRead(sub string, args []string) bool {
	for _, w := range args {
		if w == "--output" || strings.HasPrefix(w, "--output=") || strings.HasPrefix(w, "--open-files-in-pager") ||
			sub == "grep" && strings.HasPrefix(w, "-O") {
			return false
		}
	}
	if form, ok := gitReadForms[sub]; ok {
		return form(args)
	}
	return gitReads[sub]
}

// shortOption reports whether args give the short option flag, alone (-o
// FILE) or with its value attached (-oFILE).
func shortOption(args []string, flag string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, flag) && !strings.HasPrefix(a, "--") })
}

// branchWrites reports whether `git branch` with these arguments creates,
// deletes, moves or configures a branch rather than listing them.
func branchWrites(args []string) bool {
	list, positional := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, valued := strings.Cut(a, "=")
		switch {
		case set("-d", "-D", "--delete", "-m", "-M", "--move", "-c", "-C", "--copy", "-f", "--force", "-u",
			"--set-upstream-to", "--unset-upstream", "--edit-description", "-t", "--track", "--no-track",
			"--create-reflog")[name]:
			return true
		case name == "-l" || name == "--list" || name == "--show-current":
			list = true
		case !valued && set("--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--format",
			"--sort")[name]:
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		case !strings.HasPrefix(a, "-"):
			positional = true
		}
	}
	return positional && !list
}

// checkGit checks a git command run in dir, "" when the guard cannot tell
// where, with the assignments env made for it, in a call made in checkout,
// the hook's directory. expands says which words the shell expands, fed
// that xargs adds more, and staged what a git add earlier on the line
// stages (stagedPaths).
func checkGit(ctx context.Context, words []string, expands []bool, env []string, who role, dir, checkout string, fed bool, staged []string) string {
	i, config, located, dir, physical, reason := gitInvocationOptions(ctx, words, expands, dir)
	if reason != "" {
		return reason
	}
	if i >= len(words) {
		return ""
	}
	sub, rest := words[i], words[i+1:]
	if sub == "delegate" {
		return obsoleteCommand
	}
	if who == reviewer && !gitRead(sub, rest) {
		repo, ok := scratchRepo(ctx, sub, rest, expands[min(i+1, len(expands)):], physical, checkout, env)
		if located || !ok {
			return reviewerGit
		}
		// In its own repository a reviewer is held to what every session
		// is, such as never signing.
		who, dir = baseline, repo
	}
	if reason := checkPlanCheckout(ctx, sub, rest, dir); reason != "" {
		return reason
	}
	if reason := checkGitAgentSettings(ctx, sub, rest, expands[min(i+1, len(expands)):], physical, checkout); reason != "" {
		return reason
	}
	if reason := checkGitSession(ctx, sub, rest, gitState{dir: dir}); reason != "" {
		return reason
	}
	if reason := checkGitOperation(ctx, sub, rest, expands[min(i+1, len(expands)):], gitState{dir: dir, config: config, env: env}, fed, staged); reason != "" {
		return reason
	}
	return checkSandboxDenied(ctx, words, expands, sub, rest, gitState{dir: dir})
}

func gitInvocationOptions(ctx context.Context, words []string, expands []bool, dir string) (i int, config []string, located bool, logical, physical, reason string) {
	i = 1
	// Where git runs, as it reaches it: each -C a chdir, through links.
	physical = dir
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		// Configuration given on the command line.
		key := ""
		switch w := words[i]; {
		case (w == "-c" || w == "--config-env") && i+1 < len(words):
			key, _, _ = strings.Cut(words[i+1], "=")
			config = append(config, w, words[i+1])
		case strings.HasPrefix(w, "--config-env="):
			key, _, _ = strings.Cut(strings.TrimPrefix(w, "--config-env="), "=")
			config = append(config, w)
		case w == "-C" && i+1 < len(words):
			if dir = expandPath(ctx, words[i+1], dir); !filepath.IsAbs(dir) {
				dir = ""
			}
			physical = physicalPath(physical, shellPath(ctx, words[i+1], i+1 < len(expands) && expands[i+1]))
		case w == "--git-dir" || w == "--work-tree" || strings.HasPrefix(w, "--git-dir=") || strings.HasPrefix(w, "--work-tree="):
			dir = ""
			located = true
		}
		if reason := checkOneCommandKey(key); reason != "" {
			return i, config, located, dir, physical, reason
		}
		if gitValueFlags[words[i]] {
			i++
		}
		i++
	}
	return i, config, located, dir, physical, ""
}

func checkGitOperation(ctx context.Context, sub string, rest []string, expands []bool, g gitState, fed bool, staged []string) string {
	switch {
	case sub == "credential" && len(rest) > 0 && rest[0] == "fill",
		sub == "credential-osxkeychain" && len(rest) > 0 && rest[0] == "get":
		return secretRead
	case sub == "sign-pass":
		return keyTouch
	case sub == "push":
		return "Publishing a branch is the operator's step, signed with their key. Open a new branch as a draft PR with `agent-pr open`, or end your report with `git sign-pass --push` for the operator to run."
	case overSSH(ctx, sub, rest, g):
		return keyTouch
	case sub == "remote" && len(rest) > 0 && (rest[0] == "add" || rest[0] == "set-url"):
		return remotes
	case hasFlag(rest, "--no-verify") || sub == "commit" && hasFlag(rest, "-n"):
		return "Repository hooks check every change, and stay on. Fix what they report and run the command again without `--no-verify`; if a hook itself is broken, say so in your report for the operator."
	case sub == "tag" && tagWrites(rest):
		return "Tags are published history, which is the operator's to make or remove. List them with `git tag -l`, and put the `git tag` command in your report for the operator."
	case sub == "config" && !configRead(rest):
		if reason := checkGitConfigWrite(rest, expands, fed); reason != "" {
			return reason
		}
	}
	if reason := checkSigning(ctx, sub, rest, g); reason != "" {
		return reason
	}
	return checkConflictMarkers(ctx, sub, rest, gitState{dir: g.dir}, staged)
}

func checkGitConfigWrite(rest []string, expands []bool, fed bool) string {
	if shellAliasSet(rest, expands, fed) {
		return shellAlias
	}
	for _, w := range rest {
		key := strings.ToLower(w)
		switch {
		case strings.HasPrefix(key, "pr-loop."):
			return "pr-loop.* settings are the operator's to change. Read them with `git config --get`, and put the `git config` command you propose in the report for the operator."
		case key == "user.signingkey" || strings.HasPrefix(key, "gpg."):
			// In any file, --worktree included: a program named here runs
			// when the operator signs, and a key names whose
			// signatures count as theirs.
			return "Signing settings say which key signs for the operator and which program signs and checks, so they are the operator's to change. Commit unsigned with `git -c commit.gpgsign=false commit`, and put the `git config` command you propose in the report for the operator."
		case includeKey(key):
			return includeConfig
		case remoteURL.MatchString(key):
			return remotes
		}
		if reason := checkConfigKey(key); reason != "" {
			return reason
		}
		if !hasFlag(rest, "--worktree") && sharedKeys.MatchString(key) {
			return sharedConfig
		}
	}
	return ""
}

// movesGit reports whether git is sent elsewhere for the rest of a line:
// moved already, or c assigns a variable that does (gitLocated), for
// itself or as the words of export, declare or typeset.
func movesGit(c call, moved bool) bool {
	if moved || gitLocated(c.env) {
		return true
	}
	n := c.named()
	return len(n.words) > 0 && exporters[n.words[0]] && gitLocated(n.words[1:])
}

// exporters are the builtins whose words assign and export variables.
var exporters = set("export", "declare", "typeset")

// gitLocated reports whether the assignments env name a git directory,
// work tree, index or object store, so git works somewhere other than
// where it runs.
func gitLocated(env []string) bool {
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if set("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR")[name] {
			return true
		}
	}
	return false
}

// scratchRepo reports whether a reviewer's git command sub, with these
// arguments (expands saying which the shell expands) and the assignments
// vars made for it, run in dir as git reaches it, works only in a
// repository the reviewer made for itself, and returns that repository's
// directory: the one init or clone makes, else dir. That directory, each
// file the command writes outside it, and the git directory, common
// directory and work tree git opens there must all lie under one of
// scratchRoots and apart from checkout and from the repository it belongs
// to. A copy of a worktree, whose .git file leads back to the reviewed
// repository, or a link into the checkout, therefore never passes. No push or pack sent to another repository
// passes, nor a variable naming another repository's directories.
func scratchRepo(ctx context.Context, sub string, rest []string, expands []bool, dir, checkout string, vars []string) (string, bool) {
	if dir == "" || checkout == "" || set("push", "send-pack", "receive-pack")[sub] {
		return "", false
	}
	if gitLocated(vars) {
		return "", false
	}
	// The checkout, and the repository it belongs to, wherever that is.
	reviewed := []string{checkout}
	if common, ok := (gitState{dir: checkout}).run(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir"); ok {
		reviewed = append(reviewed, common)
	}
	free := func(path string) bool {
		return path != "" &&
			!slices.ContainsFunc(reviewed, func(r string) bool { return within(path, r) || within(r, path) }) &&
			slices.ContainsFunc(scratchRoots(env.From(ctx)), func(root string) bool { return within(path, root) })
	}
	repo, outputs := gitTargets(ctx, sub, rest, expands, dir)
	if !free(repo) || slices.ContainsFunc(outputs, func(path string) bool { return !free(path) }) {
		return "", false
	}
	opened, ok := openedRepo(ctx, repo)
	if !ok || slices.ContainsFunc(opened, func(path string) bool { return !free(path) }) {
		return "", false
	}
	return repo, true
}

// repoTimeout bounds each git the guard runs; a git that takes longer is
// a refusal.
var repoTimeout = 5 * time.Second

// gitDeadlineKey is the context key of withGitDeadline's deadline.
type gitDeadlineKey struct{}

// withGitDeadline is ctx with d in place of repoTimeout for each git
// timedGit runs under it, so a test's stalled git ends without that wait.
func withGitDeadline(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, gitDeadlineKey{}, d)
}

// gitDeadline bounds each git timedGit runs under ctx: repoTimeout, or
// what withGitDeadline gave ctx.
func gitDeadline(ctx context.Context) time.Duration {
	if d, ok := ctx.Value(gitDeadlineKey{}).(time.Duration); ok {
		return d
	}
	return repoTimeout
}

// openedRepo is the git directory, common directory and work tree git
// opens in dir, as git itself finds them: through a .git file and its
// commondir, and core.worktree. It is none, and ok, where dir does not
// exist or holds no repository yet, which init or clone makes. ok is false
// when git fails there for any other reason, or takes longer than
// repoTimeout.
func openedRepo(ctx context.Context, dir string) (paths []string, ok bool) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, true
	} else if err != nil {
		return nil, false
	}
	run := func(args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(ctx, repoTimeout)
		defer cancel()
		cmd := git.Command(ctx, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(gitenv.Without(cmd.Env), "LC_ALL=C")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), stderr.String(), err
	}
	out, stderr, err := run("rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	switch {
	case err == nil:
		paths = strings.Split(out, "\n")
	case strings.Contains(stderr, "not a git repository"):
		return nil, true
	default:
		return nil, false
	}
	switch top, stderr, err := run("rev-parse", "--show-toplevel"); {
	case err == nil:
		paths = append(paths, top)
	case strings.Contains(stderr, "must be run in a work tree"): // a bare repository
	default:
		return nil, false
	}
	return paths, true
}

// configUnread is why a git configuration file named for a command is
// refused when the guard cannot read it.
const configUnread = "Git's configuration is named here as a file the guard cannot read: it does not exist yet, or its path " +
	"comes from a variable. Name an existing file by its full path, or /dev/null."

// configFileEntries are the KEY, VALUE entries of the git configuration
// file at path, as git reads them, within repoTimeout. A file that is
// missing, named by a relative or expanded path, or unreadable, and one
// that includes another, is refused with the reason.
func configFileEntries(ctx context.Context, path string) (entries [][2]string, reason string) {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "$`") {
		return nil, configUnread
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, configUnread
	}
	ctx, cancel := context.WithTimeout(ctx, repoTimeout)
	defer cancel()
	cmd := git.Command(ctx, "config", "--file", path, "--null", "--list")
	cmd.Env = append(gitenv.Without(cmd.Env), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, configUnread
	}
	for _, entry := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		if k := strings.ToLower(key); strings.HasPrefix(k, "include.") || strings.HasPrefix(k, "includeif.") {
			return nil, configInclude
		}
		if key != "" {
			entries = append(entries, [2]string{key, value})
		}
	}
	return entries, ""
}

// gitTargets are the repository a git command sub, run in dir, works in
// (the one init or clone makes, else dir) and the files and directories it
// writes outside it, as git reaches each from dir.
func gitTargets(ctx context.Context, sub string, args []string, expands []bool, dir string) (repo string, outputs []string) {
	path := func(j int) string { return physicalPath(dir, shellPath(ctx, args[j], j < len(expands) && expands[j])) }
	type option struct{ short, long string }
	writes := []option{{"", "--output"}}
	switch sub {
	case "archive":
		writes = append(writes, option{"-o", "--output"})
	case "format-patch":
		writes = append(writes, option{"-o", "--output-directory"})
	case "checkout-index":
		writes = append(writes, option{"", "--prefix"})
	case "init", "clone":
		writes = append(writes, option{"", "--separate-git-dir"})
	}
	for j := range args {
		for _, o := range writes {
			if p, ok := gitOutputOption(ctx, args, expands, dir, j, o.short, o.long); ok {
				outputs = append(outputs, p)
			}
		}
	}
	positional := gitPositionals(sub, args)
	repo = dir
	switch {
	case sub == "init" && len(positional) > 0:
		repo = path(positional[0])
	case sub == "clone" && len(positional) > 1:
		repo = path(positional[1])
	case sub == "clone" && len(positional) == 1:
		source := strings.TrimSuffix(strings.TrimSuffix(args[positional[0]], "/"), "/.git")
		if !strings.Contains(source, "://") && !strings.Contains(source, ":") {
			source = path(positional[0])
		}
		name := strings.TrimSuffix(filepath.Base(strings.ReplaceAll(source, ":", "/")), ".git")
		repo = filepath.Join(dir, name)
	case (sub == "worktree" || sub == "bundle") && len(positional) > 1 &&
		(args[positional[0]] == "add" || args[positional[0]] == "create"):
		outputs = append(outputs, path(positional[1]))
	}
	return repo, outputs
}

// gitOutputOption reads the path given by an option and its attached or next-word value.
// short may be empty; returned paths follow shell expansion and filesystem links.
func gitOutputOption(ctx context.Context, args []string, expands []bool, dir string, j int, short, long string) (string, bool) {
	a := args[j]
	switch {
	case (short != "" && a == short || a == long) && j+1 < len(args):
		return physicalPath(dir, shellPath(ctx, args[j+1], j+1 < len(expands) && expands[j+1])), true
	case strings.HasPrefix(a, long+"="):
		return physicalPath(dir, shellPath(ctx, strings.TrimPrefix(a, long+"="), j < len(expands) && expands[j])), true
	case short != "" && len(a) > len(short) && strings.HasPrefix(a, short) && !strings.HasPrefix(a, "--"):
		return physicalPath(dir, shellPath(ctx, a[len(short):], j < len(expands) && expands[j])), true
	}
	return "", false
}

// gitPositionals are the indexes of the arguments of git's command sub
// that are neither options nor the values of the options that take one.
func gitPositionals(sub string, args []string) []int {
	valued := map[string]map[string]bool{
		"init": set("--template", "--separate-git-dir", "-b", "--initial-branch", "--object-format", "--ref-format"),
		"clone": set("-o", "--origin", "-b", "--branch", "-u", "--upload-pack", "--template", "-c", "--config",
			"--depth", "--shallow-since", "--shallow-exclude", "--reference", "--reference-if-able",
			"--separate-git-dir", "-j", "--jobs", "--filter", "--server-option", "--bundle-uri", "--revision"),
		"worktree": set("-b", "-B", "--reason"),
	}[sub]
	var out []int
	for j := 0; j < len(args); j++ {
		switch a := args[j]; {
		case a == "--":
			for k := j + 1; k < len(args); k++ {
				out = append(out, k)
			}
			return out
		case valued[a]:
			j++
		case !strings.HasPrefix(a, "-"):
			out = append(out, j)
		}
	}
	return out
}

// physicalPath is where a chdir to p from base lands: each step taken
// through the links it meets, as the kernel takes it, so that ".." after a
// link leaves the link's target, not the link. "" when base is "" and p is
// relative.
func physicalPath(base, p string) string {
	cur := base
	switch {
	case filepath.IsAbs(p):
		cur = "/"
	case base == "":
		return ""
	}
	if real := realPath(cur); real != "" {
		cur = real
	}
	for _, step := range strings.Split(p, "/") {
		switch step {
		case "", ".":
		case "..":
			cur = filepath.Dir(cur)
		default:
			cur = filepath.Join(cur, step)
			if real := realPath(cur); real != "" {
				cur = real
			}
		}
	}
	return cur
}

// shellPath is word, a path as a command line gives it, with $HOME and ~
// in their place, as expandPath has them, and $TMPDIR where the shell
// expands the word.
func shellPath(ctx context.Context, word string, expanded bool) string {
	if tmp := env.From(ctx).Get("TMPDIR"); expanded && tmp != "" {
		for _, v := range []string{"${TMPDIR}", "$TMPDIR"} {
			if word == v || strings.HasPrefix(word, v+"/") {
				word = strings.TrimSuffix(tmp, "/") + strings.TrimPrefix(word, v)
				break
			}
		}
	}
	home := homeDir(ctx)
	for _, h := range []string{"${HOME}", "$HOME"} {
		if word == h || strings.HasPrefix(word, h+"/") {
			word = home + strings.TrimPrefix(word, h)
		}
	}
	if word == "~" || strings.HasPrefix(word, "~/") {
		word = home + word[1:]
	}
	return word
}

// tagLists are the `git tag` options that make it list or verify tags.
var tagLists = set("-l", "--list", "-v", "--verify", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at")

// tagWrites reports whether `git tag` with these arguments creates,
// deletes or moves a tag rather than listing or verifying them.
func tagWrites(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, _ := strings.Cut(a, "=")
		switch {
		case tagLists[name], strings.HasPrefix(a, "-n") && !strings.HasPrefix(a, "--"):
			return false
		case a == "--sort" || a == "--format" || a == "--color" || a == "--column":
			i++
		case !strings.HasPrefix(a, "-"),
			set("-a", "-s", "-u", "-f", "-d", "-m", "-F", "-e", "--annotate", "--sign", "--local-user", "--force",
				"--delete", "--message", "--file", "--edit")[name]:
			return true
		}
	}
	return false
}

const remotes = "Where a repository's remotes point is the operator's configuration. Use the remotes as they are, and put the change you need in your report for the operator."

var remoteURL = regexp.MustCompile(`^remote\..*\.(push)?url$`)

// configRead reports whether `git config`'s arguments only read.
func configRead(args []string) bool {
	if len(args) > 0 && (args[0] == "get" || args[0] == "list") {
		return true
	}
	for _, a := range args {
		switch {
		case a == "--get" || a == "--get-all" || a == "--get-regexp" || a == "--get-urlmatch" || a == "-l" || a == "--list",
			strings.HasPrefix(a, "--get-color"):
			return true
		}
	}
	return false
}

// checkGh checks gh's arguments, with which of them the shell expands, for
// who: a reviewer is kept to reading GitHub, and every session to what is
// not the operator's call. It reads files a GraphQL call names only inside
// workspace, and none when workspace is "".
func checkGh(args []string, expanded []bool, workspace string, who role) string {
	if who == reviewer && !ghReadsOnly(args, expanded, workspace) {
		return reviewerReport
	}
	return checkBaselineGh(args, expanded, workspace)
}

// ghReadsOnly reports whether a gh call only reads GitHub.
func ghReadsOnly(args []string, expanded []bool, workspace string) bool {
	switch {
	case len(args) >= 2 && ghReadOnly[args[0]+" "+args[1]]:
		return true
	case len(args) >= 1 && args[0] == "api":
		return checkAPI(args[1:], expanded[1:], workspace, "a write") == ""
	}
	return false
}

// checkAPI denies a `gh api` call that writes, with write as the reason
// for a REST call.
func checkAPI(args []string, expanded []bool, workspace, write string) string {
	endpoint := ""
	for i := 0; i < len(args); i++ {
		if ghAPIValueFlags[args[i]] {
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			endpoint = args[i]
			break
		}
	}
	if endpoint == "graphql" {
		return checkGraphQL(args, expanded, workspace)
	}
	method, explicit, fields := apiMethod(args)
	if method != "GET" || (fields && !explicit) {
		return write
	}
	return ""
}

// ghReads are the gh commands every session may run, by command group;
// an empty verb stands for every command in the group, and the group alone
// for gh's help.
var ghReads = map[string]map[string]bool{
	"":           set(""),
	"pr":         set("", "view", "list", "diff", "checks", "status", "checkout"),
	"issue":      set("", "view", "list", "status"),
	"repo":       set("", "view", "list", "clone", "set-default"),
	"run":        set("", "view", "list", "watch", "download"),
	"release":    set("", "view", "list", "download"),
	"workflow":   set("", "view", "list"),
	"gist":       set("", "view", "list"),
	"label":      set("", "list"),
	"secret":     set("", "list"),
	"variable":   set("", "list", "get"),
	"cache":      set("", "list"),
	"ruleset":    set("", "list", "view", "check"),
	"extension":  set("", "list", "search", "browse"),
	"alias":      set("", "list"),
	"config":     set("", "get", "list"),
	"org":        set("", "list"),
	"auth":       set("", "status"),
	"search":     nil,
	"browse":     nil,
	"status":     nil,
	"version":    nil,
	"help":       nil,
	"completion": nil,
}

const (
	ghOperatorsCall = "Merging, closing, reopening or marking a PR ready is the operator's call. Say in your report that the PR is ready for it."
	ghComments      = "Reviews, top-level comments and issues are the operator's to write. Reply inside a review thread with `agent-pr reply`, and put anything else in your report for the operator."
	ghDraft         = "A PR opens as a draft; marking it ready is the operator's call. Open it with `agent-pr open`, or with `gh pr create --draft`."
	ghEdit          = "Only a PR's base, title and body may change here. Use `gh pr edit` with `--base`, `--title`, `--body` or `--body-file`, and leave labels, reviewers and the rest to the operator."
	ghAuth          = "GitHub credentials stay with gh and agent-pr. Use `gh` or `agent-pr` commands, which hold the login, and leave gh's login to the operator."
	ghAPIWrite      = "Only read-only `gh api` calls are allowed. Reply in a review thread with `agent-pr reply` or `resolve`, and put any other write in your report for the operator."
)

// ghEditFlags are the `gh pr edit` flags every session may use, with
// whether each takes the next word as its value.
var ghEditFlags = map[string]bool{"--base": true, "-B": true, "--title": true, "-t": true, "--body": true, "-b": true,
	"--body-file": true, "-F": true, "--repo": true, "-R": true}

// checkBaselineGh keeps every session from the GitHub changes that are
// the operator's to make.
func checkBaselineGh(args []string, expanded []bool, workspace string) string {
	words := ghCommandWords(args)
	group, verb := "", ""
	if len(words) > 0 {
		group = words[0]
	}
	if len(words) > 1 {
		verb = words[1]
	}
	switch {
	case group == "api":
		at := slices.Index(args, "api")
		return checkAPI(args[at+1:], expanded[at+1:], workspace, ghAPIWrite)
	case group == "auth" && verb == "status" && hasFlag(args, "-t", "--show-token"):
		return ghAuth
	case group == "auth" && !ghReads[group][verb]:
		return ghAuth
	case group == "pr" && verb == "create":
		return checkGhCreate(args)
	case group == "pr" && verb == "edit":
		return checkGhEdit(args)
	case group == "pr" && verb == "ready":
		if hasFlag(args, "--undo") {
			return ""
		}
		return ghOperatorsCall
	case group == "pr" && (verb == "merge" || verb == "close" || verb == "reopen"):
		return ghOperatorsCall
	case group == "pr" && (verb == "review" || verb == "comment"), group == "issue" && !ghReads[group][verb]:
		return ghComments
	}
	verbs, known := ghReads[group]
	switch {
	case !known:
		return "The guard does not know `gh " + group + "`, so it cannot tell a read from a write. Use a gh command it knows, such as `gh pr view` or a GET with `gh api`, or put the command in your report for the operator."
	case verbs == nil || verbs[verb]:
		return ""
	}
	return "`gh " + group + " " + verb + "` changes GitHub in a way that is the operator's call. Put the command in your report for the operator."
}

func ghCommandWords(args []string) []string {
	var words []string
	for i := 0; i < len(args) && len(words) < 2; i++ {
		switch a := args[i]; {
		case a == "-R" || a == "--repo" || a == "--hostname":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			words = append(words, a)
		}
	}
	return words
}

func checkGhCreate(args []string) string {
	// The last --draft or -d decides, and a value must parse as true.
	draft := false
	for _, a := range args {
		name, value, valued := strings.Cut(a, "=")
		if name != "--draft" && name != "-d" {
			continue
		}
		draft = true
		if valued {
			draft, _ = strconv.ParseBool(value)
		}
	}
	if draft {
		return ""
	}
	return ghDraft
}

func checkGhEdit(args []string) string {
	after := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !after {
			after = a == "edit"
			continue
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, _, attached := strings.Cut(a, "=")
		value, known := ghEditFlags[name]
		if !known {
			return ghEdit
		}
		if value && !attached {
			i++
		}
	}
	return ""
}

const graphQLMutation = "GraphQL mutations go through agent-pr. Use `agent-pr push`, `reply`, `resolve`, `request` or `link`; " +
	"any other write goes in the report for the operator."

const unreadableQuery = "The guard cannot read this GraphQL query, so it cannot tell a read from a mutation. " +
	"Pass the query inline with `gh api graphql -f query='...'`, or name a file in the workspace with `-F query=@FILE` in a command of its own; " +
	"a write goes through `agent-pr push`, `reply`, `resolve` or `request`."

// checkGraphQL denies a mutation, and a query or request body the guard
// cannot read: one from stdin, one the shell expands, or a file that
// readQuery refuses. Other fields are GraphQL variables, which cannot make a
// read a write.
func checkGraphQL(args []string, expanded []bool, workspace string) string {
	if strings.Contains(strings.Join(args, " "), "mutation") {
		return graphQLMutation
	}
	for i := 0; i < len(args); i++ {
		flag, value, at, next := apiOption(args, i)
		i = next
		var file string
		switch flag {
		case "-f", "-F", "--field", "--raw-field":
			key, v, _ := strings.Cut(value, "=")
			if expanded[at] && (key == "query" || strings.ContainsAny(key, "$`")) {
				return unreadableQuery
			}
			// Only -F and --field read the file; checking it for -f too
			// denies nothing a read needs.
			if key != "query" || !strings.HasPrefix(v, "@") {
				continue
			}
			file = v[1:]
		case "--input":
			if expanded[at] {
				return unreadableQuery
			}
			file = value
		default:
			continue
		}
		query, err := readQuery(workspace, file)
		if err != nil {
			return unreadableQuery
		}
		if strings.Contains(string(query), "mutation") {
			return graphQLMutation
		}
	}
	return ""
}

func apiOption(args []string, i int) (flag, value string, at, next int) {
	flag, value, at = args[i], "", i
	switch {
	case strings.HasPrefix(flag, "--") && strings.Contains(flag, "="):
		flag, value, _ = strings.Cut(flag, "=")
	case len(flag) > 2 && (flag[:2] == "-f" || flag[:2] == "-F"):
		flag, value = flag[:2], flag[2:]
	case ghAPIValueFlags[flag] && i+1 < len(args):
		i++
		value, at = args[i], i
	}
	return flag, value, at, i
}

// readQuery reads a regular file of at most a mebibyte that resolves, through
// any symlinks, to a path inside workspace. A relative path is relative to
// workspace.
func readQuery(workspace, path string) ([]byte, error) {
	if workspace == "" || path == "" || path == "-" {
		return nil, errors.New("no file the guard can read")
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(workspace, path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("outside the workspace")
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("not a small regular file")
	}
	return os.ReadFile(real)
}

// apiMethod reads a `gh api` call's method, whether it was given, and
// whether the call sends fields, which make gh POST unless a method is
// given; each flag separate from its value or attached (-XPOST,
// --method=PUT, -fbody=x).
func apiMethod(args []string) (method string, explicit, fields bool) {
	method = "GET"
	for i, a := range args {
		switch {
		case a == "-X" || a == "--method":
			if i+1 < len(args) {
				method, explicit = strings.ToUpper(args[i+1]), true
			}
		case strings.HasPrefix(a, "--method="):
			method, explicit = strings.ToUpper(strings.TrimPrefix(a, "--method=")), true
		case strings.HasPrefix(a, "-X"):
			method, explicit = strings.ToUpper(strings.TrimPrefix(a[2:], "=")), true
		case a == "-f" || a == "-F" || a == "--field" || a == "--raw-field" || a == "--input",
			strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F"),
			strings.HasPrefix(a, "--field=") || strings.HasPrefix(a, "--raw-field=") || strings.HasPrefix(a, "--input="):
			fields = true
		}
	}
	return method, explicit, fields
}
