// Command gh-read-tests runs gh-read, built around a fake gh that prints
// what it was given, where it ran and what git found there, and checks what
// gh-read refuses and what it passes gh:
//
//	gh-read-tests -gh-read GH-READ
//
// Every case runs, and the failures are counted at the end. It needs git
// on PATH.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	check.RunFake(map[string]func([]string) int{"mark": mark})
	ghRead := flag.String("gh-read", "", "the gh-read to check, built around the fake gh")
	flag.Parse()
	if *ghRead == "" {
		fmt.Fprintln(os.Stderr, "usage: gh-read-tests -gh-read GH-READ")
		os.Exit(2)
	}
	c := &check.Checker{}
	t := tests{c: c, ghRead: *ghRead, top: c.TempDir("", "gh-read-tests-")}
	home := filepath.Join(t.top, "home")
	c.Must(os.MkdirAll(home, 0o755), "making HOME")
	c.Must(os.Setenv("HOME", home), "setting HOME")
	c.Must(os.Setenv("GIT_CONFIG_NOSYSTEM", "1"), "setting GIT_CONFIG_NOSYSTEM")
	t.run()
	c.Exit("gh-read tests passed")
}

// mark is the program a hostile repository's config runs: it records that
// it ran in the file marker beside it.
func mark(args []string) int {
	marker := filepath.Join(filepath.Dir(os.Args[0]), "marker")
	if !check.AppendLine(marker, strings.Join(append([]string{os.Args[0]}, args...), " ")) {
		return 1
	}
	return 0
}

type tests struct {
	c      *check.Checker
	ghRead string
	top    string
}

// repo makes a repository at dir whose origin is origin, or none for "".
func (t tests) repo(dir, origin string) {
	t.c.Must(os.MkdirAll(dir, 0o755), "making "+dir)
	t.git(dir, "init", "-q")
	if origin != "" {
		t.git(dir, "remote", "add", "origin", origin)
	}
}

func (t tests) git(dir string, args ...string) string {
	return t.c.Run(check.Command("", "git", append([]string{"-C", dir}, args...)...))
}

// gh runs gh-read in dir with env added to its environment, and returns
// its stdout and stderr together and whether it exited 0.
func (t tests) gh(dir string, env []string, args ...string) (string, bool) {
	cmd := check.Command(dir, t.ghRead, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil && check.ExitCode(err) < 0 {
		t.c.Fatalf("running gh-read: %v", err)
	}
	return string(out), err == nil
}

// refused checks that gh-read refuses args in dir, and reports whether it
// did.
func (t tests) refused(dir string, args ...string) bool {
	out, ok := t.gh(dir, nil, args...)
	switch {
	case ok:
		t.c.Errorf("gh-read %s in %s ran: %s", strings.Join(args, " "), dir, out)
	case !strings.HasPrefix(out, "gh-read: refused") || strings.Contains(out, "args:"):
		t.c.Errorf("gh-read %s in %s failed without refusing: %s", strings.Join(args, " "), dir, out)
	default:
		return true
	}
	return false
}

// passed checks that gh-read args in dir passes gh want, the argument list
// as the fake gh prints it, and reports whether it did.
func (t tests) passed(dir, want string, args ...string) bool {
	out, ok := t.gh(dir, nil, args...)
	if !ok {
		t.c.Errorf("gh-read %s in %s was refused: %s", strings.Join(args, " "), dir, out)
		return false
	}
	if !check.HasLine(out, "args:"+want) {
		t.c.Errorf("gh-read %s in %s passed gh %s, not args:%s", strings.Join(args, " "), dir, argsLines(out), want)
		return false
	}
	return true
}

// argsLines is the lines of the fake gh's output that start with args:.
func argsLines(out string) string {
	var lines []string
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "args:") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return strings.Join(lines, "\n")
}

func (t tests) run() {
	plain := filepath.Join(t.top, "plain")
	t.repo(plain, "https://github.com/o/r.git")
	t.git(plain, "symbolic-ref", "HEAD", "refs/heads/wgn/topic")
	t.subcommands(plain)
	t.namedRepository(plain)
	t.workingDirectoryRepository(plain)
	t.checkedOutBranch(plain)
	t.flagValues(plain)
	t.dashes()
	t.baseRepository()
	t.otherHosts(plain)
	t.unnamedRepository()
	t.hostileConfig(plain)
}

// subcommands: subcommands other than the reads, and flags that open a
// browser, are refused.
func (t tests) subcommands(plain string) {
	for _, args := range [][]string{
		{"api", "repos/o/r"},
		{"pr", "create"},
		{"pr", "merge", "1"},
		{"pr"},
		{"auth", "token"},
		{"repo", "clone", "o/r"},
		{"run", "rerun", "1"},
		{},
	} {
		t.refused(plain, args...)
	}
	for _, flag := range []string{"--web", "-w", "--web=true", "-cw"} {
		t.refused(plain, "pr", "view", "1", "-R", "o/r", flag)
	}
	t.refused(plain, "run", "view", "1", "-w")
	t.refused(plain, "repo", "view", "o/r", "--web")
	t.pronouns(plain)
}

// pronouns: of gh api, gh-read runs only the pull-requests skill's query
// for one user's name and pronouns, with a valid GitHub login, and passes
// it on without naming a repository.
func (t tests) pronouns(plain string) {
	query := func(login string) string { return `query=query{user(login:"` + login + `"){name pronouns}}` }
	for _, login := range []string{"octo-cat", "a", strings.Repeat("a", 39)} {
		t.passed(plain, " [api] [graphql] [-f] ["+query(login)+"]", "api", "graphql", "-f", query(login))
	}
	for _, args := range [][]string{
		{"api", "graphql", "-f", "query=query{viewer{login}}"},
		{"api", "graphql", "-f", "query=mutation{user(login:\"octo\"){name pronouns}}"},
		{"api", "graphql", "-f", query("-octo")},
		{"api", "graphql", "-f", query("octo-")},
		{"api", "graphql", "-f", query("oc--to")},
		{"api", "graphql", "-f", query(strings.Repeat("a", 40))},
		{"api", "graphql", "-f", query(`octo"){name} viewer{login`)},
		{"api", "graphql", "-f", query("")},
		{"api", "graphql", "--raw-field", query("octo")},
		{"api", "graphql", "-F", query("octo")},
		{"api", "graphql", "-f", query("octo"), "--hostname", "evil.example"},
		{"api", "graphql", "-f", query("octo"), "-f", "login=x"},
		{"api", "graphql", "-f"},
		{"api", "graphql"},
	} {
		t.refused(plain, args...)
	}
}

// namedRepository: arguments that name a repository pass unchanged.
func (t tests) namedRepository(plain string) {
	for _, c := range []struct {
		want string
		args []string
	}{
		{" [pr] [view] [12] [-R] [o/r]", []string{"pr", "view", "12", "-R", "o/r"}},
		{" [pr] [view] [-Ro/r] [1]", []string{"pr", "view", "-Ro/r", "1"}},
		{" [pr] [view] [--repo=o/r] [-c] [1]", []string{"pr", "view", "--repo=o/r", "-c", "1"}},
		{" [pr] [view] [https://github.com/o/r/pull/1]", []string{"pr", "view", "https://github.com/o/r/pull/1"}},
		// After --, an argument starting with - is an operand, not a flag.
		{" [pr] [view] [-R] [o/r] [--] [-w]", []string{"pr", "view", "-R", "o/r", "--", "-w"}},
		{" [repo] [view] [o/r] [-b] [wgn/feature/x] [--json] [name]", []string{"repo", "view", "o/r", "-b", "wgn/feature/x", "--json", "name"}},
		{" [pr] [view] [1] [-R] [o/r] [--json] [title] [--jq] [.title]", []string{"pr", "view", "1", "-R", "o/r", "--json", "title", "--jq", ".title"}},
		{" [pr] [view] [1] [-R] [o/r] [--json] [title] [-q] [.title]", []string{"pr", "view", "1", "-R", "o/r", "--json", "title", "-q", ".title"}},
		{" [pr] [view] [1] [-R] [o/r] [--json] [title] [--template] [{{.title}}]", []string{"pr", "view", "1", "-R", "o/r", "--json", "title", "--template", "{{.title}}"}},
	} {
		t.passed(plain, c.want, c.args...)
	}
	// gh takes a run by its ID alone: its URL names no repository.
	for _, run := range [][]string{
		{"run", "view", "https://github.com/o/r/actions/runs/5"},
		{"run", "watch", "-R", "o/r", "--", "https://github.com/o/r/actions/runs/5"},
		{"run", "view", "o:5"},
	} {
		out, _ := t.gh(plain, nil, run...)
		if t.refused(plain, run...) && !strings.Contains(out, "ID") {
			t.c.Errorf("gh-read %s refused without naming the run's ID: %s", strings.Join(run, " "), out)
		}
	}
}

// workingDirectoryRepository: otherwise gh-read names the working
// directory's repository itself.
func (t tests) workingDirectoryRepository(plain string) {
	for _, c := range []struct {
		want string
		args []string
	}{
		{" [pr] [view] [-R] [github.com/o/r] [12]", []string{"pr", "view", "12"}},
		{" [pr] [list] [-R] [github.com/o/r] [--state] [open] [-L] [5]", []string{"pr", "list", "--state", "open", "-L", "5"}},
		{" [pr] [diff] [-R] [github.com/o/r] [1] [--name-only]", []string{"pr", "diff", "1", "--name-only"}},
		{" [pr] [checks] [-R] [github.com/o/r] [1] [--watch] [--interval] [5]", []string{"pr", "checks", "1", "--watch", "--interval", "5"}},
		{" [pr] [status] [-R] [github.com/o/r]", []string{"pr", "status"}},
		{" [run] [list] [-R] [github.com/o/r] [-L] [5] [--branch] [main]", []string{"run", "list", "-L", "5", "--branch", "main"}},
		{" [run] [view] [-R] [github.com/o/r] [123] [--log]", []string{"run", "view", "123", "--log"}},
		{" [run] [watch] [-R] [github.com/o/r] [123] [--exit-status]", []string{"run", "watch", "123", "--exit-status"}},
		{" [repo] [view] [-b] [wgn/feature/x] [github.com/o/r]", []string{"repo", "view", "-b", "wgn/feature/x"}},
	} {
		t.passed(plain, c.want, c.args...)
	}
}

// checkedOutBranch: a pull request command that names no pull request
// takes the branch checked out in the working directory.
func (t tests) checkedOutBranch(plain string) {
	for _, c := range []struct {
		want string
		args []string
	}{
		{" [pr] [view] [-R] [github.com/o/r] [wgn/topic]", []string{"pr", "view"}},
		{" [pr] [view] [-R] [github.com/o/r] [--json] [title] [-q] [.title] [wgn/topic]", []string{"pr", "view", "--json", "title", "-q", ".title"}},
		{" [pr] [checks] [-R] [github.com/o/r] [--watch] [--interval] [5] [wgn/topic]", []string{"pr", "checks", "--watch", "--interval", "5"}},
		{" [pr] [diff] [-R] [github.com/o/r] [--name-only] [wgn/topic]", []string{"pr", "diff", "--name-only"}},
		{" [pr] [view] [-R] [o/r] [wgn/topic]", []string{"pr", "view", "-R", "o/r"}},
		{" [pr] [view] [-R] [github.com/o/r] [other]", []string{"pr", "view", "other"}},
		{" [pr] [list] [-R] [github.com/o/r]", []string{"pr", "list"}},
	} {
		t.passed(plain, c.want, c.args...)
	}
	detached := filepath.Join(t.top, "detached")
	t.repo(detached, "https://github.com/o/r.git")
	t.git(detached, "-c", "user.name=t", "-c", "user.email=t@e", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x")
	t.git(detached, "checkout", "-q", "--detach")
	if !t.refused(detached, "pr", "view") || !t.refused(detached, "pr", "checks") {
		t.c.Errorf("a detached HEAD")
	}
	if !t.passed(detached, " [pr] [view] [-R] [github.com/o/r] [7]", "pr", "view", "7") {
		t.c.Errorf("a detached HEAD with a number")
	}
}

// flagValues: a switch is no pull request, and a flag's value is none
// either, short or long, alone or in a cluster.
func (t tests) flagValues(plain string) {
	for _, c := range []struct {
		want string
		args []string
	}{
		{" [pr] [view] [-R] [github.com/o/r] [-c] [wgn/topic]", []string{"pr", "view", "-c"}},
		{" [pr] [view] [-R] [github.com/o/r] [-cq] [.title] [wgn/topic]", []string{"pr", "view", "-cq", ".title"}},
		{" [pr] [view] [-R] [github.com/o/r] [-q.title] [wgn/topic]", []string{"pr", "view", "-q.title"}},
		{" [pr] [checks] [-R] [github.com/o/r] [-i] [5] [--required] [wgn/topic]", []string{"pr", "checks", "-i", "5", "--required"}},
		{" [pr] [diff] [-R] [github.com/o/r] [-e] [*.lock] [--patch] [wgn/topic]", []string{"pr", "diff", "-e", "*.lock", "--patch"}},
		{" [pr] [diff] [-R] [github.com/o/r] [--color] [never] [wgn/topic]", []string{"pr", "diff", "--color", "never"}},
		{" [pr] [diff] [-R] [github.com/o/r] [--color=never] [wgn/topic]", []string{"pr", "diff", "--color=never"}},
		// run list's -w is --workflow, not --web.
		{" [run] [list] [-R] [github.com/o/r] [-w] [ci.yml]", []string{"run", "list", "-w", "ci.yml"}},
	} {
		t.passed(plain, c.want, c.args...)
	}
	t.refused(plain, "run", "list", "--web")
}

// dashes: a branch or host that starts with - would reach gh as a flag.
func (t tests) dashes() {
	dash := filepath.Join(t.top, "dash")
	t.repo(dash, "https://github.com/o/r.git")
	for _, branch := range []string{"--web", "-w", "--repo=evil.example/o/r"} {
		t.git(dash, "symbolic-ref", "HEAD", "refs/heads/"+branch)
		if !t.refused(dash, "pr", "view") {
			t.c.Errorf("the branch %s", branch)
		}
	}
	dashHost := filepath.Join(t.top, "dashhost")
	t.repo(dashHost, "https://-wb/o/r.git")
	if !t.refused(dashHost, "repo", "view") || !t.refused(dashHost, "pr", "view", "1") {
		t.c.Errorf("a host starting with -")
	}
}

// baseRepository: the base repository is gh's: the remote `gh repo
// set-default` marked, else upstream, else origin.
func (t tests) baseRepository() {
	fork := filepath.Join(t.top, "fork")
	t.repo(fork, "https://github.com/me/r.git")
	t.git(fork, "remote", "add", "upstream", "https://github.com/o/r.git")
	if !t.passed(fork, " [pr] [view] [-R] [github.com/o/r] [12]", "pr", "view", "12") {
		t.c.Errorf("a fork clone")
	}
	t.git(fork, "remote", "add", "other", "https://github.com/x/r.git")
	t.git(fork, "config", "remote.other.gh-resolved", "base")
	if !t.passed(fork, " [pr] [view] [-R] [github.com/x/r] [12]", "pr", "view", "12") {
		t.c.Errorf("a set default")
	}
	for n, origin := range []string{
		"git@github.com:o/r.git",
		"ssh://git@github.com/o/r",
		"https://github.com/o/r/",
		"https://user@github.com/o/r.git",
	} {
		dir := filepath.Join(t.top, "forms", strconv.Itoa(n+1))
		t.repo(dir, origin)
		if !t.passed(dir, " [pr] [view] [-R] [github.com/o/r] [1]", "pr", "view", "1") {
			t.c.Errorf("origin %s", origin)
		}
	}
	ghe := filepath.Join(t.top, "ghe")
	t.repo(ghe, "ssh://git@ghe.example.com:2222/team/tool.git")
	if !t.refused(ghe, "pr", "view", "1") || !t.refused(ghe, "repo", "view") {
		t.c.Errorf("an origin on another host")
	}
}

// otherHosts: gh-read runs outside the sandbox's network allow list, so
// it reads github.com alone, and refuses every way gh's arguments name
// another host: a repository as HOST/OWNER/REPO or a URL, given to -R,
// --repo or repo view, and a pull request's URL.
func (t tests) otherHosts(plain string) {
	for _, args := range [][]string{
		{"pr", "view", "1", "-R", "evil.example/o/r"},
		{"pr", "view", "1", "-Revil.example/o/r"},
		{"pr", "view", "1", "-cR", "evil.example/o/r"},
		{"pr", "view", "1", "--repo", "evil.example/o/r"},
		{"pr", "view", "1", "--repo=evil.example/o/r"},
		{"pr", "view", "1", "-R", "github.com.evil.example/o/r"},
		{"pr", "view", "1", "-R", "git@evil.example:o/r"},
		{"pr", "view", "1", "-R", "https://evil.example/o/r"},
		{"pr", "view", "1", "-R", "ssh://git@evil.example/o/r"},
		{"pr", "list", "-R", "o/r", "-R", "evil.example/o/r"},
		{"pr", "view", "https://evil.example/o/r/pull/1"},
		{"pr", "view", "HTTPS://evil.example/o/r/pull/1"},
		{"pr", "view", "http://github.com/o/r/pull/1"},
		{"pr", "view", "https://github.com.evil.example/o/r/pull/1"},
		{"pr", "view", "https://github.com@evil.example/o/r/pull/1"},
		{"pr", "view", "-R", "o/r", "--", "https://evil.example/o/r/pull/1"},
		{"pr", "checks", "--", "https://evil.example/o/r/pull/1"},
		{"pr", "view", "--", "-q", "https://evil.example/o/r/pull/1"},
		{"run", "view", "https://evil.example/o/r/actions/runs/5"},
		{"repo", "view", "evil.example/o/r"},
		{"repo", "view", "git@evil.example:o/r"},
		{"repo", "view", "https://evil.example/o/r"},
		{"repo", "view", "--", "evil.example/o/r"},
	} {
		t.refused(plain, args...)
	}
	for _, c := range []struct {
		want string
		args []string
	}{
		{" [pr] [view] [1] [-R] [github.com/o/r]", []string{"pr", "view", "1", "-R", "github.com/o/r"}},
		{" [pr] [view] [1] [-R] [https://github.com/o/r]", []string{"pr", "view", "1", "-R", "https://github.com/o/r"}},
		{" [repo] [view] [github.com/o/r]", []string{"repo", "view", "github.com/o/r"}},
		{" [repo] [view] [r]", []string{"repo", "view", "r"}},
		// A colon in a flag's value names no host.
		{" [pr] [list] [-R] [github.com/o/r] [--search] [is:open review:required]", []string{"pr", "list", "--search", "is:open review:required"}},
	} {
		t.passed(plain, c.want, c.args...)
	}
}

// unnamedRepository: a working directory gh-read cannot name a repository
// from.
func (t tests) unnamedRepository() {
	none := filepath.Join(t.top, "none")
	t.repo(none, "")
	if !t.refused(none, "pr", "view", "1") {
		t.c.Errorf("no origin")
	}
	local := filepath.Join(t.top, "local")
	t.repo(local, "/srv/git/r.git")
	if !t.refused(local, "pr", "view", "1") {
		t.c.Errorf("a local origin")
	}
	bare := filepath.Join(t.top, "bare")
	t.c.Must(os.MkdirAll(bare, 0o755), "making "+bare)
	if !t.refused(bare, "pr", "view", "1") {
		t.c.Errorf("no repository")
	}
}

// hostileConfig: a repository whose config runs a program whenever git
// reads its index, uses SSH or takes an alias: gh's git finds no
// repository, so none runs. Nor does a GIT_DIR the session exported name a
// repository to gh's git, and gh never sees a GH_* the session set.
func (t tests) hostileConfig(plain string) {
	marker := filepath.Join(t.top, "marker")
	markProgram := t.c.LinkFake(t.top, "mark")
	hostile := filepath.Join(t.top, "hostile")
	t.repo(hostile, "https://github.com/o/r.git")
	t.c.WriteFile(filepath.Join(hostile, "file"), "x\n", 0o644)
	t.git(hostile, "add", "file")
	t.git(hostile, "config", "core.fsmonitor", markProgram)
	t.git(hostile, "config", "core.sshCommand", markProgram)
	t.git(hostile, "config", "alias.st", "!"+markProgram)
	t.git(hostile, "symbolic-ref", "HEAD", "refs/heads/topic")
	marked := func() (string, bool) {
		data, err := os.ReadFile(marker)
		return string(data), err == nil
	}
	// The control: plain git in that repository runs the program.
	_ = check.Command("", "git", "-C", hostile, "status").Run()
	if data, ok := marked(); !ok || data == "" {
		t.c.Errorf("the control did not run the hostile config's program, so the test proves nothing")
	} else {
		t.c.Must(os.Remove(marker), "removing the marker")
		out, _ := t.gh(hostile, nil, "pr", "view", "1")
		if data, ok := marked(); ok {
			t.c.Errorf("gh-read in a repository with a hostile config ran its program: %s", data)
		}
		if !check.HasLine(out, "args: [pr] [view] [-R] [github.com/o/r] [1]") {
			t.c.Errorf("gh-read in the hostile repository passed gh: %s", out)
		}
		if foundRepository(out, true) {
			t.c.Errorf("gh's git found a repository: %s", out)
		}
		if !check.HasLine(out, "global: /dev/null") {
			t.c.Errorf("gh's git reads a global config: %s", out)
		}
		dir := lineValue(out, "pwd: ")
		if strings.HasPrefix(dir, hostile) {
			t.c.Errorf("gh ran in the working directory: %s", dir)
		}
		if _, err := os.Lstat(dir); dir == "" || err == nil {
			t.c.Errorf("gh's directory %s was not removed", dir)
		}
		// Reading the branch there runs nothing either.
		out, _ = t.gh(hostile, nil, "pr", "view")
		if data, ok := marked(); ok {
			t.c.Errorf("gh-read pr view in a repository with a hostile config ran its program: %s", data)
		}
		if !check.HasLine(out, "args: [pr] [view] [-R] [github.com/o/r] [topic]") {
			t.c.Errorf("gh-read pr view in the hostile repository passed gh: %s", out)
		}
	}

	out, _ := t.gh(plain, []string{"GIT_DIR=" + filepath.Join(hostile, ".git")}, "pr", "view", "1")
	if foundRepository(out, false) {
		t.c.Errorf("gh's git took the session's GIT_DIR: %s", out)
	}
	if data, ok := marked(); ok {
		t.c.Errorf("gh-read with GIT_DIR ran the hostile program: %s", data)
	}

	// gh reads with the operator's own config and login, never a GH_* the
	// session set.
	out, _ = t.gh(plain, []string{
		"GH_REPO=evil.example/o/r",
		"GH_CONFIG_DIR=" + hostile,
		"GH_HOST=evil.example",
		"GH_TOKEN=x",
	}, "pr", "view", "1")
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "env: GH_") {
			t.c.Errorf("the session's GH_* reached gh: %s", out)
			break
		}
	}
	if !check.HasLine(out, "args: [pr] [view] [-R] [github.com/o/r] [1]") {
		t.c.Errorf("gh-read with GH_* set passed gh: %s", out)
	}
}

// foundRepository reports whether the fake gh's output says its git found
// a repository: git status succeeded or git remote listed a remote, and,
// where alias is set, the alias git st ran.
func foundRepository(out string, alias bool) bool {
	for line := range strings.Lines(out) {
		if strings.Contains(line, "git status: found a repository") ||
			strings.HasPrefix(line, "remote: ") ||
			(alias && strings.Contains(line, "git st: ran")) {
			return true
		}
	}
	return false
}

// lineValue is the rest of the first line of out that starts with prefix,
// or "".
func lineValue(out, prefix string) string {
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSuffix(v, "\n")
		}
	}
	return ""
}
