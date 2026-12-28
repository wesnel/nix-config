package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	shared "github.com/wesnel/agent-tools/internal/availability"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/record"
	"github.com/wesnel/agent-tools/internal/redact"
	"github.com/wesnel/agent-tools/internal/refusal"
	"github.com/wesnel/agent-tools/internal/repos"
	"github.com/wesnel/agent-tools/internal/routes"
)

const name = "agent-review"

// span is the range under review: as given, and resolved. For a pull
// request, slug and pr name it, and top is where it was fetched: a
// worktree, with nothing checked out, of the operator's clone (home), or
// its bare clone under Root.
type span struct {
	given, base, tip, top, common string
	commits                       string
	slug                          string
	pr                            int
	home                          bool
	// authorTop survives cleanup of a pull request's temporary checkout.
	authorTop string
	// own is whether the change is the operator's: a range of this
	// repository, or a pull request whose author is the gh login's user.
	own bool
	// cleanup, where set, removes what resolving r made.
	cleanup func()
	// env is the environment the review runs in: its context's Env.
	env env.Env
	// under is the context r was resolved in, without its cancellation, so
	// that its git commands are answered as that context's git.Fake says;
	// nil is context.Background().
	under context.Context
}

// ctx is r's Env under r's context.
func (r *span) ctx() context.Context {
	under := r.under
	if under == nil {
		under = context.Background()
	}
	return env.With(under, r.env)
}

// git runs git in r's Env.
func (r *span) git() git.Where { return git.In(r.ctx()) }

// release removes what resolving r made, once the review is done with it.
func (r *span) release() {
	if r.cleanup != nil {
		r.cleanup()
	}
}

// settings are the agent settings of the clone r is in: for a pull
// request, the operator's clone's, or none in its own bare clone.
func (r *span) settings() (*repos.Settings, error) {
	return repos.Lookup(git.At(r.ctx(), r.top))
}

// resolve resolves the range given in the repository at dir, or, for "", the
// one containing the directory of ctx's Env, in which the review runs.
func resolve(ctx context.Context, dir, given string) (*span, error) {
	base, tip, ok := strings.Cut(given, "..")
	if !ok || strings.HasPrefix(tip, ".") || base == "" || tip == "" {
		return nil, refusal.New("%q is not a range BASE..TIP; pass the range whose commits make up the change, "+
			"such as `origin/main..HEAD`", given)
	}
	r := &span{given: given, top: dir, env: env.From(ctx), under: context.WithoutCancel(ctx)}
	g := r.git()
	var err error
	if r.top == "" {
		if r.top, err = g.Toplevel(); err != nil {
			return nil, err
		}
	}
	if r.common, err = g.Run("-C", r.top, "rev-parse", "--path-format=absolute", "--git-common-dir"); err != nil {
		return nil, err
	}
	for _, p := range []struct {
		rev  string
		into *string
	}{{base, &r.base}, {tip, &r.tip}} {
		if *p.into, err = g.Run("-C", r.top, "rev-parse", "--verify", "--end-of-options", p.rev+"^{commit}"); err != nil {
			return nil, err
		}
	}
	if r.commits, err = g.Run("-C", r.top, "log", "--reverse", "--format=%H %s", r.base+".."+r.tip); err != nil {
		return nil, err
	}
	if r.commits == "" {
		return nil, refusal.New("%s has no commits to review; pass the range whose commits make up the change, "+
			"such as `origin/main..HEAD`", given)
	}
	return r, nil
}

// readFile reads path, relative to the directory of e where it is
// relative, or stdin for "-".
func readFile(e env.Env, path string, stdin io.Reader) (string, error) {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(inDir(e, path))
	}
	return string(data), err
}

// generalReviewer is the other family than the harness e says the caller
// runs in.
func generalReviewer(e env.Env) string {
	if e.Get("CODEX_SANDBOX") != "" || e.Get("CODEX_THREAD_ID") != "" {
		return "claude"
	}
	return "codex"
}

// unavailable says why Codex may not or cannot review from here, in ctx's
// Env, or "". Its account's availability is the caller's to check.
func unavailable(ctx context.Context) string {
	e := env.From(ctx)
	if _, err := e.LookPath("codex"); err != nil {
		return "codex is not on PATH"
	}
	config, err := loadDelegateConfig(e)
	switch {
	case err != nil:
		return fmt.Sprintf("agent-tools' config %s cannot be read: %v", repos.Path(e), err)
	case config.Codex != nil:
		// The provider's auth command stands in for Codex's login, which
		// `codex login status` checks.
		if _, err := config.Codex.args(); err != nil {
			return fmt.Sprintf("agent-tools' config %s: %v", repos.Path(e), err)
		}
		return ""
	}
	// A review's Codex home has only this file of the user's to sign in
	// with.
	if _, err := codexLogin(e); err != nil {
		return err.Error()
	}
	if err := env.Command(ctx, "codex", "login", "status").Run(); err != nil {
		return "codex is not signed in (`codex login status` fails)"
	}
	return ""
}

// codexConfig is the model provider Codex runs reach their model through,
// such as an AI gateway, in place of Codex's own login, the model they
// use where --model names none, and, where set, the context window in
// tokens Codex assumes for a model it does not know. `--ignore-user-config`
// keeps the user's config.toml, and any provider it names, out of every
// run, so these go on the command line.
type codexConfig struct {
	Model         string        `json:"model"`
	ContextWindow int           `json:"contextWindow"`
	Provider      codexProvider `json:"provider"`
}

// codexProvider is a Codex `model_providers` entry speaking the Responses
// API, whose bearer token is what AuthCommand with AuthArgs prints. Codex
// runs that command itself, so the token is in no argument or environment
// of delegate's.
type codexProvider struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	BaseURL     string   `json:"baseURL"`
	AuthCommand string   `json:"authCommand"`
	AuthArgs    []string `json:"authArgs"`
}

// providerID is what an id may hold to be a bare TOML key, which the
// `model_providers.ID` key path of a `-c` override needs.
var providerID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// args are the `codex exec` arguments that select c's provider.
func (c *codexConfig) args() ([]string, error) {
	p := c.Provider
	if !providerID.MatchString(p.ID) {
		return nil, fmt.Errorf("delegate.codex.provider.id %q is not lower-case letters, digits, `-` and `_`", p.ID)
	}
	if p.BaseURL == "" || p.AuthCommand == "" {
		return nil, fmt.Errorf("delegate.codex.provider %q names no baseURL or no authCommand", p.ID)
	}
	str := func(s string) (string, error) {
		if strings.ContainsFunc(s, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
			return "", fmt.Errorf("delegate.codex.provider %q: %q has a control character, which Codex's "+
				"configuration cannot hold", p.ID, s)
		}
		return `"` + tomlEscape.Replace(s) + `"`, nil
	}
	values := append([]string{p.Name, p.BaseURL, p.AuthCommand}, p.AuthArgs...)
	quoted := make([]string, len(values))
	for i, v := range values {
		q, err := str(v)
		if err != nil {
			return nil, err
		}
		quoted[i] = q
	}
	// Codex's analytics go to OpenAI, not the provider; --ignore-user-config
	// drops the config.toml that turns them off for interactive Codex.
	args := []string{
		"-c", `model_provider="` + p.ID + `"`,
		"-c", fmt.Sprintf(`model_providers.%s={name=%s, base_url=%s, wire_api="responses", auth={command=%s, args=[%s]}}`,
			p.ID, quoted[0], quoted[1], quoted[2], strings.Join(quoted[3:], ", ")),
		"-c", "analytics.enabled=false",
	}
	if c.ContextWindow > 0 {
		args = append(args, "-c", fmt.Sprintf("model_context_window=%d", c.ContextWindow))
	}
	return args, nil
}

type inputs struct {
	availability                 *availability
	r                            *span
	goal, items, prior, redCheck string
	tipChecks                    string
	// adequacy is what the reviewer is told of test adequacy, beside
	// red-check's results.
	adequacy string
	// instructions is the general review's list of the repository's
	// instruction docs at BASE; "" for every other review.
	instructions string
	where        string
	// commands are the clone's ReviewerCommands, which a Claude reviewer
	// but the walkthrough may run; nil for the walkthrough.
	commands []string
	// contract is a focused review's instructions, in place of Contract,
	// and focused the sections it adds: threat notes, the Rollout and
	// reverting section and overlapping branches.
	contract, focused string
	// description is the pull request description, and descriptionFrom
	// what it is, for a refusal to name; "" where none was given.
	description, descriptionFrom string
	// upgrades are an upgrade review's pins and what was gathered for
	// them, which raise its unread-upgrade findings.
	upgrades *upgrades
	// printed is whether the prompt is printed for a sub-agent, whose
	// reply delegate never sees.
	printed bool
}

// notesSection is the security prompt's threat notes, the operator's,
// fenced and redacted, or that there are none.
func notesSection(notes string) string {
	if strings.TrimSpace(notes) == "" {
		return "\n## Threat notes\n\nThe operator keeps no threat notes for this repository: the Checklist alone applies.\n"
	}
	return "\n## Threat notes\n\nThe operator's threat notes for this repository:\n\n" + fenced("text", redact.Secrets(notes))
}

// prompt is the contract, then the range, the goal statement, the items, the
// earlier findings, red-check's JSON and the findings it raised: nothing of
// the author's beyond them.
func prompt(in inputs) string {
	var b strings.Builder
	if in.contract != "" {
		b.WriteString(in.contract)
	} else {
		b.WriteString(Contract)
	}
	fmt.Fprintf(&b, "\n# This review\n\n## Range\n\nBASE..TIP is %s..%s (given as `%s`). Its commits, oldest first:\n\n%s\n\n%s\n",
		in.r.base, in.r.tip, in.r.given, in.r.commits, in.where)
	fmt.Fprintf(&b, "\n## Goal statement\n\n%s\n", redact.Secrets(strings.TrimSpace(in.goal)))
	b.WriteString(in.instructions)
	// Items and earlier findings carry threads and CI logs.
	if s := strings.TrimSpace(in.items); s != "" {
		fmt.Fprintf(&b, "\n## Items\n\n%s\n", redact.Secrets(s))
	}
	if s := strings.TrimSpace(in.prior); s != "" {
		fmt.Fprintf(&b, "\n## Earlier findings\n\nAn earlier finding still standing is reported again, with `reopens` naming it.\n\n%s\n",
			redact.Secrets(s))
	}
	b.WriteString(in.focused)
	b.WriteString(in.tipChecks)
	if in.redCheck != "" {
		fmt.Fprintf(&b, "\n## git red-check %s..%s\n\n%s", in.r.base, in.r.tip, redact.Secrets(in.redCheck))
	}
	if in.adequacy != "" {
		fmt.Fprintf(&b, "\n## Test adequacy\n\n%s", in.adequacy)
	}
	b.WriteString("\nReply with the JSON object the Output section describes, and nothing else.\n")
	return b.String()
}

// Codex is one confined, read-only Codex run.
type Codex struct {
	availability *availability
	// Checkout is a worktree the caller made and removes, whose parent
	// directory is the caller's own and takes the schema, the reply and
	// the run's Codex home.
	Checkout string
	Prompt   string
	// Schema is the JSON schema the reply must fit.
	Schema  []byte
	Model   string
	Timeout time.Duration
	// Log receives Codex's output.
	Log io.Writer
	// Git runs git in the checkout; nil for the git package's Run, with
	// the user's config.
	Git func(args ...string) (string, error)
}

// CodexReply holds the reply and the explicitly requested model, if any.
// Codex's JSON events do not report its automatically selected model.
type CodexReply struct {
	Text, Model string
	// Refused is each call the harness refused the reviewer, as
	// refusalLine writes it.
	Refused []string
}

// CodexRun runs Codex with c's prompt in c's checkout, confined as
// confinement says. It returns an Unconfined where Codex's sandbox cannot
// start confined to the checkout.
func CodexRun(ctx context.Context, c Codex) (*CodexReply, error) {
	e := env.From(ctx)
	a := c.availability
	if a == nil {
		a = newAvailability(e)
	}
	if err := a.check(shared.Codex); err != nil {
		return nil, err
	}
	dir := filepath.Dir(c.Checkout)
	schema, reply := filepath.Join(dir, "reply.schema.json"), filepath.Join(dir, "reply.json")
	if err := os.WriteFile(schema, c.Schema, 0o644); err != nil { //nolint:gosec // a JSON schema compiled into this program
		return nil, err
	}
	head, codex, confined, err := codexConfinement(ctx, c)
	if err != nil {
		return nil, err
	}
	config, err := loadDelegateConfig(e)
	if err != nil {
		return nil, err
	}
	model := c.Model
	var provider []string
	if config.Codex != nil {
		if provider, err = config.Codex.args(); err != nil {
			return nil, err
		}
		if model == "" {
			model = config.Codex.Model
		}
	}

	// A provider's auth command stands in for the login.
	home, err := codexHome(e, dir, config.Codex == nil)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	// Codex's sandbox does not start inside another macOS sandbox; Codex
	// must then not run at all, rather than run its commands unconfined.
	vars := codexVars(e, home)
	if err := probeConfinement(ctx, codex, c.Checkout, head, confined, vars); err != nil {
		return nil, err
	}
	args := append([]string{"exec", "--json", "--ignore-user-config", "--ignore-rules", "--ephemeral", "-C", c.Checkout,
		"--output-schema", schema, "-o", reply}, confined...)
	args = append(args, provider...)
	if model != "" {
		args = append(args, "-m", model)
	}
	cmd := env.Command(ctx, codex, append(args, "-")...)
	cmd.Dir = c.Checkout
	cmd.Env = vars
	cmd.Stdin = strings.NewReader(c.Prompt)
	// Codex's stdout and stderr are copied by goroutines of their own, and
	// both reach c.Log, which need not be safe for concurrent writes.
	log := &lockedWriter{w: c.Log}
	events := &failureEvents{w: log}
	cmd.Stdout, cmd.Stderr = events, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		stopGroup(cmd.Process.Pid, 5*time.Second)
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return nil, events.runError(ctx, err, a)
	}
	data, err := os.ReadFile(reply)
	if err != nil {
		return nil, fmt.Errorf("codex left no reply: %w", err)
	}
	return &CodexReply{Text: string(data), Model: model}, nil
}

// codexVars is the environment Codex runs in: e's, less the variables
// that aim git at a repository, with PATH's directories real and home as
// its Codex home.
func codexVars(e env.Env, home string) []string {
	vars := slices.DeleteFunc(gitenv.Without(e.Environ()), func(kv string) bool { return strings.HasPrefix(kv, "CODEX_HOME=") })
	return append(vars, "PATH="+RealDirs(e.Get("PATH")), "CODEX_HOME="+home)
}

// probeConfinement runs git in Codex's sandbox, confined to checkout, with
// vars as its environment. It returns an Unconfined unless git there reads
// head.
func probeConfinement(ctx context.Context, codex, checkout, head string, confined, vars []string) error {
	probe := env.Command(ctx, codex, append(append([]string{"sandbox"}, confined...),
		"-P", profile, "-C", checkout, "--", "git", "rev-parse", "--verify", "HEAD")...)
	probe.Env = vars
	var probeErr bytes.Buffer
	probe.Stderr = &probeErr
	if out, err := probe.Output(); err != nil || strings.TrimSpace(string(out)) != head {
		return Unconfined(fmt.Sprintf("Codex's sandbox, confined to the worktree, could not run git there (%v: %s)",
			err, strings.TrimSpace(probeErr.String())))
	}
	return nil
}

// codexHome makes a Codex home of one run's own in dir, the caller's
// directory, which removes it. Codex reads instructions, skills, agents,
// memories and hooks from its home, and --ignore-user-config skips only
// its config.toml, so a run in the user's home (CODEX_HOME, else ~/.codex)
// would see them. With login, the new home holds links to the user's
// auth.json and to auth.lock, which Codex holds while it refreshes the
// login; Codex follows the link to replace auth.json, so a refresh reaches
// the user's home, and the lock keeps it from racing the user's own
// Codex. Without the user's auth.json, Codex is not run at all. e names
// the user's home.
func codexHome(e env.Env, dir string, login bool) (string, error) {
	home, err := os.MkdirTemp(dir, "codex-home-")
	if err != nil || !login {
		return home, err
	}
	user, err := codexLogin(e)
	if err != nil {
		return "", err
	}
	for _, name := range []string{"auth.json", "auth.lock"} {
		if err := os.Symlink(filepath.Join(user, name), filepath.Join(home, name)); err != nil {
			return "", err
		}
	}
	return home, nil
}

// codexLogin is the user's Codex home (CODEX_HOME, else ~/.codex, as e
// gives them), as an absolute path, where it holds their login, auth.json;
// else an error naming that file.
func codexLogin(e env.Env) (string, error) {
	user := e.Get("CODEX_HOME")
	if user == "" {
		h := e.Get("HOME")
		if h == "" {
			return "", errors.New("$HOME is not defined")
		}
		user = filepath.Join(h, ".codex")
	}
	if !filepath.IsAbs(user) {
		user = filepath.Join(e.Dir(), user)
	}
	user = filepath.Clean(user)
	if _, err := os.Stat(filepath.Join(user, "auth.json")); err != nil { //nolint:gosec // the user's own Codex home, as their CODEX_HOME or home directory names it
		return "", fmt.Errorf("no Codex login to review with: %w (sign in with `codex login`)", err)
	}
	return user, nil
}

func (events *failureEvents) runError(ctx context.Context, err error, a *availability) error {
	if !events.discard {
		events.event(events.line)
	}
	if events.why != "" {
		return a.failed(shared.Codex, events.why)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("codex stopped: %w", ctx.Err())
	}
	return fmt.Errorf("codex: %w", err)
}

func codexConfinement(ctx context.Context, c Codex) (head, codex string, confined []string, err error) {
	run := c.Git
	if run == nil {
		g := git.In(ctx)
		run = func(args ...string) (string, error) { return g.Run(append([]string{"-C", c.Checkout}, args...)...) }
	}
	head, err = run("rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", "", nil, err
	}
	admin, err := run("rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return "", "", nil, err
	}
	common, err := run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", nil, err
	}
	// Codex runs helpers in its sandbox by executing itself, from the path
	// it was started by, so start it by a path the sandbox lets it read.
	codex, err = env.From(ctx).LookPath("codex")
	if err == nil {
		codex, err = filepath.EvalSymlinks(codex)
	}
	if err != nil {
		return "", "", nil, err
	}
	confined, err = confinement(common, admin, codex, env.From(ctx).TempDir())
	if err != nil {
		return "", "", nil, err
	}
	return head, codex, confined, nil
}

// lockedWriter writes to w one Write at a time.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// stopGroup kills the process group pgid until it is empty, or for at most
// bound. One kill is not enough: a process that forks as the kill lands can
// leave a child in the group that the kill missed.
func stopGroup(pgid int, bound time.Duration) {
	deadline := time.Now().Add(bound)
	for syscall.Kill(-pgid, syscall.SIGKILL) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// Unconfined says why Codex cannot run confined.
type Unconfined string

func (e Unconfined) Error() string { return string(e) }

// profile names the Codex permissions profile confinement defines.
const profile = "delegate"

// FilesystemTable is the filesystem table of a Codex permissions profile,
// as a -c option's value: ":minimal" read, the workspace roots given the
// access NewFilesystemTable names, and each path Add names. TOML holds each
// key of a table once; given one twice, Codex reads the whole -c value as a
// string, and refuses to start. On Linux it also refuses to start on a
// deny inside a denied directory: it mounts over each denied path, and
// cannot create the inner mount point once the outer one is mounted.
type FilesystemTable struct {
	workspace string
	paths     []string // in the order added
	named     map[string]string
}

// NewFilesystemTable is a table whose workspace roots have access workspace.
func NewFilesystemTable(workspace string) *FilesystemTable {
	return &FilesystemTable{workspace: workspace, named: map[string]string{}}
}

// ErrNotAbsolute is Add's error for a relative path: Codex refuses a table
// naming one, and Add's only other keys, the built-in ones, start with ":".
var ErrNotAbsolute = errors.New("Codex's sandbox names only absolute paths")

// Add gives path access. Naming a path again with the same access changes
// nothing; with another, a relative path, or a control character
// TOMLString refuses, it is an error.
func (t *FilesystemTable) Add(path, access string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %q", ErrNotAbsolute, path)
	}
	switch t.named[path] {
	case "":
	case access:
		return nil
	default:
		return fmt.Errorf("Codex's sandbox would name %s both %s and %s", path, t.named[path], access)
	}
	if _, err := TOMLString(path); err != nil {
		return err
	}
	t.named[path] = access
	t.paths = append(t.paths, path)
	return nil
}

// String is the table. It leaves out each denied path whose nearest named
// directory above is denied too, but keeps every denied glob, which can
// match inside a path granted below that directory. It does not know where
// the workspace roots are: a deny inside a root that is itself in a denied
// directory is kept only if Add named the root.
func (t *FilesystemTable) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, `{":minimal"="read", ":workspace_roots"={"."="%s"}`, t.workspace)
	for _, path := range t.paths {
		access := t.named[path]
		if access == "deny" && !strings.ContainsAny(path, "[]*?{}") && t.above(path) == "deny" {
			continue
		}
		quoted, _ := TOMLString(path) // Add refused what it refuses
		fmt.Fprintf(&text, `, %s="%s"`, quoted, access)
	}
	return text.String() + "}"
}

// above is the access of the nearest directory above path the table names,
// or "" where it names none.
func (t *FilesystemTable) above(path string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if access := t.named[dir]; access != "" || dir == filepath.Dir(dir) {
			return access
		}
	}
}

// confinement is the Codex configuration a review runs with: commands may
// read the worktree (Codex's workspace root), what macOS or Linux needs to
// run them (":minimal"), the Nix store, the codex executable and the parts
// of the git directory git needs to show the change, and nothing else; they
// may not write or reach the network. tmp is the review's own temporary
// directory, which is denied with the others. The user's configuration
// stays out with --ignore-user-config, so no MCP server or plugin of theirs
// loads, and the tools that read or reach out outside the sandbox are
// disabled.
func confinement(common, admin, codex, tmp string) ([]string, error) {
	fs := NewFilesystemTable("read")
	reads := []string{"/nix/store", codex, admin}
	for _, p := range []string{"HEAD", "config", "objects", "refs", "packed-refs", "info", "shallow"} {
		reads = append(reads, filepath.Join(common, p))
	}
	// Temporary directories hold other programs' files, which :minimal
	// would let Codex read and write; a read granted above, inside one,
	// still holds, as the more specific rule.
	denies := []string{"/tmp", "/private/tmp", "/private/var/folders", filepath.Clean(tmp)}
	for _, p := range reads {
		if err := fs.Add(p, "read"); err != nil {
			return nil, err
		}
	}
	for _, p := range denies {
		if err := fs.Add(p, "deny"); err != nil {
			return nil, err
		}
	}
	var gitEnv []string
	for _, kv := range gitenv.NoConfig {
		name, value, _ := strings.Cut(kv, "=")
		gitEnv = append(gitEnv, name+`="`+tomlEscape.Replace(value)+`"`)
	}
	args := []string{
		"-c", `default_permissions="` + profile + `"`,
		"-c", "permissions." + profile + ".filesystem=" + fs.String(),
		"-c", `shell_environment_policy.inherit="core"`,
		// Git cannot read the user's configuration in the sandbox, and
		// stops if told to.
		"-c", "shell_environment_policy.set={" + strings.Join(gitEnv, ", ") + "}",
		"-c", `web_search="disabled"`,
	}
	// Each must be a feature `codex features list` knows, or Codex refuses
	// to start.
	for _, feature := range []string{"apps", "browser_use", "browser_use_external", "computer_use", "hooks",
		"image_generation", "in_app_browser", "memories", "multi_agent", "plugins", "remote_plugin",
		"skill_mcp_dependency_install", "tool_suggest", "view_image"} {
		args = append(args, "--disable", feature)
	}
	return args, nil
}

// RealDirs resolves the symbolic links in each directory of a PATH. Codex
// grants its sandbox the real paths of what it may read, so it cannot follow
// a link such as nix-darwin's /run, and Codex takes its shell from PATH.
func RealDirs(path string) string {
	dirs := filepath.SplitList(path)
	for i, dir := range dirs {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dirs[i] = real
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// TOMLString quotes s as a TOML basic string for a Codex -c option. It
// refuses a control character, which Codex's configuration cannot hold.
func TOMLString(s string) (string, error) {
	if strings.ContainsFunc(s, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		return "", fmt.Errorf("%q has a control character, which Codex's configuration cannot hold", s)
	}
	return `"` + tomlEscape.Replace(s) + `"`, nil
}

// tomlEscape escapes text for the inside of a TOML basic string.
var tomlEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// Finding is one problem a reviewer reports.
type Finding struct {
	// Finding is its ID in the review record, which settle takes.
	Finding  string  `json:"finding,omitempty"`
	ID       string  `json:"id"`
	Path     string  `json:"path"`
	Line     int     `json:"line"`
	EndLine  *int    `json:"endLine,omitempty"`
	Kind     string  `json:"kind"`
	Claim    string  `json:"claim"`
	Evidence string  `json:"evidence"`
	About    *string `json:"about,omitempty"`
	Reopens  *string `json:"reopens,omitempty"`
	// Reviewer is "red-check" for a finding the review raised itself from
	// red-check's verdicts, "upgrade" for one it raised for an unread pin,
	// and empty for the reviewer's.
	Reviewer string `json:"reviewer,omitempty"`
}

// Dropped is a finding left out of the result, and why.
type Dropped struct {
	Finding json.RawMessage `json:"finding"`
	Reason  string          `json:"reason"`
}

// Output is one reviewer type's part of a review.
type Output struct {
	Reviewer   string     `json:"reviewer"`
	Model      *string    `json:"model"`
	Range      string     `json:"range"`
	Tip        string     `json:"tip"`
	Findings   []*Finding `json:"findings"`
	Dropped    []Dropped  `json:"dropped"`
	Unverified []string   `json:"unverified"`
	// Routes are the focused reviews the change needs, where a general
	// review found any.
	Routes []routes.Route `json:"routes,omitempty"`
	// Focus is a focused review's route.
	Focus string `json:"focus,omitempty"`
	// Walkthrough is the guide's, in the order to read the change.
	Walkthrough []Chunk `json:"walkthrough,omitempty"`
	// Diagrams are the diagrams a diagram review kept, and diagrams those
	// the record keeps.
	Diagrams []DiagramResult `json:"diagrams,omitempty"`
	diagrams []record.Diagram
	// Upgrades are an upgrade review's account of each moved pin, from
	// its reply.
	Upgrades []UpgradeRead `json:"upgrades,omitempty"`
	// proposed are the routes the reviewer's reply named.
	proposed []proposedRoute
}

// proposedRoute is a route a reviewer's reply names.
type proposedRoute struct {
	Route string   `json:"route"`
	Why   string   `json:"why"`
	Paths []string `json:"paths"`
}

func (o *Output) exit() int {
	if len(o.Findings) > 0 {
		return 3
	}
	return 0
}

var kinds = map[string]bool{"goal-unmet": true, "bug": true, "regression": true, "unresolved": true,
	"out-of-scope": true, "untested": true, "untrue-doc": true, "convention": true}

// validate parses a reviewer's reply, which may be wrapped in prose or a
// code fence, and keeps the findings that fit the schema and point at a line
// that exists at TIP. A path inside wt, the checkout the reviewer read, is
// made relative to it. A focused review's reply, of focus fc named
// focusName, may hold its kinds too, must name every category of its
// checklist as checked, and has its findings' IDs prefixed with the
// focus, so that settling one never names a general review's.
func validate(reply string, r *span, wt, focusName string, fc *focus) (*Output, error) {
	blob := func(path string) ([]byte, error) {
		return r.git().Bytes(nil, "-C", r.top, "cat-file", "blob", r.tip+":"+path)
	}
	return validateWith(reply, r.given, r.tip, blob, wt, focusName, fc)
}

func validateWith(reply, given, tip string, blob func(path string) ([]byte, error), wt, focusName string,
	fc *focus) (*Output, error) {
	text := strings.TrimSpace(reply)
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return nil, errors.New("the reply holds no JSON object; ask the reviewer again for the JSON the contract describes")
	}
	var parsed struct {
		Findings   *[]json.RawMessage `json:"findings"`
		Unverified []string           `json:"unverified"`
		Routes     []proposedRoute    `json:"routes"`
		Checked    []string           `json:"checked"`
		Upgrades   []UpgradeRead      `json:"upgrades"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &parsed); err != nil || parsed.Findings == nil {
		return nil, fmt.Errorf("the reply is not the JSON the contract describes (%v); ask the reviewer again", err)
	}
	schema := Schema
	if fc != nil {
		schema = fc.schema()
	}
	item, err := checkReply(schema, []byte(text[start:end+1]))
	if err != nil {
		return nil, fmt.Errorf("the reply does not fit its schema: %v", err)
	}
	allowed := kinds
	if fc != nil {
		if left := fc.unchecked(parsed.Checked); len(left) > 0 {
			return nil, fmt.Errorf("the reply does not name as checked the categories %s of its checklist; "+
				"ask a new reviewer to go through every one", strings.Join(left, ", "))
		}
		allowed = maps.Clone(kinds)
		for _, k := range fc.kinds {
			allowed[k] = true
		}
		parsed.Routes = nil
	}
	out := &Output{Range: given, Tip: tip, Findings: []*Finding{}, Dropped: []Dropped{}, Unverified: []string{},
		proposed: parsed.Routes}
	if parsed.Unverified != nil {
		out.Unverified = parsed.Unverified
	}
	if fc != nil && fc.upgrades {
		out.Upgrades = parsed.Upgrades
	}
	out.addFindings(*parsed.Findings, blob, wt, focusName, allowed, item)
	return out, nil
}

func (out *Output) addFindings(findings []json.RawMessage, blob func(string) ([]byte, error), wt, focusName string, allowed map[string]bool, item func(json.RawMessage) error) {
	seen := map[string]bool{}
	lines := map[string]int{}
	for _, raw := range findings {
		f, why := normalise(raw, blob, wt, lines, allowed)
		if why == "" {
			if err := item(raw); err != nil {
				why = "does not fit the schema: " + err.Error()
			}
		}
		if why == "" && focusName != "" {
			f.ID = focusName + "-" + f.ID
		}
		if why == "" && seen[f.ID] {
			why = "another finding has the id " + f.ID
		}
		if why != "" {
			out.Dropped = append(out.Dropped, Dropped{Finding: raw, Reason: why})
			continue
		}
		seen[f.ID] = true
		out.Findings = append(out.Findings, f)
	}
}

// normalise checks one finding, returning it cleaned up or why it is
// dropped. lines caches each file's line count at TIP, -1 for no such file.
func normalise(raw json.RawMessage, blob func(path string) ([]byte, error), wt string, lines map[string]int,
	kinds map[string]bool) (*Finding, string) {
	var f Finding
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, "does not fit the schema: " + err.Error()
	}
	f.Reviewer, f.Finding = "", ""
	switch {
	case strings.TrimSpace(f.ID) == "":
		return nil, "has no id"
	case isOwn(f.ID):
		return nil, "ids starting " + mechanicalPrefix + " or " + unreadPrefix + " are the review's own"
	case !kinds[f.Kind]:
		return nil, fmt.Sprintf("kind %q is not one the contract defines", f.Kind)
	case strings.TrimSpace(f.Claim) == "" || strings.TrimSpace(f.Evidence) == "":
		return nil, "has no claim or no evidence"
	}
	path := f.Path
	if wt != "" && strings.HasPrefix(path, wt+string(filepath.Separator)) {
		path = strings.TrimPrefix(path, wt+string(filepath.Separator))
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if filepath.IsAbs(path) || path == "." || path == ".." || strings.HasPrefix(path, "../") {
		return nil, fmt.Sprintf("%s is not a path in the repository", f.Path)
	}
	f.Path = path
	n := fileLines(path, blob, lines)
	switch {
	case n < 0:
		return nil, fmt.Sprintf("%s does not exist at TIP", path)
	case f.Line < 1 || f.Line > n:
		return nil, fmt.Sprintf("%s has %d lines at TIP, so line %d does not exist", path, n, f.Line)
	}
	if f.EndLine != nil && (*f.EndLine < f.Line || *f.EndLine > n) {
		f.EndLine = nil
	}
	for _, p := range []**string{&f.About, &f.Reopens} {
		if *p != nil && strings.TrimSpace(**p) == "" {
			*p = nil
		}
	}
	return &f, ""
}

func fileLines(path string, blob func(string) ([]byte, error), lines map[string]int) int {
	n, ok := lines[path]
	if !ok {
		n = -1
		if data, err := blob(path); err == nil {
			n = bytes.Count(data, []byte("\n"))
			if len(data) > 0 && data[len(data)-1] != '\n' {
				n++
			}
		}
		lines[path] = n
	}
	return n
}
