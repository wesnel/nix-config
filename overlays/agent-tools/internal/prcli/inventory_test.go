package prcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
)

func TestInventoryCommand(t *testing.T) {
	t.Parallel()
	// GitHub is represented by a local server; this command must not need a checkout.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string
			Variables struct{ Owner, Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Method != http.MethodPost || r.URL.Path != "/graphql" || request.Variables.Owner != "owner" || request.Variables.Name != "repo" || !strings.Contains(request.Query, "states: [OPEN]") {
			t.Errorf("unexpected inventory request: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"repository":{"nameWithOwner":"owner/repo","pullRequests":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
	}))
	t.Cleanup(server.Close)
	e := env.Process().Set("PR_LOOP_SESSION=", "GH_TOKEN=test-token").In(t.TempDir())
	ctx := gh.WithAPI(env.With(t.Context(), e), server.URL)
	var out, errOut bytes.Buffer
	code := Run(ctx, "list", []string{"--repo", "owner/repo"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"pullRequests": []`) || !strings.Contains(out.String(), `"repository": "owner/repo"`) {
		t.Fatalf("exit %d; stdout %s; stderr %s", code, &out, &errOut)
	}
}
