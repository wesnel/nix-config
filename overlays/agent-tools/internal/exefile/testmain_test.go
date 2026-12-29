package exefile_test

import (
	"os"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
)

// These tests are in a package of their own because gitenv imports exefile.
func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}
