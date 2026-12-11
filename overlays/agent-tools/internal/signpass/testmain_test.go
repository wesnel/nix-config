package signpass

import (
	"os"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/gitenv/gitenvtest"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	cleanup := gitenvtest.IsolateUser()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
