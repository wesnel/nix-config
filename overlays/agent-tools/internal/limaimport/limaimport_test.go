package limaimport

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

func TestParseName(t *testing.T) {
	for _, s := range []string{"work", "ngrok-agent.v4_2", "0", strings.Repeat("a", 64)} {
		if _, err := ParseName(s); err != nil {
			t.Errorf("ParseName(%q) = %v", s, err)
		}
	}
	for _, s := range []string{"", ".hidden", "-flag", "Work", "a/b", "../x", "a b", "a\x00", strings.Repeat("a", 65), "work.bundle/"} {
		if _, err := ParseName(s); !errors.Is(err, ErrName) {
			t.Errorf("ParseName(%q) = %v, want ErrName", s, err)
		}
	}
}
