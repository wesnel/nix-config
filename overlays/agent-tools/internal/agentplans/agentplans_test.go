package agentplans

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/hostpaths"
)

func TestPaths(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	e := env.New(t.TempDir(), "XDG_STATE_HOME="+state)
	if Dir(e) != filepath.Join(state, "agent-plans") || Session(e) != filepath.Join(state, "agent-plans", "session") {
		t.Errorf("dir %s, session %s", Dir(e), Session(e))
	}
	// A build that bakes the directories in takes neither from the
	// environment.
	baked := t.TempDir()
	e = e.Set(hostpaths.TestBaked(filepath.Join(baked, "config"), filepath.Join(baked, "state"))...)
	if Dir(e) != filepath.Join(baked, "state", "agent-plans") {
		t.Errorf("baked: dir %s", Dir(e))
	}
}

// The targets are agentPlans in agent-tools' config.json, which the llm
// module writes from the machine's options, null where one is unset.
func TestLoadTargets(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.json")
	e := env.New(t.TempDir(), "AGENT_TOOLS_CONFIG="+file)
	if _, err := LoadTargets(e); err == nil || !strings.Contains(err.Error(), file) {
		t.Errorf("without the file: %v", err)
	}
	for _, c := range []struct{ body, space string }{
		{`{"agentPlans": {"spacePage": "page_0123abcd"}}`, "page_0123abcd"},
		{`{"agentPlans": {"spacePage": null}}`, ""},
		{`{"plans": {}}`, ""},
	} {
		os.WriteFile(file, []byte(c.body), 0o600)
		if got, err := LoadTargets(e); got.SpacePage != c.space || err != nil {
			t.Errorf("%s: %+v %v", c.body, got, err)
		}
	}
	for _, body := range []string{`{"agentPlans": {"spacePage": "page/../x"}}`, `{"agentPlans": {"spacePage": ""}}`,
		`not json`, `{"agentPlans": {"spacePage": ["x"]}}`} {
		os.WriteFile(file, []byte(body), 0o600)
		if got, err := LoadTargets(e); got != (Targets{}) || err == nil {
			t.Errorf("%s: %+v %v", body, got, err)
		}
	}
}
