// Command fetch-urls-tests checks the Git includes Home Manager generates:
// each of the operator's repositories fetches over HTTPS, pushes to both
// SSH destinations, resets the GitHub credential helper and maps its sign
// pass mirror, from the checkout and from a linked worktree; an unrelated
// repository gets none of it.
//
//	fetch-urls-tests -includes JSON -helper HELPER -operator-home DIR
//
// JSON holds the conditional includes, each {"condition", "path"}; HELPER
// is the global GitHub credential helper; DIR is the operator's home, under
// which the mirror mapping names each repository's common directory. It
// needs git on PATH.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	includesPath := flag.String("includes", "", "a JSON file of the conditional includes, each {condition, path}")
	helper := flag.String("helper", "", "the global GitHub credential helper")
	operatorHome := flag.String("operator-home", "", "the operator's home directory")
	flag.Parse()
	// HELPER may be "", which resets the helper.
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if *includesPath == "" || !set["helper"] || *operatorHome == "" {
		fmt.Fprintln(os.Stderr, "usage: fetch-urls-tests -includes JSON -helper HELPER -operator-home DIR")
		os.Exit(2)
	}
	c := &check.Checker{}
	root := c.TempDir("", "fetch-urls-tests-")
	home := filepath.Join(root, "home")
	global := filepath.Join(root, "global")
	for name, value := range map[string]string{
		"HOME":              home,
		"GIT_CONFIG_SYSTEM": "/dev/null",
		"GIT_CONFIG_GLOBAL": global,
	} {
		c.Must(os.Setenv(name, value), "setting "+name)
	}
	c.Must(os.MkdirAll(filepath.Join(home, "git/github.com/wesnel"), 0o755), "making the repositories' directory")

	var includes []struct {
		Condition string `json:"condition"`
		Path      string `json:"path"`
	}
	c.Must(json.Unmarshal([]byte(c.ReadFile(*includesPath)), &includes), "reading the includes")
	for _, inc := range includes {
		if info, err := os.Stat(inc.Path); err != nil || !info.Mode().IsRegular() {
			c.Fatalf("generated include is missing: %s", inc.Path)
		}
		git(c, "config", "--file", global, "includeIf."+inc.Condition+".path", inc.Path)
	}
	git(c, "config", "--file", global, "credential.https://github.com.helper", *helper)

	for _, repo := range []string{"nix-config", "emacs-config"} {
		checkRepository(c, root, home, global, *operatorHome, repo)
	}
	checkUnrelated(c, home)
	c.Exit("fetch and push URL checks passed")
}

func git(c *check.Checker, args ...string) string {
	return c.Run(exec.Command("git", args...))
}

func checkRepository(c *check.Checker, root, home, global, operatorHome, repo string) {
	dir := filepath.Join(home, "git/github.com/wesnel", repo)
	git(c, "init", "-q", dir)
	git(c, "-C", dir, "config", "remote.origin.url", "git@github.com:wesnel/"+repo+".git")
	if actual, expected := git(c, "-C", dir, "remote", "get-url", "origin"), "https://github.com/wesnel/"+repo+".git"; actual != expected {
		c.Fatalf("%s fetch: expected %s; got %s", repo, expected, actual)
	}
	actual := git(c, "-C", dir, "remote", "get-url", "--push", "--all", "origin")
	if expected := "ssh://git@github.com/wesnel/" + repo + ".git\ngit@git.sr.ht:~wgn/" + repo; actual != expected {
		c.Fatalf("%s push destinations differ: %s", repo, actual)
	}
	out, err := exec.Command("git", "-C", dir, "config", "--get", "credential.https://github.com.helper").Output()
	if err != nil {
		c.Fatalf("%s GitHub credential helper reset is missing", repo)
	}
	if value := strings.TrimRight(string(out), "\n"); value != "" {
		c.Fatalf("%s GitHub credential helper reset is not empty: %q", repo, value)
	}
	worktree := filepath.Join(root, repo+"-worktree")
	for _, checkout := range []string{dir, worktree} {
		if checkout == worktree {
			git(c, "-C", dir, "-c", "commit.gpgsign=false", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-q", "--allow-empty", "-m", "initial")
			git(c, "-C", dir, "worktree", "add", "-q", "--detach", checkout)
		}
		// A key git does not find is "", which no expected value is.
		mirror := func(key string) string {
			out, _ := exec.Command("git", "-C", checkout, "config", "--file", global, "--includes", "--get-all", "signpass.mirror."+key).Output()
			return strings.TrimRight(string(out), "\n")
		}
		if got := mirror("github"); got != "wesnel/"+repo {
			c.Fatalf("%s mirror mapping missing or incorrect in %s: github is %q", repo, checkout, got)
		}
		if got, want := mirror("destination"), "git@git.sr.ht:~wgn/"+repo; got != want {
			c.Fatalf("%s mirror destination in %s: expected %s; got %q", repo, checkout, want, got)
		}
		if got, want := mirror("commonDir"), operatorHome+"/git/github.com/wesnel/"+repo+"/.git"; got != want {
			c.Fatalf("%s mirror common directory in %s: expected %s; got %q", repo, checkout, want, got)
		}
	}
}

// checkUnrelated: a repository of the operator's that is neither gets no
// mirror mapping and keeps its fetch URL.
func checkUnrelated(c *check.Checker, home string) {
	dir := filepath.Join(home, "git/github.com/wesnel/unrelated")
	git(c, "init", "-q", dir)
	git(c, "-C", dir, "config", "remote.origin.url", "git@github.com:wesnel/unrelated.git")
	out, err := exec.Command("git", "--no-pager", "-C", dir, "config", "--get-regexp", `^signpass\.mirror\.`).Output()
	switch status := check.ExitCode(err); status {
	case 0:
		c.Fatalf("unrelated repository unexpectedly authorizes upstream mirror history: %s", out)
	case 1:
	default:
		c.Fatalf("git config --get-regexp in the unrelated repository exited %d: %v", status, err)
	}
	if got := git(c, "-C", dir, "remote", "get-url", "origin"); got != "git@github.com:wesnel/unrelated.git" {
		c.Fatalf("unrelated repository fetch URL was rewritten: %s", got)
	}
}
