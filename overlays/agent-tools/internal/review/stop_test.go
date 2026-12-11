package review

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// forkingCodex stands in for `codex`: its sandbox prints $FAKE_HEAD, as the
// confined `git rev-parse --verify HEAD` would, and its exec records its
// process group, then starts children without pause, sending the cue to
// stop the run among them.
const forkingCodex = `#!/bin/sh
case "$1" in
  sandbox) echo "$FAKE_HEAD" ;;
  exec)
    cat > /dev/null
    echo $$ > "$FAKE_CODEX_LOG/group"
    i=0
    while [ $i -lt 300 ]; do
      sleep 30 > /dev/null 2>&1 &
      i=$((i+1))
      if [ $i = 20 ]; then echo > "$FAKE_CODEX_LOG/started"; fi
    done
    wait ;;
  *) echo "fake codex: unexpected $*" >&2; exit 64 ;;
esac
`

// A Codex run stopped while Codex forks leaves none of Codex's process
// group behind: a child forked as the kill lands is killed too.
func TestCodexStoppedWhileForking(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(forkingCodex), 0o755); err != nil { //nolint:gosec // the test's own codex
		t.Fatal(err)
	}
	f.setenv("PATH", bin+string(os.PathListSeparator)+f.env.Get("PATH"))
	f.setenv("FAKE_HEAD", grownID)
	started := filepath.Join(f.log, "started")
	if err := syscall.Mkfifo(started, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx(t))
	t.Cleanup(cancel)
	go func() {
		if r, err := os.Open(started); err == nil {
			bufio.NewReader(r).ReadString('\n')
			r.Close()
		}
		cancel()
	}()

	// The checkout's git is answered as git answers in a worktree of
	// setUp's repository.
	work := t.TempDir()
	checkout, common := filepath.Join(work, "checkout"), filepath.Join(work, "r.git")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{
		"rev-parse --verify HEAD":                           grownID,
		"rev-parse --path-format=absolute --git-dir":        filepath.Join(common, "worktrees", "checkout"),
		"rev-parse --path-format=absolute --git-common-dir": common,
	}
	run := func(args ...string) (string, error) {
		if out, ok := answers[strings.Join(args, " ")]; ok {
			return out, nil
		}
		t.Errorf("git %q has no answer", args)
		return "", errors.New("no answer")
	}
	_, err := CodexRun(ctx, Codex{Checkout: checkout, Prompt: "Review the change.", Schema: []byte(`{"type": "object"}`),
		Timeout: time.Minute, Log: io.Discard, Git: run})
	if err == nil || !strings.Contains(err.Error(), "codex stopped") {
		t.Fatalf("the run ended with %v, want it stopped", err)
	}
	data, _ := os.ReadFile(filepath.Join(f.log, "group"))
	pgid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("Codex recorded no process group: %q", data)
	}
	// Whatever survives is this test's to stop.
	t.Cleanup(func() { syscall.Kill(-pgid, syscall.SIGKILL) })
	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		left, _ := exec.Command("ps", "-o", "pid,stat,command", "-g", strconv.Itoa(pgid)).CombinedOutput()
		t.Errorf("Codex's process group %d outlived the run (%v):\n%s", pgid, err, left)
	}
}
