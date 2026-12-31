package agentplans

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ArtifactMirrorTargets is every session's bound Artifact. Corrupt records
// refuse classification because an unreadable destination cannot be ruled out.
func ArtifactMirrorTargets() ([]string, error) {
	entries, err := os.ReadDir(MirrorDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result []string
	for _, entry := range entries {
		name := entry.Name()
		stem := strings.TrimSuffix(name, ".json")
		if len(stem) != 64 || strings.Trim(stem, "0123456789abcdef") != "" || name != stem+".json" {
			continue
		}
		page, err := artifactMirrorTarget(name)
		if err != nil {
			return nil, err
		}
		if page != "" {
			result = append(result, page)
		}
	}
	return result, nil
}

func artifactMirrorTarget(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(MirrorDir(), name))
	if err != nil {
		return "", err
	}
	var m Mirror
	if err := json.Unmarshal(data, &m); err != nil {
		return "", err
	}
	if name != PageHash([]byte(m.Session))+".json" || m.File != filepath.Join(MirrorDir(), PageHash([]byte(m.Session))+".html") {
		return "", errors.New("invalid session mirror identity")
	}
	switch {
	case m.Backend == "space" && strings.HasPrefix(m.Session, "codex:") && (m.Page == "" || spacePage.MatchString(m.Page)):
		return "", nil
	case m.Backend == "claude" && strings.HasPrefix(m.Session, "claude:") && (m.Page == "" || pageURL.MatchString(m.Page)):
		return m.Page, nil
	default:
		return "", errors.New("invalid mirror backend or destination")
	}
}
