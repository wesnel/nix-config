// Package agentspawn starts a claude or codex session, with a prompt, in a
// terminal buffer of the operator's running Emacs. It is the one place that
// talks to the operator's Emacs server for an agent: the agent-spawn
// command and agent-ops' agent_spawn tool both call Run, and they run
// outside the agent's sandbox, so nothing an agent passes may choose the
// Lisp, the program or the socket. The values a request carries are
// checked here and quoted into a fixed form; the socket and the programs
// come from agent-tools' config, which a home-manager switch writes.
package agentspawn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wesnel/agent-tools/internal/checkedfile"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/refusal"
	"github.com/wesnel/agent-tools/internal/uuid"
)

// Harness names the agent a session runs: Claude or Codex.
type Harness string

const (
	Claude Harness = "claude"
	Codex  Harness = "codex"
)

// Config is agent-tools' config.json agentSpawn: the operator's Emacs
// server socket and the absolute paths of emacsclient and of each harness.
// Absolute, since a caller's PATH could name a program an agent planted,
// and the session runs with the daemon's, where the harness may be missing.
type Config struct {
	Socket      string `json:"socket"`
	Emacsclient string `json:"emacsclient"`
	Claude      string `json:"claude"`
	Codex       string `json:"codex"`
}

// Request is what a caller asks for: the harness to run, the directory to
// run it in, and the prompt it starts with.
type Request struct {
	Harness Harness
	Dir     string
	Prompt  string
	// ID, Args and Env are for Go callers that fix their values, such as
	// review-watch; the command and the tool offer none of them, since each
	// chooses how the session is confined. ID is the Claude session's, a
	// new one where empty. Args go to the harness before the prompt. Env
	// holds NAME=value entries the session starts with.
	ID   string
	Args []string
	Env  []string
}

// Result is the session started: its buffer, harness, the directory it
// runs in, symbolic links resolved, and its depth.
type Result struct {
	Buffer  string `json:"buffer"`
	Harness string `json:"harness"`
	Dir     string `json:"dir"`
	Depth   int    `json:"depth"`
	// Session is the address of a Claude child, the ID and name it was
	// started with; nil for Codex, which is not given one at start.
	Session *Session `json:"session,omitempty"`
}

// Session is a session's harness, ID and name, as agent-plan commits
// prints one.
type Session struct {
	Harness string `json:"harness"`
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
}

const (
	// DepthEnv holds how many spawns deep a session is: unset in one the
	// operator started, and one more in each session Run starts.
	DepthEnv = "AGENT_SPAWN_DEPTH"
	// MaxDepth is the depth from which a session may not spawn, so an
	// accidental loop of sessions starting sessions stops.
	MaxDepth = 2
	// timeout bounds the emacsclient call: a busy daemon would otherwise
	// hold an agent's tool call for as long as the harness allows.
	timeout = 30 * time.Second
)

// Load reads path's agentSpawn, refusing a host whose config has none,
// such as one with no Emacs server.
func Load(path string) (Config, error) {
	var file struct {
		AgentSpawn *Config `json:"agentSpawn"`
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		return Config{}, fmt.Errorf("reading agent-tools' config: %w", err)
	}
	c := file.AgentSpawn
	if c == nil {
		return Config{}, refusal.New("agent-spawn is not enabled on this host: agent-tools' config %s has no agentSpawn", path)
	}
	for name, p := range map[string]string{"socket": c.Socket, "emacsclient": c.Emacsclient, "claude": c.Claude, "codex": c.Codex} {
		if !filepath.IsAbs(p) {
			return Config{}, fmt.Errorf("agent-tools' config %s gives agentSpawn.%s %q, not an absolute path; "+
				"hand the operator this message, since a home-manager switch writes it", path, name, p)
		}
	}
	return *c, nil
}

// Run starts req's session from the caller ctx's Env describes: its
// directory is the caller's, and its DepthEnv the caller's depth. It
// refuses a request it cannot start safely before it reaches Emacs.
func Run(ctx context.Context, cfg Config, req Request) (Result, error) {
	program, err := cfg.program(req.Harness)
	if err != nil {
		return Result{}, err
	}
	if err := checkPrompt(req.Prompt); err != nil {
		return Result{}, err
	}
	if err := checkStart(req); err != nil {
		return Result{}, err
	}
	depth, err := callerDepth(env.From(ctx))
	if err != nil {
		return Result{}, err
	}
	dir, err := sameRepository(ctx, req.Dir)
	if err != nil {
		return Result{}, err
	}
	name := fmt.Sprintf("*agent-spawn: %s %s*", req.Harness, filepath.Base(dir))
	var session *Session
	args := append(slices.Clone(req.Args), "--", req.Prompt)
	if req.Harness == Claude {
		id := req.ID
		if id == "" {
			id = uuid.New()
		}
		// The directory's name tells the operator which session it is in
		// ListAgents; the ID's start keeps two in one directory apart.
		session = &Session{Harness: string(Claude), ID: id, Name: "spawn-" + filepath.Base(dir) + "-" + id[:8]}
		args = append([]string{"--session-id", id, "--name", session.Name}, args...)
	}
	f := form(dir, program, args, string(req.Harness), name,
		append([]string{fmt.Sprintf("%s=%d", DepthEnv, depth+1)}, req.Env...))
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := env.Command(ctx, cfg.Emacsclient, "--socket-name="+cfg.Socket, "--alternate-editor=false",
		"--timeout="+strconv.Itoa(int(timeout/time.Second)), "--eval", f)
	// No server runs the alternate editor, false, by $PATH, outside the
	// sandbox: with no environment, that is the system's default path,
	// never the caller's.
	cmd.Env = []string{}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return Result{}, fmt.Errorf("emacsclient on %s: %w: %s", cfg.Socket, err, strings.TrimSpace(stderr.String()))
	}
	buffer, err := readLispString(strings.TrimSpace(string(out)))
	if err != nil {
		return Result{}, fmt.Errorf("emacsclient on %s printed %q: %w", cfg.Socket, out, err)
	}
	return Result{Buffer: buffer, Harness: string(req.Harness), Dir: dir, Depth: depth + 1, Session: session}, nil
}

// ReadPrompt is the text of the prompt file at path, a regular file in the
// caller's work tree or the scratch area and not a credential, as
// checkedfile.Read checks: it is read outside the sandbox and its text
// goes to a model, so it must be one the agent could read itself.
func ReadPrompt(ctx context.Context, path string) (string, error) {
	data, err := checkedfile.Read(ctx, path, promptRoots(ctx))
	write := "write the prompt to a file of its own under $TMPDIR and name that"
	switch {
	case errors.Is(err, checkedfile.ErrLinked):
		return "", refusal.New("%s has other hard links, which may be anywhere; %s", path, write)
	case errors.Is(err, checkedfile.ErrCredential):
		return "", refusal.New("%s is a credential, which stays out of prompts; %s", path, write)
	case errors.Is(err, checkedfile.ErrOutside), errors.Is(err, checkedfile.ErrNotRegular):
		return "", refusal.New("%s is not a regular file in the caller's work tree or the scratch area ($TMPDIR, /tmp); %s", path, write)
	case err != nil:
		return "", err
	}
	return string(data), nil
}

func (c Config) program(h Harness) (string, error) {
	switch h {
	case Claude:
		return c.Claude, nil
	case Codex:
		return c.Codex, nil
	}
	return "", refusal.New("harness %q is neither claude nor codex", h)
}

func checkPrompt(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return refusal.New("the prompt is empty")
	case strings.ContainsRune(p, 0):
		return refusal.New("the prompt holds a NUL byte, which no program argument can")
	case !utf8.ValidString(p):
		return refusal.New("the prompt is not UTF-8")
	}
	return nil
}

// checkStart refuses an ID, Args or Env the harness could not be started
// with as given.
func checkStart(req Request) error {
	if req.ID != "" && (req.Harness != Claude || !uuid.Valid(req.ID)) {
		return refusal.New("the session ID %q is not a UUID for claude, the one harness that takes one", req.ID)
	}
	for _, v := range slices.Concat(req.Args, req.Env) {
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
			return refusal.New("the argument or environment entry %q holds a NUL byte or is not UTF-8", v)
		}
	}
	for _, v := range req.Env {
		if strings.IndexByte(v, '=') < 1 {
			return refusal.New("the environment entry %q is not NAME=value", v)
		}
	}
	return nil
}

func callerDepth(e env.Env) (int, error) {
	v := e.Get(DepthEnv)
	if v == "" {
		return 0, nil
	}
	d, err := strconv.Atoi(v)
	if err != nil || d < 0 {
		return 0, refusal.New("%s=%q is no depth", DepthEnv, v)
	}
	if d >= MaxDepth {
		return 0, refusal.New("this session is at spawn depth %d, the limit: a session it started could not report back "+
			"to anyone watching; hand the prompt to the operator instead", d)
	}
	return d, nil
}

// sameRepository is dir with symbolic links resolved, where it is a
// directory in a work tree of the caller's repository: the caller's own or
// a linked worktree of it, which share a git common directory. A session
// elsewhere would run under another project's agent config, which may be
// looser than the caller's. Inside the repository, project config the
// caller wrote, such as a subdirectory's .claude/settings.local.json or a
// worktree's .codex/config.toml, still applies to the session: this check
// is sized to an agent's accidents, not to one planting config on purpose.
func sameRepository(ctx context.Context, dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", refusal.New("the directory %q is not an absolute path", dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err == nil {
		var info os.FileInfo
		if info, err = os.Stat(resolved); err == nil && !info.IsDir() {
			err = fmt.Errorf("not a directory")
		}
	}
	if err != nil {
		return "", refusal.New("%s is not a directory: %v", dir, err)
	}
	g := git.In(ctx)
	if _, err := g.Toplevel(); err != nil {
		return "", refusal.New("the caller's directory %s is in no git repository's work tree: %v", env.From(ctx).Dir(), err)
	}
	mine, err := g.Run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	there := git.In(git.At(ctx, resolved))
	if inside, err := there.Run("rev-parse", "--is-inside-work-tree"); err != nil || inside != "true" {
		return "", refusal.New("%s is not in a git work tree", dir)
	}
	theirs, err := there.Run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if canonical(mine) != canonical(theirs) {
		return "", refusal.New("%s is in another repository than the caller's (%s, not %s); start the session in a "+
			"worktree of this one, such as one git task-worktree makes", dir, theirs, mine)
	}
	return resolved, nil
}

func canonical(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// form is the Lisp the server evaluates: a new buffer named after name,
// shown in a window of the selected frame, or of a visible one, without
// selecting it, running program with args in dir with vars added to its
// environment, the first of a name winning, in ghostel where ghostel-exec
// is defined and term otherwise. It returns the buffer's name. Every value
// is quoted by lispString; nothing else varies.
func form(dir, program string, args []string, harness, name string, vars []string) string {
	quoted := func(values []string) string {
		out := make([]string, len(values))
		for i, v := range values {
			out[i] = lispString(v)
		}
		return strings.Join(out, " ")
	}
	return fmt.Sprintf(formTemplate,
		lispString(dir+"/"), lispString(program), quoted(args),
		quoted(vars), lispString(name), lispString(harness))
}

const formTemplate = `(let* ((dir %s)
       (program %s)
       (args (list %s))
       (process-environment (append (list %s) process-environment))
       (default-directory dir)
       (buffer (generate-new-buffer %s))
       (harness %s)
       (frame (if (frame-visible-p (selected-frame))
                  (selected-frame)
                (seq-find (function frame-visible-p) (frame-list)))))
  (with-current-buffer buffer
    (setq default-directory dir))
  (when frame
    (with-selected-frame frame
      (display-buffer buffer
                      (quote ((display-buffer-use-some-window display-buffer-pop-up-window)
                              (inhibit-same-window . t))))))
  (if (and (require (quote ghostel) nil t) (fboundp (quote ghostel-exec)))
      (ghostel-exec buffer program args
                    (list (cons (quote kind) (quote agent-spawn)) (cons (quote harness) harness)))
    (require (quote term))
    (with-current-buffer buffer
      (term-mode)
      (term-exec buffer (buffer-name buffer) program nil args)
      (term-char-mode)))
  (with-current-buffer buffer
    (setq-local agent-spawn-harness harness))
  (message "agent-spawn: %%s started in %%s" (buffer-name buffer) dir)
  (buffer-name buffer))`

// lispString is s as an Emacs Lisp string literal: a quote and a backslash
// escaped, and every rune outside printable ASCII written as \N{U+X}, which
// no following character can extend, so the server reads s back whatever
// the coding system between emacsclient and it.
func lispString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r >= ' ' && r <= '~':
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, `\N{U+%X}`, r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// promptRoots are the directories a prompt file may be in: the scratch
// area and the caller's work tree.
func promptRoots(ctx context.Context) []string {
	roots := guard.ScratchRoots(ctx)
	if top, err := git.In(ctx).Toplevel(); err == nil {
		roots = append(roots, top)
	}
	return roots
}

// readLispString is the string whose printed form s is, as the server
// prints a string for emacsclient's --eval with pp: in quotes, with a
// quote and a backslash escaped, a newline as \n, a form feed as \f, and
// every other character as itself.
func readLispString(s string) (string, error) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", fmt.Errorf("not a Lisp string")
	}
	var b strings.Builder
	body := s[1 : len(s)-1]
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '\\' {
			if i+1 == len(body) {
				return "", fmt.Errorf("a trailing backslash")
			}
			i++
			switch c = body[i]; c {
			case 'n':
				c = '\n'
			case 'f':
				c = '\f'
			}
		} else if c == '"' {
			return "", fmt.Errorf("an unescaped quote")
		}
		b.WriteByte(c)
	}
	return b.String(), nil
}
