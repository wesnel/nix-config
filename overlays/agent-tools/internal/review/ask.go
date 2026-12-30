package review

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/checkedfile"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/redact"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// AskUsage is `agent-review ask -h`.
const AskUsage = `usage: agent-review ask [--reviewer TYPE] [--print-prompt] --question FILE [--model M] [--timeout S] PATH...

Asks another model for a second opinion on a design question: the
question in FILE, judged from the files PATH names in this repository and
nothing else. Without --reviewer it is the family other than the author's
of the branch checked out here, as a review's general reviewer is chosen
(agent-review -h). FILE, where its symlinks lead, is in this
repository or under $TMPDIR or /tmp, and is no credential the guard
lists; the reviewer is sent it with only known secret shapes taken out,
as it is sent the files. It runs as a review of that TYPE does (git
delegate -h), in a throwaway repository under the git directory's
delegate/ holding copies of those files, removed on every exit. It
writes no record. --print-prompt exports the same contract, question and
redacted file snapshots for a fresh primary-harness sub-agent, without
starting a provider. Reviewer availability is shared with every review.

Writes JSON on stdout: reviewer, model, answer and unverified (what the
answer rests on that the files do not show). Exit status: 0 answered; 4
the reviewer cannot answer here, for the reasons a review exits 4; 1 the
question could not be asked; 2 a usage error or refusal.
`

// askContract is what the reviewer is told before the question.
const askContract = `You give an independent second opinion on one design question.
The working directory or supplied file snapshots hold copies of the files the
question names, and nothing else. Only read: never edit a file, run the
code, or reach anything outside the working directory.

Judge from what the files say, not from what the question hopes. Answer
with your choice, the reasons for it, and what it risks. Where the answer
rests on something the files do not show, name it in unverified.

Reply with one JSON object and nothing else:
{"answer": "...", "unverified": ["..."]}
`

// askSchema is the JSON Schema of Codex's answer, in the strict subset
// Codex's --output-schema takes.
const askSchema = `{"type": "object", "additionalProperties": false, "required": ["answer", "unverified"],
 "properties": {"answer": {"type": "string"}, "unverified": {"type": "array", "items": {"type": "string"}}}}`

// Answer is what `agent-review ask` prints.
type Answer struct {
	Reviewer   string   `json:"reviewer"`
	Model      *string  `json:"model"`
	Answer     string   `json:"answer"`
	Unverified []string `json:"unverified"`
}

// ask runs `agent-review ask` with args and returns its exit status.
func ask(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	e := env.From(ctx)
	flags := flag.NewFlagSet(name+" ask", flag.ContinueOnError)
	reviewer := flags.String("reviewer", "", "")
	question := flags.String("question", "", "")
	model := flags.String("model", "", "")
	timeout := flags.Int("timeout", 900, "")
	printPrompt := flags.Bool("print-prompt", false, "")
	var paths []string
	for {
		if code, ok := cli.Parse(flags, args, AskUsage, stdout, stderr); !ok {
			return code
		}
		if flags.NArg() == 0 {
			break
		}
		paths = append(paths, flags.Arg(0))
		args = flags.Args()[1:]
	}
	report := func(result any, err error, code int) int {
		return cli.Report(name, result, err, code, stdout, stderr)
	}
	if *reviewer == "" {
		*reviewer = reviewerFor(ctx, originRepo(ctx), checkedOut(git.In(ctx)), stderr)
	}
	ty, ok := reviewerTypes[*reviewer]
	if !ok {
		return report(nil, refusal.New("%q is not a reviewer type; pass `--reviewer` with one of %s", *reviewer,
			strings.Join(slices.Sorted(maps.Keys(reviewerTypes)), ", ")), 0)
	}
	if *question == "" {
		return report(nil, refusal.New("a second opinion answers a question; write it to a file under the working "+
			"directory and pass `--question FILE`"), 0)
	}
	if len(paths) == 0 {
		return report(nil, refusal.New("the reviewer reads only the files a question names, and none is named; "+
			"pass each file the answer rests on, as `agent-review ask --question %s PATH...`", *question), 0)
	}
	g := git.In(ctx)
	if err := g.CheckConfig(""); err != nil {
		return report(nil, err, 0)
	}
	top, err := g.Toplevel()
	if err == nil {
		top, err = filepath.EvalSymlinks(top)
	}
	if err != nil {
		return report(nil, err, 0)
	}
	text, err := questionText(ctx, top, *question, stdin)
	if err != nil {
		return report(nil, err, 0)
	}
	if strings.TrimSpace(text) == "" {
		return report(nil, refusal.New("the question %s is empty; write the question into it and pass `--question %s` again",
			*question, *question), 0)
	}
	files, err := named(ctx, top, paths)
	if err != nil {
		return report(nil, err, 0)
	}
	if *printPrompt {
		printAskPrompt(stdout, text, files)
		return 0
	}
	if why := runnable(ctx, newAvailability(e), ty); why != "" {
		fmt.Fprintf(stderr, "%s: the %s reviewer cannot answer here: %s. Ask a new sub-agent that only reads instead, "+
			"in the primary harness with a fresh context: add `--print-prompt` to this ask command, with %s and the same "+
			"files, for its contract and file snapshots, and give it none of your own reasoning.\n", name, *reviewer, why, *question)
		return 4
	}
	out, err := askIn(ctx, top, text, files, *reviewer, ty, *model, time.Duration(*timeout)*time.Second, stderr)
	var unavailable providerUnavailable
	if errors.As(err, &unavailable) {
		fmt.Fprintf(stderr, "%s: %s. Add `--print-prompt` to this ask command and give the result to a fresh read-only sub-agent in the primary harness instead, with none of your reasoning.\n", name, err)
		return 4
	}
	var unconfined Unconfined
	if errors.As(err, &unconfined) {
		fmt.Fprintf(stderr, "%s: Codex cannot answer here: %s. Ask a new sub-agent that only reads instead, "+
			"giving it %s and the same files; or report that `agent-review ask` needs running outside this sandbox.\n",
			name, unconfined, *question)
		return 4
	}
	if err != nil {
		return report(nil, err, 0)
	}
	return report(out, nil, 0)
}

func printAskPrompt(stdout io.Writer, text string, files []askFile) {
	fmt.Fprint(stdout, askPrompt(text, files))
	for _, f := range files {
		fmt.Fprintf(stdout, "\n## File: %s\n\n%s", f.rel, fenced("text", redact.Secrets(string(f.data))))
	}
}

// inDir is path, taken relative to the directory of e where it is relative.
func inDir(e env.Env, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(e.Dir(), path)
}

// questionText is the question in the file path names, or on stdin for
// "-". Codex is sent it as it is, so the file, where its symlinks lead,
// must be in the repository at top or a scratch root of ctx's seams, and
// not a credential in ctx's Env. A relative path is relative to the
// directory of ctx's Env.
func questionText(ctx context.Context, top, path string, stdin io.Reader) (string, error) {
	if path == "-" {
		data, err := io.ReadAll(stdin)
		return string(data), err
	}
	roots := append([]string{top}, seamsOf(ctx).scratchRoots(ctx)...)
	data, err := checkedfile.Read(ctx, inDir(env.From(ctx), path), roots)
	write := "write the question to a file of its own under $TMPDIR or in the repository, and pass that as `--question FILE`"
	switch {
	case errors.Is(err, checkedfile.ErrLinked):
		return "", linked(path)
	case errors.Is(err, checkedfile.ErrCredential):
		return "", refusal.New("%s is a credential, which stays out of what Codex is sent; %s", path, write)
	case errors.Is(err, checkedfile.ErrOutside):
		return "", refusal.New("%s is outside the repository and the scratch area ($TMPDIR, /tmp), and Codex is sent the question as it is; %s",
			path, write)
	}
	return string(data), err
}

// linked is the refusal of a file at path with other hard links.
func linked(path string) error {
	return refusal.New("%s has other hard links, which may be anywhere, so where it is cannot be told from its "+
		"name; put what the question needs from it into a file of its own, and pass that to `agent-review ask`", path)
}

// askFile is a file a question names: its path relative to the repository,
// and what it held when named checked it.
type askFile struct {
	rel  string
	data []byte
}

// named reads each path, relative to the directory of ctx's Env or
// absolute, refusing one that is not a regular file in the repository at
// top, and one that is a credential in ctx's Env by its name or by where
// its links lead. top has its symlinks resolved, and the checks are made
// on the path the kernel has for the file opened, so a link leading out of
// the repository or to a credential is refused and what is read is the
// file checked.
func named(ctx context.Context, top string, paths []string) ([]askFile, error) {
	var out []askFile
	for _, p := range paths {
		abs := filepath.Clean(inDir(env.From(ctx), p))
		f, real, err := checkedfile.OpenIn(ctx, abs, []string{top})
		switch {
		case errors.Is(err, checkedfile.ErrLinked):
			return nil, linked(abs)
		case errors.Is(err, checkedfile.ErrCredential):
			return nil, refusal.New("%s is a credential, which stays out of what a reviewer is sent; name only the "+
				"files the answer rests on, as `agent-review ask --question FILE PATH...`", p)
		case errors.Is(err, checkedfile.ErrOutside):
			return nil, refusal.New("%s is outside the repository at %s; put what the question needs from it into the "+
				"question file, and name only files in the repository, as `agent-review ask --question FILE PATH...`", p, top)
		case err != nil:
			return nil, refusal.New("%s is not a file; name each file the answer rests on, as `agent-review ask "+
				"--question FILE PATH...`", p)
		}
		rel, err := filepath.Rel(top, real)
		if err != nil {
			f.Close()
			return nil, err
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, askFile{filepath.ToSlash(rel), data})
	}
	return out, nil
}

// askIn writes files, redacted, into a throwaway repository under the git
// directory's delegate/, has the reviewer of type ty answer text there,
// redacted too, confined as a review of that type is, and removes the
// repository however it ends.
func askIn(ctx context.Context, top, text string, files []askFile, reviewer string, ty reviewerType, model string,
	timeout time.Duration, log io.Writer) (*Answer, error) {
	g := git.In(ctx)
	common, err := g.Run("-C", top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	parent := filepath.Join(common, "delegate")
	if err := os.MkdirAll(parent, 0o755); err != nil { //nolint:gosec // holds copies of the repository's files, in its git directory
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, "ask-")
	if err != nil {
		return nil, err
	}
	defer func() {
		os.RemoveAll(dir)
		// Left in place while a review is using it.
		os.Remove(parent)
	}()
	tree := filepath.Join(dir, "tree")
	for _, f := range files {
		to := filepath.Join(tree, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil { //nolint:gosec // holds copies of the repository's files, in its git directory
			return nil, err
		}
		if err := os.WriteFile(to, []byte(redact.Secrets(string(f.data))), 0o644); err != nil { //nolint:gosec // named refuses an f that leaves the repository, so to stays in tree
			return nil, err
		}
	}
	// A repository of its own, which none of the user's configuration
	// reaches, so that committing signs nothing and runs no hook.
	run := func(args ...string) (string, error) {
		return g.RunEnv(gitenv.NoConfig,
			append([]string{"-C", tree, "-c", "user.name=delegate", "-c", "user.email=delegate@localhost",
				"-c", "commit.gpgsign=false"}, args...)...)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "The files the question names"}} {
		if _, err := run(args...); err != nil {
			return nil, err
		}
	}

	var reply *CodexReply
	if ty.claude {
		reply, err = ClaudeRun(ctx, Claude{Checkout: tree, Agent: ty.agent, Prompt: askPrompt(text, files), Schema: []byte(askSchema),
			Timeout: timeout, Log: log})
	} else {
		reply, err = CodexRun(ctx, Codex{Checkout: tree, Prompt: askPrompt(text, files), Schema: []byte(askSchema), Model: model,
			Timeout: timeout, Log: log, Git: run})
	}
	if err != nil {
		return nil, err
	}
	out := &Answer{Unverified: []string{}}
	if err := json.Unmarshal([]byte(strings.TrimSpace(reply.Text)), out); err != nil || strings.TrimSpace(out.Answer) == "" {
		return nil, fmt.Errorf("the %s reply is not the answer asked for (%v): %s", reviewer, err, reply.Text)
	}
	out.Reviewer = reviewer
	if out.Unverified == nil {
		out.Unverified = []string{}
	}
	if reply.Model != "" {
		out.Model = &reply.Model
	}
	return out, nil
}

func askPrompt(text string, files []askFile) string {
	var prompt strings.Builder
	prompt.WriteString(askContract)
	fmt.Fprintf(&prompt, "\n# The question\n\n%s\n\n# The files\n\n", redact.Secrets(strings.TrimSpace(text)))
	for _, f := range files {
		fmt.Fprintf(&prompt, "- %s\n", f.rel)
	}
	return prompt.String()
}
