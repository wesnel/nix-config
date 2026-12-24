// Package exefile writes programs this process then runs.
package exefile

import (
	"os"
	"syscall"
)

// Write writes content to path as a program its owner can run. Use it, not
// os.WriteFile, for a program this process runs: a child another goroutine
// forks during that write holds the file open for writing until it execs,
// and Linux refuses to run the file meanwhile (ETXTBSY).
func Write(path, content string) error {
	return WithoutForks(func() error {
		return os.WriteFile(path, []byte(content), 0o700) //nolint:gosec // its owner runs it
	})
}

// WithoutForks runs write while this process starts no child, so none
// inherits a file write opens and closes. A write that starts a program
// deadlocks.
func WithoutForks(write func() error) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return write()
}
