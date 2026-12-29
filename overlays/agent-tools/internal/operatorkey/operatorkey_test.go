package operatorkey

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

func TestSSHFingerprint(t *testing.T) {
	public := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"
	// ssh-keygen -lf for this fixed public fixture reports this digest.
	const want = "SHA256:kmYcvdi2GkPeWxB6XLjrZB8JHsy2Hm8luHMFp9GMvqk"
	if got, err := SSHFingerprint(public); err != nil || got != want {
		t.Fatalf("public fingerprint = %q, %v; want %q", got, err, want)
	}
	if _, err := SSHFingerprint("ssh-ed25519 !"); err == nil {
		t.Fatal("invalid public encoding accepted")
	}
}

// operator is the full fingerprint of the OpenPGP key the profile in
// TestVerifyMarks names.
const operator = "0123456789ABCDEF0123456789ABCDEF01234567"

// Verify counts a commit as the operator's only for a good signature, which
// git marks G or U, by the profile's key: one by another key, a bad one, one
// git cannot check, and one by the operator's key revoked or expired, or
// whose signature expired, are refused. Each mark is the one git 2.56.0
// printed for the status gpg prints in that case.
func TestVerifyMarks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		mark string
		ok   bool
	}{
		{"good", "G\x00" + operator + "\x00" + operator, true},
		{"good, unknown trust", "U\x00" + operator + "\x00" + operator, true},
		{"mixed keyrings", "G\x00" + operator + "\x00" + operator, false},
		{"good, another key", "G\x00" + strings.Repeat("1", 40) + "\x00" + strings.Repeat("1", 40), false},
		{"bad", "B\x00\x00", false},
		{"cannot be checked", "E\x00\x00", false},
		{"revoked key", "R\x00" + operator + "\x00" + operator, false},
		{"expired signature", "X\x00" + operator + "\x00" + operator, false},
		{"expired key", "Y\x00" + operator + "\x00" + operator, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub, ctx := pgpProfile(t)
			if c.name == "mixed keyrings" {
				dir := filepath.Join(filepath.Dir(filepath.Dir(stub)), ".gnupg", "public-keys.d")
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "pubring.db"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx = signed(t, ctx, stub, func([]string, []string) string { return c.mark })
			n, err := Verify(ctx, tip, []string{base})
			if c.ok {
				if err != nil || n != 1 {
					t.Errorf("a good signature by the operator's key: %d, %v", n, err)
				}
				return
			}
			var r refusal.Refusal
			want := "no verified signature by the protected operator key"
			if c.name == "mixed keyrings" {
				want = "both legacy and keyboxd public keys"
			}
			if !errors.As(err, &r) || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %d, %v", c.name, n, err)
			}
		})
	}
}

// Not parallel: it replaces defaultEnvProgram for the package.
func TestVerifyEnvironmentProgram(t *testing.T) {
	for _, name := range []string{"configured", "symlink", "missing"} {
		t.Run(name, func(t *testing.T) {
			stub, ctx := pgpProfile(t)
			script := "#!/bin/sh\n" +
				"[ -z \"${OPERATOR_ENV_CANARY+x}\" ] || exit 1\n" +
				"[ \"$HOME\" = \"$GNUPGHOME\" ] && [ \"$TMPDIR\" = \"$GNUPGHOME\" ] || exit 1\n" +
				"[ \"$LC_ALL\" = C ] && [ \"$PATH\" = /usr/bin:/bin ] || exit 1\n" +
				"echo '[GNUPG:] NEWSIG'\n" +
				"echo '[GNUPG:] GOODSIG 89ABCDEF01234567 T <t@e>'\n" +
				"echo '[GNUPG:] VALIDSIG " + operator + " 2023-11-14 1700000000 0 4 0 22 8 00 " + operator + "'\n" +
				"echo '[GNUPG:] TRUST_ULTIMATE 0 pgp'\n"
			if err := exefile.Write(stub, script); err != nil {
				t.Fatal(err)
			}
			original := defaultEnvProgram
			defaultEnvProgram = filepath.Join(filepath.Dir(stub), "env 'fixture")
			t.Cleanup(func() { defaultEnvProgram = original })
			marker := filepath.Join(t.TempDir(), "environment-program-ran")
			if name != "missing" {
				// The shim records selection, then uses the real env to isolate GPG.
				script := "#!/bin/sh\nprintf used > " + quote(marker) + "\nexec " + quote(original) + " \"$@\"\n"
				program := defaultEnvProgram
				if name == "symlink" {
					// Nix's multicall coreutils dispatches by its invoked symlink name.
					program = filepath.Join(filepath.Dir(stub), "multicall")
					script = "#!/bin/sh\n[ \"$0\" = " + quote(defaultEnvProgram) + " ] || exit 1\n" +
						"printf used > " + quote(marker) + "\nexec " + quote(original) + " \"$@\"\n"
					if err := os.Symlink(program, defaultEnvProgram); err != nil {
						t.Fatal(err)
					}
				}
				if err := exefile.Write(program, script); err != nil {
					t.Fatal(err)
				}
			}
			ctx = env.With(ctx, env.From(ctx).Set("OPERATOR_ENV_CANARY=inherited"))
			ctx = signed(t, ctx, stub, func(args, environ []string) string { return runVerifier(t, args, environ) })
			n, err := Verify(ctx, tip, []string{base})
			if name == "missing" {
				var r refusal.Refusal
				if !errors.As(err, &r) || !strings.Contains(err.Error(), "protected environment program") {
					t.Fatalf("missing configured env: %d, %v; want environment-program refusal", n, err)
				}
				return
			}
			if err != nil || n != 1 {
				t.Fatalf("verification through configured env: %d, %v", n, err)
			}
			if got, err := os.ReadFile(marker); err != nil || string(got) != "used" {
				t.Fatalf("configured environment program was not used: %q, %v", got, err)
			}
		})
	}
}

// runVerifier runs the gpg.program the git command line args name, with
// the arguments git 2.56.0 gives it to verify a commit and the command's
// environment, and is the mark git prints for what it reports: G by the
// operator's key for its good signature, else E.
func runVerifier(t *testing.T, args, environ []string) string {
	t.Helper()
	var program string
	for _, a := range args {
		if p, ok := strings.CutPrefix(a, "gpg.program="); ok {
			program = p
		}
	}
	cmd := exec.Command(program, "--keyid-format=long", "--status-fd=1", "--verify", filepath.Join(t.TempDir(), "sig"), "-")
	cmd.Env = environ
	out, err := cmd.Output()
	if err != nil || !bytes.Contains(out, []byte("[GNUPG:] VALIDSIG "+operator)) {
		return "E\x00\x00"
	}
	return "G\x00" + operator + "\x00" + operator
}

// pgpProfile bakes in an OpenPGP operator profile for operator, verified by
// the stand-in program it returns the path of, in the protected config home,
// which the context it returns bakes in. Load reads the profile's settings
// only through git, which signed answers.
func pgpProfile(t *testing.T) (string, context.Context) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configHome := filepath.Join(home, ".config")
	for _, d := range []string{filepath.Join(configHome, "git"), filepath.Join(home, ".gnupg")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".gnupg", "pubring.kbx"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "git", "config"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(configHome, "gpg")
	if err := exefile.Write(stub, "#!/bin/sh\nexit 2\n"); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return stub, env.With(t.Context(), env.Process().Set(hostpaths.TestBaked(configHome, state)...))
}

// base and tip are an unsigned commit and, on it, a commit with an OpenPGP
// signature header, whose object is tipObject, as git 2.56.0 wrote them.
const (
	base      = "027711ea992ab85e333f7782729421615198d9ba"
	tip       = "c829128f8b7fad2a072fa44b42d73db6aaf3d596"
	tipObject = "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent " + base + "\n" +
		"author T <t@e> 1700000000 +0000\ncommitter T <t@e> 1700000000 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n iHUEABYKAB0WIQQAAAAAAAAAAAAAAAAAAAAAAAAAAAUCZQAAAAAACgkQAAAAAAAAAAAA\n" +
		" =AAAA\n -----END PGP SIGNATURE-----\n\nSigned\n"
)

// signed is ctx in a repository holding base and tip, with git answering as
// git 2.56.0 did there and in Verify's object-only view of it: settings from
// the profile pgpProfile wrote, whose gpg.openpgp.program is stub, and, for
// tip's signature, the mark marks returns for the command's arguments and
// environment. The view, a bare repository of its own, holds base and tip
// only when GIT_OBJECT_DIRECTORY names the repository's objects.
func signed(t *testing.T, ctx context.Context, stub string, marks func(args, environ []string) string) context.Context {
	t.Helper()
	repo := t.TempDir()
	config := filepath.Join(filepath.Dir(stub), "git", "config")
	settings := map[string]string{"user.signingkey": operator, "gpg.format": "openpgp", "gpg.openpgp.program": stub}
	ctx = git.Fake(ctx, func(_ string, environ []string, _ []byte, args []string) ([]byte, string, int) {
		cmd := args
		if len(cmd) > 2 && cmd[0] == "-C" {
			cmd = cmd[2:]
		}
		for len(cmd) > 1 && cmd[0] == "-c" {
			cmd = cmd[2:]
		}
		objects := ""
		for _, kv := range environ {
			if value, ok := strings.CutPrefix(kv, "GIT_OBJECT_DIRECTORY="); ok {
				objects = value
			}
		}
		if cmd[0] == "rev-list" || cmd[0] == "cat-file" || cmd[0] == "log" {
			switch {
			case objects != repo+"/.git/objects" && cmd[0] == "cat-file":
				return nil, "fatal: git cat-file " + tip + ": bad file\n", 128
			case objects != repo+"/.git/objects":
				return nil, "fatal: bad object " + tip + "\n", 128
			}
		}
		switch line := strings.Join(cmd, " "); {
		case strings.HasPrefix(line, "config --file "+config+" --includes --null --show-origin --get-all "):
			value, ok := settings[cmd[len(cmd)-1]]
			if !ok {
				return nil, "", 1
			}
			return []byte("file:" + config + "\x00" + value + "\x00"), "", 0
		case line == "rev-parse --path-format=absolute --git-path objects":
			return []byte(repo + "/.git/objects\n"), "", 0
		case line == "rev-parse --show-object-format":
			return []byte("sha1\n"), "", 0
		case line == "init -q --bare --template= --object-format=sha1":
			return nil, "", 0
		case line == "rev-list "+tip+" --not "+base:
			return []byte(tip + "\n"), "", 0
		case line == "cat-file commit "+tip:
			return []byte(tipObject), "", 0
		case line == "log -1 --format=%G?%x00%GF%x00%GP "+tip:
			return []byte(marks(args, environ) + "\n"), "", 0
		}
		t.Errorf("unexpected git %q", args)
		return nil, "", 128
	})
	return env.With(ctx, env.From(ctx).In(repo))
}
