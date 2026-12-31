package reviewwatch

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/refusal"
)

// repository is an owner/name, as wgn.home.review-watch.repositories takes it.
var repository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// Config is agent-tools' config.json reviewWatch: the GitHub repositories,
// as owner/name, whose pull requests are reviewed. Any other's is ignored.
type Config struct {
	Repositories []string `json:"repositories"`
}

// allows is whether repo is one of the repositories, which GitHub names
// ignoring case.
func (c Config) allows(repo string) bool {
	return slices.ContainsFunc(c.Repositories, func(r string) bool { return strings.EqualFold(r, repo) })
}

// Load reads the Config from the config.json at path, and refuses one that
// names no repository or something that is not one.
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
	if len(c.Repositories) == 0 {
		return Config{}, refusal.New("agent-tools' config %s gives reviewWatch no repositories", path)
	}
	for _, r := range c.Repositories {
		if !repository.MatchString(r) {
			return Config{}, refusal.New("agent-tools' config %s gives reviewWatch %q, not a repository's owner/name", path, r)
		}
	}
	return c, nil
}
