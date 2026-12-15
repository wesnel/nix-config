package gitgrant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// stateDir is a state home without symlinks on its path, which the grant
// directory requires; $TMPDIR may be one, such as /tmp on macOS.
func stateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestConsumeCaller(t *testing.T) {
	t.Parallel()
	const childKey = "AGENT_GRANT_CALLER_CASE"
	selected := env.From(t.Context()).Get(childKey)
	for _, tc := range []struct {
		name, agent, caller string
		allowed             bool
	}{
		{"main", "", "parent", true},
		{"child", "child", "child", true},
		{"parent_cannot_use_child_grant", "child", "parent", false},
		{"sibling_cannot_use_child_grant", "child", "sibling", false},
		{"child_cannot_use_main_grant", "", "child", false},
		{"missing_caller", "child", "", false},
	} {
		if selected != "" && selected != tc.name {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if selected == "" {
				self, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				dir := stateDir(t)
				e := env.From(t.Context()).In(dir).Set(hostpaths.TestBaked(dir, dir)...).Set(childKey + "=" + tc.name)
				cmd := env.Command(env.With(t.Context(), e), self, "-test.run=^TestConsumeCaller$", "-test.v")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("isolated caller check: %v\n%s", err, out)
				}
				return
			}
			args := []byte(`{"paths":["one"],"worktree":"/work"}`)
			token, err := Issue(Record{Tool: "stage", Session: "parent", Agent: tc.agent, Call: "call", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			record, err := Consume(token, "stage", tc.caller, args)
			if accepted := err == nil; accepted != tc.allowed {
				t.Fatalf("caller %q, agent %q: accepted=%v, want %v (%v)", tc.caller, tc.agent, accepted, tc.allowed, err)
			}
			if tc.allowed && (record.Session != "parent" || record.Agent != tc.agent) {
				t.Fatalf("ownership identity changed: session=%q agent=%q", record.Session, record.Agent)
			}
			if _, err := Consume(token, "stage", tc.caller, args); err == nil {
				t.Fatal("caller reused its one-use grant")
			}
		})
	}
}

func TestConsume(t *testing.T) {
	t.Run("refuses a symlinked grant", func(t *testing.T) {
		state := stateDir(t)
		t.Setenv(hostpaths.TestStateHomeEnv, state)
		args := []byte(`{"path":"file"}`)
		r := Record{Tool: "stage", Session: "session", Call: "call", Arguments: args}
		token, err := Issue(r)
		if err != nil {
			t.Fatal(err)
		}
		r.Expires = time.Now().Add(time.Minute)
		data, _ := json.Marshal(r)
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(outside, data, 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(state, "agent-tools", "git-authorizations", token)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, path); err != nil {
			t.Fatal(err)
		}
		if _, err := Consume(token, "stage", "session", args); err == nil {
			t.Fatal("symlinked grant was accepted")
		}
	})
	t.Run("issuing a grant removes expired grants", func(t *testing.T) {
		state := stateDir(t)
		t.Setenv(hostpaths.TestStateHomeEnv, state)
		r := Record{Tool: "stage", Session: "session", Call: "call", Arguments: []byte(`{}`)}
		old, err := Issue(r)
		if err != nil {
			t.Fatal(err)
		}
		r.Expires = time.Now().Add(-time.Minute)
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(state, "agent-tools", "git-authorizations", old)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Issue(r); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expired grant remains: %v", err)
		}
	})
	t.Run("refuses an expired grant", func(t *testing.T) {
		state := stateDir(t)
		t.Setenv(hostpaths.TestStateHomeEnv, state)
		args := []byte(`{"path":"file"}`)
		r := Record{Tool: "stage", Session: "session", Call: "call", Arguments: args}
		token, err := Issue(r)
		if err != nil {
			t.Fatal(err)
		}
		r.Expires = time.Now().Add(-time.Minute)
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(state, "agent-tools", "git-authorizations", token)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Consume(token, "stage", "session", args); err == nil {
			t.Fatal("expired grant was accepted")
		}
	})
	t.Run("refuses a symlinked authority parent", func(t *testing.T) {
		state := stateDir(t)
		t.Setenv(hostpaths.TestStateHomeEnv, state)
		if err := os.Symlink(t.TempDir(), filepath.Join(state, "agent-tools")); err != nil {
			t.Fatal(err)
		}
		_, err := Issue(Record{Tool: "stage", Session: "session", Call: "call", Arguments: []byte(`{}`)})
		if err == nil {
			t.Fatal("authorization issued through a symlinked parent")
		}
	})
	t.Run("oversized authorization is refused", func(t *testing.T) {
		t.Setenv(hostpaths.TestStateHomeEnv, stateDir(t))
		args := []byte(`{"path":"` + strings.Repeat("x", 65536) + `"}`)
		if _, err := Issue(Record{Tool: "stage", Session: "session", Call: "call", Arguments: args}); err == nil {
			t.Fatal("oversized authorization was accepted")
		}
	})
	t.Run("only one concurrent caller can consume a grant", func(t *testing.T) {
		t.Setenv(hostpaths.TestStateHomeEnv, stateDir(t))
		args := []byte(`{"paths":["one"],"worktree":"/work"}`)
		token, err := Issue(Record{Tool: "stage", Session: "session", Call: "call", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var successes atomic.Int32
		var wait sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wait.Add(1)
			go func() {
				defer wait.Done()
				<-start
				if _, err := Consume(token, "stage", "session", args); err == nil {
					successes.Add(1)
				}
			}()
		}
		close(start)
		wait.Wait()
		if got := successes.Load(); got != 1 {
			t.Fatalf("successful consumers = %d, want 1", got)
		}
	})
}
