// Command codex-sandbox-parent-tests checks the Linux codexSandboxParents
// activation in temporary homes: creation, dry runs, repeat runs and
// browser-profile parents, and preservation of existing Cargo state.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	activation := flag.String("activation", "", "a file holding codexSandboxParents activation text")
	flag.Parse()
	if *activation == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-sandbox-parent-tests -activation FILE")
		os.Exit(2)
	}
	c := &check.Checker{}
	parents := []string{".aws", ".var/app", "Library/Application Support", "Library/Containers", "Library/Group Containers", ".local/share/fish"}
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
			cmd := exec.Command("bash", "-e", *activation)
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
			for _, unexpected := range []string{"git/**", ".claude/worktrees/**", "run"} {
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
	}
	c.Exit("PASS: deny-parent activation creates browser parents and preserves Cargo state and dry runs")
}
