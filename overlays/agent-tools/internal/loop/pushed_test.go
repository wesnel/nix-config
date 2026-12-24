package loop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// The commits of pushedBranch's checkout, and what git 2.56.0 said of them,
// as a real checkout laid out the same way had them: each commit empty, by
// T <t@e> unless its comment says otherwise, authored and committed at
// 2026-01-01T00:00:00Z, and the signed ones signed by the key whose public
// half is operatorPublicKey. A test that moves a branch to one of these finds
// git's answers about it in pushedHistory.
const (
	// startID is main's "Start".
	startID = "e603fe648d48fb8cb3b06137dcdee476b002e59c"
	// featID is feat's "Add feat", unsigned, on startID.
	featID = "6de50a9da0f7c0b735ebdda622530b3aa1fbc4ea"
	// signedFeatID is featID signed.
	signedFeatID = "d15604bd9de58988c749878f0c65d207c00f20e0"
	// signedMoreID is "Add more", signed, on signedFeatID.
	signedMoreID = "1db7db65dc5ffe53a3072aa693c5dc377eb7c39e"
	// signedLocalID is "Add local work", signed, on signedFeatID.
	signedLocalID = "957f74185b6c158e4f335711fc7cb669ea54bbc4"
	// periodID is "Add x.", unsigned, on featID.
	periodID = "76263f9c296a7653e1a007d3dc5d88d888c5322b"
	// theirsID is "Add theirs" by T <other@e>, unsigned, on signedFeatID.
	theirsID = "14e25d1df1dc23d22d2733d2a1587f742e127829"
	// otherAuthorID is "Add feat" by T <another@invalid>, signed, on startID.
	otherAuthorID = "c69f035400cad4cec20d59670844ebb802219bc8"
	// forgedID is signedFeatID's object with its message changed to "Add
	// forged", which its signature no longer covers.
	forgedID = "dba61dbba2c17a5693f44cc8840c201a71d6bf51"
	// signedWorkID is "Add signed work", signed, on featID.
	signedWorkID = "88181a02b51863f37beb38420eb2859b8d38a123"
	// remoteWorkID is "Add remote work", unsigned, on featID.
	remoteWorkID = "b4ffe0112bb4f6e5e9c3ef15676d7eedf5f134c3"
	// freshID is "Add fresh", unsigned, on startID.
	freshID = "981fd80f0d2e0b78301efbf64bcc6aa950746fb5"
	// quotedID is "Add quoted branch", unsigned, on startID.
	quotedID = "306614d2d43197cbe03aa39e5122a5b7d0ea4730"
	// unpushedID is "Add more", unsigned, on signedFeatID, which no test
	// asks git about.
	unpushedID = "78748b43f9ea8b35df6d2e41b080af9f1186d514"

	// operatorPublicKey signed the signed commits; its fingerprint is
	// operatorFingerprint.
	operatorPublicKey   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIl44h8DBC9mhRfd5AhUTA08lAjdCYt8DdT03vKqHHv1"
	operatorFingerprint = "SHA256:C1hyGDtHjlwiWCof5WG2yG/OIUtXziCAy6O9yZEPXvE"

	// operatorSigned is what `git log -1 --format=%G?%x00%GF%x00%GP` says
	// of a commit operatorPublicKey signed, with that key allowed.
	operatorSigned = "G\x00" + operatorFingerprint + "\x00\n"
)

// rawCommit is the object `git cat-file commit` prints for an empty commit
// on parent by author at 2026-01-01T00:00:00Z, with the SSH signature
// signature, its armored body's lines, unless that is "".
func rawCommit(parent, author, signature, message string) string {
	raw := "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent " + parent +
		"\nauthor " + author + " 1767225600 +0000\ncommitter " + author + " 1767225600 +0000\n"
	if signature != "" {
		raw += "gpgsig -----BEGIN SSH SIGNATURE-----\n" + signature + " -----END SSH SIGNATURE-----\n"
	}
	return raw + "\n" + message + "\n"
}

// signedFeatRaw is signedFeatID's object.
var signedFeatRaw = rawCommit(startID, "T <t@e>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQLG7YEgJNOSQ1uFhT248uMhsMRNezeNlcXZo0oGcwRow9LpxYeCRh7rBjAq/fU7YQ4\n XFK1KWOAmRi0ptfPYdZw0=\n", "Add feat")

// workflowChanges is the command that lists a commit past main, among
// those of a branch at tip that GitHub lacks, that changes a workflow. Its
// pathspec is anchored at the top of the tree, so a command run from a
// subdirectory still looks there, and it walks every merge's parents.
func workflowChanges(tip string) []string {
	return []string{"rev-list", "-1", "--full-history", tip, "--not", startID, "--remotes=origin/*", "--", ":(top).github/workflows/"}
}

// pushedHistory is what git said of pushedBranch's commits to the commands
// that ask of history, recorded from the real checkouts the tests ran in
// before they ran none. The argument `--format=%B%x00%an <%ae>%x01` lists
// commits' messages and authors; START..TIP and TIP --not START are the
// commits past START.
var pushedHistory = []gittest.Reply{
	// Commits' objects.
	{Args: []string{"cat-file", "commit", featID}, Stdout: rawCommit(startID, "T <t@e>", "", "Add feat")},
	{Args: []string{"cat-file", "commit", signedFeatID}, Stdout: signedFeatRaw},
	{Args: []string{"cat-file", "commit", signedMoreID}, Stdout: rawCommit(signedFeatID, "T <t@e>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQOjcJeaGxnHBhyjBmlSQmzg57xYsSNotUSJM8xceOH2oVKrLcpCJyHsVChuTKvaFH0\n QsMJMMrtP7WtKJVY1umQM=\n", "Add more")},
	{Args: []string{"cat-file", "commit", signedLocalID}, Stdout: rawCommit(signedFeatID, "T <t@e>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQP7qjsh/Rocz+mRXrsoAxSy6Pm+emhUZ/85Reb6Owh5ue4d+EPq4Y7J/RUTsWGiR0b\n WX2J87Ls+2RCNkl5sliQc=\n", "Add local work")},
	{Args: []string{"cat-file", "commit", theirsID}, Stdout: rawCommit(signedFeatID, "T <other@e>", "", "Add theirs")},
	{Args: []string{"cat-file", "commit", otherAuthorID}, Stdout: rawCommit(startID, "T <another@invalid>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQNCTKi+23vWgHJpzbnVQTV1JDiN2YjyjoNKkG99rg4HNnqFJhB/6JR9mHIZ39ziVyK\n VnvuTYQwd23DBzTSq4QgU=\n", "Add feat")},
	{Args: []string{"cat-file", "commit", forgedID}, Stdout: rawCommit(startID, "T <t@e>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQLG7YEgJNOSQ1uFhT248uMhsMRNezeNlcXZo0oGcwRow9LpxYeCRh7rBjAq/fU7YQ4\n XFK1KWOAmRi0ptfPYdZw0=\n", "Add forged")},
	{Args: []string{"cat-file", "commit", signedWorkID}, Stdout: rawCommit(featID, "T <t@e>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgiXjiHwMEL2aFF93kCFRMDTyUCN\n 0Ji3wN1PTe8qoce/UAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQDx3oD+BE33KObBrnKXqTJQZ74SvCru+m4/TQJjxMQN0RSE4iU7ax2ZUMWFG//ZzGh\n Xi6UouwmcXRhdacFlLOg0=\n", "Add signed work")},
	{Args: []string{"cat-file", "commit", freshID}, Stdout: rawCommit(startID, "T <t@e>", "", "Add fresh")},
	{Args: []string{"cat-file", "commit", quotedID}, Stdout: rawCommit(startID, "T <t@e>", "", "Add quoted branch")},

	// Signatures, with operatorPublicKey allowed.
	{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", signedFeatID}, Stdout: operatorSigned},
	{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", otherAuthorID}, Stdout: operatorSigned},
	{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", signedWorkID}, Stdout: operatorSigned},
	{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", forgedID}, Stdout: "B\x00\x00\n"},

	// Where a branch starts.
	{Args: []string{"merge-base", "refs/heads/feat", "refs/remotes/origin/main"}, Stdout: startID + "\n"},
	{Args: []string{"merge-base", "refs/heads/fresh", "refs/remotes/origin/main"}, Stdout: startID + "\n"},
	{Args: []string{"merge-base", "refs/heads/empty", "refs/remotes/origin/main"}, Stdout: startID + "\n"},
	{Args: []string{"merge-base", "refs/heads/fresh'`true`", "refs/remotes/origin/main"}, Stdout: startID + "\n"},
	{Args: []string{"merge-base", "refs/heads/feat'`true`", "refs/heads/main"}, Stdout: startID + "\n"},
	{Args: []string{"merge-base", "refs/heads/feat'`true`", "refs/remotes/origin/main"}, Stdout: startID + "\n"},
	{Args: []string{"merge-base", "--is-ancestor", signedFeatID, signedMoreID}},
	{Args: []string{"merge-base", "--is-ancestor", signedFeatID, signedLocalID}},
	{Args: []string{"merge-base", "--is-ancestor", featID, signedFeatID}, Code: 1},
	{Args: []string{"merge-base", "--is-ancestor", featID, startID}, Code: 1},
	{Args: []string{"merge-base", "--is-ancestor", remoteWorkID, featID}, Code: 1},
	{Args: []string{"merge-base", "--is-ancestor", "refs/remotes/origin/feat", freshID}, Code: 1},
	{Args: []string{"merge-base", "--is-ancestor", "refs/remotes/origin/feat", quotedID}, Code: 1},

	// The commits past main, as the stack and signing checks list them.
	{Args: []string{"rev-list", "--count", startID + ".." + startID}, Stdout: "0\n"},
	{Args: []string{"rev-list", "--count", startID + ".." + featID}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", startID + ".." + signedFeatID}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", startID + ".." + signedMoreID}, Stdout: "2\n"},
	{Args: []string{"rev-list", "--count", startID + ".." + signedLocalID}, Stdout: "2\n"},
	{Args: []string{"rev-list", "--count", startID + ".." + freshID}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", startID + ".." + quotedID}, Stdout: "1\n"},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + startID}},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + featID}, Stdout: featID + "\x00Add feat\n"},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + signedFeatID}, Stdout: signedFeatID + "\x00Add feat\n"},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + signedMoreID}, Stdout: signedFeatID + "\x00Add feat\n" + signedMoreID + "\x00Add more\n"},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + signedLocalID}, Stdout: signedFeatID + "\x00Add feat\n" + signedLocalID + "\x00Add local work\n"},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + freshID}, Stdout: freshID + "\x00Add fresh\n"},
	{Args: []string{"log", "--reverse", "--format=%H%x00%s", startID + ".." + quotedID}, Stdout: quotedID + "\x00Add quoted branch\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", featID + "^.." + featID}, Stdout: "Add feat\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", freshID + "^.." + freshID}, Stdout: "Add fresh\n\x00T <t@e>\x01\n"},
	{Args: []string{"rev-list", startID + ".." + featID}, Stdout: featID + "\n"},
	{Args: []string{"rev-list", startID + ".." + signedFeatID}, Stdout: signedFeatID + "\n"},

	// The commits past main that no remote-tracking branch but the
	// branch's own has, as Open lists them.
	{Args: []string{"rev-list", "--count", featID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", signedFeatID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", periodID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "2\n"},
	{Args: []string{"rev-list", "--count", theirsID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "2\n"},
	{Args: []string{"rev-list", "--count", otherAuthorID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", forgedID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", signedWorkID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", freshID, "--not", startID, "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"rev-list", "--count", quotedID, "--not", startID, "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", featID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", signedFeatID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", periodID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\nAdd x.\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", theirsID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\nAdd theirs\n\x00T <other@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", otherAuthorID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <another@invalid>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", forgedID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add forged\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", signedWorkID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add signed work\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", freshID, "--not", startID, "--remotes=origin/*"}, Stdout: "Add fresh\n\x00T <t@e>\x01\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", quotedID, "--not", startID, "--remotes=origin/*"}, Stdout: "Add quoted branch\n\x00T <t@e>\x01\n"},
	{Args: []string{"rev-list", "--objects", freshID, "--not", startID, "--remotes=origin/*"}, Stdout: freshID + "\n"},
	{Args: []string{"rev-list", "--objects", quotedID, "--not", startID, "--remotes=origin/*"}, Stdout: quotedID + "\n"},
	{Args: []string{"rev-list", "--topo-order", "--reverse", freshID, "--not", startID, "--remotes=origin/*"}, Stdout: freshID + "\n"},
	{Args: []string{"rev-list", "--topo-order", "--reverse", quotedID, "--not", startID, "--remotes=origin/*"}, Stdout: quotedID + "\n"},
	// Neither changes a workflow.
	{Args: workflowChanges(freshID)},
	{Args: workflowChanges(quotedID)},

	// The commits operatorkey.Verify checks, in its view of the objects.
	{Args: []string{"rev-list", featID, "--not", startID}, Stdout: featID + "\n"},
	{Args: []string{"rev-list", signedFeatID, "--not", startID}, Stdout: signedFeatID + "\n"},
	{Args: []string{"rev-list", theirsID, "--not", startID}, Stdout: theirsID + "\n" + signedFeatID + "\n"},
	{Args: []string{"rev-list", otherAuthorID, "--not", startID}, Stdout: otherAuthorID + "\n"},
	{Args: []string{"rev-list", forgedID, "--not", startID}, Stdout: forgedID + "\n"},
	{Args: []string{"rev-list", signedWorkID, "--not", startID}, Stdout: signedWorkID + "\n" + featID + "\n"},

	// What no test changes.
	{Args: []string{"config", "--name-only", "--get-regexp", "^remote\\.git-sign-pass\\."}, Code: 1},
	{Args: []string{"symbolic-ref", "-q", "refs/remotes/origin/HEAD"}, Code: 1},
	{Args: []string{"symbolic-ref", "-q", "refs/remotes/origin'`true`/HEAD"}, Code: 1},
}

// pushedBranch makes a checkout of o/r, whose operator is t@e, on branch
// feat at featID, one commit past main at startID, which GitHub has at that
// tip as the checkout last fetched it, with no pull request; git answers
// there from pushedHistory. Its Env has a state directory of the test's
// own, which the signature checks of internal/signpass and operatorkey
// read.
func pushedBranch(t *testing.T) *fakeOpen {
	t.Helper()
	c := newCheckout(t, "feat")
	c.remote("origin", "https://github.com/o/r.git")
	c.set("user.email", "t@e")
	c.ref("refs/heads/main", startID)
	c.ref("refs/heads/feat", featID)
	c.ref("refs/remotes/origin/main", startID)
	c.reply(pushedHistory...)
	f := &fakeOpen{heads: map[string]string{"main": startID}, prs: map[string]int{},
		repo: c, e: env.Process().Set("XDG_STATE_HOME=" + t.TempDir())}
	published(f, "feat")
	return f
}

// published puts branch on GitHub at its local tip, as a push would.
func published(f *fakeOpen, branch string) {
	tip := f.repo.at("refs/heads/" + branch)
	f.heads[branch] = tip
	f.repo.ref("refs/remotes/origin/"+branch, tip)
	f.repo.set("branch."+branch+".remote", "origin")
	f.repo.set("branch."+branch+".merge", "refs/heads/"+branch)
}

// operatorProfile bakes in a config home and a state home of the test's
// own, the config home holding the operator's protected profile: git's
// config there names operatorPublicKey, in ~/.ssh/operator.pub, as the
// operator's SSH signing key, and a verifier program, which nothing runs. It
// returns the home directory, the config home's parent.
func operatorProfile(t *testing.T, f *fakeOpen) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configHome := filepath.Join(home, ".config")
	config := filepath.Join(configHome, "git", "config")
	public := filepath.Join(home, ".ssh", "operator.pub")
	program := filepath.Join(configHome, "ssh-keygen")
	for path, data := range map[string]string{config: "", public: operatorPublicKey + "\n", program: ""} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setting := func(key, value string) gittest.Reply {
		return gittest.Reply{Args: profileSetting(config, key), Stdout: "file:" + config + "\x00" + value + "\x00"}
	}
	f.repo.reply(setting("user.signingkey", public), setting("gpg.format", "ssh"), setting("gpg.ssh.program", program),
		gittest.Reply{Args: profileSetting(config, "gpg.ssh.revocationFile"), Code: 1})
	bakeOperatorProfile(t, f, configHome)
	return home
}

// profileSetting is the command operatorkey reads key of the profile in
// config with.
func profileSetting(config, key string) []string {
	return []string{"config", "--file", config, "--includes", "--null", "--show-origin", "--get-all", key}
}

// pushedOperatorBranch is pushedBranch with feat signed by the operator, at
// signedFeatID, and published there, and the operator's profile baked in.
func pushedOperatorBranch(t *testing.T) *fakeOpen {
	t.Helper()
	f := pushedBranch(t)
	operatorProfile(t, f)
	f.repo.ref("refs/heads/feat", signedFeatID)
	published(f, "feat")
	return f
}

// bakedConfig is the git config of the profile f bakes in.
func bakedConfig(f *fakeOpen) string {
	return filepath.Join(hostpaths.BakedConfigHome(f.e), "git", "config")
}
