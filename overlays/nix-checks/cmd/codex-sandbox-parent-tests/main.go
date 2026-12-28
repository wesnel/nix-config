// Command codex-sandbox-parent-tests checks the Linux codexSandboxParents
// activation in temporary homes: creation, dry runs, repeat runs, the notes
// repository's read-only directories, and preservation of existing Cargo
// state.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

// script runs the activation text as Home Manager does, with its warnEcho
// and a step after it, which prints nextStep.
const (
	nextStep = "the next activation step ran"
	script   = `warnEcho() { echo "$*" >&2; }; . "$1"; echo "` + nextStep + `"`
)

func main() {
	activation := flag.String("activation", "", "a file holding codexSandboxParents activation text")
	flag.Parse()
	if *activation == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-sandbox-parent-tests -activation FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
	parents := []string{".aws", ".var/app", ".local/share/fish"}
	for _, state := range []string{"absent", "directory", "symlink", "file"} {
		home := c.TempDir("", "codex-sandbox-parent-")
		cargo := filepath.Join(home, ".cargo")
		target := cargo
		if state == "symlink" {
			target = filepath.Join(home, "cargo-target")
			c.Must(os.Symlink(target, cargo), "linking Cargo directory")
		}
		if state == "directory" || state == "symlink" {
			c.Must(os.Mkdir(target, 0o750), "making existing Cargo directory")
			c.Must(os.Chmod(target, 0o750), "setting existing directory mode")
			c.WriteFile(filepath.Join(target, "credentials.toml"), "fixture", 0o600)
		}
		if state == "file" {
			c.WriteFile(cargo, "existing file", 0o600)
		}
		run := func(dry bool) *exec.Cmd {
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", script, "activate", *activation)
			cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
			if dry {
				cmd.Env = append(cmd.Env, "DRY_RUN=1")
			}
			return cmd
		}
		c.Run(run(true))
		for _, parent := range parents {
			if _, err := os.Lstat(filepath.Join(home, parent)); !os.IsNotExist(err) {
				c.Fatalf("dry run created deny parent %s: %v", parent, err)
			}
		}
		if _, err := os.Lstat(cargo); state == "absent" && !os.IsNotExist(err) {
			c.Fatalf("dry run created .cargo: %v", err)
		}
		for range 2 {
			if state == "file" {
				out, err := run(false).CombinedOutput()
				if check.ExitCode(err) <= 0 || c.ReadFile(cargo) != "existing file" {
					c.Fatalf("activation must reject and preserve a file at .cargo: %v %s", err, out)
				}
				continue
			}
			c.Run(run(false))
			for _, unexpected := range []string{"git/**", ".claude/worktrees/**", "run", "Library"} {
				if _, err := os.Lstat(filepath.Join(home, unexpected)); !os.IsNotExist(err) {
					c.Fatalf("activation created excluded deny parent %s: %v", unexpected, err)
				}
			}
			for _, parent := range parents {
				info, err := os.Stat(filepath.Join(home, parent))
				if err != nil || !info.IsDir() {
					c.Fatalf("activation did not provide deny parent %s: %v", parent, err)
				}
			}
			info, err := os.Stat(cargo)
			if err != nil || !info.IsDir() {
				c.Fatalf("activation did not provide a Cargo parent for %s: %v", state, err)
			}
			if state != "absent" {
				if info.Mode().Perm() != 0o750 || c.ReadFile(filepath.Join(cargo, "credentials.toml")) != "fixture" {
					c.Fatalf("activation changed existing %s Cargo state", state)
				}
			}
			if state == "symlink" {
				got, err := os.Readlink(cargo)
				if err != nil || got != target {
					c.Fatalf("activation replaced Cargo symlink: %q %v", got, err)
				}
			}
		}
		if state == "file" {
			continue
		}
		// A clone refuses a directory that already holds files, so
		// activation leaves the notes repository alone until it is there.
		notes := filepath.Join(home, "git/github.com/wesnel/notes")
		if _, err := os.Lstat(notes); !os.IsNotExist(err) {
			c.Fatalf("activation created the notes repository's directory before its clone: %v", err)
		}
		c.Must(os.MkdirAll(filepath.Join(notes, ".git"), 0o755), "making the notes repository")
		notesDirs := []string{"agents/plans", "digests", "brag"}
		c.Run(run(true))
		for _, dir := range notesDirs {
			if _, err := os.Lstat(filepath.Join(notes, dir)); !os.IsNotExist(err) {
				c.Fatalf("dry run created the read-only notes directory %s: %v", dir, err)
			}
		}
		for _, blocked := range notesDirs {
			path := filepath.Join(notes, blocked)
			c.Must(os.MkdirAll(filepath.Dir(path), 0o755), "making the parent of "+path)
			c.WriteFile(path, "existing file", 0o600)
			out, err := run(false).CombinedOutput()
			if err != nil || !strings.Contains(string(out), nextStep) {
				c.Fatalf("a file at %s stopped the activation: %v %s", blocked, err, out)
			}
			if !strings.Contains(string(out), "Codex's read-only directory "+path+" was not made.") {
				c.Fatalf("activation did not say it could not make %s: %s", blocked, out)
			}
			if c.ReadFile(path) != "existing file" {
				c.Fatalf("activation changed the file at %s", blocked)
			}
			for _, dir := range notesDirs {
				if info, err := os.Lstat(filepath.Join(notes, dir)); dir != blocked && (err != nil || !info.IsDir()) {
					c.Fatalf("with a file at %s, activation did not provide %s: %v", blocked, dir, err)
				}
			}
			for _, dir := range notesDirs {
				c.Must(os.RemoveAll(filepath.Join(notes, dir)), "removing "+dir)
			}
		}
		c.Run(run(false))
		for _, dir := range notesDirs {
			if info, err := os.Lstat(filepath.Join(notes, dir)); err != nil || !info.IsDir() {
				c.Fatalf("activation did not provide the read-only notes directory %s: %v", dir, err)
			}
		}
	}
	c.Exit("PASS: activation creates deny parents and the notes' read-only directories, and preserves Cargo state and dry runs")
}
