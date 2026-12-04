// Command pdfm-mcp-check starts the packaged Parallels MCP server with fake
// Parallels CLIs and checks its handshake, that it lists the tools recorded
// upstream, and that --allow-tools leaves exactly the tools the guard
// inventory reads or confirms:
//
//	pdfm-mcp-check -binary PDFM_MCP -inventory MCP_JSON -recorded TOOLS_JSON
//
// The fakes are this program, run as prlctl and prlsrvctl through
// symlinks, since the real CLIs could initialize Parallels or inspect the
// operator's VMs: each records its arguments, lists no VMs, and refuses
// every other subcommand.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wesnel/nix-checks/internal/check"
)

func main() {
	check.RunFake(map[string]func([]string) int{"prlctl": prl, "prlsrvctl": prl})
	binary := flag.String("binary", "", "the packaged pdfm-mcp")
	inventoryPath := flag.String("inventory", "", "the guard's MCP inventory, mcp.json")
	recordedPath := flag.String("recorded", "", "the tools/list reply recorded upstream")
	flag.Parse()
	if *binary == "" || *inventoryPath == "" || *recordedPath == "" {
		fmt.Fprintln(os.Stderr, "usage: pdfm-mcp-check -binary PDFM_MCP -inventory MCP_JSON -recorded TOOLS_JSON")
		os.Exit(2)
	}
	c := &check.Checker{}
	var inventory struct {
		Parallels struct {
			Reads    []string `json:"reads"`
			Confirms []string `json:"confirms"`
		} `json:"parallels"`
	}
	c.Must(json.Unmarshal([]byte(c.ReadFile(*inventoryPath)), &inventory), "reading the inventory")
	var recordedList struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	c.Must(json.Unmarshal([]byte(c.ReadFile(*recordedPath)), &recordedList), "reading the recorded tools")
	recorded := map[string]bool{}
	for _, tool := range recordedList.Tools {
		recorded[tool.Name] = true
	}
	if actual := tools(c, *binary); !maps.Equal(actual, recorded) {
		c.Fatalf("upstream tool inventory changed: %v", difference(actual, recorded))
	}
	allowed := map[string]bool{}
	for _, name := range append(inventory.Parallels.Reads, inventory.Parallels.Confirms...) {
		allowed[name] = true
	}
	if !allowed["parallels_vm_exec"] || allowed["parallels_vm_delete"] {
		c.Fatalf("the inventory must allow parallels_vm_exec and not parallels_vm_delete: %v", slices.Sorted(maps.Keys(allowed)))
	}
	actual := tools(c, *binary, "--allow-tools", strings.Join(slices.Sorted(maps.Keys(allowed)), ","))
	if !maps.Equal(actual, allowed) {
		c.Fatalf("upstream allow-tools mismatch: %v", difference(actual, allowed))
	}
	c.Exit("Parallels MCP handshake, tool inventory and allowlist passed")
}

// prl is the fake prlctl and prlsrvctl: it records its arguments in
// PDFM_TEST_CALLS, lists no VMs, and refuses every other subcommand.
func prl(args []string) int {
	if !check.AppendLine(os.Getenv("PDFM_TEST_CALLS"), strings.Join(args, " ")) {
		return 1
	}
	if len(args) > 0 && args[0] == "list" {
		fmt.Println("[]")
		return 0
	}
	return 64
}

// lockedBuffer is a bytes.Buffer safe to read while another goroutine
// writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// difference is the names in one set and not the other.
func difference(a, b map[string]bool) []string {
	var names []string
	for name := range a {
		if !b[name] {
			names = append(names, name)
		}
	}
	for name := range b {
		if !a[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// tools starts the server with args, the fakes on its PATH, and returns
// the names of the tools it lists after its handshake.
func tools(c *check.Checker, binary string, args ...string) map[string]bool {
	dir := c.TempDir("", "pdfm-mcp-check-")
	c.LinkFake(dir, "prlctl")
	c.LinkFake(dir, "prlsrvctl")
	calls := filepath.Join(dir, "calls")
	cmd := exec.Command(binary, args...)
	cmd.Env = []string{
		"HOME=" + dir,
		"TMPDIR=" + dir,
		"PATH=" + dir + ":/usr/bin:/bin",
		"PDFM_MCP_TELEMETRY_DISABLED=true",
		"PDFM_MCP_LOG_LEVEL=error",
		"PDFM_TEST_CALLS=" + calls,
	}
	// Its log, which says only that it stopped when it is stopped, is
	// shown where it exits too soon. It is read while cmd.Wait may still
	// be copying to it, so it is locked.
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	// Wait returns once the server has exited, even where a process it
	// started holds its output open.
	cmd.WaitDelay = 5 * time.Second
	stdin, err := cmd.StdinPipe()
	c.Must(err, "opening the server's stdin")
	stdout, err := cmd.StdoutPipe()
	c.Must(err, "opening the server's stdout")
	c.Must(cmd.Start(), "starting "+binary)
	lines := make(chan string)
	go func() {
		defer close(lines)
		r := bufio.NewReader(stdout)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	c.Cleanup(func() { _ = cmd.Process.Kill() })
	// exited is closed once the server has exited, its output drained;
	// cmd.ProcessState then says how. Nothing waits on it until the
	// first call, since cmd.Wait closes the output it reads.
	var exited chan struct{}
	exit := func() <-chan struct{} {
		if exited == nil {
			exited = make(chan struct{})
			go func() {
				for range lines {
				}
				_ = cmd.Wait()
				close(exited)
			}()
		}
		return exited
	}
	// terminate sends the server SIGTERM and kills it where it has not
	// exited within 5 seconds, which it reports as false.
	terminate := func() bool {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exit():
			return true
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			return false
		}
	}
	stop := func() {
		if !terminate() {
			c.Fatalf("%s did not exit within 5 seconds of SIGTERM", binary)
		}
	}
	// ended says how a server that closed its output ended: by itself,
	// where it exits within a second, or else stopped by the check.
	ended := func() string {
		select {
		case <-exit():
			return "exited by itself (" + cmd.ProcessState.String() + ")"
		case <-time.After(time.Second):
		}
		if terminate() {
			return "was still running, and the check stopped it with SIGTERM"
		}
		return "was still running, and the check killed it after it ignored SIGTERM for 5 seconds"
	}

	// request sends message and, where it has an id, returns the result of
	// the reply to it.
	request := func(message map[string]any) map[string]any {
		data, err := json.Marshal(message)
		c.Must(err, "writing a request")
		_, err = stdin.Write(append(data, '\n'))
		c.Must(err, "sending a request")
		id, ok := message["id"]
		if !ok {
			return nil
		}
		var line string
		select {
		case l, open := <-lines:
			if !open {
				how := ended()
				c.Fatalf("MCP server closed its output before its response to %s, and %s:\n%s", data, how, stderr.String())
			}
			line = l
		case <-time.After(15 * time.Second):
			c.Fatalf("MCP response to %s timed out", data)
		}
		var response struct {
			ID     any             `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result map[string]any  `json:"result"`
		}
		c.Must(json.Unmarshal([]byte(line), &response), "reading the response "+line)
		if response.ID != id {
			c.Fatalf("a response to %v has id %v: %s", id, response.ID, line)
		}
		if response.Error != nil {
			c.Fatalf("the response to %s is an error: %s", data, line)
		}
		return response.Result
	}

	result := request(map[string]any{"jsonrpc": "2.0", "id": 1.0, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2024-11-05", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "package-check", "version": "1"},
	}})
	if info, _ := result["serverInfo"].(map[string]any); info["name"] != "pdfm-mcp" {
		stop()
		c.Fatalf("the server is not pdfm-mcp: %v", result)
	}
	request(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	result = request(map[string]any{"jsonrpc": "2.0", "id": 2.0, "method": "tools/list", "params": map[string]any{}})
	names := map[string]bool{}
	list, ok := result["tools"].([]any)
	if !ok {
		stop()
		c.Fatalf("tools/list returned no list of tools: %v", result)
	}
	for _, tool := range list {
		t, _ := tool.(map[string]any)
		name, ok := t["name"].(string)
		if !ok {
			stop()
			c.Fatalf("tools/list returned a tool without a name: %v", tool)
		}
		names[name] = true
	}
	stop()
	if data, err := os.ReadFile(calls); err == nil {
		for line := range strings.Lines(string(data)) {
			if !strings.HasPrefix(line, "list ") {
				c.Fatalf("the server ran a Parallels CLI for more than listing:\n%s", data)
			}
		}
	}
	return names
}
