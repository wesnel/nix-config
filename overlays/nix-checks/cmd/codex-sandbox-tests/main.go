// Command codex-sandbox-tests checks the generated Codex permissions with
// native Codex on macOS, outside a sandbox: in Codex's own Seatbelt
// sandbox, the generated SOPS denies let a command read the rendered Git
// identity and deny it every other secret, through the secrets directory
// and its sops-nix alias.
//
// From the repository root, generate the policy and run the fixture with
// the installed Codex on PATH:
//
//	nix eval --json .#darwinConfigurations.ngrok.config.home-manager.users.wgn.wgn.home.codex.sandbox > /private/tmp/codex-sandbox.json
//	nix shell .#nix-checks --command codex-sandbox-tests -policy /private/tmp/codex-sandbox.json
//
// The fixture reads only its temporary files. Run it again after a Codex
// upgrade; the Nix regex assertions cannot detect differences in Seatbelt
// matching.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/wesnel/nix-checks/internal/check"
)

// source is where the generated denies place the SOPS secrets directory.
const source = "/private/var/folders/"

func main() {
	check.RunFake(map[string]func([]string) int{"read-probe": readProbe})
	policy := flag.String("policy", "", "a JSON file of wgn.home.codex.sandbox")
	flag.Parse()
	if *policy == "" {
		fmt.Fprintln(os.Stderr, "usage: codex-sandbox-tests -policy JSON")
		os.Exit(2)
	}
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "Run this native Seatbelt check on macOS.")
		os.Exit(1)
	}
	codex, err := exec.LookPath("codex")
	if err != nil {
		fmt.Fprintln(os.Stderr, "Install Codex before running this check.")
		os.Exit(1)
	}
	c := &check.Checker{}
	var config struct {
		Permissions        map[string]map[string]any `json:"permissions"`
		DefaultPermissions string                    `json:"default_permissions"`
	}
	c.Must(json.Unmarshal([]byte(c.ReadFile(*policy)), &config), "reading the policy")
	profile := config.Permissions[config.DefaultPermissions]
	if profile == nil {
		c.Fatalf("the policy has no default permissions profile %q", config.DefaultPermissions)
	}
	profile["network"] = map[string]any{"enabled": false}
	filesystem, _ := profile["filesystem"].(map[string]any)
	patterns := map[string]any{}
	for path, access := range filesystem {
		if strings.HasPrefix(path, source) && strings.Contains(path, "/T/secrets.d/") {
			patterns[path] = access
		}
	}
	if len(patterns) == 0 {
		c.Fatalf("Missing generated SOPS denies")
	}
	for path, access := range patterns {
		if access != "deny" {
			c.Fatalf("Missing generated SOPS denies: %s is %v, not deny", path, access)
		}
	}

	root := c.TempDir("/private/tmp", "codex-sandbox-test-")
	cases := fixtures(c, root)
	childHome := filepath.Join(root, "codex")
	c.Must(os.Mkdir(childHome, 0o755), "making the child's CODEX_HOME")
	probe := c.LinkFake(root, "read-probe")
	env := append(os.Environ(), "CODEX_HOME="+childHome, "TMPDIR="+root)

	run := func() []bool {
		args := []string{"sandbox", "-C", root, "-P", "fixture", "-c", "permissions.fixture=" + toml(profile), "--", probe}
		for _, tc := range cases {
			args = append(args, tc.path)
		}
		cmd := exec.Command(codex, args...)
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			c.Fatalf("Codex sandbox failed before checking reads (exit %d):\n%s", check.ExitCode(err), stderr.String())
		}
		var readable []bool
		c.Must(json.Unmarshal(stdout.Bytes(), &readable), "reading the probe's output "+stdout.String())
		if len(readable) != len(cases) {
			c.Fatalf("the probe reported %d paths, not %d", len(readable), len(cases))
		}
		return readable
	}

	if baseline := run(); slices.Contains(baseline, false) {
		c.Fatalf("Baseline cannot read fixture files: %v", baseline)
	}
	for _, path := range slices.Sorted(maps.Keys(patterns)) {
		filesystem[strings.Replace(path, source, filepath.Join(root, "folders")+"/", 1)] = patterns[path]
	}
	for i, readable := range run() {
		if readable != cases[i].readable {
			rel, _ := filepath.Rel(root, cases[i].path)
			c.Errorf("%s: expected readable=%v, got %v", rel, cases[i].readable, readable)
		}
	}
	c.Exit("PASS: generated SOPS rules allow Git identity and deny fixture secrets")
}

type readCase struct {
	path     string
	readable bool
}

// fixtures writes the secrets a command may or may not read under root,
// and returns each with whether it may.
func fixtures(c *check.Checker, root string) []readCase {
	secrets := filepath.Join(root, "folders/a/b/T/secrets.d")
	var cases []readCase
	for _, g := range []struct {
		generation string
		readable   bool
	}{
		{"1", true}, {"111", true}, {"9876543210", true},
		{strings.Repeat("1", 20), true}, {strings.Repeat("1", 21), false}, {strings.Repeat("1", 30), false},
		{"x1", false}, {"12x3", false}, {strings.Repeat("1", 19) + "x", false},
		{"latest", false},
	} {
		cases = append(cases, readCase{filepath.Join(secrets, g.generation, "rendered/git.inc"), g.readable})
	}
	for _, name := range []string{
		"age-keys.txt", "111/notes-deploy-key", "111/rendered/ssh.inc",
		"111/rendered/git.inc.bak", "111/rendered/git.in", "111/renderedx/git.inc",
	} {
		cases = append(cases, readCase{filepath.Join(secrets, name), false})
	}
	for _, tc := range cases {
		c.Must(os.MkdirAll(filepath.Dir(tc.path), 0o755), "making "+filepath.Dir(tc.path))
		c.WriteFile(tc.path, "sandbox fixture\n", 0o644)
	}
	alias := filepath.Join(root, "config/sops-nix/secrets")
	c.Must(os.MkdirAll(filepath.Dir(alias), 0o755), "making the alias's directory")
	c.Must(os.Symlink(filepath.Join(secrets, "111"), alias), "linking the alias")
	return append(cases,
		readCase{filepath.Join(alias, "rendered/git.inc"), true},
		readCase{filepath.Join(alias, "rendered/ssh.inc"), false},
		readCase{filepath.Join(alias, "notes-deploy-key"), false},
	)
}

// readProbe runs in Codex's sandbox: it prints, as a JSON list, whether it
// could read a byte of each path, and fails on any error but a denial.
func readProbe(paths []string) int {
	result := []bool{}
	for _, path := range paths {
		f, err := os.Open(path)
		if err == nil {
			_, err = f.Read(make([]byte, 1))
			f.Close()
		}
		switch {
		case err == nil:
			result = append(result, true)
		case errors.Is(err, fs.ErrPermission):
			result = append(result, false)
		default:
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	out, _ := json.Marshal(result)
	fmt.Println(string(out))
	return 0
}

// toml writes value as a TOML value for codex's -c: a map as an inline
// table, anything else as JSON, which TOML reads alike for strings,
// numbers, booleans and lists of them.
func toml(value any) string {
	if m, ok := value.(map[string]any); ok {
		var fields []string
		for _, k := range slices.Sorted(maps.Keys(m)) {
			fields = append(fields, jsonText(k)+"="+toml(m[k]))
		}
		return "{" + strings.Join(fields, ",") + "}"
	}
	return jsonText(value)
}

func jsonText(value any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
