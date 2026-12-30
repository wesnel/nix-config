// Package claudesession reads the record Claude Code keeps of each session
// it runs, ~/.claude/sessions/<PID>.json, and finds the session a process
// runs in. The record's format is Claude Code's own and undocumented, so
// this package is the one place that names its fields.
package claudesession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
)

// Record is what this package reads of one session's record.
type Record struct {
	// PID is the Claude Code process running the session.
	PID       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	// Cwd is the directory the session works in.
	Cwd string `json:"cwd"`
	// Name is the session's SendMessage address, "" for one unnamed.
	Name string `json:"name"`
	// Written is when Claude Code last wrote the record.
	Written time.Time `json:"-"`
}

// Dir is where Claude Code keeps its records under $HOME in e, "" where e
// names no home.
func Dir(e env.Env) string {
	home := e.Get("HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "sessions")
}

// Records are the records in dir. One that does not parse or names no
// process is skipped, as is a missing dir.
func Records(dir string) []Record {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var records []Record
	for _, file := range files {
		if r, ok := read(file); ok {
			records = append(records, r)
		}
	}
	return records
}

func read(file string) (Record, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return Record{}, false
	}
	info, err := os.Stat(file)
	if err != nil {
		return Record{}, false
	}
	r := Record{Written: info.ModTime()}
	if json.Unmarshal(data, &r) != nil || r.PID <= 0 {
		return Record{}, false
	}
	return r, true
}

// Process is a running process's parent and when it started.
type Process struct {
	Parent  int
	Started time.Time
}

// Caller is the ID of the Claude Code session process pid runs in: that of
// the record in dir of pid or, failing that, of its nearest ancestor that
// has one, as process gives each one's parent. It is "" where none has.
//
// A record outlives a session that crashed, and the system gives its
// process ID to a later process, so a record written before its process
// started is another process's and is skipped.
func Caller(dir string, process func(pid int) (Process, bool), pid int) string {
	// Each step goes to a process that started earlier, but a table read
	// while processes come and go need not be a tree, so the walk is
	// bounded by more ancestors than any session has.
	for range 64 {
		p, ok := process(pid)
		if !ok {
			return ""
		}
		r, ok := read(filepath.Join(dir, strconv.Itoa(pid)+".json"))
		if ok && r.PID == pid && r.SessionID != "" && !r.Written.Before(p.Started) {
			return r.SessionID
		}
		pid = p.Parent
	}
	return ""
}
