package loop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

func bakeOperatorProfile(t *testing.T, f *fakeOpen, configHome string) {
	t.Helper()
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.bake(t, configHome, state)
}

const (
	// wrongKeyID is featID signed by wrongPublicKey's key, not the
	// operator's.
	wrongKeyID = "01e4be092880878e6ba622573ce0f6baf1400b63"
	// wrongPublicKey is another throwaway key than operatorPublicKey.
	wrongPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJnUOE+8aUU5ke1vmltDgd9PMubcm95nYA7eIOZX4g4M"
)

// wrongKey is what git says of wrongKeyID, with operatorPublicKey allowed.
// Its object and its signature's check were recorded from real git; the
// listings, which no signature changes, are signedFeatID's with the ID
// replaced.
var wrongKey = []gittest.Reply{
	{Args: []string{"cat-file", "commit", wrongKeyID}, Stdout: rawCommit(startID, "T <t@e>", " U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgmdQ4T7xpRTmR7W+aW0OB308y5t\n yb3mdgDt4g5lfiDgwAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQE+MNQtJyVGeYAaT+YFeYzJG90R8hCQcHsMpfL2Fgc0No6QTQpyfF/Yi1p1swpkbtn\n T7wlgD3MwMHyUwE0iHIgM=\n", "Add feat")},
	{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", wrongKeyID}, Stdout: "U\x00SHA256:J3Tlg0FI8eiWD93ZlTcjMNIjOqb43Ic0YLYRhdRHMW8\x00\n"},
	{Args: []string{"rev-list", "--count", wrongKeyID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
	{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", wrongKeyID, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\n"},
	{Args: []string{"rev-list", wrongKeyID, "--not", startID}, Stdout: wrongKeyID + "\n"},
}

func TestOpenAuthorityFailure(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing profile", "malformed include", "blocked public key", "profile read past the deadline"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := pushedOperatorBranch(t)
			config := bakedConfig(f)
			home := filepath.Dir(filepath.Dir(config))
			var ctx context.Context
			switch name {
			case "profile read past the deadline":
				// git never answers reading the profile, as it does not
				// reading an include that blocks; only the check's deadline
				// ends it.
				stalls := func(dir string, environ []string, stdin []byte, args []string) ([]byte, string, int) {
					if slices.Contains(args, "--includes") && slices.Contains(args, config) {
						return nil, "", git.Stalled
					}
					return f.repo.answer(dir, environ, stdin, args)
				}
				ctx = withOutside(f.answering(t, stalls), outside{graphQL: f.graphQL, verifyTimeout: 50 * time.Millisecond})
			case "missing profile":
				f.bake(t, filepath.Join(t.TempDir(), ".config"), t.TempDir())
			case "blocked public key":
				public := filepath.Join(filepath.Dir(home), ".ssh", "operator.pub")
				if err := os.Remove(public); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(public, 0600); err != nil {
					t.Fatal(err)
				}
			case "malformed include":
				// What git said of a profile including a file that holds "[".
				f.repo.reply(gittest.Reply{Args: []string{"config", "--file", config, "--includes"},
					Stderr: "fatal: bad config line 1 in file " + filepath.Join(home, "bad-config") + "\n", Code: 128})
			}
			if ctx == nil {
				ctx = f.ctx(t)
			}
			_, err := Open(ctx, "feat", "", "Add feat", "Why it is needed.", false)
			if len(f.calls) != 0 {
				t.Fatalf("authority failure wrote to GitHub: %v", f.calls)
			}
			switch name {
			case "profile read past the deadline":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("a check past its deadline lost the cause: %v", err)
				}
			case "missing profile", "blocked public key":
				var policy Refusal
				if !errors.As(err, &policy) {
					t.Fatalf("missing authority should refuse: %v", err)
				}
			case "malformed include":
				if code, ok := git.ExitCode(err); !ok || code != 128 {
					t.Fatalf("config failure lost command cause: %v", err)
				}
			}
		})
	}
}

// A check of the operator's signatures is bounded by the timeout the loop's
// context carries, 30 s by default, and not by a fixed one. The deadline is
// read, not waited for, and the bounds are minutes apart, so no host speed
// changes the result.
func TestVerifyContext(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		ctx      context.Context
		min, max time.Duration
	}{
		{"configured", withOutside(t.Context(), outside{verifyTimeout: time.Hour}), 30 * time.Minute, time.Hour},
		{"default", t.Context(), 0, 30 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := verifyContext(c.ctx)
			defer cancel()
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("a check of the operator's signatures has no deadline")
			}
			if left := time.Until(deadline); left <= c.min || left > c.max {
				t.Errorf("the deadline is %s away, want between %s and %s", left, c.min, c.max)
			}
		})
	}
}

func TestOpenOperatorSignature(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"different author", "unsigned", "wrong key", "public key hardlink", "configuration hardlink", "tracking exclusion", "object identity", "temporary environment ignored", "environment override", "included key override", "public key escape", "tampered payload", "unbaked"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			home := operatorProfile(t, f)
			c := f.repo
			config := filepath.Join(home, ".config", "git", "config")
			want := name == "different author" || name == "environment override" || name == "temporary environment ignored"
			tip := signedFeatID
			switch name {
			case "different author":
				tip = otherAuthorID
			case "unsigned", "object identity":
				tip = featID
			case "tampered payload":
				tip = forgedID
			case "tracking exclusion":
				c.ref("refs/remotes/origin/main", featID)
				tip = signedWorkID
			case "wrong key", "public key hardlink", "configuration hardlink":
				tip = wrongKeyID
				c.reply(wrongKey...)
			}
			switch name {
			case "public key hardlink", "configuration hardlink":
				// Through a second name outside the protected home, the
				// operator's key becomes the one that signed the tip.
				public := filepath.Join(home, ".ssh", "operator.pub")
				data := []byte(wrongPublicKey + "\n")
				if name == "configuration hardlink" {
					public, data = config, []byte("[user]\n signingkey = key::"+wrongPublicKey+"\n")
					c.reply(gittest.Reply{Args: profileSetting(config, "user.signingkey"), Stdout: "file:" + config + "\x00key::" + wrongPublicKey + "\x00"})
				}
				alias := filepath.Join(c.dir, "public-key-alias")
				if err := os.Link(public, alias); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(alias, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "object identity":
				// The named object must match its content even when the other
				// payload carries a legitimate signature.
				c.reply(gittest.Reply{Args: []string{"cat-file", "commit", featID}, Stdout: signedFeatRaw})
			case "environment override":
				f.set("HOME="+t.TempDir(), "XDG_CONFIG_HOME="+t.TempDir(), "GIT_CONFIG_GLOBAL="+filepath.Join(c.dir, "forged-global"))
			case "temporary environment ignored":
				f.set("TMPDIR=" + filepath.Join(t.TempDir(), "missing-untrusted-temp"))
			case "included key override":
				include, attacker := filepath.Join(c.dir, "included-config"), filepath.Join(c.dir, "attacker.pub")
				if err := os.WriteFile(include, []byte("[user]\n\tsigningkey = "+attacker+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				public := filepath.Join(home, ".ssh", "operator.pub")
				c.reply(gittest.Reply{Args: profileSetting(config, "user.signingkey"),
					Stdout: "file:" + config + "\x00" + public + "\x00file:" + include + "\x00" + attacker + "\x00"})
			case "public key escape":
				public := filepath.Join(home, ".ssh", "operator.pub")
				outside := filepath.Join(c.dir, "untrusted.pub")
				if err := os.WriteFile(outside, []byte(operatorPublicKey+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(public); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, public); err != nil {
					t.Fatal(err)
				}
			case "unbaked":
				f.bake(t, "", "")
				f.set("XDG_CONFIG_HOME=" + filepath.Join(home, ".config"))
			}
			c.ref("refs/heads/feat", tip)
			published(f, "feat")
			_, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
			if want {
				if err != nil || strings.Join(f.calls, " ") != "createPullRequest" {
					t.Fatalf("authorized: error %v, mutations %v", err, f.calls)
				}
			} else if name == "object identity" {
				if err == nil || !strings.Contains(err.Error(), "hash mismatch") || len(f.calls) != 0 {
					t.Fatalf("corrupt object: error %v, mutations %v", err, f.calls)
				}
			} else {
				var policy Refusal
				if !errors.As(err, &policy) || len(f.calls) != 0 {
					t.Fatalf("unauthorized: error %v, mutations %v", err, f.calls)
				}
			}
		})
	}
}

// The OpenPGP-signed commits: "Add feat" on startID, by T <t@e> at
// 2026-01-01T00:00:00Z, signed by the operator's signing subkey or its
// primary key. gpg-agent cannot start in the sandbox these were made in, so
// their objects are written in git's format by hand, with signature
// packets gpg would not accept, and named by their SHA-1 as git hash-object
// names them; what git says of their signatures is what it says of a good
// one by that key.
const (
	openPGPPrimary = "4163ADDF6A90DF83DB9F09905A89451CEE6BDE78"
	openPGPSubkey  = "E415F259CAC20CD7E9EA55CE5DC784CE73CBE922"
	subkeySignedID = "116f7fad398199c2677840c76c094970c4027b36"
	primarySigned  = "395a63a36abb599af79b22721db5efdb96e5efd2"
)

// openPGPSigned is what git says of subkeySignedID and primarySigned.
var openPGPSigned = func() []gittest.Reply {
	object := func(signature string) string {
		return "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent " + startID +
			"\nauthor T <t@e> 1767225600 +0000\ncommitter T <t@e> 1767225600 +0000\n" +
			"gpgsig -----BEGIN PGP SIGNATURE-----\n \n" + signature + " -----END PGP SIGNATURE-----\n\nAdd feat\n"
	}
	replies := []gittest.Reply{
		{Args: []string{"cat-file", "commit", subkeySignedID}, Stdout: object(" iHUEABYKAB0WIQYKSqnq5uceJNONJZQXYyYZYLJhhSnJOOU6AcVqBH90QD1zYDcr\n uwrn3BZ2gwwDeXJL4QEHJJ19jIXucjSdhKLA==\n =Yk3q\n")},
		{Args: []string{"cat-file", "commit", primarySigned}, Stdout: object(" iHUEABYKAB0WIQ4I1BvJ9emDzbTEo6mP3yo8baGav9CPgJcfETb3Teg7aCwfpNM7\n bJhXM46Jx0b1jzJoL8t8EDe7A+B0cYBBaYYQ==\n =4I1B\n")},
		{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", subkeySignedID}, Stdout: "G\x00" + openPGPSubkey + "\x00" + openPGPPrimary + "\n"},
		{Args: []string{"log", "-1", "--format=%G?%x00%GF%x00%GP", primarySigned}, Stdout: "G\x00" + openPGPPrimary + "\x00" + openPGPPrimary + "\n"},
	}
	for _, id := range []string{subkeySignedID, primarySigned} {
		replies = append(replies,
			gittest.Reply{Args: []string{"rev-list", "--count", id, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "1\n"},
			gittest.Reply{Args: []string{"log", "--reverse", "--format=%B%x00%an <%ae>%x01", id, "--not", startID, "--exclude=origin/feat", "--remotes=origin/*"}, Stdout: "Add feat\n\x00T <t@e>\x01\n"},
			gittest.Reply{Args: []string{"rev-list", id, "--not", startID}, Stdout: id + "\n"})
	}
	return replies
}()

// openPGPProfile bakes in, as operatorProfile does, a profile naming key as
// the operator's OpenPGP signing key, with a public keyring in ~/.gnupg and
// a gpg, which nothing runs.
func openPGPProfile(t *testing.T, f *fakeOpen, key string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configHome := filepath.Join(home, ".config")
	config := filepath.Join(configHome, "git", "config")
	program := filepath.Join(configHome, "gpg")
	for _, path := range []string{config, program, filepath.Join(home, ".gnupg", "pubring.kbx")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setting := func(key, value string) gittest.Reply {
		return gittest.Reply{Args: profileSetting(config, key), Stdout: "file:" + config + "\x00" + value + "\x00"}
	}
	f.repo.reply(setting("user.signingkey", key), setting("gpg.format", "openpgp"), setting("gpg.openpgp.program", program))
	bakeOperatorProfile(t, f, configHome)
}

func TestOpenOperatorOpenPGP(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, key, tip string
		want           bool
	}{
		// A key named without "!" stands for its subkeys too.
		{"primary permits certified subkey", openPGPPrimary, subkeySignedID, true},
		{"pinned primary refuses subkey", openPGPPrimary + "!", subkeySignedID, false},
		{"pinned subkey", openPGPSubkey + "!", subkeySignedID, true},
		{"forced subkey excludes primary", openPGPSubkey + "!", primarySigned, false},
		{"wrong protected fingerprint", "B" + openPGPPrimary[1:], subkeySignedID, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			openPGPProfile(t, f, c.key)
			f.repo.reply(openPGPSigned...)
			f.repo.ref("refs/heads/feat", c.tip)
			published(f, "feat")
			_, err := Open(f.ctx(t), "feat", "", "Add feat", "Why it is needed.", false)
			if c.want {
				if err != nil || strings.Join(f.calls, " ") != "createPullRequest" {
					t.Fatalf("authorized OpenPGP: error %v, mutations %v", err, f.calls)
				}
				return
			}
			var policy Refusal
			if !errors.As(err, &policy) || len(f.calls) != 0 || !strings.Contains(err.Error(), "no verified signature by the protected operator key") {
				t.Fatalf("unauthorized OpenPGP: error %v, mutations %v", err, f.calls)
			}
		})
	}
}
