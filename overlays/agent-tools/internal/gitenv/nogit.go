package gitenv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wesnel/agent-tools/internal/exefile"
)

// callsVar names the variable that, set to an absolute path, makes the
// banned git also append each call to that file, one line each: the
// directory it ran in, then the command. A test that swallows the banned
// git's failure still passes; the checks that run the tests
// (passthru.tested in default.nix, which CI builds) set it and fail when the
// file is not empty.
const callsVar = "GITENV_BANNED_CALLS"

// banScript is the git that banGit puts first on PATH. Its exit status is
// one git itself never returns, so a caller that branches on git's codes
// (1 for an unset config key, 128 outside a repository) sees an error
// rather than an answer. It reads the calls file's path from the file
// calls beside it, not from the environment, which a test may hand git
// without callsVar.
const banScript = "#!/bin/sh\n" +
	"printf 'gitenv: a test ran `git %s`: answer it with git.Fake (internal/git)\\n' \"$*\" >&2\n" +
	"if [ -r \"${0%/*}/calls\" ]; then\n" +
	"\tIFS= read -r calls <\"${0%/*}/calls\"\n" +
	"\tprintf '%s: git %s\\n' \"$(pwd -P)\" \"$*\" >>\"$calls\"\n" +
	"fi\n" +
	"exit 97\n"

// banGit puts first on this process's PATH a directory whose git writes
// banScript's message, naming the command, and fails, and, where callsVar
// is set, records the call in the file it names. The directory sits
// beside the test binary, in go test's work directory, which go test
// removes after the run, and does not depend on the environment, which a
// test may hand a child of the binary bare. A program run by absolute
// path, or with a PATH of its own that leaves out this process's, is not
// banned.
func banGit() {
	exe, err := os.Executable()
	if err != nil {
		panic("gitenv: no test binary to put the banned git beside: " + err.Error())
	}
	dir := filepath.Join(filepath.Dir(exe), "nogit")
	if err := writeBan(dir, os.Getenv(callsVar)); err != nil {
		panic(err.Error())
	}
	os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// writeBan writes the banned git into dir and, where calls is not empty,
// names calls as the file it records its calls in. Where calls is empty it
// leaves dir's calls file as it is: a child of the test binary given a
// bare environment writes the banned git again, and the parent's record
// goes on. So a binary built by go test -c and run again in the same
// directory without callsVar still records to the file an earlier run
// named.
func writeBan(dir, calls string) error {
	if calls != "" && (!filepath.IsAbs(calls) || strings.Contains(calls, "\n")) {
		return fmt.Errorf("gitenv: %s=%q: want an absolute path on one line", callsVar, calls)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("gitenv: no directory for the banned git: %w", err)
	}
	if calls != "" {
		if err := place(dir, "calls", calls+"\n", 0o600); err != nil {
			return err
		}
	}
	return place(dir, "git", banScript, 0o700)
}

// place writes content to dir/name with mode perm, renamed into place,
// since a child of the test binary writes it again while the parent may be
// running it.
func place(dir, name, content string, perm os.FileMode) error {
	err := exefile.WithoutForks(func() error {
		f, err := os.CreateTemp(dir, name+"-*")
		if err != nil {
			return err
		}
		_, err = f.WriteString(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(f.Name(), perm)
		}
		if err == nil {
			err = os.Rename(f.Name(), filepath.Join(dir, name))
		}
		if err != nil {
			os.Remove(f.Name())
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("gitenv: writing the banned git: %w", err)
	}
	return nil
}
