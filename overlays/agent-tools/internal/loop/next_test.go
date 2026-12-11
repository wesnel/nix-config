package loop

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git/gittest"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

// nextStep is the one step Next gives for branch in f's checkout.
func nextStep(t *testing.T, f *fakeOpen, branch string) NextStep {
	t.Helper()
	steps, err := Next(f.ctx(t), []string{branch})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 {
		t.Fatalf("steps: %v", steps)
	}
	return steps[0]
}

// signPass is the start of the sign-pass Next hands over: it names the
// worktree, so the operator may run it from any directory.
func signPass(c *checkout) string {
	return "git sign-pass -C " + shellQuote(c.dir)
}

// renameBranch renames branch from to, as `git branch -m FROM TO` does.
func renameBranch(c *checkout, from, to string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refs["refs/heads/"+to] = c.refs["refs/heads/"+from]
	delete(c.refs, "refs/heads/"+from)
	for _, key := range []string{"remote", "merge"} {
		if value, ok := c.config["branch."+from+"."+key]; ok {
			c.config["branch."+to+"."+key] = value
			delete(c.config, "branch."+from+"."+key)
		}
	}
	if c.branch == from {
		c.branch = to
	}
}

// renameRemote renames remote from to, as `git remote rename FROM TO` does.
func renameRemote(c *checkout, from, to string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remotes[to] = c.remotes[from]
	delete(c.remotes, from)
	for _, ref := range slices.Collect(maps.Keys(c.refs)) {
		if rest, ok := strings.CutPrefix(ref, "refs/remotes/"+from+"/"); ok {
			c.refs["refs/remotes/"+to+"/"+rest] = c.refs[ref]
			delete(c.refs, ref)
		}
	}
	for key, value := range c.config {
		if strings.HasPrefix(key, "branch.") && strings.HasSuffix(key, ".remote") && value == from {
			c.config[key] = to
		}
	}
}

// unpublished puts c on a new branch at id, one commit past main, which
// the push guard lets go public, with what git's object check says of id.
func unpublished(c *checkout, branch, id string) {
	c.set("push-guard.allowPublic", "o/r")
	c.switchTo(branch, id)
	c.reply(gittest.Reply{Args: []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"}, Stdout: id + " commit\n"})
}

// TestNext gives each state of a branch its one next step, from pushedBranch's
// checkout: feat, one unsigned commit past main, which GitHub has at its tip.
func TestNext(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"fetch", "push", "upstream"} {
		t.Run("quoted operands/"+state, func(t *testing.T) {
			t.Parallel()
			f := pushedBranch(t)
			c := f.repo
			branch, remote := "feat'`true`", "origin'`true`"
			renameRemote(c, "origin", remote)
			renameBranch(c, "feat", branch)
			tip := featID
			if state == "push" {
				tip = signedFeatID
			}
			c.ref("refs/heads/"+branch, tip)
			f.heads[branch], f.prs[branch] = tip, 7
			c.ref("refs/remotes/"+remote+"/"+branch, tip)
			c.set("branch."+branch+".remote", remote)
			c.set("branch."+branch+".merge", "refs/heads/"+branch)
			switch state {
			case "fetch":
				f.heads[branch] = startID
			case "push":
				c.ref("refs/heads/"+branch, signedLocalID)
			case "upstream":
				c.set("branch."+branch+".merge", "refs/heads/main")
			}
			step := nextStep(t, f, branch)
			command := ""
			if state == "push" {
				push, ok := step.(ToPush)
				if !ok {
					t.Fatalf("push state: %#v", step)
				}
				command = push.Command
			} else {
				blocked, ok := step.(Blocked)
				if !ok {
					t.Fatalf("blocked state: %#v", step)
				}
				start, end := strings.Index(blocked.Why, "`git "), strings.LastIndex(blocked.Why, "`, then")
				if start < 0 || end <= start {
					t.Fatalf("no recovery command: %s", blocked.Why)
				}
				command = blocked.Why[start+1 : end]
			}
			out, err := exec.CommandContext(t.Context(), "sh", "-c", "printf '%s\\n' "+command).CombinedOutput()
			if err != nil {
				t.Fatalf("cannot parse recovery command: %v: %s", err, out)
			}
			words := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if words[len(words)-1] != branch {
				t.Errorf("branch changed: %q", words)
			}
			if state == "fetch" && (len(words) != 4 || words[2] != remote) {
				t.Errorf("remote changed: %q", words)
			}
			if state == "upstream" && (len(words) != 4 || words[2] != "--set-upstream-to="+remote+"/"+branch) {
				t.Errorf("upstream changed: %q", words)
			}
		})
	}
	t.Run("not on GitHub: open it, signed or not", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		unpublished(f.repo, "fresh", freshID)
		step, ok := nextStep(t, f, "fresh").(ToOpen)
		if !ok || step.Kind != "open" || !strings.HasPrefix(step.Command, "agent-pr open --title") || !strings.HasSuffix(step.Command, " fresh") {
			t.Errorf("fresh: %+v", step)
		}
	})

	t.Run("on GitHub with no pull request: open it", func(t *testing.T) {
		t.Parallel()
		f := pushedOperatorBranch(t)
		if step, ok := nextStep(t, f, "feat").(ToOpen); !ok || !strings.HasSuffix(step.Command, " feat") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("unsigned on GitHub with no pull request: signing authority blocks opening", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		operatorProfile(t, f)
		step, ok := nextStep(t, f, "feat").(Blocked)
		if !ok || !strings.Contains(step.Why, "no signature") {
			t.Errorf("unsigned published branch: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("a pull request with unsigned commits: the operator signs and pushes", func(t *testing.T) {
		f := pushedBranch(t)
		f.prs["feat"] = 7
		step, ok := nextStep(t, f, "feat").(ToSign)
		if !ok || step.Command != signPass(f.repo)+" --push --notify ID feat" || step.Notify != "agent-plan sign-id --branch feat" || step.PR != 7 {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("a pull request at the signed tip: nothing", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", signedFeatID)
		published(f, "feat")
		if step, ok := nextStep(t, f, "feat").(Done); !ok || step.PR != 7 || step.Kind != "complete" || !strings.Contains(step.text(), "publication complete") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("GitHub behind the signed tip: the operator pushes", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", signedFeatID)
		published(f, "feat")
		f.repo.ref("refs/heads/feat", signedMoreID)
		if step, ok := nextStep(t, f, "feat").(ToPush); !ok || step.Command != signPass(f.repo)+" --push --notify ID feat" {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("rewritten signed tip is blocked even with the same tree", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", signedFeatID)
		if _, ok := nextStep(t, f, "feat").(Blocked); !ok {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("unsigned local history cannot replace remote commits", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", remoteWorkID)
		published(f, "feat")
		f.repo.ref("refs/heads/feat", featID)
		if step := nextStep(t, f, "feat"); step == nil {
			t.Fatal("no next state")
		} else if _, ok := step.(Blocked); !ok {
			t.Fatalf("remote-ahead history must be blocked: %#v", step)
		}
	})

	t.Run("empty local range cannot hide remote commits", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.repo.ref("refs/heads/feat", startID)
		if step := nextStep(t, f, "feat"); step == nil {
			t.Fatal("no next state")
		} else if _, ok := step.(Blocked); !ok {
			t.Fatalf("remote-ahead empty local range must be blocked: %#v", step)
		}
	})

	t.Run("branch arguments survive shell parsing", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		branch := "feat'`true`"
		renameBranch(f.repo, "feat", branch)
		published(f, branch)
		f.prs[branch] = 7
		step, ok := nextStep(t, f, branch).(ToSign)
		if !ok {
			t.Fatalf("next state: %#v", nextStep(t, f, branch))
		}
		for name, command := range map[string]string{"command": step.Command, "notify": step.Notify} {
			out, err := exec.CommandContext(t.Context(), "sh", "-c", "printf '%s\\n' "+command).CombinedOutput()
			if err != nil {
				t.Errorf("%s cannot be parsed: %v: %s", name, err, out)
				continue
			}
			words := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if words[len(words)-1] != branch {
				t.Errorf("%s changed branch argument: %q", name, words)
			}
		}
	})

	t.Run("an unpublished quoted branch has one literal open argument", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		branch := "fresh'`true`"
		unpublished(f.repo, branch, quotedID)
		step, ok := nextStep(t, f, branch).(ToOpen)
		if !ok {
			t.Fatalf("next state: %#v", nextStep(t, f, branch))
		}
		out, err := exec.CommandContext(t.Context(), "sh", "-c", "printf '%s\\n' "+step.Command).CombinedOutput()
		if err != nil {
			t.Fatalf("open command cannot be parsed: %v: %s", err, out)
		}
		words := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if words[len(words)-1] != branch {
			t.Errorf("open command changed branch: %q", words)
		}
	})

	t.Run("GitHub moved since the last fetch: fetch first", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"] = 7
		f.heads["feat"] = startID
		if step, ok := nextStep(t, f, "feat").(Blocked); !ok || !strings.Contains(step.Why, "git fetch origin feat") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("no commits of its own: nothing", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.repo.ref("refs/heads/empty", startID)
		if step, ok := nextStep(t, f, "empty").(Done); !ok || step.Kind != "complete" {
			t.Errorf("empty: %#v", nextStep(t, f, "empty"))
		}
	})

	t.Run("another user's pull request: blocked", func(t *testing.T) {
		t.Parallel()
		f := pushedBranch(t)
		f.prs["feat"], f.authors = 7, map[string]string{"feat": "someone-else"}
		if step, ok := nextStep(t, f, "feat").(Blocked); !ok || !strings.Contains(step.Why, "#7 is not a same-repository pull request by me") {
			t.Errorf("feat: %#v", nextStep(t, f, "feat"))
		}
	})

	t.Run("the current branch by default, and the text", func(t *testing.T) {
		f := pushedBranch(t)
		f.prs["feat"] = 7
		steps, err := Next(f.ctx(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		text := FormatNext(steps)
		if !strings.HasPrefix(text, "feat: sign:") || !strings.Contains(text, "\n  agent-plan sign-id --branch feat\n") ||
			!strings.Contains(text, "\n  "+signPass(f.repo)+" --push --notify ID feat\n") {
			t.Errorf("text:\n%s", text)
		}
		data, err := json.Marshal(steps)
		if err != nil {
			t.Fatal(err)
		}
		var decoded []map[string]any
		json.Unmarshal(data, &decoded)
		if len(decoded) != 1 || decoded[0]["kind"] != "sign" || decoded[0]["notify"] != "agent-plan sign-id --branch feat" {
			t.Errorf("JSON: %s", data)
		}
	})
}

// Next only reads, so the guard runs it as a read: with its config and state
// homes and the repository's git directory read-only, it still checks the
// operator's signatures, and leaves every file in them as it was.
func TestNextWritesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// pr is the branch's pull request, 0 for none; ahead is whether the
		// branch has a signed commit GitHub lacks.
		pr    int
		ahead bool
		kind  string
	}{
		{"on GitHub with no pull request: open it", 0, false, "open"},
		{"GitHub behind the signed tip: push it", 7, true, "push"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := pushedOperatorBranch(t)
			if c.pr != 0 {
				f.prs["feat"] = c.pr
			}
			if c.ahead {
				f.repo.ref("refs/heads/feat", signedMoreID)
			}
			// The git directory is not .git, which a sandbox may keep the
			// test from making.
			f.repo.gitDir = filepath.Join(f.repo.dir, "git")
			if err := os.MkdirAll(filepath.Join(f.repo.gitDir, "objects"), 0o700); err != nil {
				t.Fatal(err)
			}
			dirs := []string{hostpaths.BakedConfigHome(f.e), hostpaths.BakedStateHome(f.e), f.e.Get("XDG_STATE_HOME"), f.repo.gitDir}
			before := files(t, dirs...)
			readOnly(t, dirs...)
			step := nextStep(t, f, "feat")
			data, _ := json.Marshal(step)
			var got struct{ Kind string }
			json.Unmarshal(data, &got)
			if got.Kind != c.kind {
				t.Errorf("step %#v, want %s", step, c.kind)
			}
			if after := files(t, dirs...); !maps.Equal(before, after) {
				t.Errorf("next wrote files:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// files is each file and directory under dirs, with its size and time of
// change.
func files(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			all[path] = fmt.Sprintf("%d %s", info.Size(), info.ModTime())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// readOnly takes write permission from every directory under dirs until the
// test ends.
func readOnly(t *testing.T, dirs ...string) {
	t.Helper()
	var changed []string
	for _, d := range dirs {
		filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				changed = append(changed, path)
			}
			return nil
		})
	}
	for _, d := range changed {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, d := range changed {
			os.Chmod(d, 0o700)
		}
	})
}
