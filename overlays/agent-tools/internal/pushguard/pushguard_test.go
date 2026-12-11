package pushguard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/refusal"
)

const zero = "0000000000000000000000000000000000000000"

// TestCheck pushes from a checkout whose origin is a private fork of a
// public upstream: upstream's history is public, the fork's own commits are
// not. history says what the checkout holds.
func TestCheck(t *testing.T) {
	t.Parallel()

	// Stands in for GitHub's visibility lookup, which reaches outside the
	// machine.
	visibility := map[string]bool{"org/public": true, "org/other-public": true, "org/private": false}
	lookup := func(_ context.Context, slug string) (bool, error) {
		public, ok := visibility[slug]
		if !ok {
			return false, errors.New("offline")
		}
		return public, nil
	}
	push := func(local string) []Update {
		return []Update{{"refs/heads/x", local, "refs/heads/x", zero}}
	}
	deleting := func(remote string) []Update {
		return []Update{{"(delete)", zero, "refs/heads/x", remote}}
	}

	// Each case names the commit it pushes: the fork's private commit, or
	// the new commit on public history. The allowed cases set AllowKey to
	// the repository they name.
	cases := []struct {
		name    string
		url     string
		updates func(private, fix string) []Update
		refused bool
	}{
		{"private history to a public repository", "git@github.com:org/other-public.git", func(p, _ string) []Update { return push(p) }, true},
		{"private history to upstream", "https://github.com/org/public", func(p, _ string) []Update { return push(p) }, true},
		{"new work on public history", "git@github.com:org/other-public.git", func(_, f string) []Update { return push(f) }, false},
		{"to the private repository itself", "git@github.com:org/private.git", func(p, _ string) []Update { return push(p) }, false},
		{"to a host other than GitHub", "git@git.sr.ht:~me/mirror", func(p, _ string) []Update { return push(p) }, false},
		{"allowed for this repository", "git@github.com:org/other-public.git", func(p, _ string) []Update { return push(p) }, false},
		{"allowed for another repository", "git@github.com:org/other-public.git", func(p, _ string) []Update { return push(p) }, true},
		{"deleting a branch", "git@github.com:org/other-public.git", func(p, _ string) []Update { return deleting(p) }, false},
		{"visibility unknown", "git@github.com:org/unknown.git", func(_, f string) []Update { return push(f) }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, commits := answered(t)
			err := Check(ctx, c.url, c.updates(commits["private work"], commits["new public fix"]), lookup)
			var r refusal.Refusal
			if c.refused != errors.As(err, &r) {
				t.Errorf("refused = %v, want %v (err: %v)", err != nil, c.refused, err)
			}
		})
	}
}

// TestGitHub holds the GitHub lookup to the Env of the context Check runs
// in: it authenticates with that Env's GH_TOKEN, and its server is the one
// the context names.
func TestGitHub(t *testing.T) {
	t.Parallel()
	// Stands in for GitHub, which is outside the machine: it says a
	// repository is private only to a caller with the Env's token.
	const token = "pushguard-test-token"
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		asked.Add(1)
		fmt.Fprint(w, `{"private":true}`)
	}))
	t.Cleanup(srv.Close)
	ctx, commits := answered(t)
	ctx = gh.WithAPI(env.With(ctx, env.From(ctx).Set("GH_TOKEN="+token)), srv.URL)
	if err := Check(ctx, "https://github.com/org/hidden", []Update{{"refs/heads/x", commits["new public fix"], "refs/heads/x", zero}}, GitHub()); err != nil {
		t.Errorf("a push to a repository GitHub calls private, asked with the Env's token: %v", err)
	}
	if asked.Load() == 0 {
		t.Error("GitHub was never asked with the Env's token")
	}
}

func TestParse(t *testing.T) {
	t.Run("one update", func(t *testing.T) {
		updates, err := Parse(strings.NewReader("refs/heads/a 1111 refs/heads/a 2222\n\n"))
		if err != nil || len(updates) != 1 || updates[0].Remote != "2222" {
			t.Fatalf("Parse = %v, %v", updates, err)
		}
	})

	t.Run("malformed input", func(t *testing.T) {
		if _, err := Parse(strings.NewReader("garbage\n")); err == nil {
			t.Error("malformed input was accepted")
		}
	})
}
