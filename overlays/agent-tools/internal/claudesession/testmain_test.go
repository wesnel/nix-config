package claudesession

import (
	"io"
	"os"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
)

// waitEnv, set to 1, makes this test binary a process that runs until its
// standard input closes, for a test that needs a live child whose start it
// saw.
const waitEnv = "CLAUDESESSION_TEST_WAIT"

func TestMain(m *testing.M) {
	if os.Getenv(waitEnv) == "1" {
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	gitenv.Isolate()
	os.Exit(m.Run())
}
