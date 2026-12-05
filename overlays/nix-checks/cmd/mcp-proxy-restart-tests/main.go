// Command mcp-proxy-restart-tests runs mcp-proxy-authorize's restart with
// a fake launchctl, since the real one would act on the operator's running
// agents, and checks that it loads the plist of an agent loaded in no
// domain and fails where that load fails:
//
//	mcp-proxy-restart-tests -restart RESTART -plist PLIST
//
// The fake is this program, run as launchctl through a symlink. Its
// kickstart fails as launchctl's does for a service loaded in no domain
// (113), and its bootstrap exits LAUNCHCTL_BOOTSTRAP_EXIT. PLIST is the
// plist the restart must load; the agent is in the gui domain.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	check.RunFake(map[string]func([]string) int{"launchctl": launchctl})
	restart := flag.String("restart", "", "mcp-proxy-authorize's restart program")
	plist := flag.String("plist", "", "the plist the restart must load")
	flag.Parse()
	if *restart == "" || *plist == "" {
		fmt.Fprintln(os.Stderr, "usage: mcp-proxy-restart-tests -restart RESTART -plist PLIST")
		os.Exit(2)
	}
	c := &check.Checker{}
	root := c.TempDir("", "mcp-proxy-restart-tests-")
	bin := filepath.Join(root, "bin")
	c.Must(os.Mkdir(bin, 0o755), "making the fake's directory")
	c.LinkFake(bin, "launchctl")
	calls := filepath.Join(root, "calls")
	env := append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LAUNCHCTL_CALLS="+calls)
	domain := "gui/" + strconv.Itoa(os.Getuid())

	cmd := check.Command("", *restart)
	cmd.Env = append(env, "LAUNCHCTL_BOOTSTRAP_EXIT=0")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		c.Fatalf("restart failed with bootstrap succeeding: %v", err)
	}
	expected := "kickstart -k " + domain + "/org.nix-community.home.mcp-proxy\nbootstrap " + domain + " " + *plist
	if actual := strings.TrimRight(c.ReadFile(calls), "\n"); actual != expected {
		c.Fatalf("unloaded agent: expected launchctl calls\n%s\ngot\n%s", expected, actual)
	}

	c.Must(os.Remove(calls), "removing the calls")
	cmd = check.Command("", *restart)
	cmd.Env = append(env, "LAUNCHCTL_BOOTSTRAP_EXIT=5")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err == nil {
		c.Fatalf("restart succeeded although bootstrap failed")
	}
	c.Exit("mcp-proxy restart checks passed")
}

// launchctl records its arguments in LAUNCHCTL_CALLS; its kickstart finds
// no service, and its bootstrap exits LAUNCHCTL_BOOTSTRAP_EXIT.
func launchctl(args []string) int {
	if !check.AppendLine(os.Getenv("LAUNCHCTL_CALLS"), strings.Join(args, " ")) {
		return 1
	}
	if len(args) == 0 {
		return 0
	}
	switch args[0] {
	case "kickstart":
		fmt.Fprintln(os.Stderr, "Could not find service")
		return 113
	case "bootstrap":
		status, err := strconv.Atoi(os.Getenv("LAUNCHCTL_BOOTSTRAP_EXIT"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "launchctl fake: LAUNCHCTL_BOOTSTRAP_EXIT:", err)
			return 1
		}
		return status
	}
	return 0
}
