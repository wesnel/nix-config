// Command lint-policy-tests checks agent-tools' lint policy with the
// golangci-lint on PATH, by linting fixture modules against it:
//
//	lint-policy-tests -config .golangci.yml
//
// Each case lints one fixture file and expects exactly the linters named
// to report it, golangci-lint exiting 1 where any does and 0 where none
// does. flake.nix's agent-tools-lint check runs it before linting
// agent-tools itself.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/nix-checks/internal/check"
)

// cognitive is a function of cognitive complexity branches.
func cognitive(branches int) string {
	var body strings.Builder
	for i := range branches {
		fmt.Fprintf(&body, "if x == %d { x++ }\n", i)
	}
	return "package fixture\nfunc Cognitive(x int) int {\n" + body.String() + "return x\n}\n"
}

// methods is an interface of count methods.
func methods(count int) string {
	var body strings.Builder
	for i := range count {
		fmt.Fprintf(&body, "Method%d()\n", i)
	}
	return "package fixture\ntype Service interface {\n" + body.String() + "}\n"
}

const insecureWrite = "package fixture\nimport \"os\"\n" +
	"func Write() error { return os.WriteFile(\"public\", nil, 0777) }\n"

func main() {
	configPath := flag.String("config", "", "the lint policy, .golangci.yml")
	flag.Parse()
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "usage: lint-policy-tests -config .golangci.yml")
		os.Exit(2)
	}
	c := &check.Checker{}
	config, err := filepath.Abs(*configPath)
	c.Must(err, "resolving the config")
	linter, err := exec.LookPath("golangci-lint")
	c.Must(err, "golangci-lint must be on PATH")
	root := c.TempDir("", "agent-tools-lint-")
	env := append(os.Environ(),
		"HOME="+filepath.Join(root, "home"),
		"GOCACHE="+filepath.Join(root, "go-cache"),
		"GOMODCACHE="+filepath.Join(root, "go-mod"),
		"GOLANGCI_LINT_CACHE="+filepath.Join(root, "lint-cache"),
		"GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	c.Must(os.Mkdir(filepath.Join(root, "home"), 0o755), "making the home")

	type issue struct {
		FromLinter string
		Text       string
	}
	// lint lints source as filename in a fixture module, and fails the
	// command where the linters reporting it are not expected, which none
	// may be. It returns the issues.
	lint := func(name, source string, expected []string, filename string) []issue {
		module, err := os.MkdirTemp(root, "fixture-")
		c.Must(err, "making a fixture module")
		c.WriteFile(filepath.Join(module, "go.mod"), "module example.com/fixture\n\ngo 1.25\n", 0o644)
		c.WriteFile(filepath.Join(module, "base.go"), "package fixture\n", 0o644)
		c.WriteFile(filepath.Join(module, filename), source, 0o644)
		report := filepath.Join(module, "issues.json")
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, linter, "run", "--config", config, "--output.json.path", report, "./...")
		cmd.Dir, cmd.Env = module, env
		out, err := cmd.CombinedOutput()
		want := 0
		if len(expected) > 0 {
			want = 1
		}
		if got := check.ExitCode(err); got != want {
			c.Errorf("%s: golangci-lint exited %d, not %d (%v):\n%s", name, got, want, err, out)
			return nil
		}
		data, err := os.ReadFile(report)
		if err != nil {
			c.Errorf("%s: no report: %v\n%s", name, err, out)
			return nil
		}
		// The report must have Issues, which may be null for none.
		var fields map[string]json.RawMessage
		var issues []issue
		err = json.Unmarshal(data, &fields)
		if raw, ok := fields["Issues"]; err == nil && !ok {
			err = fmt.Errorf("no Issues in %s", data)
		} else if err == nil {
			err = json.Unmarshal(raw, &issues)
		}
		if err != nil {
			c.Errorf("%s: reading the report: %v", name, err)
			return nil
		}
		linters := map[string]bool{}
		for _, i := range issues {
			linters[i.FromLinter] = true
		}
		got := slices.Sorted(maps.Keys(linters))
		slices.Sort(expected)
		if !slices.Equal(got, expected) {
			c.Errorf("%s: linters %v reported it, not %v:\n%s", name, got, expected, out)
		}
		return issues
	}

	lint("cognitive complexity 20", cognitive(20), nil, "fixture.go")
	if issues := lint("cognitive complexity 21", cognitive(21), []string{"gocognit"}, "fixture.go"); len(issues) > 0 &&
		!strings.Contains(issues[0].Text, "complexity 21") {
		c.Errorf("cognitive complexity 21: the issue %q does not name complexity 21", issues[0].Text)
	}
	lint("cognitive complexity of tests is exempt", cognitive(21), nil, "fixture_test.go")
	lint("interface of 10 methods", methods(10), nil, "fixture.go")
	lint("interface of 11 methods", methods(11), []string{"interfacebloat"}, "fixture.go")
	lint("test interfaces are checked", methods(11), []string{"interfacebloat"}, "fixture_test.go")
	lint("security is checked", insecureWrite, []string{"gosec"}, "fixture.go")
	lint("security test exemption is preserved", insecureWrite, nil, "fixture_test.go")
	lint("suppression needs a reason", "package fixture\nimport \"os\"\nfunc Write() error {\n"+
		"//nolint:gosec\nreturn os.WriteFile(\"public\", nil, 0777)\n}\n", []string{"nolintlint"}, "fixture.go")
	lint("suppression needs a linter", "package fixture\nimport \"os\"\nfunc Write() error {\n"+
		"//nolint // Fixture for a missing linter name.\nreturn os.WriteFile(\"public\", nil, 0777)\n}\n",
		[]string{"nolintlint"}, "fixture.go")
	c.Exit("lint policy: complexity, interface, security and suppression limits passed")
}
