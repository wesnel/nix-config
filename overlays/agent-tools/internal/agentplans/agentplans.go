// Package agentplans manages plan mirror destinations and session ownership
// under the host's XDG state directory.
package agentplans

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/repos"
)

// Dir is the mirrors' state directory, $XDG_STATE_HOME/agent-plans in e.
func Dir(e env.Env) string { return filepath.Join(hostpaths.StateHome(e), "agent-plans") }

// PageHash is the hex SHA-256 of a page's bytes.
func PageHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SpaceStateFile is where plan-dash refresh records the thread and the block
// it publishes the Space page in, which the guard keeps sessions from
// writing.
func SpaceStateFile(e env.Env) string { return filepath.Join(Dir(e), "space.json") }

// RefreshStateFile is where plan-dash refresh keeps what it last reported, so
// that it reports only a change. Removing it makes the next refresh report.
func RefreshStateFile(e env.Env) string { return filepath.Join(Dir(e), "refresh.json") }

// MaxSnapshot is the most bytes of HTML a published plan page may hold: the
// Space create_page_visualization tool's limit on its html, which the
// Claude mirrors keep too.
const MaxSnapshot = 256 << 10

// Session is the session's working directory, which holds its settings.
func Session(e env.Env) string { return filepath.Join(Dir(e), "session") }

// Targets are where the dashboard is published, each "" where the machine
// sets none: "agentPlans" in agent-tools' config.json, which the llm
// module writes from wgn.home.llm.agentPlans. The file is the operator's,
// read-only and guarded, so no session can point publication elsewhere.
type Targets struct {
	// ClaudePage is the Agent plans artifact's claude.ai URL.
	ClaudePage string `json:"claudePage"`
	// SpacePage is the ID of the ChatGPT Space page plan-dash refresh
	// publishes to.
	SpacePage string `json:"spacePage"`
}

var (
	// pageURL is an artifact's claude.ai URL, and nothing after its ID.
	pageURL = regexp.MustCompile(`^https://claude\.ai/(?:code/)?artifact/[A-Za-z0-9-]{1,100}$`)
	// spacePage is a Space page's ID, as read_page takes it.
	spacePage = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	// artifactIcon is the Artifact tool's icon: one short generic word.
	artifactIcon = regexp.MustCompile(`^[a-z]{1,40}$`)
)

// LoadTargets reads Targets from the config e names, refusing a value that
// is set but not the shape of its kind.
func LoadTargets(e env.Env) (Targets, error) {
	file := repos.Path(e)
	data, err := os.ReadFile(file)
	if err != nil {
		return Targets{}, fmt.Errorf("the Agent plans targets: %w", err)
	}
	var config struct {
		AgentPlans struct {
			ClaudePage *string `json:"claudePage"`
			SpacePage  *string `json:"spacePage"`
		} `json:"agentPlans"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return Targets{}, fmt.Errorf("%s: %w", file, err)
	}
	var t Targets
	if p := config.AgentPlans.ClaudePage; p != nil {
		if !pageURL.MatchString(*p) {
			return Targets{}, fmt.Errorf("%s: agentPlans.claudePage is not an artifact's claude.ai URL, https://claude.ai/artifact/ID", file)
		}
		t.ClaudePage = *p
	}
	if p := config.AgentPlans.SpacePage; p != nil {
		if !spacePage.MatchString(*p) {
			return Targets{}, fmt.Errorf("%s: agentPlans.spacePage is not a Space page's ID", file)
		}
		t.SpacePage = *p
	}
	return t, nil
}
