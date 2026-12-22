// Command devbox-ssh-proxy-tests runs the ngrok Mac's devbox ssh
// ProxyCommand with a fake aws and a fake ngrok proxy, since the real ones
// reach AWS and wake a real devbox, and checks that it finds the instance by
// its Name and Owner tags, logs in to AWS SSO once when the session has
// expired, refuses a second connection while one is open, ends a tunnel whose
// ssh is gone, and hands the proxy the instance ID with nothing written to
// the ssh stream before it:
//
//	devbox-ssh-proxy-tests -proxy PROXY -config CONFIG
//
// CONFIG is the AWS config file PROXY must name in AWS_CONFIG_FILE. The fakes
// are this program, run through symlinks: aws as NGROK_DEVBOX_PROXY_AWS
// names it, which the wrapper and ngrok's proxy both read, and the proxy as
// ~/.local/bin/ngrok-devbox-ssh-proxy under a HOME of each case's own.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wesnel/nix-checks/internal/check"
)

const (
	name   = "devbox-test"
	region = "us-west-2"
	owner  = "someone@example.com"
	port   = "22"
	// What the fake proxy writes to stdout, the ssh stream; the wrapper's
	// stdout must hold this and nothing else.
	stream = "PROXY-STREAM"
)

func main() {
	check.RunFake(map[string]func([]string) int{
		"aws":                    aws,
		"ngrok-devbox-ssh-proxy": proxy,
	})
	wrapper := flag.String("proxy", "", "the devbox ssh ProxyCommand")
	config := flag.String("config", "", "the AWS config file the wrapper must name")
	flag.Parse()
	if *wrapper == "" || *config == "" {
		fmt.Fprintln(os.Stderr, "usage: devbox-ssh-proxy-tests -proxy PROXY -config CONFIG")
		os.Exit(2)
	}
	c := &check.Checker{}
	root := c.TempDir("", "devbox-ssh-proxy-tests-")
	bin := filepath.Join(root, "bin")
	c.Must(os.Mkdir(bin, 0o755), "making the fakes' directory")
	fakeAWS := c.LinkFake(bin, "aws")

	lookup := "ec2 describe-instances" +
		" --filters Name=tag:Name,Values=" + name +
		" Name=tag:Owner,Values=" + owner +
		" Name=instance-state-name,Values=pending,running,stopping,stopped" +
		" --query Reservations[].Instances[].InstanceId --output text"
	profile := "AWS_PROFILE=ngrok-devbox-user AWS_REGION=" + region + " AWS_CONFIG_FILE=" + *config + " "
	login := "sso login --profile ngrok-noop-session-creator --use-device-code"

	t := &cases{c: c, root: root, bin: bin, aws: fakeAWS, wrapper: *wrapper,
		sockets: c.TempDir("/tmp", "devbox-ssh-proxy-")}

	// One match: the proxy gets the devbox's name, the instance ID and the
	// port, with the devbox profile in place of the one ssh's environment
	// had, as the ngrok devenv exports one for another account.
	r := t.run("one-match", "i-0123", true, true)
	if r.err != nil {
		c.Errorf("one match: the wrapper failed: %v\n%s", r.err, r.stderr)
	}
	t.expectCalls("one match", r, profile+"sts get-caller-identity\n"+profile+lookup)
	expectedProxy := name + " i-0123 " + port + "\nAWS_REGION=" + region + " AWS_PROFILE=ngrok-devbox-user AWS_CONFIG_FILE=" + *config
	if r.proxyCalls != expectedProxy {
		c.Errorf("one match: expected the proxy run as\n%s\ngot\n%s", expectedProxy, r.proxyCalls)
	}
	if r.stdout != stream {
		c.Errorf("one match: expected stdout %q, the proxy's alone, got %q", stream, r.stdout)
	}

	// No match and two matches refuse without running the proxy.
	for _, tc := range []struct{ name, ids string }{
		{"no match", ""},
		{"two matches", "i-0123\ti-0456"},
	} {
		r := t.run(strings.ReplaceAll(tc.name, " ", "-"), tc.ids, true, true)
		if r.err == nil {
			c.Errorf("%s: the wrapper succeeded", tc.name)
		}
		t.expectCalls(tc.name, r, profile+"sts get-caller-identity\n"+profile+lookup)
		if r.proxyCalls != "" {
			c.Errorf("%s: the proxy ran:\n%s", tc.name, r.proxyCalls)
		}
		if !strings.Contains(r.stderr, "nd devbox list") {
			c.Errorf("%s: expected stderr to name nd devbox list, got\n%s", tc.name, r.stderr)
		}
	}

	// An expired session logs in once, with the proxy's login profile, then
	// looks up, which fails itself where the login left no session; the
	// login's own output stays off the ssh stream, and its lock is gone
	// afterwards.
	r = t.run("expired", "i-0123", false, true)
	if r.err != nil {
		c.Errorf("expired session: the wrapper failed: %v\n%s", r.err, r.stderr)
	}
	t.expectLogin("expired session", r, 1, profile+login, profile+lookup)
	if r.stdout != stream {
		c.Errorf("expired session: expected stdout %q, the proxy's alone, got %q", stream, r.stdout)
	}
	if _, err := os.Stat(r.loginLock); !os.IsNotExist(err) {
		c.Errorf("expired session: the login lock %s is left behind (%v)", r.loginLock, err)
	}

	// A login lock left by a process that has exited is taken over, so a
	// killed connection does not block the next one's login.
	r = t.prepare("stale-lock", "i-0123", false, true)
	exited := exec.Command("true")
	c.Must(exited.Run(), "running a process that exits")
	c.Must(os.MkdirAll(r.loginLock, 0o700), "making the stale login lock")
	c.WriteFile(filepath.Join(r.loginLock, "pid"), strconv.Itoa(exited.Process.Pid)+"\n", 0o600)
	t.exec(r)
	if r.err != nil {
		c.Errorf("stale lock: the wrapper failed: %v\n%s", r.err, r.stderr)
	}
	t.expectLogin("stale lock", r, 1, profile+login, profile+lookup)

	// A session another connection's login made after this one found it
	// expired, but before this one took the lock, is used without a
	// second device code.
	r = t.prepare("login-lands", "i-0123", false, true)
	r.env = append(r.env, "AWS_FAKE_OTHER_LOGIN=1")
	t.exec(r)
	if r.err != nil {
		c.Errorf("another login lands: the wrapper failed: %v\n%s", r.err, r.stderr)
	}
	t.expectLogin("another login lands", r, 0, profile+login, profile+lookup)

	// A failed login fails the connection, removes the lock and looks
	// nothing up.
	r = t.prepare("login-fails", "i-0123", false, true)
	r.env = append(r.env, "AWS_FAKE_LOGIN_EXIT=1")
	t.exec(r)
	if r.err == nil {
		c.Errorf("failed login: the wrapper succeeded")
	}
	t.expectLogin("failed login", r, 1, profile+login, profile+login)
	if _, err := os.Stat(r.loginLock); !os.IsNotExist(err) {
		c.Errorf("failed login: the login lock %s is left behind (%v)", r.loginLock, err)
	}

	// While another connection to the devbox is open, or ngrok's proxy is
	// still waking the devbox for it, a second one is refused before it asks
	// AWS anything, so its agent forwards cannot replace the first one's.
	for _, tc := range []struct{ name, mode string }{
		{"connection held", "tunnel"},
		{"connection waking", "wake"},
	} {
		r := t.prepare(strings.ReplaceAll(tc.name, " ", "-"), "i-0123", true, true)
		held := t.connect(r, false, "PROXY_FAKE_STAYS="+tc.mode)
		t.exec(r)
		t.expectRefused(tc.name, r)
		held.expectAlive(tc.name)
		held.kill()
	}

	// A tunnel left running by an ssh that is gone is ended, with the
	// plugin it started, and its lock is taken over, whether that ssh removed
	// its control socket or left one nothing listens on.
	for _, tc := range []struct {
		name   string
		socket bool
	}{
		{"tunnel left", false},
		{"tunnel and socket left", true},
	} {
		r := t.prepare(strings.ReplaceAll(tc.name, " ", "-"), "i-0123", true, true)
		if tc.socket {
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: r.control, Net: "unix"})
			c.Must(err, "listening on the control socket")
			listener.SetUnlinkOnClose(false)
			c.Must(listener.Close(), "leaving the control socket")
		}
		left := t.connect(r, true, "PROXY_FAKE_STAYS=tunnel")
		t.exec(r)
		if r.err != nil {
			c.Errorf("%s: the wrapper failed: %v\n%s", tc.name, r.err, r.stderr)
			left.kill()
		} else {
			left.expectEnded(tc.name)
		}
		if r.stdout != stream {
			c.Errorf("%s: expected stdout %q, the proxy's alone, got %q", tc.name, stream, r.stdout)
		}
	}

	// A persisted master's tunnel has also lost the ssh that started it, but
	// the master answers on its control socket, so the lock still holds, also
	// against an ssh whose own control socket, for another user, is missing.
	r = t.prepare("connection-shared", "i-0123", true, true)
	shared := t.connect(r, true, "PROXY_FAKE_STAYS=tunnel")
	answered := t.serveMaster(r.control)
	r.control += "-other"
	t.exec(r)
	t.expectRefused("connection shared", r)
	shared.expectAlive("connection shared")
	if answered.Load() == 0 {
		c.Errorf("connection shared: the wrapper never checked the first connection's control socket")
	}
	shared.kill()

	// A control socket the wrapper cannot connect to may still have a master,
	// so the lock holds.
	r = t.prepare("socket-unreadable", "i-0123", true, true)
	unreadable := t.connect(r, true, "PROXY_FAKE_STAYS=tunnel")
	t.serveMaster(r.control)
	c.Must(os.Chmod(r.control, 0), "closing the control socket to the wrapper")
	t.exec(r)
	t.expectRefused("socket unreadable", r)
	unreadable.expectAlive("socket unreadable")
	unreadable.kill()

	// A plugin that outlives the attempt to end it may still hold the
	// connection, so the lock holds, and so does the process it names.
	r = t.prepare("plugin-stays", "i-0123", true, true)
	stays := t.connect(r, true, "PROXY_FAKE_STAYS=tunnel", "AWS_FAKE_PLUGIN_STAYS=1")
	t.exec(r)
	t.expectRefused("plugin stays", r)
	stays.expectAlive("plugin stays")
	stays.kill()

	// A lock whose process ID has gone to another process is taken over, and
	// that process is left alone, even one that is itself a tunnel whose
	// parent is gone.
	r = t.prepare("pid-reused", "i-0123", true, true)
	other := t.connect(t.prepare("pid-reused-other", "i-0456", true, true), true, "PROXY_FAKE_STAYS=tunnel")
	t.writeLock(r, map[string]string{
		"pid":     strconv.Itoa(other.pid),
		"started": "Thu Jan  1 00:00:00 1970",
		"control": r.control,
	})
	t.exec(r)
	if r.err != nil {
		c.Errorf("process ID reused: the wrapper failed: %v\n%s", r.err, r.stderr)
	}
	other.expectAlive("process ID reused")
	other.kill()

	// A lock that cannot be checked holds: one that does not say when its
	// process started, or not in full, though the wrapper may not signal that
	// process, and one whose process ps cannot look up.
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"start time missing", map[string]string{"pid": "1"}},
		{"start time cut short", map[string]string{"pid": "1", "started": "Thu Jan  1 00:00:00 19"}},
		{"process ID unreadable", map[string]string{"pid": "nonsense", "started": "Thu Jan  1 00:00:00 1970"}},
	} {
		r := t.prepare(strings.ReplaceAll(tc.name, " ", "-"), "i-0123", true, true)
		t.writeLock(r, tc.files)
		t.exec(r)
		t.expectRefused(tc.name, r)
	}

	// The lock a connection leaves when it ends is taken over.
	r = t.prepare("connection-ended", "i-0123", true, true)
	t.exec(r)
	t.exec(r)
	if r.err != nil {
		c.Errorf("connection ended: the wrapper failed: %v\n%s", r.err, r.stderr)
	}
	if r.stdout != stream {
		c.Errorf("connection ended: expected stdout %q, the proxy's alone, got %q", stream, r.stdout)
	}

	// Without ngrok's proxy, the wrapper says how to download it, before it
	// asks AWS anything.
	r = t.run("no-proxy", "i-0123", true, false)
	if r.err == nil {
		c.Errorf("missing proxy: the wrapper succeeded")
	}
	if !strings.Contains(r.stderr, "gh api") {
		c.Errorf("missing proxy: expected stderr to give the gh api download, got\n%s", r.stderr)
	}
	t.expectCalls("missing proxy", r, "")

	c.Exit("devbox ssh proxy checks passed")
}

type cases struct {
	c       *check.Checker
	root    string
	bin     string
	aws     string
	wrapper string
	// Holds the control sockets, whose paths macOS limits to 103 bytes, which
	// a path under a Nix build's own directory can pass.
	sockets string
}

type result struct {
	dir        string
	env        []string
	loginLock  string
	connLock   string
	control    string
	err        error
	stdout     string
	stderr     string
	awsCalls   string
	proxyCalls string
}

// prepare gives a case a HOME and TMPDIR of its own, the instance IDs the
// fake lookup prints, a valid SSO session or none, and ngrok's proxy or none.
// The locks are expected under HOME, never TMPDIR: each nix develop or direnv
// shell has a TMPDIR of its own, so a lock there would not see one taken from
// another shell.
func (t *cases) prepare(dir, ids string, session, withProxy bool) *result {
	home := filepath.Join(t.root, dir)
	tmp := filepath.Join(home, "tmp")
	t.c.Must(os.MkdirAll(tmp, 0o700), "making "+tmp)
	if withProxy {
		local := filepath.Join(home, ".local", "bin")
		t.c.Must(os.MkdirAll(local, 0o755), "making "+local)
		t.c.LinkFake(local, "ngrok-devbox-ssh-proxy")
	}
	locks := filepath.Join(home, ".ssh", "control")
	connLock := filepath.Join(locks, "devbox-ssh-"+name+".lock")
	sessionFile := filepath.Join(home, "session")
	if session {
		t.c.WriteFile(sessionFile, "", 0o600)
	}
	return &result{
		dir:       home,
		loginLock: filepath.Join(locks, "devbox-sso-login.lock"),
		connLock:  connLock,
		control:   filepath.Join(t.sockets, dir),
		env: []string{
			"CONNECTION_LOCK=" + connLock,
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"TMPDIR=" + tmp,
			// The ngrok devenv's profile, which the wrapper must override.
			"AWS_PROFILE=ngrok-dev",
			"NGROK_DEVBOX_PROXY_AWS=" + t.aws,
			"AWS_CALLS=" + filepath.Join(home, "aws-calls"),
			"PROXY_CALLS=" + filepath.Join(home, "proxy-calls"),
			"AWS_FAKE_SESSION=" + sessionFile,
			"AWS_FAKE_IDS=" + ids,
		},
	}
}

// exec runs the wrapper as ssh runs a ProxyCommand and reads what the fakes
// recorded. The deadline only ends a wrapper stuck waiting on a login lock,
// so that it fails the check instead of hanging the build.
func (t *cases) exec(r *result) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, t.wrapper, name, region, owner, port, r.control)
	cmd.Dir = r.dir
	cmd.Env = r.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	r.err = cmd.Run()
	r.stdout, r.stderr = stdout.String(), stderr.String()
	r.awsCalls = readIfExists(t.c, filepath.Join(r.dir, "aws-calls"))
	r.proxyCalls = readIfExists(t.c, filepath.Join(r.dir, "proxy-calls"))
}

func (t *cases) run(dir, ids string, session, withProxy bool) *result {
	r := t.prepare(dir, ids, session, withProxy)
	t.exec(r)
	return r
}

// writeLock makes r's connection lock of files, by name, for a holder no
// connection of the wrapper's own can leave.
func (t *cases) writeLock(r *result, files map[string]string) {
	t.c.Must(os.MkdirAll(r.connLock, 0o700), "making the connection lock")
	for name, content := range files {
		t.c.WriteFile(filepath.Join(r.connLock, name), content+"\n", 0o600)
	}
}

func (t *cases) expectRefused(what string, r *result) {
	if r.err == nil {
		t.c.Errorf("%s: the wrapper succeeded", what)
	}
	t.expectCalls(what, r, "")
	if r.proxyCalls != "" {
		t.c.Errorf("%s: the proxy ran:\n%s", what, r.proxyCalls)
	}
	if !strings.Contains(r.stderr, "Run ssh again") {
		t.c.Errorf("%s: expected stderr to say to run ssh again, got\n%s", what, r.stderr)
	}
}

// tunnel is a connection the wrapper opened: the process that holds its lock
// and the plugin that process started, or itself while it has none. Both
// hold the write end of open, so it reads EOF once both have exited.
type tunnel struct {
	c      *check.Checker
	pid    int
	plugin int
	open   *os.File
}

// connect runs the wrapper for r, with env added to r's, and leaves the
// connection open. Its parent is this program or, where orphaned, has exited.
func (t *cases) connect(r *result, orphaned bool, env ...string) *tunnel {
	args := []string{t.wrapper, name, region, owner, port, r.control}
	if orphaned {
		args = append([]string{"sh", "-c", `"$@" &`, "sh"}, args...)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = r.dir
	// The calls a case checks are those of the connection it opens next.
	cmd.Env = append(append(slices.Clone(r.env), "AWS_CALLS="), env...)
	open, held, err := os.Pipe()
	t.c.Must(err, "making the tunnel's pipe")
	cmd.Stdout = held
	cmd.Stderr = os.Stderr
	t.c.Must(cmd.Start(), "starting a connection")
	_ = held.Close()
	if orphaned {
		t.c.Must(cmd.Wait(), "leaving the connection without its parent")
	} else {
		go func() { _ = cmd.Wait() }()
	}
	left := &tunnel{c: t.c, open: open}
	_, err = fmt.Fscanln(open, &left.pid, &left.plugin)
	t.c.Must(err, "reading the connection's process IDs")
	return left
}

func (l *tunnel) expectAlive(what string) {
	for _, pid := range []int{l.pid, l.plugin} {
		if err := syscall.Kill(pid, 0); err != nil {
			l.c.Errorf("%s: the wrapper ended process %d of the open tunnel (%v)", what, pid, err)
		}
	}
}

// expectEnded waits for both processes to exit, and kills them only if they
// do not, since the ID of one that has may be another process's. The deadline
// only fails a check that would otherwise hang the build.
func (l *tunnel) expectEnded(what string) {
	l.c.Must(l.open.SetReadDeadline(time.Now().Add(2*time.Minute)), "setting the tunnel's deadline")
	if _, err := io.ReadAll(l.open); err != nil {
		l.c.Errorf("%s: the leftover tunnel is still running: %v", what, err)
		l.kill()
	}
}

func (l *tunnel) kill() {
	_ = syscall.Kill(l.plugin, syscall.SIGKILL)
	_ = syscall.Kill(l.pid, syscall.SIGKILL)
}

// serveMaster answers ssh -O check on the control socket at path as a shared
// connection's master does, and counts its answers. It stands in for a real
// master, which needs an sshd to connect to. Each message is its length and
// then big-endian 32-bit words, as OpenSSH's PROTOCOL.mux gives them.
func (t *cases) serveMaster(path string) *atomic.Int32 {
	const (
		hello      = 0x00000001
		version    = 4
		aliveCheck = 0x10000004
		alive      = 0x80000005
	)
	listener, err := net.Listen("unix", path)
	t.c.Must(err, "listening on the control socket")
	t.c.Cleanup(func() { _ = listener.Close() })
	answered := &atomic.Int32{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = binary.Write(conn, binary.BigEndian, []uint32{8, hello, version})
			for {
				var length uint32
				if binary.Read(conn, binary.BigEndian, &length) != nil {
					break
				}
				message := make([]byte, length)
				if _, err := io.ReadFull(conn, message); err != nil {
					break
				}
				if length >= 8 && binary.BigEndian.Uint32(message) == aliveCheck {
					request := binary.BigEndian.Uint32(message[4:])
					_ = binary.Write(conn, binary.BigEndian, []uint32{12, alive, request, uint32(os.Getpid())})
					answered.Add(1)
				}
			}
			_ = conn.Close()
		}
	}()
	return answered
}

func (t *cases) expectCalls(what string, r *result, expected string) {
	if r.awsCalls != expected {
		t.c.Errorf("%s: expected aws calls\n%s\ngot\n%s\nstderr:\n%s", what, expected, r.awsCalls, r.stderr)
	}
}

// expectLogin checks that the wrapper ran login logins times and made last
// the call last, whatever session checks it made on the way.
func (t *cases) expectLogin(what string, r *result, logins int, login, last string) {
	lines := strings.Split(r.awsCalls, "\n")
	if got := strings.Count(r.awsCalls+"\n", login+"\n"); got != logins {
		t.c.Errorf("%s: expected %d logins, got %d; aws calls:\n%s\nstderr:\n%s", what, logins, got, r.awsCalls, r.stderr)
	}
	if lines[len(lines)-1] != last {
		t.c.Errorf("%s: expected %q last; aws calls:\n%s", what, last, r.awsCalls)
	}
}

func readIfExists(c *check.Checker, path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return ""
	}
	return strings.TrimRight(c.ReadFile(path), "\n")
}

// aws records its profile, region, config file and arguments in AWS_CALLS.
// sts get-caller-identity succeeds while AWS_FAKE_SESSION exists, and with
// AWS_FAKE_OTHER_LOGIN set makes it as it fails, sso login
// creates it (or exits AWS_FAKE_LOGIN_EXIT) and writes to stdout as the real
// login does, and ec2 describe-instances prints AWS_FAKE_IDS as the real
// lookup's text output does. ssm start-session starts a child, as the real
// one starts session-manager-plugin, which prints both process IDs, and runs
// until the child exits; with AWS_FAKE_PLUGIN_STAYS set the child ignores
// SIGTERM.
func aws(args []string) int {
	line := "AWS_PROFILE=" + os.Getenv("AWS_PROFILE") + " AWS_REGION=" + os.Getenv("AWS_REGION") +
		" AWS_CONFIG_FILE=" + os.Getenv("AWS_CONFIG_FILE") + " " + strings.Join(args, " ")
	// connect's connections are no case's own call, so they set no AWS_CALLS.
	if calls := os.Getenv("AWS_CALLS"); calls != "" && !check.AppendLine(calls, line) {
		return 1
	}
	session := os.Getenv("AWS_FAKE_SESSION")
	switch {
	case len(args) >= 2 && args[0] == "sts" && args[1] == "get-caller-identity":
		if _, err := os.Stat(session); err != nil {
			if os.Getenv("AWS_FAKE_OTHER_LOGIN") != "" {
				// Another connection's login lands just after this check.
				if err := os.WriteFile(session, nil, 0o600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
			}
			fmt.Fprintln(os.Stderr, "Error when retrieving token from sso: Token has expired and refresh failed")
			return 255
		}
		fmt.Println(`{"Account": "000000000000"}`)
		return 0
	case len(args) >= 2 && args[0] == "sso" && args[1] == "login":
		fmt.Println("Open https://device.sso.example/ and enter the code ABCD-EFGH")
		if status := os.Getenv("AWS_FAKE_LOGIN_EXIT"); status != "" && status != "0" {
			code, _ := strconv.Atoi(status)
			return code
		}
		if err := os.WriteFile(session, nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case len(args) >= 2 && args[0] == "ssm" && args[1] == "start-session":
		// Far longer than expectEnded waits, so only a kill ends it in time.
		script := `echo "$PPID $$"; exec sleep 3600`
		if os.Getenv("AWS_FAKE_PLUGIN_STAYS") != "" {
			script = "trap '' TERM; " + script
		}
		plugin := exec.Command("sh", "-c", script)
		plugin.Stdout = os.Stdout
		if err := plugin.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		_ = plugin.Wait()
		return 0
	case len(args) >= 2 && args[0] == "ec2" && args[1] == "describe-instances":
		fmt.Println(os.Getenv("AWS_FAKE_IDS"))
		return 0
	}
	fmt.Fprintln(os.Stderr, "aws fake: unexpected call:", strings.Join(args, " "))
	return 2
}

// proxy records its arguments and AWS environment in PROXY_CALLS and writes
// the ssh stream's marker to stdout. It fails unless CONNECTION_LOCK names
// its own process, so that the lock holds for the whole connection. With
// PROXY_FAKE_STAYS set to tunnel it becomes the aws it starts the tunnel with,
// as the real one does, and set to wake it stays as the real one does while it
// wakes the devbox, printing its process ID where the plugin's would be too.
func proxy(args []string) int {
	pid, err := os.ReadFile(filepath.Join(os.Getenv("CONNECTION_LOCK"), "pid"))
	if err != nil || strings.TrimSpace(string(pid)) != strconv.Itoa(os.Getpid()) {
		fmt.Fprintf(os.Stderr, "proxy fake: the connection lock names %q, not this process %d (%v)\n", pid, os.Getpid(), err)
		return 1
	}
	switch os.Getenv("PROXY_FAKE_STAYS") {
	case "tunnel":
		aws := os.Getenv("NGROK_DEVBOX_PROXY_AWS")
		err := syscall.Exec(aws, []string{aws, "ssm", "start-session", "--target", args[1],
			"--document-name", "AWS-StartSSHSession", "--parameters", "portNumber=" + args[2]}, os.Environ())
		fmt.Fprintln(os.Stderr, "proxy fake: starting the tunnel:", err)
		return 1
	case "wake":
		fmt.Println(os.Getpid(), os.Getpid())
		time.Sleep(time.Hour)
		return 1
	}
	line := strings.Join(args, " ") + "\nAWS_REGION=" + os.Getenv("AWS_REGION") +
		" AWS_PROFILE=" + os.Getenv("AWS_PROFILE") + " AWS_CONFIG_FILE=" + os.Getenv("AWS_CONFIG_FILE")
	if !check.AppendLine(os.Getenv("PROXY_CALLS"), line) {
		return 1
	}
	fmt.Print(stream)
	return 0
}
