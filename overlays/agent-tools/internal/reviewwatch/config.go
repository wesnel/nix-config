package reviewwatch

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/record"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// Config is agent-tools' config.json reviewWatch: the GitHub organizations
// whose pull requests are reviewed. Any other's is ignored.
type Config struct {
	Organizations []string `json:"organizations"`
}

// allows is whether owner is one of the organizations, which GitHub names
// ignoring case.
func (c Config) allows(owner string) bool {
	return slices.ContainsFunc(c.Organizations, func(o string) bool { return strings.EqualFold(o, owner) })
}

// Load reads the Config from the config.json at path, and refuses one that
// names no organization or something that is not one.
func Load(path string) (Config, error) {
	var file struct {
		ReviewWatch *Config `json:"reviewWatch"`
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		return Config{}, fmt.Errorf("reading agent-tools' config: %w", err)
	}
	if file.ReviewWatch == nil {
		return Config{}, refusal.New("review-watch is not enabled on this host: agent-tools' config %s has no reviewWatch", path)
	}
	c := *file.ReviewWatch
	if len(c.Organizations) == 0 {
		return Config{}, refusal.New("agent-tools' config %s gives reviewWatch no organizations", path)
	}
	for _, o := range c.Organizations {
		if !record.ValidName(o) {
			return Config{}, refusal.New("agent-tools' config %s gives reviewWatch %q, not an organization's name", path, o)
		}
	}
	return c, nil
}
