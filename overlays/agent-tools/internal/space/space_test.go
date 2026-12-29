package space

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/exefile"
	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// block is one block of a fake Space page.
type block struct{ id, hash, markdown string }

// fakeCodex stands in for `codex app-server` and the ChatGPT Space plugin
// behind it, which is a service of the operator's account. It answers as
// codex 0.165 does and with the shapes of the Space tools' schemas in
// codex's tool cache: a thread started without a turn survives to another
// connection only once items are injected into it, a tool is called
// through a thread loaded in the same connection, read_page returns the
// blocks asked for, and create_page_visualization appends a block or
// replaces one whose hash it is given.
type fakeCodex struct {
	pages   map[string][]block
	threads map[string]bool // materialized
	seq     int
	n       int
	// request, where set, is a request the fake sends the client before
	// answering a tool call, such as an approval.
	request string
	// toolError, where set, is the error code create_page_visualization
	// fails with.
	toolError   string
	loseReceipt bool
	dials       int
}

func newFake(pages ...string) *fakeCodex {
	f := &fakeCodex{pages: map[string][]block{}, threads: map[string]bool{}}
	for _, p := range pages {
		// Each page holds a block of the operator's, which no publish touches.
		f.pages[p] = []block{{"operator", "h-operator", "Notes of the operator's"}}
	}
	return f
}

func (f *fakeCodex) dial(ctx context.Context) (io.ReadWriteCloser, error) {
	f.dials++
	clientIn, serverOut := io.Pipe()
	serverIn, clientOut := io.Pipe()
	go f.serve(serverIn, serverOut)
	return struct {
		io.Reader
		io.Writer
		io.Closer
	}{clientIn, clientOut, clientOut}, nil
}

func (f *fakeCodex) serve(in io.ReadCloser, out io.WriteCloser) {
	defer out.Close()
	loaded := map[string]bool{} // threads loaded in this connection
	enc := json.NewEncoder(out)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 4<<20)
	for scanner.Scan() {
		var req struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.ID == nil {
			continue // a notification
		}
		result, rpcErr := f.handle(req.Method, req.Params, loaded, enc)
		if rpcErr != "" {
			enc.Encode(map[string]any{"id": *req.ID, "error": map[string]any{"code": -32600, "message": rpcErr}})
			continue
		}
		enc.Encode(map[string]any{"id": *req.ID, "result": result})
	}
}

func (f *fakeCodex) handle(method string, raw json.RawMessage, loaded map[string]bool, enc *json.Encoder) (any, string) {
	var p map[string]json.RawMessage
	json.Unmarshal(raw, &p)
	str := func(k string) string { var s string; json.Unmarshal(p[k], &s); return s }
	switch method {
	case "initialize":
		enc.Encode(map[string]any{"method": "remoteControl/status/changed", "params": map[string]any{"status": "disabled"}})
		return map[string]any{"userAgent": "codex/0.165.0"}, ""
	case "thread/start":
		f.n++
		id := fmt.Sprintf("thread-%d", f.n)
		f.threads[id] = false
		loaded[id] = true
		return map[string]any{"thread": map[string]any{"id": id, "ephemeral": false}}, ""
	case "thread/inject_items":
		id := str("threadId")
		if !loaded[id] {
			return nil, "thread not found: " + id
		}
		f.threads[id] = true
		return map[string]any{}, ""
	case "thread/resume":
		id := str("threadId")
		if !f.threads[id] {
			return nil, "no rollout found for thread id " + id
		}
		loaded[id] = true
		return map[string]any{"thread": map[string]any{"id": id}}, ""
	case "mcpServer/tool/call":
		if !loaded[str("threadId")] {
			return nil, "thread not found: " + str("threadId")
		}
		if str("server") != "codex_apps" {
			return nil, "unknown MCP server '" + str("server") + "'"
		}
		if f.request != "" {
			enc.Encode(map[string]any{"id": 99, "method": f.request, "params": map[string]any{}})
		}
		var args map[string]json.RawMessage
		json.Unmarshal(p["arguments"], &args)
		switch str("tool") {
		case "chatgpt_space.read_page":
			return f.readPage(args), ""
		case "chatgpt_space.create_page_visualization":
			return f.createVisualization(args), ""
		}
		return nil, "tool call failed for `codex_apps/" + str("tool") + "`"
	}
	return nil, "unknown method " + method
}

func toolResult(structured any, isError bool) any {
	return map[string]any{"content": []any{}, "structuredContent": structured, "isError": isError}
}

func (f *fakeCodex) readPage(args map[string]json.RawMessage) any {
	var page string
	var ids []string
	json.Unmarshal(args["page_id"], &page)
	json.Unmarshal(args["block_ids"], &ids)
	blocks, ok := f.pages[page]
	if !ok {
		return toolResult(map[string]any{"error": map[string]any{"code": "page_not_found", "message": "no such page"}}, true)
	}
	selected, missing := []any{}, []string{}
	for _, id := range ids {
		found := false
		for _, b := range blocks {
			if b.id == id {
				selected = append(selected, map[string]any{"id": b.id, "hash": b.hash, "kind": "markdown", "markdown": b.markdown})
				found = true
			}
		}
		if !found {
			missing = append(missing, id)
		}
	}
	return toolResult(map[string]any{
		"content":   map[string]any{"page_id": page, "schema_version": 2, "title": "Dashboard", "title_hash": "t", "through_sequence": f.seq, "blocks": selected},
		"metadata":  map[string]any{"page_id": page, "url": "https://chatgpt.com/p/" + page},
		"selection": map[string]any{"mode": "block_ids", "selection_complete": len(missing) == 0, "missing_block_ids": missing},
	}, false)
}

func (f *fakeCodex) createVisualization(args map[string]json.RawMessage) any {
	for k := range args {
		if k != "page_id" && k != "html" && k != "title" && k != "replace_block" && k != "base_sequence" && k != "after_block_id" {
			return toolResult(map[string]any{"error": map[string]any{"code": "invalid_arguments"}}, true)
		}
	}
	var page, html, title string
	json.Unmarshal(args["page_id"], &page)
	json.Unmarshal(args["html"], &html)
	json.Unmarshal(args["title"], &title)
	blocks, ok := f.pages[page]
	if !ok || html == "" || title == "" {
		return toolResult(map[string]any{"error": map[string]any{"code": "invalid_arguments"}}, true)
	}
	if f.toolError != "" {
		return toolResult(map[string]any{"edit": map[string]any{"error": map[string]any{"code": f.toolError, "commit_status": "not_committed", "message": "x"}}}, true)
	}
	f.seq++
	file := fmt.Sprintf("file_%d", f.seq)
	b := block{fmt.Sprintf("blk-%d", f.seq), fmt.Sprintf("h-%d", f.seq), "![" + title + "](visualize:" + file + ")"}
	created := []string{b.id}
	if raw, ok := args["replace_block"]; ok && string(raw) != "null" {
		var r struct {
			BlockID      string `json:"block_id"`
			ExpectedHash string `json:"expected_hash"`
		}
		json.Unmarshal(raw, &r)
		i := -1
		for j, old := range blocks {
			if old.id == r.BlockID {
				i = j
			}
		}
		if i < 0 || blocks[i].hash != r.ExpectedHash {
			return toolResult(map[string]any{"edit": map[string]any{"error": map[string]any{"code": "edit_conflict", "commit_status": "not_committed", "message": "x"}}}, true)
		}
		b.id, created = r.BlockID, []string{}
		blocks[i] = b
	} else {
		blocks = append(blocks, b)
	}
	f.pages[page] = blocks
	if f.loseReceipt {
		return toolResult(map[string]any{"edit": map[string]any{}}, false)
	}
	return toolResult(map[string]any{"page_id": page, "title": title, "file_reference": file, "markdown": b.markdown,
		"edit": map[string]any{"new_sequence": f.seq, "operation_results": []any{map[string]any{
			"operation_index": 0, "status": "applied", "ignored_reason": nil, "error_code": nil,
			"affected_blocks": []any{map[string]any{"block_id": b.id, "hash": b.hash}}, "created_block_ids": created,
			"continuation_position": nil, "preceding_block_id": nil}}}}, false)
}

// ours is the page's blocks but the operator's.
func (f *fakeCodex) ours(page string) []block {
	var out []block
	for _, b := range f.pages[page] {
		if b.id != "operator" {
			out = append(out, b)
		}
	}
	return out
}

func (f *fakeCodex) operatorKept(t *testing.T, page string) {
	t.Helper()
	if b := f.pages[page][0]; b != (block{"operator", "h-operator", "Notes of the operator's"}) {
		t.Errorf("the operator's block changed: %+v", b)
	}
}

func readState(t *testing.T, file string) State {
	t.Helper()
	var s State
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func publisher(t *testing.T, f *fakeCodex) Publisher {
	t.Helper()
	dir := t.TempDir()
	return Publisher{Dial: f.dial, StateFile: filepath.Join(dir, "space.json"), Dir: dir}
}

// The first run makes a thread and a block at the page's end and records
// both; a later run with other HTML replaces that block alone, in the same
// thread; one with the same HTML starts nothing.
func TestPublish(t *testing.T) {
	t.Parallel()
	f := newFake("page_a")
	p := publisher(t, f)
	got, err := p.Publish(t.Context(), "page_a", []byte("<p>one</p>"))
	if err != nil {
		t.Fatal(err)
	}
	s := readState(t, p.StateFile)
	if got.Status != "created" || len(f.ours("page_a")) != 1 || s.Page != "page_a" || s.Thread != "thread-1" ||
		s.Block != f.ours("page_a")[0].id || got.Block != s.Block {
		t.Fatalf("first run: %+v, state %+v, page %+v", got, s, f.pages["page_a"])
	}
	first := s.Block

	if got, err := p.Publish(t.Context(), "page_a", []byte("<p>one</p>")); err != nil || got.Status != "unchanged" || f.dials != 1 {
		t.Errorf("same HTML: %+v %v, %d dials", got, err, f.dials)
	}

	got, err = p.Publish(t.Context(), "page_a", []byte("<p>two</p>"))
	if err != nil {
		t.Fatal(err)
	}
	s = readState(t, p.StateFile)
	if ours := f.ours("page_a"); got.Status != "replaced" || len(ours) != 1 || ours[0].id != first || ours[0].hash == "h-1" ||
		s.Block != first || s.Thread != "thread-1" || f.n != 1 {
		t.Errorf("second run: %+v, state %+v, page %+v, %d threads", got, s, f.pages["page_a"], f.n)
	}
	f.operatorKept(t, "page_a")
}

func TestPublishRecovery(t *testing.T) {
	t.Run("collection time alone does not republish", func(t *testing.T) {
		f := newFake("page_a")
		p := publisher(t, f)
		p.Revision = "same-source"
		if _, err := p.Publish(t.Context(), "page_a", []byte("collected first")); err != nil {
			t.Fatal(err)
		}
		got, err := p.Publish(t.Context(), "page_a", []byte("collected later"))
		if err != nil || got.Status != "unchanged" || f.dials != 1 {
			t.Fatalf("result=%+v err=%v dials=%d", got, err, f.dials)
		}
		p.Revision = "changed-source"
		got, err = p.Publish(t.Context(), "page_a", []byte("new data"))
		if err != nil || got.Status != "replaced" || f.dials != 2 {
			t.Fatalf("result=%+v err=%v dials=%d", got, err, f.dials)
		}
	})
	t.Run("another publisher owns the transaction", func(t *testing.T) {
		f := newFake("page_a")
		p := publisher(t, f)
		lock, err := os.OpenFile(p.StateFile+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		got, err := p.Publish(t.Context(), "page_a", []byte("one"))
		if err != nil || got.Status != "busy" || f.dials != 0 {
			t.Fatalf("concurrent publication: result=%+v err=%v dials=%d", got, err, f.dials)
		}
	})
	t.Run("lost creation receipt never appends again", func(t *testing.T) {
		f := newFake("page_a")
		p := publisher(t, f)
		f.loseReceipt = true
		if _, err := p.Publish(t.Context(), "page_a", []byte("one")); err == nil {
			t.Fatal("accepted missing receipt")
		}
		f.loseReceipt = false
		_, err := p.Publish(t.Context(), "page_a", []byte("two"))
		if err == nil || len(f.ours("page_a")) != 1 {
			t.Fatalf("retry after uncertain creation: err=%v blocks=%d", err, len(f.ours("page_a")))
		}
		data, err := os.ReadFile(p.StateFile)
		if err != nil {
			t.Fatal(err)
		}
		var journal struct {
			PendingRequest map[string]any `json:"pendingRequest"`
		}
		if err := json.Unmarshal(data, &journal); err != nil {
			t.Fatal(err)
		}
		if journal.PendingRequest["html"] != "one" || journal.PendingRequest["page_id"] != "page_a" {
			t.Fatalf("lost original reconciliation evidence: %s", data)
		}
	})
	t.Run("human edit is preserved", func(t *testing.T) {
		f := newFake("page_a")
		p := publisher(t, f)
		if _, err := p.Publish(t.Context(), "page_a", []byte("one")); err != nil {
			t.Fatal(err)
		}
		f.pages["page_a"][1].hash = "human-edit"
		f.pages["page_a"][1].markdown = "Human content"
		_, err := p.Publish(t.Context(), "page_a", []byte("two"))
		if err == nil || f.pages["page_a"][1].markdown != "Human content" {
			t.Fatalf("overwrote edited block: err=%v block=%+v", err, f.pages["page_a"][1])
		}
	})
}

// A page set to another starts a block there, in the same thread, and
// leaves the old page as it was.
func TestPublishNewPage(t *testing.T) {
	t.Parallel()
	f := newFake("page_a", "page_b")
	p := publisher(t, f)
	if _, err := p.Publish(t.Context(), "page_a", []byte("<p>one</p>")); err != nil {
		t.Fatal(err)
	}
	old := f.ours("page_a")
	got, err := p.Publish(t.Context(), "page_b", []byte("<p>one</p>"))
	s := readState(t, p.StateFile)
	if err != nil || got.Status != "created" || len(f.ours("page_b")) != 1 || s.Page != "page_b" ||
		s.Block != f.ours("page_b")[0].id || s.Thread != "thread-1" || len(f.ours("page_a")) != 1 || f.ours("page_a")[0] != old[0] {
		t.Errorf("%+v %v, state %+v, pages %+v", got, err, s, f.pages)
	}
	f.operatorKept(t, "page_b")
}

// What stops a publish records nothing new and makes no second block.
func TestPublishRefuses(t *testing.T) {
	t.Parallel()
	setUp := func(t *testing.T) (*fakeCodex, Publisher, State) {
		f := newFake("page_a")
		p := publisher(t, f)
		if _, err := p.Publish(t.Context(), "page_a", []byte("<p>one</p>")); err != nil {
			t.Fatal(err)
		}
		return f, p, readState(t, p.StateFile)
	}
	for _, c := range []struct {
		name   string
		break_ func(*fakeCodex)
		want   string
	}{
		{"its block is gone", func(f *fakeCodex) { f.pages["page_a"] = f.pages["page_a"][:1] }, "is not on page"},
		{"codex asks the client something", func(f *fakeCodex) { f.request = "item/permissions/requestApproval" }, "item/permissions/requestApproval"},
		{"the edit conflicts", func(f *fakeCodex) { f.toolError = "edit_conflict" }, "edit_conflict"},
		{"its thread is gone", func(f *fakeCodex) { f.threads = map[string]bool{} }, "no rollout found"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, p, before := setUp(t)
			c.break_(f)
			blocks := len(f.pages["page_a"])
			_, err := p.Publish(t.Context(), "page_a", []byte("<p>two</p>"))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
			if after := readState(t, p.StateFile); !reflect.DeepEqual(after, before) || len(f.pages["page_a"]) > blocks {
				t.Errorf("state %+v after %+v, %d blocks after %d", after, before, len(f.pages["page_a"]), blocks)
			}
		})
	}
}

// Codex starts the codex the PATH of the context's Env finds, in dir, with
// that Env's variables. It runs alone: the child it forks holds, until it
// execs, every descriptor of this process, the publish tests' state locks
// among them, which then report another publisher busy.
func TestCodex(t *testing.T) {
	bin, dir := t.TempDir(), filepath.Join(t.TempDir(), "made")
	// It stands in for codex, which would reach the operator's account.
	script := "#!/bin/sh\necho \"$* $(pwd -P) $SPACE_FAKE\"\n"
	if err := exefile.Write(filepath.Join(bin, "codex"), script); err != nil {
		t.Fatal(err)
	}
	ctx := env.With(t.Context(), env.New(t.TempDir(), "PATH="+bin+":/usr/bin:/bin", "SPACE_FAKE=from-env"))
	rw, err := Codex(dir)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(rw)
	closed := rw.Close()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := "app-server --listen stdio:// " + real + " from-env"; strings.TrimSpace(string(out)) != want {
		t.Errorf("codex printed %q, want %q", out, want)
	}
	if closed != nil {
		t.Errorf("Close: %v", closed)
	}
}

// Against the real `codex app-server`, in a CODEX_HOME of its own with no
// login: the thread the first run makes and records is the one a second
// app-server resumes, though no Space tool can run. It needs codex on
// PATH, and runs only with PLAN_DASH_REAL_CODEX=1, since codex tries the
// network. It runs alone, as TestCodex does, since it forks codex.
func TestPublishRealCodexThread(t *testing.T) {
	if os.Getenv("PLAN_DASH_REAL_CODEX") != "1" {
		t.Skip("set PLAN_DASH_REAL_CODEX=1, with codex on PATH, to run it")
	}
	ctx := env.With(t.Context(), env.Process().Set("CODEX_HOME="+t.TempDir()))
	dir := t.TempDir()
	p := Publisher{Dial: Codex(dir), StateFile: filepath.Join(dir, "space.json"), Dir: dir}
	if _, err := p.Publish(ctx, "page_a", []byte("<p>one</p>")); err == nil {
		t.Fatal("published with no login")
	}
	first := readState(t, p.StateFile)
	_, err := p.Publish(ctx, "page_a", []byte("<p>one</p>"))
	if second := readState(t, p.StateFile); first.Thread == "" || !reflect.DeepEqual(second, first) || err == nil ||
		!strings.Contains(err.Error(), "mcpServer/tool/call") {
		t.Errorf("first %+v, second %+v: %v", first, second, err)
	}
	t.Logf("thread %s; the tool call failed: %v", first.Thread, err)
}
