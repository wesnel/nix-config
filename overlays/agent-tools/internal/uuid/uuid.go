// Package uuid makes random (version 4) UUIDs.
package uuid

import (
	"crypto/rand"
	"fmt"
	"regexp"
)

var form = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// Valid reports whether s is a UUID of any version in the form New gives.
func Valid(s string) bool { return form.MatchString(s) }

// New is a random UUID in its lower-case hyphenated form.
func New() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
