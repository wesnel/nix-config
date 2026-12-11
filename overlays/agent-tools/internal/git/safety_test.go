package git

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A git that cannot list the config within ConfigTimeout, as one reading a
// FIFO at .git/config cannot, has the directory refused, strictly or not,
// by a refusal naming it. Not parallel: it shortens ConfigTimeout for the
// package.
func TestCheckConfigTimeout(t *testing.T) {
	old := ConfigTimeout
	ConfigTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ConfigTimeout = old })
	for _, strict := range []bool{false, true} {
		r := &recorder{code: Stalled}
		w := In(faked(t, r, "/work"))
		checked := w.CheckConfig
		if strict {
			checked = w.CheckConfigStrict
		}
		done := make(chan error, 1)
		go func() { done <- checked("/work/repo") }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "took over") || !strings.Contains(err.Error(), "/work/repo") {
				t.Errorf("strict %v: %v, want a refusal naming the directory git stalled in", strict, err)
			}
		// Only a broken test waits this long: the deadline is 50ms.
		case <-time.After(30 * time.Second):
			t.Fatalf("strict %v: CheckConfig outlived ConfigTimeout", strict)
		}
		r.only(t)
	}
}

// listed is `git config --list --show-scope -z` printing entries, each
// "SCOPE KEY=VALUE", as git does: scope, NUL, key, newline, value, NUL.
func listed(entries ...string) string {
	var b strings.Builder
	for _, e := range entries {
		scope, kv, _ := strings.Cut(e, " ")
		key, value, _ := strings.Cut(kv, "=")
		b.WriteString(scope + "\x00" + key + "\n" + value + "\x00")
	}
	return b.String()
}

// TestCheckConfig checks what CheckConfig refuses of the config git lists:
// a key in the repository's own or the worktree's config that names a
// program, and, strictly, config git cannot list.
func TestCheckConfig(t *testing.T) {
	t.Parallel()
	// ordinary is a repository's own config as git init and a clone leave it.
	ordinary := []string{"global user.name=T", "global core.sshcommand=ssh -i key", "local core.repositoryformatversion=0",
		"local core.bare=false", "local remote.origin.url=https://github.com/o/r.git", "local branch.main.remote=origin"}
	check := func(t *testing.T, strict bool, r *recorder) error {
		t.Helper()
		w := In(faked(t, r, "/work"))
		checked := w.CheckConfig
		if strict {
			checked = w.CheckConfigStrict
		}
		err := checked("/work/repo")
		if c := r.only(t); !slices.Equal(c.args, []string{"-C", "/work/repo", "config", "--list", "--show-scope", "-z"}) {
			t.Errorf("ran %q", c.args)
		}
		return err
	}

	t.Run("ordinary", func(t *testing.T) {
		t.Parallel()
		if err := check(t, true, &recorder{stdout: listed(ordinary...)}); err != nil {
			t.Errorf("refused: %v", err)
		}
	})

	// git prints section and variable names in lower case.
	for _, key := range []string{"core.sshcommand", "filter.x.clean", "diff.x.textconv", "credential.helper", "gpg.program",
		"include.path", "url.https://evil/.insteadof", "hook.x.command", "trailer.x.cmd", "trailer.x.command",
		"gpg.ssh.defaultkeycommand", "core.alternaterefscommand"} {
		for _, scope := range []string{"local", "worktree"} {
			t.Run("refuses "+scope+" "+key, func(t *testing.T) {
				t.Parallel()
				err := check(t, false, &recorder{stdout: listed(append(ordinary, scope+" "+key+"=x")...)})
				if err == nil || !strings.Contains(err.Error(), scope+" "+key) {
					t.Errorf("%s %s: %v, want a refusal naming it", scope, key, err)
				}
			})
		}
	}

	t.Run("allows trailer metadata", func(t *testing.T) {
		t.Parallel()
		if err := check(t, false, &recorder{stdout: listed(append(ordinary, "local trailer.x.key=Reviewed-by")...)}); err != nil {
			t.Errorf("ordinary trailer metadata refused: %v", err)
		}
	})

	// git submodule update runs a submodule's update value as a shell
	// command when it starts with !.
	for value, refused := range map[string]bool{"!touch x": true, " !touch x": true, "rebase": false} {
		t.Run("submodule update "+value, func(t *testing.T) {
			t.Parallel()
			err := check(t, false, &recorder{stdout: listed(append(ordinary, "local submodule.x.update="+value)...)})
			if (err != nil) != refused {
				t.Errorf("CheckConfig: %v, want refusal %v", err, refused)
			}
		})
	}

	// Malformed config, or no repository: strictly refused, and otherwise
	// nothing to check.
	t.Run("git cannot list the config", func(t *testing.T) {
		t.Parallel()
		failed := func() *recorder {
			return &recorder{stderr: "fatal: bad config line 1 in file .git/config\n", code: 128}
		}
		if err := check(t, true, failed()); err == nil || !strings.Contains(err.Error(), "/work/repo") {
			t.Errorf("CheckConfigStrict: %v, want a refusal naming the directory", err)
		}
		if err := check(t, false, failed()); err != nil {
			t.Errorf("CheckConfig: %v", err)
		}
	})
}
