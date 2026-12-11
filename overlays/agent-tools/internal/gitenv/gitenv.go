// Package gitenv holds the environment variables that decide which
// repository git acts on, and the means to clear them, and isolates a test
// binary from the user's configuration, the network and git itself.
package gitenv

import (
	"net"
	"os"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/env"
)

// Location is the environment that would point git somewhere other than the
// directory it runs in. git sets it for commands it starts (rebase --exec,
// hooks, aliases), so a process started that way inherits the caller's
// repository.
var Location = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
}

// NoConfig is the environment that keeps git from reading the user's and
// the system's configuration: the user's can name programs (filters,
// aliases, a signing command) and include files a sandbox denies, which
// stops every git command there.
var NoConfig = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

// handsConfig reports whether the variable name gives git configuration:
// GIT_CONFIG and every GIT_CONFIG_ one, `git -c`'s among them, which git
// hands down to the commands it starts; and GIT_TEMPLATE_DIR, whose hooks
// and config git init and clone copy into the repository they make.
func handsConfig(name string) bool {
	return name == "GIT_CONFIG" || name == "GIT_TEMPLATE_DIR" || strings.HasPrefix(name, "GIT_CONFIG_")
}

// WithoutConfig is Without(env) minus every variable that gives git
// configuration, plus NoConfig: the environment for git, or a program that
// runs it, that must read no configuration but the repository's own.
func WithoutConfig(env []string) []string {
	var out []string
	for _, kv := range Without(env) {
		if name, _, _ := strings.Cut(kv, "="); !handsConfig(name) {
			out = append(out, kv)
		}
	}
	return append(out, NoConfig...)
}

// WithNoConfig is e for git, and every program started in it, that must
// read no git configuration but the repository's own: without every
// variable that gives git configuration, and with NoConfig. Unlike
// WithoutConfig, it keeps Location.
func WithNoConfig(e env.Env) env.Env {
	var names []string
	for _, kv := range e.Environ() {
		if name, _, _ := strings.Cut(kv, "="); handsConfig(name) {
			names = append(names, name)
		}
	}
	return e.Without(names...).Set(NoConfig...)
}

// SetNoConfig makes this process's environment, and that of every program
// it starts, read no git configuration but the repository's own: it
// removes every variable that gives git configuration and sets NoConfig.
func SetNoConfig() {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); handsConfig(name) {
			os.Unsetenv(name)
		}
	}
	for _, kv := range NoConfig {
		name, value, _ := strings.Cut(kv, "=")
		os.Setenv(name, value)
	}
}

// Without is env, as os.Environ returns it, minus Location: the environment
// for a git command aimed at a directory of its own, or a program started in
// one, which must not act on the repository the caller's environment names.
func Without(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(Location, name) {
			out = append(out, kv)
		}
	}
	return out
}

// Clear removes Location from this process's environment.
func Clear() {
	for _, name := range Location {
		os.Unsetenv(name)
	}
}

// Isolate is for a test binary's TestMain: it clears Location, and, as
// SetNoConfig does, the configuration `git -c` passes down, the caller's
// template directory, and the user's and the system's configuration, which
// would sign commits with the hardware key. A test
// that wants its own global configuration sets GIT_CONFIG_GLOBAL itself.
//
// It also fails the network closed: HTTP and HTTPS requests from the
// binary and the programs it starts, git and gh included, go to a proxy
// of its own that drops every connection, so a request that escapes a
// test's local stand-ins fails instead of reaching the internet. Requests
// to localhost, such as an httptest server's, bypass it. Go reads the
// proxy variables once per process, so Isolate must run before the first
// request.
//
// It also bans git: a git the binary or its programs start through PATH
// fails, naming the command, so a test answers git through git.Fake
// (internal/git) instead. With GITENV_BANNED_CALLS set to an absolute path,
// each such git also appends its directory and command to that file, which
// the checks that run the tests require empty, since code under test may
// swallow the failure.
func Isolate() {
	Clear()
	SetNoConfig()
	refuseNetwork()
	banGit()
}

// refuseNetwork points the proxy variables at a listener that closes every
// connection it accepts, for the rest of the process.
func refuseNetwork() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("gitenv: no listener for the refusing proxy: " + err.Error())
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	proxy := "http://" + ln.Addr().String()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		os.Setenv(name, proxy)
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		os.Setenv(name, "localhost,127.0.0.1,::1")
	}
}
