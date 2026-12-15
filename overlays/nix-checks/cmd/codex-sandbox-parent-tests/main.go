// Command codex-sandbox-parent-tests checks the Linux codexSandboxParents
// activation in temporary homes: creation, dry runs, repeat runs and
// preservation of existing Cargo directories, symlinks and contents.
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
	c.Exit("PASS: Cargo parent activation preserves existing state and dry runs")
}
