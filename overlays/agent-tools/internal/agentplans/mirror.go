package agentplans

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/plans"
)

// Mirror binds one session's prepared bytes to the native publication receipt.
// Pending survives failed or missing receipts; preparation cannot clear it.
type Mirror struct {
	Session       string         `json:"session"`
	Plan          string         `json:"plan"`
	Title         string         `json:"title"`
	File          string         `json:"file"`
	Hash          string         `json:"hash"`
	Revision      string         `json:"revision"`
	PublishedHash string         `json:"publishedHash"`
	Backend       string         `json:"backend"`
	Page          string         `json:"page"`
	Block         string         `json:"block"`
	BlockHash     string         `json:"blockHash"`
	CreateKey     string         `json:"createKey"`
	Pending       *MirrorPending `json:"pending,omitempty"`
}

// MirrorPending is the native call journalled before it runs. Refused is why
// the last post-tool receipt for it was refused, which the hook's caller never
// sees: Claude Code drops a PostToolUse hook's error from the model's view.
type MirrorPending struct {
	Tool      string `json:"tool"`
	Call      string `json:"call"`
	InputHash string `json:"inputHash"`
	Refused   string `json:"refused,omitempty"`
}

// pendingError says a publication awaits reconciliation, and why its receipt
// was refused when one was.
func pendingError(p *MirrorPending) error {
	if p.Refused != "" {
		return fmt.Errorf("mirror publication pending (receipt refused: %s); operator reconciliation required", p.Refused)
	}
	return errors.New("mirror publication pending; operator reconciliation required")
}

// MirrorDir is where the mirrors are kept, under Dir of the process
// environment.
func MirrorDir() string { return filepath.Join(Dir(env.Process()), "mirrors") }

func mirrorFile(session string) string {
	return filepath.Join(MirrorDir(), PageHash([]byte(session))+".json")
}

func currentSession(session string) error {
	h, id := plans.EnvSession(env.Process())
	if id == "" || session != h+":"+id {
		return errors.New("mirror requires the current harness session")
	}
	return nil
}

func loadMirror(session string) (Mirror, error) {
	var m Mirror
	b, err := os.ReadFile(mirrorFile(session))
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(b, &m)
	if err == nil && (m.Session != session || m.File != filepath.Join(MirrorDir(), PageHash([]byte(session))+".html")) {
		err = errors.New("invalid mirror identity")
	}
	return m, err
}

func LoadMirror(session string) (Mirror, error) {
	if err := currentSession(session); err != nil {
		return Mirror{}, err
	}
	return loadMirror(session)
}

// mirrorLock serializes the changes to one session's mirror.
func mirrorLock(session string, fn func() error) error {
	if err := os.MkdirAll(MirrorDir(), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(MirrorDir(), PageHash([]byte(session))+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

func mirrorWrite(file string, data []byte) error {
	f, err := os.CreateTemp(MirrorDir(), ".mirror-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), file)
}

func saveMirror(m Mirror) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return mirrorWrite(mirrorFile(m.Session), b)
}

// PrepareMirror takes a content revision independent of the render timestamp.
// An unchanged revision reuses the existing bytes only if their exact hash matches.
func PrepareMirror(session, plan, title, revision string, html []byte) (Mirror, error) {
	var m Mirror
	if err := currentSession(session); err != nil {
		return m, err
	}
	if plan == "" || title == "" || revision == "" || len(title) > 512 || len(html) == 0 || len(html) > MaxSnapshot || !utf8.Valid(html) {
		return m, errors.New("mirror requires a plan, title, revision and bounded UTF-8 snapshot")
	}
	err := mirrorLock(session, func() error {
		var err error
		m, err = loadMirror(session)
		if errors.Is(err, os.ErrNotExist) {
			backend := "space"
			if strings.HasPrefix(session, "claude:") {
				backend = "claude"
			}
			m = Mirror{Session: session, Plan: plan, Title: title, Backend: backend, File: filepath.Join(MirrorDir(), PageHash([]byte(session))+".html"), CreateKey: "plan-mirror-" + PageHash([]byte(session))}
		} else if err != nil {
			return err
		}
		if m.Title != title {
			return errors.New("mirror title binding is immutable")
		}
		if m.Pending != nil {
			return pendingError(m.Pending)
		}
		m.Plan = plan
		if reusableSnapshot(m, revision) {
			return saveMirror(m)
		}
		if err := mirrorWrite(m.File, html); err != nil {
			return err
		}
		m.Hash = PageHash(html)
		m.Revision = revision
		return saveMirror(m)
	})
	return m, err
}

func reusableSnapshot(m Mirror, revision string) bool {
	if m.Revision != revision || m.Hash == "" {
		return false
	}
	b, err := os.ReadFile(m.File)
	return err == nil && PageHash(b) == m.Hash
}

// BeginMirror journals an exact native mutation before the guard permits it.
// The caller supplies the session and call identity from the native hook event.
func BeginMirror(session, tool, call string, input json.RawMessage) error {
	if err := currentSession(session); err != nil {
		return err
	}
	if call == "" {
		return errors.New("native mirror call has no identity")
	}
	return mirrorLock(session, func() error {
		m, err := loadMirror(session)
		if err != nil {
			return err
		}
		if m.Pending != nil {
			return pendingError(m.Pending)
		}
		if err := matchMirror(m, tool, input); err != nil {
			return err
		}
		m.Pending = &MirrorPending{Tool: tool, Call: call, InputHash: PageHash(input)}
		return saveMirror(m)
	})
}

func exactInput(input json.RawMessage, keys ...string) (map[string]json.RawMessage, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(input, &args); err != nil || args == nil {
		return nil, errors.New("invalid mirror input")
	}
	for k := range args {
		found := false
		for _, want := range keys {
			if k == want {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("unexpected mirror argument %s", k)
		}
	}
	return args, nil
}

func textArg(args map[string]json.RawMessage, key string) string {
	var s string
	json.Unmarshal(args[key], &s)
	return s
}

var errMirrorMismatch = errors.New("native write does not match the prepared session mirror")

func matchMirror(m Mirror, tool string, input json.RawMessage) error {
	switch tool {
	case "mcp__codex_apps__chatgpt_space__create_page":
		return matchPageCreation(m, input)
	case "mcp__codex_apps__chatgpt_space__create_page_visualization":
		return matchVisualization(m, input)
	case "Artifact":
		return matchArtifact(m, input)
	default:
		return errMirrorMismatch
	}
}

func matchPageCreation(m Mirror, input json.RawMessage) error {
	a, err := exactInput(input, "title", "idempotency_key")
	if err != nil {
		return err
	}
	if m.Backend != "space" || m.Page != "" || textArg(a, "title") != m.Title || textArg(a, "idempotency_key") != m.CreateKey {
		return errMirrorMismatch
	}
	return nil
}

func matchVisualization(m Mirror, input json.RawMessage) error {
	a, err := exactInput(input, "page_id", "title", "html", "replace_block", "base_sequence")
	if err != nil {
		return err
	}
	if m.Backend != "space" || m.Page == "" || textArg(a, "page_id") != m.Page || textArg(a, "title") != m.Title || PageHash([]byte(textArg(a, "html"))) != m.Hash {
		return errMirrorMismatch
	}
	b, err := os.ReadFile(m.File)
	if err != nil || PageHash(b) != m.Hash {
		return errMirrorMismatch
	}
	if m.Block == "" {
		if _, ok := a["replace_block"]; ok {
			return errMirrorMismatch
		}
	} else {
		r, err := exactInput(a["replace_block"], "block_id", "expected_hash")
		if err != nil || textArg(r, "block_id") != m.Block || textArg(r, "expected_hash") != m.BlockHash {
			return errMirrorMismatch
		}
	}
	return nil
}

// matchArtifact admits only a publish of the prepared file to the bound page.
// The tool's title, description and label would put text beside the page that
// the prepared bytes do not hold, so they are refused; an icon is one word.
func matchArtifact(m Mirror, input json.RawMessage) error {
	a, err := exactInput(input, "action", "url", "file_path", "capabilities", "icon")
	if err != nil {
		return err
	}
	if _, ok := a["action"]; ok && textArg(a, "action") != "publish" {
		return errMirrorMismatch
	}
	if _, ok := a["icon"]; ok && !artifactIcon.MatchString(textArg(a, "icon")) {
		return errMirrorMismatch
	}
	if m.Backend != "claude" || textArg(a, "url") != m.Page || textArg(a, "file_path") != m.File {
		return errMirrorMismatch
	}
	var capabilities map[string]any
	if raw, ok := a["capabilities"]; ok && (!bytes.Equal(bytes.TrimSpace(raw), []byte(`{}`)) || json.Unmarshal(raw, &capabilities) != nil) {
		return errMirrorMismatch
	}
	b, err := os.ReadFile(m.File)
	if err != nil || PageHash(b) != m.Hash {
		return errMirrorMismatch
	}
	return nil
}

// RecordMirror accepts only a matching successful native post-tool receipt.
// Unknown responses retain Pending and require operator reconciliation.
func RecordMirror(event []byte) error {
	var e struct {
		Event    string          `json:"hook_event_name"`
		Session  string          `json:"session_id"`
		Turn     string          `json:"turn_id"`
		Agent    string          `json:"agent_id"`
		Tool     string          `json:"tool_name"`
		Call     string          `json:"tool_use_id"`
		CallID   string          `json:"tool_call_id"`
		Input    json.RawMessage `json:"tool_input"`
		Response json.RawMessage `json:"tool_response"`
	}
	if err := json.Unmarshal(event, &e); err != nil {
		return err
	}
	if e.CallID != "" {
		if e.Call != "" && e.Call != e.CallID {
			return errors.New("conflicting native call identities")
		}
		e.Call = e.CallID
	}
	if e.Event != "PostToolUse" || e.Agent != "" || e.Call == "" {
		return errors.New("mirror receipt requires a native main-session PostToolUse event")
	}
	h := "claude"
	if e.Turn != "" {
		h = "codex"
	}
	session := h + ":" + e.Session
	if err := currentSession(session); err != nil {
		return err
	}
	return mirrorLock(session, func() error {
		m, err := loadMirror(session)
		if err != nil {
			return err
		}
		if m.Pending == nil || m.Pending.Tool != e.Tool || m.Pending.Call != e.Call {
			return errors.New("mirror receipt does not match pending call")
		}
		published := m
		err = matchReceiptInput(m, e.Tool, e.Input)
		if err == nil {
			err = applyMirrorReceipt(&published, e.Response)
		}
		if err != nil {
			m.Pending.Refused = err.Error()
			return errors.Join(err, saveMirror(m))
		}
		published.Pending = nil
		return saveMirror(published)
	})
}

// matchReceiptInput ties a receipt's input to the pending call. Claude Code
// hands PostToolUse an Artifact input that is not byte for byte the one
// PreToolUse saw, so an Artifact receipt is matched by the fields that chose
// its destination, which BeginMirror checked against this mirror.
func matchReceiptInput(m Mirror, tool string, input json.RawMessage) error {
	if tool != "Artifact" {
		if m.Pending.InputHash != PageHash(input) {
			return errors.New("receipt input differs from the pending call's")
		}
		return nil
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(input, &args) != nil {
		return errors.New("receipt input is not a JSON object")
	}
	if file := textArg(args, "file_path"); file != m.File {
		return fmt.Errorf("receipt file_path %q is not the prepared snapshot %q", file, m.File)
	}
	if url := textArg(args, "url"); url != m.Page {
		return fmt.Errorf("receipt url %q is not the bound page %q", url, m.Page)
	}
	return nil
}

var errMirrorReceipt = errors.New("mirror receipt is uncertain; operator reconciliation required")

type pageMirrorReceipt struct {
	Error    json.RawMessage `json:"error"`
	Page     string          `json:"page_id"`
	Metadata struct {
		Page string `json:"page_id"`
	} `json:"metadata"`
	Content struct {
		Page string `json:"page_id"`
	} `json:"content"`
	Edit struct {
		Error   json.RawMessage `json:"error"`
		Results []struct {
			Status   string          `json:"status"`
			Code     json.RawMessage `json:"error_code"`
			Ignored  json.RawMessage `json:"ignored_reason"`
			Created  []string        `json:"created_block_ids"`
			Affected []struct {
				ID   string `json:"block_id"`
				Hash string `json:"hash"`
			} `json:"affected_blocks"`
		} `json:"operation_results"`
	} `json:"edit"`
}

func applyMirrorReceipt(m *Mirror, raw json.RawMessage) error {
	if m.Pending.Tool == "Artifact" {
		return applyArtifactReceipt(m, raw)
	}
	var response struct {
		IsError    bool            `json:"isError"`
		Error      json.RawMessage `json:"error"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	if json.Unmarshal(raw, &response) != nil || response.IsError || present(response.Error) {
		return errMirrorReceipt
	}
	var r pageMirrorReceipt
	if json.Unmarshal(response.Structured, &r) != nil || present(r.Error) || present(r.Edit.Error) {
		return errMirrorReceipt
	}
	switch m.Pending.Tool {
	case "mcp__codex_apps__chatgpt_space__create_page":
		return applyPageCreationReceipt(m, r)
	case "mcp__codex_apps__chatgpt_space__create_page_visualization":
		return applyVisualizationReceipt(m, r)
	default:
		return errMirrorReceipt
	}
}

// applyArtifactReceipt reads the Artifact tool's publish result, which names
// the page's url and the published file's path; a refusal is plain text.
func applyArtifactReceipt(m *Mirror, raw json.RawMessage) error {
	var r struct {
		URL  string `json:"url"`
		Path string `json:"path"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Path != m.File || !pageURL.MatchString(r.URL) || m.Page != "" && m.Page != r.URL {
		return errMirrorReceipt
	}
	m.Page = r.URL
	m.PublishedHash = m.Hash
	return nil
}

func applyPageCreationReceipt(m *Mirror, r pageMirrorReceipt) error {
	if !spacePage.MatchString(r.Metadata.Page) || m.Page != "" || r.Content.Page != "" && r.Content.Page != r.Metadata.Page {
		return errMirrorReceipt
	}
	m.Page = r.Metadata.Page
	return nil
}

func applyVisualizationReceipt(m *Mirror, r pageMirrorReceipt) error {
	if r.Page != m.Page || len(r.Edit.Results) != 1 {
		return errMirrorReceipt
	}
	op := r.Edit.Results[0]
	if op.Status != "applied" || present(op.Code) || present(op.Ignored) || len(op.Affected) != 1 {
		return errMirrorReceipt
	}
	b := op.Affected[0]
	if !spacePage.MatchString(b.ID) || b.Hash == "" {
		return errMirrorReceipt
	}
	if m.Block == "" {
		if len(op.Created) != 1 || op.Created[0] != b.ID {
			return errMirrorReceipt
		}
	} else if b.ID != m.Block || len(op.Created) != 0 {
		return errMirrorReceipt
	}
	m.Block, m.BlockHash = b.ID, b.Hash
	m.PublishedHash = m.Hash
	return nil
}

func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }
