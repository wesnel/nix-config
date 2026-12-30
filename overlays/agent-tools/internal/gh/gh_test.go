package gh

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
)

// The token is the Env's own: $GH_TOKEN, else $GITHUB_TOKEN. Neither case
// asks gh for its login, which TestTokenLogin covers.
func TestToken(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		vars []string
		want string
	}{
		{"GH_TOKEN", []string{"GH_TOKEN=from-gh", "GITHUB_TOKEN=from-github"}, "from-gh"},
		{"GITHUB_TOKEN", []string{"GITHUB_TOKEN=from-github"}, "from-github"},
		{"an empty GH_TOKEN", []string{"GH_TOKEN=", "GITHUB_TOKEN=from-github"}, "from-github"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := env.With(t.Context(), env.New(t.TempDir(), c.vars...))
			if got, err := Token(ctx); err != nil || got != c.want {
				t.Errorf("Token = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

// A login gh could not give is asked for again: a call cancelled before gh
// answers fails alone, the next call gets the login, and the login is then
// kept for an Env with no gh. The login is the test's own, not the
// process's, which Token keeps for every caller.
func TestTokenLogin(t *testing.T) {
	t.Parallel()
	var l login
	bin := t.TempDir()
	if err := exefile.Write(filepath.Join(bin, "gh"), "#!/bin/sh\necho made-up-login\n"); err != nil {
		t.Fatal(err)
	}
	withGh := env.New(t.TempDir(), "PATH="+bin+":/usr/bin:/bin")
	cancelled, cancel := context.WithCancel(env.With(t.Context(), withGh))
	cancel()
	if got, err := l.get(cancelled); err == nil {
		t.Fatalf("the login with a cancelled context = %q, want an error", got)
	}
	if got, err := l.get(env.With(t.Context(), withGh)); err != nil || got != "made-up-login" {
		t.Errorf("the login after a cancelled call = %q, %v; want made-up-login", got, err)
	}
	noGh := env.With(t.Context(), env.New(t.TempDir(), "PATH="+t.TempDir()))
	if got, err := l.get(noGh); err != nil || got != "made-up-login" {
		t.Errorf("the login once gh gave it = %q, %v; want made-up-login, kept", got, err)
	}
}

// Every call made with a context from WithAPI goes to that context's
// server, with the Env's token, and two contexts with different servers,
// in use at once, each reach their own. An error names the path without
// the server.
func TestWithAPI(t *testing.T) {
	t.Parallel()
	serve := func(t *testing.T, name string) context.Context {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("Authorization") != "Bearer test-token":
				http.Error(w, "no token", http.StatusUnauthorized)
			case r.URL.Path == "/graphql":
				fmt.Fprintf(w, `{"data": {"server": %q}}`, name)
			case r.URL.Path == "/missing":
				http.NotFound(w, r)
			default:
				fmt.Fprintf(w, `{"server": %q, "path": %q}`, name, r.URL.Path)
			}
		}))
		t.Cleanup(srv.Close)
		return WithAPI(env.With(t.Context(), env.New(t.TempDir(), "GH_TOKEN=test-token")), srv.URL+"/")
	}
	for _, name := range []string{"one", "two"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := serve(t, name)
			want := `{"server": "` + name + `", "path": "/repos/o/r"}`
			var rest map[string]string
			if err := REST(ctx, "GET", "repos/o/r", nil, &rest); err != nil || rest["server"] != name || rest["path"] != "/repos/o/r" {
				t.Errorf("REST: %v, %v; want server %s", rest, err, name)
			}
			if raw, err := Raw(ctx, "/repos/o/r"); err != nil || string(raw) != want {
				t.Errorf("Raw: %s, %v; want %s", raw, err, want)
			}
			if read, err := Read(ctx, "repos/o/r", "application/json"); err != nil || string(read) != want {
				t.Errorf("Read: %s, %v; want %s", read, err, want)
			}
			var q map[string]string
			if err := GraphQL(ctx, "{ viewer { login } }", nil, &q); err != nil || q["server"] != name {
				t.Errorf("GraphQL: %v, %v; want server %s", q, err, name)
			}
			var status *StatusError
			if err := REST(ctx, "GET", "missing", nil, nil); !errors.As(err, &status) || status.Code != 404 ||
				!strings.HasPrefix(err.Error(), "GET /missing: 404") {
				t.Errorf("a missing path: %v; want a 404 naming GET /missing", err)
			}
		})
	}
}

// Scopes are what the X-OAuth-Scopes header of a reply to the token says
// it may do, and unknown where the reply has no such header, as for a
// fine-grained token.
func TestScopes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, header string // header is X-OAuth-Scopes, "-" for none
		want         []string
		known        bool
	}{
		{"with workflow", "repo, workflow, read:org", []string{"repo", "workflow", "read:org"}, true},
		{"without workflow", "gist, read:org, repo", []string{"gist", "read:org", "repo"}, true},
		{"none granted", "", nil, true},
		{"no header", "-", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-token" || r.Method != "GET" || r.URL.Path != "/user" {
					http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
					return
				}
				if c.header != "-" {
					w.Header().Set("X-OAuth-Scopes", c.header)
				}
				fmt.Fprint(w, `{"login": "me"}`)
			}))
			t.Cleanup(srv.Close)
			ctx := WithAPI(env.With(t.Context(), env.New(t.TempDir(), "GH_TOKEN=test-token")), srv.URL)
			got, known, err := Scopes(ctx)
			if err != nil || known != c.known || !slices.Equal(got, c.want) {
				t.Errorf("Scopes: %q, known %v, %v; want %q, known %v", got, known, err, c.want, c.known)
			}
		})
	}
	t.Run("a refusal is an error", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)
		ctx := WithAPI(env.With(t.Context(), env.New(t.TempDir(), "GH_TOKEN=test-token")), srv.URL)
		var status *StatusError
		if _, _, err := Scopes(ctx); !errors.As(err, &status) || status.Code != 401 {
			t.Errorf("Scopes of a refused token: %v; want a 401", err)
		}
	})
}

// fakeGh is a gh that prints its argument list and one variable of its
// environment.
const fakeGh = "#!/bin/sh\necho \"$* $FAKE_GH_SAYS\"\n"

// gh runs the gh of the Env's $PATH, with the Env's variables, outside
// any repository; one the Env's $PATH lacks is not found, whatever this
// process's $PATH holds.
func TestCommand(t *testing.T) {
	t.Parallel()
	t.Run("the Env's gh and variables", func(t *testing.T) {
		t.Parallel()
		bin := t.TempDir()
		if err := exefile.Write(filepath.Join(bin, "gh"), fakeGh); err != nil {
			t.Fatal(err)
		}
		ctx := env.With(t.Context(), env.New(t.TempDir(), "PATH="+bin+":/usr/bin:/bin", "FAKE_GH_SAYS=hello"))
		cmd := Command(ctx, "api", "graphql")
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != "api graphql hello" {
			t.Errorf("ran %s: %q, %v; want the fake's \"api graphql hello\"", cmd.Path, out, err)
		}
		if cmd.Dir != Outside {
			t.Errorf("ran in %s, want %s", cmd.Dir, Outside)
		}
	})
	t.Run("none on the Env's PATH", func(t *testing.T) {
		t.Parallel()
		ctx := env.With(t.Context(), env.New(t.TempDir(), "PATH="+t.TempDir()))
		_, err := Command(ctx, "auth", "token").Output()
		if !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("ran a gh the Env's PATH lacks: %v", err)
		}
	})
	t.Run("an Env with no variables", func(t *testing.T) {
		t.Parallel()
		cmd := Command(env.With(context.Background(), env.New(t.TempDir())), "auth", "token")
		if cmd.Env == nil || len(cmd.Env) != 0 {
			t.Errorf("Env %v, want empty and not nil, which would be this process's", cmd.Env)
		}
	})
}
