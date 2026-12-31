package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/repos"
	"github.com/wesnel/agent-tools/internal/reviewwatch"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

const (
	pull    = "ngrok-private/agent#7"
	head    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	session = "0b8f5c1e-6a57-4a53-9f0e-3d1c5b7a9e21"
)

// host is a host with review-watch enabled. Its GitHub is a fake, which a
// test must not reach: it has no pull request to review.
type host struct {
	*testing.T
	ctx   context.Context
	state string
	// login is whether GitHub takes the login, and asked counts the requests.
	login bool
	asked int
}

func newHost(t *testing.T) *host {
	t.Helper()
	dir := t.TempDir()
	h := &host{T: t, login: true, state: filepath.Join(dir, "state", "agent-tools", "review-watch", "state.json")}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		h.asked++
		if !h.login {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(rw, `{"data": {"search": {"nodes": [], "pageInfo": {"hasNextPage": false, "endCursor": ""}}}}`)
	}))
	t.Cleanup(server.Close)
	h.write(filepath.Join(dir, "config", "agent-tools", "config.json"), map[string]any{
		"reviewWatch": map[string]any{"repositories": []string{"ngrok-private/agent"}},
		"agentSpawn":  map[string]any{"socket": dir + "/s", "emacsclient": "/b/emacsclient", "claude": "/b/claude", "codex": "/b/codex"}})
	h.ctx = gh.WithAPI(env.With(t.Context(), env.New(dir, append(
		hostpaths.TestBaked(filepath.Join(dir, "config"), filepath.Join(dir, "state")),
		"HOME="+dir, "PATH="+os.Getenv("PATH"), "GH_TOKEN=test-token")...)), server.URL)
	return h
}

func (h *host) write(path string, v any) {
	h.Helper()
	data, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		h.Fatal(err)
	}
}

// running records a review whose session is at work.
func (h *host) running(unmet ...string) {
	h.Helper()
	now := time.Now()
	h.write(h.state, reviewwatch.State{PRs: map[string]*reviewwatch.PR{pull: {Repo: "ngrok-private/agent", Number: 7,
		Head: head, Since: now, Requested: true, Reviews: map[string]*reviewwatch.Review{head: {Session: session, Claimed: now, Unmet: unmet}}}}})
}

// age makes the review an hour old.
func (h *host) age() {
	h.Helper()
	s, err := reviewwatch.Read(env.From(h.ctx))
	if err != nil {
		h.Fatal(err)
	}
	s.PRs[pull].Reviews[head].Claimed = time.Now().Add(-time.Hour)
	h.write(h.state, s)
}

func (h *host) review() *reviewwatch.Review {
	h.Helper()
	s, err := reviewwatch.Read(env.From(h.ctx))
	if err != nil {
		h.Fatal(err)
	}
	return s.PRs[pull].Reviews[head]
}

// run runs review-watch, whose exit status must be code, and returns both
// its outputs.
func (h *host) run(code int, stdin string, args ...string) (stdout, stderr string) {
	h.Helper()
	var out, errs strings.Builder
	if got := run(h.ctx, args, strings.NewReader(stdin), &out, &errs); got != code {
		h.Errorf("review-watch %q exited %d, want %d\n%s%s", args, got, code, out.String(), errs.String())
	}
	return out.String(), errs.String()
}

func TestRun(t *testing.T) {
	t.Parallel()

	t.Run("refuses a command it does not have", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		for _, args := range [][]string{{}, {"start"}, {"poll", "now"}, {"retry"}, {"dismiss", pull, pull}, {"off", "--short"}} {
			if _, stderr := h.run(2, "", args...); !strings.Contains(stderr, "usage: review-watch") {
				t.Errorf("review-watch %q printed %q, not its usage", args, stderr)
			}
		}
	})

	t.Run("polls quietly with nothing to review", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		if stdout, _ := h.run(0, "", "poll"); stdout != "on\n" || h.asked != 1 {
			t.Errorf("printed %q after %d requests", stdout, h.asked)
		}
		if stdout, _ := h.run(0, "", "status", "--short"); stdout != "" {
			t.Errorf("a new shell would show %q", stdout)
		}
	})

	t.Run("reports a poll that failed until one works", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		h.login = false
		if _, stderr := h.run(1, "", "poll"); !strings.Contains(stderr, "401") {
			t.Errorf("printed %q, not GitHub's refusal", stderr)
		}
		if stdout, _ := h.run(3, "", "status"); !strings.Contains(stdout, "the last poll failed") {
			t.Errorf("status is %q", stdout)
		}
		if stdout, _ := h.run(3, "", "status", "--short"); strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, "review-watch status") {
			t.Errorf("a new shell would show %q, want one line naming the command", stdout)
		}
		h.login = true
		h.run(0, "", "poll")
		h.run(0, "", "status")
	})

	t.Run("reports a configuration it cannot use", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		path := repos.Path(env.From(h.ctx))
		h.write(path, map[string]any{"reviewWatch": map[string]any{"repositories": []string{}}})
		h.run(2, "", "poll")
		if stdout, _ := h.run(3, "", "status"); !strings.Contains(stdout, path) {
			t.Errorf("status is %q, want the configuration named", stdout)
		}
	})

	t.Run("fails a poll that finds a review short, as its unit then does", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		h.running()
		h.run(0, "", "poll")
		h.age()
		if stdout, _ := h.run(3, "", "poll"); !strings.Contains(stdout, pull) {
			t.Errorf("printed %q, not the review", stdout)
		}
	})

	t.Run("asks GitHub nothing while off", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		h.running()
		if stdout, _ := h.run(0, "", "off"); !strings.Contains(stdout, pull) || !strings.HasPrefix(stdout, "off") {
			t.Errorf("printed %q, want it off and the running review named", stdout)
		}
		h.run(0, "", "poll")
		if h.asked != 0 {
			t.Errorf("sent %d requests while off", h.asked)
		}
		h.run(0, "", "on")
		h.run(0, "", "poll")
		if h.asked != 1 {
			t.Errorf("sent %d requests once on", h.asked)
		}
	})

	t.Run("dismisses and retries a review", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		h.running("the general review did not run")
		h.age()
		h.run(3, "", "status")
		h.run(0, "", "dismiss", pull)
		if got := h.review(); got.Outcome != reviewwatch.Dismissed {
			t.Errorf("the review is %+v", got)
		}
		h.run(0, "", "retry", pull)
		if got := h.review(); got != nil {
			t.Errorf("the review is still %+v", got)
		}
		h.run(2, "", "dismiss", "ngrok-private/agent#8")
	})
}

func TestTurnEnded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		input string
		ended bool
	}{
		"records a turn that left nothing running": {`{"session_id": "` + session + `", "background_tasks": []}`, true},
		"leaves out one waiting for its review":    {`{"session_id": "` + session + `", "background_tasks": [{"id": "b1"}]}`, false},
		"leaves out another session's":             {`{"session_id": "7d1c9a30-52b4-4c8e-8a6f-1e2d3c4b5a69"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			h.running()
			if stdout, _ := h.run(0, c.input, "turn-ended"); stdout != "" {
				t.Errorf("printed %q, which the harness reads", stdout)
			}
			if got := !h.review().TurnEnded.IsZero(); got != c.ended {
				t.Errorf("recorded %v, want %v", got, c.ended)
			}
		})
	}
	// A Stop hook that exits 2 keeps the session from stopping.
	t.Run("fails with 1 on input it cannot read", func(t *testing.T) {
		t.Parallel()
		newHost(t).run(1, "{", "turn-ended")
	})
}
