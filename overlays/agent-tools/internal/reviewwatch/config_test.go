package reviewwatch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, config string
		ok           bool
	}{
		{"one organization", `{"reviewWatch": {"organizations": ["ngrok-private"]}}`, true},
		{"not enabled", `{}`, false},
		{"no organizations", `{"reviewWatch": {"organizations": []}}`, false},
		{"a search term for an organization", `{"reviewWatch": {"organizations": ["ngrok-private user:x"]}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(c.config), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := Load(path)
			if (err == nil) != c.ok {
				t.Fatalf("Load = %v, %v; want ok %v", got, err, c.ok)
			}
			if c.ok && (!got.allows("NGROK-private") || got.allows("ngrok")) {
				t.Fatalf("%v does not allow its organization alone", got)
			}
		})
	}
}
