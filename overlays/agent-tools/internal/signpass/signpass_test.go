package signpass

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// under is ctx with vars, each "NAME=value", set in its Env, which the code
// under test reads in place of the process's environment.
func under(ctx context.Context, vars ...string) context.Context {
	return env.With(ctx, env.From(ctx).Set(vars...))
}

// passContext is the test's context with the pass's options a test starts
// from: a standard input that is no terminal and holds nothing, no
// automatic retry of a missed touch, and brief output.
func passContext(t *testing.T) context.Context {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { null.Close() })
	o := DefaultOptions()
	o.In, o.Retries, o.Brief = null, 0, true
	return WithOptions(t.Context(), o)
}

// tuned is ctx with the pass's options changed by f.
func tuned(ctx context.Context, f func(*Options)) context.Context {
	o := options(ctx)
	f(&o)
	return WithOptions(ctx, o)
}

// testBinary is the path of the running test binary, which every command the
// pass prints for resuming names, since no git-sign-pass on PATH is it.
func testBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// faked is a pass's context (passContext) whose Env is in a new directory,
// which is also its HOME, so the config it reads is there, and whose git
// answers with replies (gittest.Script), and after them says that directory
// is a worktree's top, as history.LintMessage asks.
func faked(t *testing.T, replies ...gittest.Reply) context.Context {
	t.Helper()
	dir := t.TempDir()
	ctx := env.With(passContext(t), env.New(dir, "HOME="+dir))
	// dir is the main checkout of its repository, where the plan lookup
	// reads.
	replies = append(slices.Clone(replies), says(dir+"\n", "-C", dir, "rev-parse", "--show-toplevel"),
		says(dir+"/.git\n"+dir+"/.git\n", "-C", dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"))
	return git.Fake(ctx, gittest.Script(t, replies...))
}

// says is git printing stdout for a command whose args begin with args.
func says(stdout string, args ...string) gittest.Reply {
	return gittest.Reply{Args: args, Stdout: stdout}
}

// fails is git exiting with code, printing nothing, for a command whose
// args begin with args: 1 for an unset config key, a ref --verify -q does
// not find, or an ancestor merge-base --is-ancestor denies.
func fails(code int, args ...string) gittest.Reply {
	return gittest.Reply{Args: args, Code: code}
}

// object is args as objectGit runs them, without the commit-graph, whose
// parents anyone able to write the repository can change.
func object(args ...string) []string {
	return append([]string{"-c", "core.commitGraph=false"}, args...)
}

// commitObject is a commit on parent as `git cat-file commit` prints it,
// with a signature header named header unless that is "", and its ID in
// format, sha1 or sha256.
func commitObject(format, parent, header, message string) (oid, raw string) {
	empty := map[string]string{"sha1": "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		"sha256": "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"}[format]
	raw = "tree " + empty + "\n"
	if parent != "" {
		raw += "parent " + parent + "\n"
	}
	raw += "author T <t@e> 1700000000 +0000\ncommitter T <t@e> 1700000000 +0000\n"
	if header != "" {
		raw += header + " -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQ==\n -----END SSH SIGNATURE-----\n"
	}
	raw += "\n" + message + "\n"
	framed := fmt.Sprintf("commit %d\x00%s", len(raw), raw)
	if format == "sha256" {
		sum := sha256.Sum256([]byte(framed))
		return hex.EncodeToString(sum[:]), raw
	}
	sum := sha1.Sum([]byte(framed))
	return hex.EncodeToString(sum[:]), raw
}

// commit is one commit of a scripted history.
type commit struct{ oid, subject, raw string }

// chain is a history of messages on parent, oldest first, each commit
// signed with header unless that is "".
func chain(format, parent, header string, messages ...string) []commit {
	var cs []commit
	for _, m := range messages {
		oid, raw := commitObject(format, parent, header, m)
		subject, _, _ := strings.Cut(m, "\n")
		cs = append(cs, commit{oid, subject, raw})
		parent = oid
	}
	return cs
}

// rangeReplies are git's answers to readRange for base..tip holding
// commits, in a repository of object format format.
func rangeReplies(format, base, tip string, commits ...commit) []gittest.Reply {
	var log strings.Builder
	replies := []gittest.Reply{says(format+"\n", object("rev-parse", "--show-object-format")...)}
	for _, c := range commits {
		fmt.Fprintf(&log, "%s\x00%s\n", c.oid, c.subject)
		replies = append(replies, says(c.raw, object("cat-file", "commit", c.oid)...))
	}
	return append(replies, says(log.String(), object("log", "--reverse", "--format=%H%x00%s", base+".."+tip)...))
}

// logged is git's answer to history.Log over revs: msgs, oldest first,
// each by T.
func logged(revs string, msgs ...string) gittest.Reply {
	var b strings.Builder
	for _, m := range msgs {
		fmt.Fprintf(&b, "%s\n\x00T <t@e>\x01\n", m)
	}
	return says(b.String(), "log", "--reverse", "--format=%B%x00%an <%ae>%x01", revs)
}

// ancestor is merge-base --is-ancestor's answer for a and b.
func ancestor(a, b string, is bool) gittest.Reply {
	if is {
		return says("", "merge-base", "--is-ancestor", a, b)
	}
	return fails(1, "merge-base", "--is-ancestor", a, b)
}

// renamed answers as answer does once each match of dir in an argument is
// name: dir matches a directory the code under test makes with
// os.MkdirTemp, whose name is random.
func renamed(dir *regexp.Regexp, name string, answer git.Answer) git.Answer {
	return func(at string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
		named := make([]string, len(args))
		for i, a := range args {
			named[i] = dir.ReplaceAllLiteralString(a, name)
		}
		return answer(at, vars, stdin, named)
	}
}

// sshOperator is a protected operator profile that signs with an SSH key,
// baked into a new home as an installed build bakes one: its git config and
// the ssh-keygen it names lie under the config home, where operatorkey
// trusts them.
type sshOperator struct{ home, configHome, state, config, program string }

func newSSHOperator(t *testing.T) sshOperator {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o := sshOperator{home: home, configHome: filepath.Join(home, ".config"), state: filepath.Join(home, ".local", "state")}
	o.config, o.program = filepath.Join(o.configHome, "git", "config"), filepath.Join(o.configHome, "ssh-keygen")
	for _, d := range []string{filepath.Dir(o.config), o.state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{o.config, o.program} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

// context is a pass's context (passContext) in o's home, with o's config
// and state homes baked in.
func (o sshOperator) context(t *testing.T) context.Context {
	t.Helper()
	return env.With(passContext(t), env.New(o.home, append([]string{"HOME=" + o.home}, hostpaths.TestBaked(o.configHome, o.state)...)...))
}

// views names, as VIEW, the object-only repository operatorkey.Verify
// makes in o's state home for each check.
func (o sshOperator) views(answer git.Answer) git.Answer {
	return renamed(regexp.MustCompile(regexp.QuoteMeta(filepath.Join(o.state, "agent-tools", "signature-verification"))+`/view-[^/]+`), "VIEW", answer)
}

// setting is git's answer to operatorkey reading key from o's config: value,
// set in that file.
func (o sshOperator) setting(key, value string) gittest.Reply {
	return says("file:"+o.config+"\x00"+value+"\x00", o.get(key)...)
}

// unset is git's answer for a key o's config does not set.
func (o sshOperator) unset(key string) gittest.Reply {
	return fails(1, o.get(key)...)
}

func (o sshOperator) get(key string) []string {
	return []string{"config", "--file", o.config, "--includes", "--null", "--show-origin", "--get-all", key}
}

func TestResumeCommand(t *testing.T) {
	exe := testBinary(t)
	bin := t.TempDir()
	t.Parallel()
	plain := under(t.Context(), "PATH="+bin+string(os.PathListSeparator)+env.Process().Get("PATH"))
	ctx := tuned(plain, func(o *Options) { o.NotifyID = "loop.0123abcd" })
	check := func(prog string) {
		t.Helper()
		// The ID is the pass's own: one without carries none.
		if got, want := resumeCommand(plain, "one", true, false), prog+" --resume --push one"; got != want {
			t.Errorf("without an ID: got %q, want %q", got, want)
		}
		if got, want := resumeCommand(ctx, "one", true, false), prog+" --resume --push --notify loop.0123abcd one"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if got, want := resumeCommand(ctx, "one", false, true), prog+" --resume --set-upstream --notify loop.0123abcd one"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check(exe)
	// Another git-sign-pass on PATH, such as an older install.
	other := filepath.Join(bin, "git-sign-pass")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	check(exe)
	os.Remove(other)
	if err := os.Symlink(exe, other); err != nil {
		t.Fatal(err)
	}
	check("git sign-pass")

	// This program found only in a relative PATH entry, which names another
	// directory wherever the pass is resumed from, is refused with
	// exec.ErrDot, as exec.LookPath refuses it, so the command names its path.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, bin)
	if err != nil {
		t.Skipf("no relative path from %s to %s: %v", wd, bin, err)
	}
	plain = under(t.Context(), "PATH="+rel+string(os.PathListSeparator)+env.Process().Get("PATH"))
	ctx = tuned(plain, func(o *Options) { o.NotifyID = "loop.0123abcd" })
	check(exe)
}

// pushTargets sends a branch only to its own name on its upstream's remote,
// or with setUpstream to a remote that has no branch of that name yet, and
// never to that remote's default branch. Each refusal names the command
// that fixes it.
func TestPushTargets(t *testing.T) {
	t.Parallel()
	const (
		mainTip    = "5d3b8f1e0c2a4b6d8e0f1a2b3c4d5e6f7a8b9c0d"
		featureTip = "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d"
	)
	// Each case's replies come before these: git's answers where nothing is
	// set and no remote-tracking ref exists, with one remote, origin.
	unset := []gittest.Reply{
		says("origin\n", "remote"),
		fails(1, "config"),
		fails(1, "rev-parse", "--verify", "-q"),
		fails(1, "symbolic-ref", "-q"),
	}
	// tracks is branch's upstream, merge on remote.
	tracks := func(branch, remote, merge string) []gittest.Reply {
		return []gittest.Reply{
			says(remote+"\n", "config", "--get", "branch."+branch+".remote"),
			says(merge+"\n", "config", "--get", "branch."+branch+".merge"),
		}
	}
	tracking := func(remote, branch, oid string) gittest.Reply {
		return says(oid+"\n", "rev-parse", "--verify", "-q", "refs/remotes/"+remote+"/"+branch)
	}
	headAt := func(remote, branch string) gittest.Reply {
		return says("refs/remotes/"+remote+"/"+branch+"\n", "symbolic-ref", "-q", "refs/remotes/"+remote+"/HEAD")
	}
	for _, c := range []struct {
		name        string
		replies     []gittest.Reply
		branch      string
		setUpstream bool
		// refused is a part of the refusal, or "" for none; then the branch
		// goes to remote on lease, or is skipped when remote is "".
		refused, remote, lease string
	}{
		{name: "a branch tracking main, as `git switch -c feature origin/main` leaves it",
			replies: tracks("feature", "origin", "refs/heads/main"), branch: "feature",
			refused: "feature tracks origin/main, a different branch, and --push only pushes a branch to its own name; " +
				"point it at its own with `git branch --unset-upstream feature` and use --set-upstream, then retry"},
		{name: "a branch tracking main, which the remote also has",
			replies: append(tracks("feature", "origin", "refs/heads/main"), tracking("origin", "feature", featureTip)), branch: "feature",
			refused: "point it at its own with `git branch --set-upstream-to=origin/feature feature`, then retry"},
		{name: "a branch tracking its own name",
			replies: append(tracks("feature", "origin", "refs/heads/feature"), tracking("origin", "feature", featureTip)), branch: "feature",
			remote: "origin", lease: featureTip},
		{name: "a branch tracking a local branch",
			replies: tracks("feature", ".", "refs/heads/main"), branch: "feature",
			refused: "feature tracks the local branch main, so --push has nowhere to send it"},
		{name: "main with no origin/HEAD",
			replies: append(tracks("main", "origin", "refs/heads/main"), tracking("origin", "main", mainTip)), branch: "main",
			refused: "main is origin's default branch, which git sign-pass never pushes to"},
		{name: "develop with no origin/HEAD",
			replies: append(tracks("develop", "origin", "refs/heads/develop"), tracking("origin", "develop", mainTip)), branch: "develop",
			remote: "origin", lease: mainTip},
		{name: "develop as origin/HEAD",
			replies: append(tracks("develop", "origin", "refs/heads/develop"), tracking("origin", "develop", mainTip), headAt("origin", "develop")),
			branch:  "develop", refused: "develop is origin's default branch"},
		{name: "main beside origin/HEAD develop",
			replies: append(tracks("main", "origin", "refs/heads/main"), tracking("origin", "main", mainTip), headAt("origin", "develop")),
			branch:  "main", remote: "origin", lease: mainTip},
		{name: "publishing develop as origin/HEAD", replies: []gittest.Reply{headAt("origin", "develop")},
			branch: "develop", setUpstream: true, refused: "develop is origin's default branch"},
		{name: "no upstream, without --set-upstream", branch: "feature"},
		{name: "no upstream, published", branch: "feature", setUpstream: true, remote: "origin"},
		{name: "no upstream, and the remote has the branch", replies: []gittest.Reply{tracking("origin", "feature", featureTip)},
			branch: "feature", setUpstream: true,
			refused: "feature has no upstream but origin already has a branch feature; if it is this one, run " +
				"`git branch --set-upstream-to=origin/feature feature`, then retry"},
		{name: "no upstream, pushRemote", replies: []gittest.Reply{says("fork\n", "config", "--get", "branch.feature.pushRemote")},
			branch: "feature", setUpstream: true, remote: "fork"},
		{name: "no upstream, remote.pushDefault", replies: []gittest.Reply{says("fork\n", "config", "--get", "remote.pushDefault")},
			branch: "feature", setUpstream: true, remote: "fork"},
		{name: "no upstream, several remotes and no origin", replies: []gittest.Reply{says("fork\nupstream\n", "remote")},
			branch: "feature", setUpstream: true,
			refused: "feature has no upstream and it is not clear which of the remotes fork, upstream to publish it to; " +
				"choose with `git config remote.pushDefault REMOTE`, then retry"},
		{name: "no upstream, several remotes and origin", replies: []gittest.Reply{says("fork\norigin\n", "remote")},
			branch: "feature", setUpstream: true, remote: "origin"},
		{name: "no upstream and no remote", replies: []gittest.Reply{says("", "remote")},
			branch: "feature", setUpstream: true, refused: "feature has no upstream and there is no remote to publish it to"},
		// A remote of the name each push sets up would add its settings to it.
		{name: "a remote named " + pushName,
			replies: []gittest.Reply{says("remote."+pushName+".pushurl\n", "config", "--name-only", "--get-regexp", `^remote\.`+pushName+`\.`)},
			branch:  "feature",
			refused: "already configures one (remote." + pushName + ".pushurl); rename it with `git remote rename " + pushName + " NAME`, then retry"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t, append(slices.Clone(c.replies), unset...)...)
			byRemote, skipped, err := pushTargets(ctx, []string{c.branch}, c.setUpstream, "retry")
			if c.refused != "" {
				var r refusal.Refusal
				if !errors.As(err, &r) || !strings.Contains(err.Error(), c.refused) {
					t.Errorf("pushTargets: %v; want a refusal saying %q", err, c.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.remote == "" {
				if got := skipped[c.branch]; got != "not pushed: no upstream" || len(byRemote) != 0 {
					t.Errorf("pushTargets = %v, skipped %v; want %s skipped for no upstream", byRemote, skipped, c.branch)
				}
				return
			}
			want := []target{{branch: c.branch, remote: c.remote, lease: c.lease, publish: c.setUpstream && c.lease == ""}}
			if got := byRemote[c.remote]; len(byRemote) != 1 || !slices.Equal(got, want) || len(skipped) != 0 {
				t.Errorf("pushTargets = %+v, skipped %v; want %+v", byRemote, skipped, want)
			}
		})
	}
}

// gate pushes only while the URL's branch is where the pass leased it,
// whatever this repository last fetched: what ls-remote reads now decides.
func TestGate(t *testing.T) {
	t.Parallel()
	const (
		leased = "1f2e3d4c5b6a79881726354a5b6c7d8e9f0a1b2c"
		moved  = "c0ffee00badc0de0123456789abcdef012345678"
		signed = "2a3b4c5d6e7f80910a1b2c3d4e5f60718293a4b5"
		url    = "git@github.com:wesnel/repo.git"
	)
	for _, c := range []struct {
		name, listed, old, refused string
	}{
		{"moved since the lease", leased + "\trefs/heads/main\n" + moved + "\trefs/heads/one\n" + moved + "\trefs/tags/v1\n", leased,
			url + "'s one is at c0ffee00badc, not at 1f2e3d4c5b6a where the pass leased its push, so nothing was pushed there"},
		{"made since the lease", leased + "\trefs/heads/main\n" + moved + "\trefs/heads/one\n", "",
			url + "'s one is at c0ffee00badc, not at nothing where the pass leased its push"},
		{"deleted since the lease", leased + "\trefs/heads/main\n", leased,
			url + "'s one is at nothing, not at 1f2e3d4c5b6a where the pass leased its push"},
		{"a tag of the branch's name", leased + "\trefs/heads/main\n" + moved + "\trefs/tags/one\n", leased,
			url + "'s one is at nothing, not at 1f2e3d4c5b6a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := faked(t, says(c.listed, "ls-remote", "--heads", "--tags", url))
			err := gate(ctx, url, refPush{Branch: "one", New: signed, Old: c.old}, nil)
			var r refusal.Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("gate: %v; want a refusal saying %q", err, c.refused)
			}
		})
	}

	// Past the lease, gate pushes only commits the operator's key signed,
	// counting as sent only the refs whose objects this repository has, and
	// turns to a protected mirror mapping only once that check fails.
	const (
		main    = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		tag     = "7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d9c8b"
		missing = "e1d2c3b4a5968778695a4b3c2d1e0f9a8b7c6d5e"
		// The operator's public key, and its fingerprint as %GF prints it.
		key         = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		fingerprint = "SHA256:kmYcvdi2GkPeWxB6XLjrZB8JHsy2Hm8luHMFp9GMvqk"
	)
	// pushing are git's answers to gate pushing commits, oldest first, on
	// leased, which is where o's url has one: the profile o, what url has,
	// and each commit and its signature as git reads them in the object-only
	// view (operatorkey.Verify).
	pushing := func(o sshOperator, commits []commit) []gittest.Reply {
		view := func(args ...string) []string { return append([]string{"-C", "VIEW"}, object(args...)...) }
		newest := ""
		for _, c := range commits {
			newest = c.oid + "\n" + newest
		}
		tip := commits[len(commits)-1].oid
		replies := []gittest.Reply{
			o.setting("user.signingkey", "key::"+key),
			o.setting("gpg.format", "ssh"),
			o.setting("gpg.ssh.program", o.program),
			o.unset("gpg.ssh.revocationFile"),
			says(leased+"\trefs/heads/one\n"+main+"\trefs/heads/main\n"+tag+"\trefs/tags/v1\n"+missing+"\trefs/tags/v0\n",
				"ls-remote", "--heads", "--tags", url),
			says(leased+" commit\n"+main+" commit\n"+tag+" tag\n"+missing+" missing\n",
				"cat-file", "--batch-check=%(objectname) %(objecttype)"),
			says(filepath.Join(o.home, ".git", "objects")+"\n", "rev-parse", "--path-format=absolute", "--git-path", "objects"),
			says("sha1\n", "rev-parse", "--show-object-format"),
			says("", "-C", "VIEW", "init", "-q", "--bare", "--template=", "--object-format=sha1"),
			says(newest, view("rev-list", tip, "--not", leased, main, tag)...),
		}
		for _, c := range commits {
			replies = append(replies,
				says(c.raw, view("cat-file", "commit", c.oid)...),
				says("G\x00"+fingerprint+"\x00"+fingerprint+"\n", view("-c", "gpg.format=ssh", "-c", "gpg.ssh.program="+o.program,
					"-c", "gpg.ssh.allowedSignersFile=VIEW/allowed_signers", "log", "-1", "--format=%G?%x00%GF%x00%GP", c.oid)...))
		}
		return replies
	}
	unsigned := chain("sha1", leased, "", "Add a")
	unsigned = append(unsigned, chain("sha1", unsigned[0].oid, "gpgsig", "Add b")...)
	const sends = "the push of one to " + url + " would send a commit the operator's key did not sign, so nothing was pushed there"
	t.Run("signed past the lease", func(t *testing.T) {
		t.Parallel()
		// No mirror mapping is scripted: reading one fails the test.
		o := newSSHOperator(t)
		commits := chain("sha1", leased, "gpgsig", "Add a", "Add b")
		ctx := git.Fake(o.context(t), o.views(gittest.Script(t, pushing(o, commits)...)))
		if err := gate(ctx, url, refPush{Branch: "one", New: commits[1].oid, Old: leased}, nil); err != nil {
			t.Errorf("gate: %v", err)
		}
	})
	t.Run("unsigned past the lease", func(t *testing.T) {
		t.Parallel()
		o := newSSHOperator(t)
		replies := append(pushing(o, unsigned), o.unset("signpass.mirror.commonDir"), o.unset("signpass.mirror.destination"),
			o.unset("signpass.mirror.github"))
		ctx := git.Fake(o.context(t), o.views(gittest.Script(t, replies...)))
		err := gate(ctx, url, refPush{Branch: "one", New: unsigned[1].oid, Old: leased}, nil)
		var r refusal.Refusal
		if !errors.As(err, &r) || !strings.Contains(err.Error(), sends) ||
			!strings.Contains(err.Error(), "commit "+unsigned[0].oid[:12]+" has no signature in the operator's signing format") {
			t.Errorf("gate: %v; want a refusal saying %q of %.12s", err, sends, unsigned[0].oid)
		}
	})
	// The upstream history a mapping names is authenticated against GitHub
	// before it may excuse a commit; where it cannot be, nothing is pushed.
	// Accepting that history runs the installed git outside internal/git,
	// which no test answers.
	t.Run("unsigned past the lease to a mapped mirror", func(t *testing.T) {
		t.Parallel()
		o := newSSHOperator(t)
		replies := append(pushing(o, unsigned), o.setting("signpass.mirror.commonDir", o.home),
			o.setting("signpass.mirror.destination", url), o.setting("signpass.mirror.github", "wesnel/repo"),
			says(o.home+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
			fails(1, "--no-pager", "config", "--null", "--get-regexp", `^url\..*\.(insteadof|pushinsteadof)$`))
		var asked []string
		ctx := context.WithValue(git.Fake(o.context(t), o.views(gittest.Script(t, replies...))), transportKey{}, &upstreamTransport{
			git: filepath.Join(o.home, "bin", "git"), ca: filepath.Join(o.home, "ca.pem"),
			advertise: func(cmd *exec.Cmd) ([]byte, error) {
				asked = cmd.Args
				return nil, errors.New("exit status 128")
			},
		})
		err := gate(ctx, url, refPush{Branch: "one", New: unsigned[1].oid, Old: leased}, nil)
		if err == nil || !strings.Contains(err.Error(), "cannot authenticate GitHub default history for wesnel/repo: exit status 128") {
			t.Errorf("gate: %v; want the upstream history unauthenticated", err)
		}
		if !slices.Contains(asked, "https://github.com/wesnel/repo.git") {
			t.Errorf("asked GitHub %q; want https://github.com/wesnel/repo.git", asked)
		}
	})
}

// Each stacked branch lands on the commits its own range leaves once its
// fixup!, amend! and squash! commits fold in.
func TestLandings(t *testing.T) {
	t.Parallel()
	const base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	stack := []string{"Add x1", "fixup! Add x1", "Add x2", "fixup! fixup! Add x1",
		"squash! Add x2\n\nMore about x2.", "amend! Add x1\n\nAdd the first x"}
	tips := chain("sha1", base, "", stack...)
	before := map[string]string{}
	var replies []gittest.Reply
	for i, b := range []string{"fix", "kept", "chain", "squash", "amend"} {
		before[b] = tips[i+1].oid
		replies = append(replies, logged(base+".."+tips[i+1].oid, stack[:i+2]...))
	}
	lands, err := landings(faked(t, replies...), before, []string{"amend", "chain", "fix", "kept", "squash"}, base)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(lands); got != "map[amend:2 chain:2 fix:1 kept:2 squash:2]" {
		t.Errorf("landings: %s", got)
	}
}

// prepare decides, before any touch, whether there is anything to sign,
// whether it may be signed, and which branches move with it.
func TestPrepare(t *testing.T) {
	t.Parallel()
	const (
		base   = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		beside = "6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b"
		tip    = "refs/heads/br"
	)
	// signing are git's answers to prepare signing br, unsigned commits on
	// base, as far as checking for passes in progress in commonDir: other is
	// for-each-ref's lines for the local branches beside br and main, whose
	// answers stackedIn gets from the caller's replies.
	signing := func(commonDir, other string, commits []commit) []gittest.Reply {
		start := commits[0].oid + "^"
		return append(rangeReplies("sha1", base, tip, commits...),
			says("", "rev-list", "--merges", start+".."+tip),
			says("br "+commits[len(commits)-1].oid+"\nmain "+base+"\n"+other,
				"for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/"),
			ancestor(base, tip, true),
			ancestor(base, start, true),
			says(commonDir+"\n", "rev-parse", "--path-format=absolute", "--git-common-dir"),
		)
	}
	refused := func(t *testing.T, err error, says ...string) {
		t.Helper()
		var r refusal.Refusal
		if !errors.As(err, &r) {
			t.Fatalf("prepare: %v; want a refusal", err)
		}
		for _, s := range says {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("prepare: %v; want a refusal saying %q", err, s)
			}
		}
	}
	t.Run("nothing to sign", func(t *testing.T) {
		t.Parallel()
		ctx := faked(t, rangeReplies("sha1", base, tip, chain("sha1", base, "gpgsig", "Add a")...)...)
		p, early, err := prepare(ctx, "br", base)
		if err != nil || p != nil || fmt.Sprint(early) != "map[branch:br signed:every commit since the base is already signed]" {
			t.Errorf("prepare = %v, %v, %v; want nothing to sign", p, early, err)
		}
	})
	t.Run("merges", func(t *testing.T) {
		t.Parallel()
		commits := chain("sha1", base, "", "Add a")
		ctx := faked(t, append(rangeReplies("sha1", base, tip, commits...),
			says(commits[0].oid+"\n", "rev-list", "--merges", commits[0].oid+"^.."+tip))...)
		_, _, err := prepare(ctx, "br", base)
		refused(t, err, "the commits to sign include merges")
	})
	t.Run("a message that would leak", func(t *testing.T) {
		t.Parallel()
		leaky := "Add a.\n\nThe symlinked case (tZ1Cm) needs it.\n\nCo-Authored-By: C <c@e>"
		commits := chain("sha1", base, "", leaky, "Add b")
		ctx := faked(t, append(signing(t.TempDir(), "", commits),
			logged(commits[0].oid+"^.."+tip, leaky, "Add b"))...)
		_, _, err := prepare(ctx, "br", base)
		refused(t, err, `br's commit "Add a." would be signed`, "period", "Co-Authored-By", `"tZ1Cm"`)
		if !refusal.SaysInstead(err.Error()) {
			t.Errorf("prepare: %v; want the refusal to say what to do instead", err)
		}
	})
	// A branch inside the range moves with it; one at or below its start,
	// or off it, stays.
	t.Run("stacked branches", func(t *testing.T) {
		t.Parallel()
		commits := chain("sha1", base, "", "Add a", "Add b", "Add c")
		start, low := commits[0].oid+"^", commits[1].oid
		ctx := faked(t, append(signing(t.TempDir(), "low "+low+"\nbeside "+beside+"\n", commits),
			logged(start+".."+tip, "Add a", "Add b", "Add c"),
			logged(start+".."+low, "Add a", "Add b"),
			ancestor(low, tip, true),
			ancestor(low, start, false),
			ancestor(beside, tip, false),
			says("4b825dc642cb6eb9a060e54bf8d69288fbee4904\x00T <t@e> 1700000000\x00Add a\n\x01\n",
				"log", "--reverse", "--format=%T%x00%an <%ae> %at%x00%B%x01", start+".."+tip),
		)...)
		p, early, err := prepare(ctx, "br", base)
		if err != nil || early != nil {
			t.Fatalf("prepare: %v, %v", early, err)
		}
		if p.Start != start || !slices.Equal(p.Stacked, []string{"low"}) || p.Lands["low"] != 2 || p.Squash {
			t.Errorf("prepare = start %s, stacked %v, lands %v, squash %v; want start %s with low stacked, landing on 2 commits",
				p.Start, p.Stacked, p.Lands, p.Squash, start)
		}
	})
	t.Run("a pass in progress", func(t *testing.T) {
		t.Parallel()
		common := t.TempDir()
		pendingDir := filepath.Join(common, "sign-pass", "pending")
		if err := os.MkdirAll(pendingDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pendingDir, "other.json"), []byte(`{"branch":"other","stacked":["br"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		commits := chain("sha1", base, "", "Add a")
		ctx := faked(t, append(signing(common, "", commits), logged(commits[0].oid+"^.."+tip, "Add a"))...)
		_, _, err := prepare(ctx, "br", base)
		refused(t, err, "a signing pass on other, which also moves br, is in progress", "--resume other`, or remove "+pendingDir)
	})
}

// unpushed picks, of the branches ahead of the base, each whose push only
// adds to what its remote has: not one the remote has at its tip already,
// and not one whose remote branch has commits it lacks, which it names.
func TestUnpushed(t *testing.T) {
	t.Parallel()
	const base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	// Each tracks its own name on origin: its tip, then where origin has it.
	tracked := map[string][2]string{
		"behind":   {"3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f", "8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9b"},
		"same":     {"4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f70", "4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f70"},
		"diverged": {"5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f7081", "9b8a7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a0b"},
	}
	var replies []gittest.Reply
	for b, at := range tracked {
		replies = append(replies,
			says("2\n", "rev-list", "--count", base+"..refs/heads/"+b),
			says("origin\n", "config", "--get", "branch."+b+".remote"),
			says("refs/heads/"+b+"\n", "config", "--get", "branch."+b+".merge"),
			says(at[1]+"\n", "rev-parse", "--verify", "-q", "refs/remotes/origin/"+b),
			says(at[0]+"\n", "rev-parse", "refs/heads/"+b))
	}
	replies = append(replies,
		ancestor(tracked["behind"][1], tracked["behind"][0], true),
		ancestor(tracked["diverged"][1], tracked["diverged"][0], false),
		// fresh has no upstream yet, and empty nothing to push.
		says("1\n", "rev-list", "--count", base+"..refs/heads/fresh"),
		says("6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192\n", "rev-parse", "refs/heads/fresh"),
		says("0\n", "rev-list", "--count", base+"..refs/heads/empty"),
		says("origin\n", "remote"),
		fails(1, "config"),
		fails(1, "rev-parse", "--verify", "-q"),
		fails(1, "symbolic-ref", "-q"))
	todo, skipped, err := unpushed(faked(t, replies...), []string{"behind", "diverged", "empty", "fresh", "same"}, base, true, "retry")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"diverged": "not pushed: origin/diverged has commits diverged lacks"}
	if !slices.Equal(todo, []string{"behind", "fresh"}) || fmt.Sprint(skipped) != fmt.Sprint(want) {
		t.Errorf("unpushed = %v, skipped %v; want [behind fresh], skipped %v", todo, skipped, want)
	}
}

// pushURL pushes each URL's share once, leased on what that URL held when
// the pass first reached it: a resumed push skips what a URL has already,
// and keeps the lease it saved; a new one reads the lease from the URL just
// before its first push there, and saves it before pushing.
func TestPushURL(t *testing.T) {
	t.Parallel()
	const (
		hub    = "git@github.com:wesnel/repo.git"
		mirror = "git@git.sr.ht:~wesnel/repo"
		main   = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		leased = "1f2e3d4c5b6a79881726354a5b6c7d8e9f0a1b2c"
		signed = "2a3b4c5d6e7f80910a1b2c3d4e5f60718293a4b5"
		moved  = "c0ffee00badc0de0123456789abcdef012345678"
	)
	free := fails(1, "config", "--name-only", "--get-regexp", `^remote\.`+pushName+`\.`)
	refused := func(t *testing.T, err error, says ...string) {
		t.Helper()
		var r refusal.Refusal
		if !errors.As(err, &r) {
			t.Fatalf("pushURL: %v; want a refusal", err)
		}
		for _, s := range says {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("pushURL: %v; want a refusal saying %q", err, s)
			}
		}
	}
	// No snapshot is scripted: taking one fails the test.
	t.Run("resumed", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "push", "br.json")
		// As saved after the hub's last ref was pushed: pushURL marks the
		// URL done only after its last save.
		todo := pushes{Branches: []string{"topic"}, URLs: []urlPush{
			{Remote: "origin", URL: hub, Refs: []refPush{{Branch: "topic", New: signed, Old: leased, Done: true}}},
			{Remote: "origin", URL: mirror, Refs: []refPush{{Branch: "topic", New: signed, Old: leased}}},
		}}
		// The mirror lost topic after the pass saved its lease there.
		ctx := faked(t, free, says(main+"\trefs/heads/main\n", "ls-remote", "--heads", "--tags", mirror))
		if err := pushURL(ctx, &todo, 0, path, "retry", nil); err != nil {
			t.Errorf("pushURL to the hub, which has topic: %v", err)
		}
		err := pushURL(ctx, &todo, 1, path, "retry", nil)
		refused(t, err, mirror+"'s topic is at nothing, not at 1f2e3d4c5b6a where the pass leased its push",
			"; pushed topic to "+hub+"; fix the cause and retry")
	})
	t.Run("first reached", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "push", "br.json")
		todo := pushes{Branches: []string{"topic"}, URLs: []urlPush{
			{Remote: "origin", URL: mirror, Refs: []refPush{{Branch: "topic", New: signed, Old: leased}}, NeedsSnapshot: true},
		}}
		// The mirror has no topic before the push, and one someone else made
		// when it comes.
		ctx := faked(t, free, fails(2, "ls-remote", "--exit-code", "--refs", mirror, "refs/heads/topic"),
			says(main+"\trefs/heads/main\n"+moved+"\trefs/heads/topic\n", "ls-remote", "--heads", "--tags", mirror))
		err := pushURL(ctx, &todo, 0, path, "retry", nil)
		refused(t, err, mirror+"'s topic is at c0ffee00badc, not at nothing where the pass leased its push")
		var saved pushes
		if found, err := readJSON(path, &saved); !found || err != nil {
			t.Fatalf("the saved push: %v, %v", found, err)
		}
		if u := saved.URLs[0]; u.NeedsSnapshot || u.Done || u.Refs[0].Old != "" || u.Refs[0].Done {
			t.Errorf("saved %+v; want the mirror's lease of nothing, and nothing pushed", u)
		}
	})
	for _, c := range []struct {
		name, at string
		publish  bool
		refused  string
	}{
		{name: "absent"},
		{name: "at the lease", at: leased},
		{name: "already new, from another URL of the repository", at: signed},
		{name: "already new when publishing", at: signed, publish: true, refused: "topic at " + mirror + " changed from the expected  to 2a3b4c5d6e7f"},
		{name: "moved", at: moved, refused: "topic at " + mirror + " changed from the expected 1f2e3d4c5b6a to c0ffee00badc"},
	} {
		t.Run("a snapshot of a branch "+c.name, func(t *testing.T) {
			t.Parallel()
			lease := leased
			if c.publish {
				lease = ""
			}
			u := urlPush{URL: mirror, Refs: []refPush{{Branch: "topic", New: signed, Old: lease, Publish: c.publish}}, NeedsSnapshot: true}
			observed := map[string]string{}
			if c.at != "" {
				observed["refs/heads/topic"] = c.at
			}
			err := u.acceptSnapshot(observed)
			if c.refused != "" {
				refused(t, err, c.refused)
				return
			}
			if err != nil || u.NeedsSnapshot || u.Refs[0].Old != c.at {
				t.Errorf("acceptSnapshot: %v, leased on %q; want leased on %q", err, u.Refs[0].Old, c.at)
			}
		})
	}
}

// finish reports, once the pass's commits verify, the branches the pass
// moved, and apart from them each branch something else moved or deleted
// during the pass; then it forgets the pass. A stacked branch the pass left
// anywhere but its signed landing is refused, and the pass kept to resume.
func TestFinish(t *testing.T) {
	t.Parallel()
	const (
		base     = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		tree     = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
		oldBr    = "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d"
		newBr    = "2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e"
		oldLow   = "3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f"
		newLow   = "4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f70"
		oldOther = "5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f7081"
		newOther = "6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192"
		gone     = "708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3"
		made     = "8192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4"
	)
	shape := []string{tree + "\x00T <t@e> 1700000000\x00Add a", tree + "\x00T <t@e> 1700000000\x00Add b"}
	// passed is the pending state of a pass that signed br's two commits on
	// base, with low on the first, saved at a new path, and git's answers to
	// finish once the pass left low at lowAt.
	passed := func(t *testing.T, lowAt string) (*pending, string, []gittest.Reply) {
		t.Helper()
		p := &pending{Branch: "br", Start: base, Shape: shape, Stacked: []string{"low"}, Lands: map[string]int{"low": 1},
			Before: map[string]string{"br": oldBr, "low": oldLow, "main": base, "other": oldOther, "gone": gone}}
		path := filepath.Join(t.TempDir(), "pending", "br.json")
		if err := writeJSON(path, p); err != nil {
			t.Fatal(err)
		}
		return p, path, []gittest.Reply{
			says(shape[0]+"\n\x01\n"+shape[1]+"\n\x01\n", "log", "--reverse", "--format=%T%x00%an <%ae> %at%x00%B%x01", base+"..refs/heads/br"),
			says(newBr[:7]+" G\n"+newLow[:7]+" G\n", "log", "--format=%h %G?", base+"..refs/heads/br"),
			says(lowAt+"\n", "rev-parse", "-q", "--verify", "refs/heads/low"),
			says(newLow+"\n"+newBr+"\n", "rev-list", "--reverse", base+"..refs/heads/br"),
		}
	}
	t.Run("signed", func(t *testing.T) {
		t.Parallel()
		p, path, replies := passed(t, newLow)
		var out strings.Builder
		ctx := tuned(faked(t, append(replies, says("br "+newBr+"\nlow "+newLow+"\nmain "+base+"\nother "+newOther+"\nmade "+made+"\n",
			"for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/"))...), func(o *Options) { o.Err = &out })
		result, moved, err := finish(ctx, p, path)
		if err != nil {
			t.Fatal(err)
		}
		wantMoved := map[string]string{"br": newBr, "low": newLow}
		wantOutside := map[string]refChange{"other": {Old: oldOther, New: newOther}, "gone": {Old: gone}}
		if fmt.Sprint(moved) != fmt.Sprint(wantMoved) || fmt.Sprint(result["moved"]) != fmt.Sprint(wantMoved) ||
			fmt.Sprint(result["changedOutsidePass"]) != fmt.Sprint(wantOutside) || result["signed"] != 2 {
			t.Errorf("finish = %v, moved %v; want %v moved and %v changed outside the pass", result, moved, wantMoved, wantOutside)
		}
		if exists(path) {
			t.Errorf("%s is left after the pass finished", path)
		}
		if out.Len() > 0 {
			t.Errorf("finish said:\n%s", out.String())
		}
	})
	for _, c := range []struct{ name, lowAt, refused string }{
		{"a stacked branch left behind", oldLow, "these branches still point at unsigned commits the pass replaced: low"},
		{"a stacked branch off its landing", newBr, "these branches are not on the signed copy of the last commit they keep: low belongs at " + newLow},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, path, replies := passed(t, c.lowAt)
			_, _, err := finish(faked(t, replies...), p, path)
			var r refusal.Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("finish: %v; want a refusal saying %q", err, c.refused)
			}
			if !exists(path) {
				t.Errorf("%s is gone, so the pass cannot resume", path)
			}
		})
	}
}

// A stacked branch gains folds from commits it does not contain when its
// rewrite ends with other files than it had, or other messages than its own
// folds leave; the pass names each such branch before the first touch.
func TestGains(t *testing.T) {
	t.Parallel()
	const (
		from    = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
		newFrom = "9f8e7d6c5b4a39281706f5e4d3c2b1a098f7e6d5"
	)
	t.Run("gaining", func(t *testing.T) {
		t.Parallel()
		old := chain("sha1", from, "", "Add a", "Add b", "Add c")
		// An amend! above them rewords the third commit, and a fixup!
		// changes the first one's files.
		rewritten := chain("sha1", newFrom, "gpgsig", "Add a", "Add b", "Add C")
		var list strings.Builder
		for _, c := range rewritten {
			list.WriteString(c.oid + "\n")
		}
		trees := []string{"a1b2c3d4e5f60718293a4b5c6d7e8f9011223344", "b2c3d4e5f60718293a4b5c6d7e8f901122334455", "c3d4e5f60718293a4b5c6d7e8f90112233445566"}
		replies := []gittest.Reply{
			says(list.String(), "rev-list", "--reverse", newFrom+".."+rewritten[2].oid),
			says("d4e5f60718293a4b5c6d7e8f9011223344556677\n", "rev-parse", rewritten[0].oid+"^{tree}"),
			logged(from+".."+old[1].oid, "Add a", "Add b"),
			logged(newFrom+".."+rewritten[1].oid, "Add a", "Add b"),
			logged(from+".."+old[2].oid, "Add a", "Add b", "Add c"),
			logged(newFrom+".."+rewritten[2].oid, "Add a", "Add b", "Add C"),
		}
		for i, tree := range trees {
			replies = append(replies, says(tree+"\n", "rev-parse", old[i].oid+"^{tree}"))
			if i > 0 {
				replies = append(replies, says(tree+"\n", "rev-parse", rewritten[i].oid+"^{tree}"))
			}
		}
		gains, err := gaining(faked(t, replies...), map[string]int{"fixed": 1, "kept": 2, "reworded": 3},
			map[string]string{"fixed": old[0].oid, "kept": old[1].oid, "reworded": old[2].oid}, from, newFrom, rewritten[2].oid)
		if err != nil || !slices.Equal(gains, []string{"fixed", "reworded"}) {
			t.Errorf("gaining = %v, %v; want [fixed reworded]", gains, err)
		}
	})
	t.Run("named before the first touch", func(t *testing.T) {
		t.Parallel()
		var out strings.Builder
		ctx := tuned(faked(t, says("3\n", "rev-list", "--count", from+"..refs/heads/upper")), func(o *Options) { o.Err = &out })
		p := &pending{Start: from, Shape: []string{"a", "b", "c"}, Stacked: []string{"lower"}, gains: []string{"lower"}}
		if err := p.announcePass(ctx, "upper", false, false); err != nil {
			t.Fatal(err)
		}
		want := "lower gains fixups from commits it does not contain\nsigning 3 commits on 2 branches; up to 3 key touches\ntouch the key when it blinks\n"
		if out.String() != want {
			t.Errorf("announcePass said:\n%s\nwant:\n%s", out.String(), want)
		}
	})
	t.Run("named in the plan", func(t *testing.T) {
		t.Parallel()
		line := describe(step{Branch: "upper", From: -1, from: from, Dir: "/w"}, nil, 3, []string{"lower"}, []string{"lower"})
		if want := "upper: sign 3 commit(s) after 0d1e2f3a4b5c, in /w; moves lower; lower gains fixups from commits it does not contain"; line != want {
			t.Errorf("describe = %q; want %q", line, want)
		}
	})
}
