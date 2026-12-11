package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// BenchmarkBaseline times the baseline hook on one Bash call from Claude
// Code's shell, in a repository's main checkout on branch topic, with git
// answered in-process: what it measures is the guard's own work, and
// git/op is how many git commands it starts, each a process in a real run.
func BenchmarkBaseline(b *testing.B) {
	top, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	common := filepath.Join(top, ".git")
	for _, d := range []string{"objects", "refs/heads", "info"} {
		if err := os.MkdirAll(filepath.Join(common, d), 0o755); err != nil {
			b.Fatal(err)
		}
	}
	for name, content := range map[string]string{"HEAD": "ref: refs/heads/topic\n",
		"refs/heads/topic": commitID + "\n", "refs/heads/main": commitID + "\n"} {
		if err := os.WriteFile(filepath.Join(common, name), []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	reply := func(stdout string, args ...string) gittest.Reply {
		return gittest.Reply{Args: append([]string{"-C", top}, args...), Stdout: stdout}
	}
	script := gittest.Script(b,
		reply(top+"\n", "rev-parse", "--show-toplevel"),
		reply(common+"\n"+common+"\n", "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"),
		reply("topic\n", "branch", "--show-current"),
		reply(commitID+"\n", "rev-parse", "--verify"),
		reply("", "diff"),
		gittest.Reply{Args: []string{"-C", top, "config"}, Code: 1},
	)
	for _, command := range []string{"git rebase main", "git status"} {
		event, err := json.Marshal(map[string]any{"session_id": "s", "tool_name": "Bash", "cwd": top,
			"tool_input": map[string]string{"command": command}})
		if err != nil {
			b.Fatal(err)
		}
		b.Run(strings.ReplaceAll(command, " ", "_"), func(b *testing.B) {
			calls := 0
			ctx := git.Fake(env.With(b.Context(), guardEnv()), func(dir string, vars []string, stdin []byte, args []string) ([]byte, string, int) {
				calls++
				return script(dir, vars, stdin, args)
			})
			var out bytes.Buffer
			for b.Loop() {
				out.Reset()
				mainIn(ctx, []string{"--baseline"}, bytes.NewReader(event), &out, io.Discard)
			}
			if strings.Contains(out.String(), `"deny"`) {
				b.Fatalf("%s: denied: %s", command, out.String())
			}
			b.ReportMetric(float64(calls)/float64(b.N), "git/op")
		})
	}
}
