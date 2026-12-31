package reviewwatch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// configured is what Load makes of a config.json whose reviewWatch names
// repositories.
func configured(t *testing.T, repositories ...string) Config {
	t.Helper()
	data, err := json.Marshal(map[string]any{"reviewWatch": map[string]any{"repositories": repositories}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoad(t *testing.T) {
	t.Parallel()
	t.Run("allows the repositories it names alone", func(t *testing.T) {
		t.Parallel()
		c := configured(t, "ngrok-private/agent", "wesnel/nix-config")
		for repo, want := range map[string]bool{
			"NGROK-private/Agent": true, "wesnel/nix-config": true,
			"ngrok-private/other": false, "wesnel/agent": false, "ngrok-private": false,
		} {
			if got := c.allows(repo); got != want {
				t.Errorf("allows(%q) = %v, want %v", repo, got, want)
			}
		}
	})
	for _, c := range []struct{ name, config string }{
		{"not enabled", `{}`},
		{"no repositories", `{"reviewWatch": {"repositories": []}}`},
		{"an organization", `{"reviewWatch": {"repositories": ["ngrok-private"]}}`},
		{"an owner GitHub does not allow", `{"reviewWatch": {"repositories": ["_owner/agent"]}}`},
		{"a path below a repository", `{"reviewWatch": {"repositories": ["ngrok-private/agent/pulls"]}}`},
		{"a search term after a repository", `{"reviewWatch": {"repositories": ["ngrok-private/agent user:x"]}}`},
	} {
		t.Run("refuses "+c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(c.config), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := Load(path)
			var refused refusal.Refusal
			if !errors.As(err, &refused) {
				t.Fatalf("Load = %v, %v, want a refusal", got, err)
			}
		})
	}
}
