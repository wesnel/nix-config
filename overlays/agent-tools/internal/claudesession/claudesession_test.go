package claudesession

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
)

// noon is when every process of a test's table started, unless it says
// otherwise.
var noon = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// table is a process table a test makes up, since no test can have the
// system reuse a process ID on demand: each process's parent, and when it
// started where that is not noon.
type table struct {
	parents map[int]int
	started map[int]time.Time
}

func (tb table) process(pid int) (Process, bool) {
	parent, ok := tb.parents[pid]
	if !ok {
		return Process{}, false
	}
	started, ok := tb.started[pid]
	if !ok {
		started = noon
	}
	return Process{Parent: parent, Started: started}, true
}

// record writes the record of process pid in dir, as Claude Code 2.x
// writes it, last written at written.
func record(t *testing.T, dir string, pid int, body string, written time.Time) {
	t.Helper()
	file := filepath.Join(dir, fmt.Sprintf("%d.json", pid))
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, written, written); err != nil {
		t.Fatal(err)
	}
}

func session(pid int, id string) string {
	return fmt.Sprintf(`{"pid": %d, "sessionId": %q, "cwd": "/work", "kind": "interactive", "procStart": "453737"}`, pid, id)
}

func TestCaller(t *testing.T) {
	t.Parallel()
	// 30 is the process asked about, 20 its parent and 10 its grandparent.
	chain := table{parents: map[int]int{30: 20, 20: 10, 10: 1}}
	after := noon.Add(time.Minute)
	cases := []struct {
		name    string
		table   table
		records func(t *testing.T, dir string)
		want    string
	}{
		{"the process's own record", chain, func(t *testing.T, dir string) {
			record(t, dir, 30, session(30, "own"), after)
			record(t, dir, 20, session(20, "parent"), after)
		}, "own"},
		{"the nearest ancestor's record", chain, func(t *testing.T, dir string) {
			record(t, dir, 20, session(20, "parent"), after)
			record(t, dir, 10, session(10, "grandparent"), after)
		}, "parent"},
		{"a record written as its process started", chain, func(t *testing.T, dir string) {
			record(t, dir, 20, session(20, "parent"), noon)
		}, "parent"},
		{"no session where no ancestor has a record", chain, func(t *testing.T, dir string) {
			record(t, dir, 40, session(40, "stranger"), after)
		}, ""},
		{"a record older than its process is another's and is skipped", chain, func(t *testing.T, dir string) {
			record(t, dir, 20, session(20, "dead"), noon.Add(-time.Second))
			record(t, dir, 10, session(10, "grandparent"), after)
		}, "grandparent"},
		{"a record naming another process is skipped", chain, func(t *testing.T, dir string) {
			record(t, dir, 20, session(99, "misfiled"), after)
		}, ""},
		{"a record with no session ID is skipped", chain, func(t *testing.T, dir string) {
			record(t, dir, 20, `{"pid": 20, "cwd": "/work"}`, after)
			record(t, dir, 10, session(10, "grandparent"), after)
		}, "grandparent"},
		{"a process the table does not have ends the search", table{parents: map[int]int{30: 20}}, func(t *testing.T, dir string) {
			record(t, dir, 20, session(20, "gone"), after)
		}, ""},
		{"a process that is its own parent ends the search", table{parents: map[int]int{30: 30}}, func(t *testing.T, dir string) {
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tc.records(t, dir)
			if got := Caller(dir, tc.table.process, 30); got != tc.want {
				t.Errorf("session %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	written := noon.Add(time.Hour)
	record(t, dir, 7, `{"pid": 7, "sessionId": "seven", "cwd": "/work/seven", "name": "Seven"}`, written)
	record(t, dir, 8, `not JSON`, written)
	record(t, dir, 9, `{"pid": 0, "sessionId": "nobody"}`, written)
	if err := os.WriteFile(filepath.Join(dir, "7.key"), []byte(`{"pid": 11, "sessionId": "key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := Records(dir)
	want := []Record{{PID: 7, SessionID: "seven", Cwd: "/work/seven", Name: "Seven", Written: written}}
	if !slices.EqualFunc(got, want, func(a, b Record) bool {
		return a.PID == b.PID && a.SessionID == b.SessionID && a.Cwd == b.Cwd && a.Name == b.Name && a.Written.Equal(b.Written)
	}) {
		t.Errorf("records %+v, want %+v", got, want)
	}
	if got := Records(filepath.Join(dir, "missing")); len(got) != 0 {
		t.Errorf("records %+v of a directory that is not there", got)
	}
}

func TestDir(t *testing.T) {
	t.Parallel()
	if got, want := Dir(env.New("/work", "HOME=/home/someone")), "/home/someone/.claude/sessions"; got != want {
		t.Errorf("records in %q, want %q, where Claude Code keeps them", got, want)
	}
	if got := Dir(env.New("/work")); got != "" {
		t.Errorf("records in %q with no home", got)
	}
}

// TestRunning reads a real child of this test from the system's own
// process table: this test binary, waiting on its standard input.
func TestRunning(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable() // os.Args[0] may be relative to the runner's directory
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	// The child's name holds what separates the fields the kernel prints
	// of a process on Linux, which gives the name among them.
	named := filepath.Join(home, "a) b (c")
	if err := os.Symlink(exe, named); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), named)
	cmd.Env = []string{"HOME=" + home, waitEnv + "=1"}
	cmd.Dir = home
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	pid := cmd.Process.Pid
	p, ok := Running(pid)
	if !ok {
		t.Fatalf("the running child %d was not found", pid)
	}
	if p.Parent != os.Getpid() {
		t.Errorf("the child's parent is %d, want this process, %d", p.Parent, os.Getpid())
	}
	// Linux gives a start to the second, rounded down.
	if p.Started.Before(before.Add(-time.Second)) || p.Started.After(after) {
		t.Errorf("the child started at %s, want between %s and %s", p.Started, before, after)
	}
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if p, ok := Running(pid); ok {
		t.Errorf("the exited and reaped child %d still runs: %+v", pid, p)
	}
}
