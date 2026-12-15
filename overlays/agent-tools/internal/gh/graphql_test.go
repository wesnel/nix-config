package gh

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
)

func BenchmarkMissingNodes(b *testing.B) {
	for _, missing := range []int{1, 50} {
		b.Run(fmt.Sprint(missing), func(b *testing.B) {
			nodes := make([]any, missing)
			failures := make([]graphQLFailure, missing)
			for i := range missing {
				failures[i] = graphQLFailure{Type: "NOT_FOUND", Path: []json.RawMessage{json.RawMessage(`"nodes"`), json.RawMessage(fmt.Sprint(i))}}
			}
			for range 50 {
				nodes = append(nodes, map[string]string{"body": strings.Repeat("a", 4096)})
			}
			data, err := json.Marshal(map[string]any{"nodes": nodes})
			if err != nil {
				b.Fatal(err)
			}
			response := &graphQLError{data: data, failures: failures}
			b.ReportAllocs()
			for b.Loop() {
				var out struct{ Nodes []json.RawMessage }
				if err := DecodeMissingNodes(response, &out); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestMissingNodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data, failures string
		accept               bool
	}{
		{"node", `{"node":null,"kept":"value"}`, `[{"type":"NOT_FOUND","path":["node"]}]`, true},
		{"nodes", `{"nodes":[{"id":"LIVE"},null],"kept":"value"}`, `[{"type":"NOT_FOUND","path":["nodes",1]}]`, true},
		{"multiple missing", `{"nodes":[null,null],"kept":"value"}`, `[{"type":"NOT_FOUND","path":["nodes",0]},{"type":"NOT_FOUND","path":["nodes",1]}]`, true},
		{"message alone", `{"node":null}`, `[{"message":"NOT_FOUND: could not resolve node"}]`, false},
		{"forbidden", `{"node":null}`, `[{"type":"FORBIDDEN","path":["node"]}]`, false},
		{"mixed errors", `{"nodes":[null,null]}`, `[{"type":"NOT_FOUND","path":["nodes",0]},{"type":"FORBIDDEN","path":["nodes",1]}]`, false},
		{"missing path", `{"node":null}`, `[{"type":"NOT_FOUND"}]`, false},
		{"other field", `{"repository":null}`, `[{"type":"NOT_FOUND","path":["repository"]}]`, false},
		{"nested path", `{"node":{"body":null}}`, `[{"type":"NOT_FOUND","path":["node","body"]}]`, false},
		{"non null node", `{"node":{"id":"LIVE"}}`, `[{"type":"NOT_FOUND","path":["node"]}]`, false},
		{"absent node", `{}`, `[{"type":"NOT_FOUND","path":["node"]}]`, false},
		{"non null entry", `{"nodes":[{"id":"LIVE"}]}`, `[{"type":"NOT_FOUND","path":["nodes",0]}]`, false},
		{"null collection", `{"nodes":null}`, `[{"type":"NOT_FOUND","path":["nodes",0]}]`, false},
		{"out of range", `{"nodes":[null]}`, `[{"type":"NOT_FOUND","path":["nodes",1]}]`, false},
		{"negative index", `{"nodes":[null]}`, `[{"type":"NOT_FOUND","path":["nodes",-1]}]`, false},
		{"null index", `{"nodes":[null]}`, `[{"type":"NOT_FOUND","path":["nodes",null]}]`, false},
		{"fractional index", `{"nodes":[null]}`, `[{"type":"NOT_FOUND","path":["nodes",0.5]}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// GitHub is external; the HTTP fixture exercises its partial-response envelope.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"data":%s,"errors":%s}`, tc.data, tc.failures)
			}))
			t.Cleanup(server.Close)
			ctx := WithAPI(env.With(t.Context(), env.New(t.TempDir(), "GH_TOKEN=test-token")), server.URL)
			var out struct {
				Kept  string
				Nodes []*struct{ ID string }
			}
			err := GraphQL(ctx, "query { nodes(ids: []) { id } }", nil, &out)
			if err == nil || out.Kept != "" || out.Nodes != nil {
				t.Fatalf("ordinary GraphQL decoded partial error data: %+v, %v", out, err)
			}
			decoded := DecodeMissingNodes(err, &out)
			if tc.accept {
				if decoded != nil || out.Kept != "value" {
					t.Fatalf("missing node data lost: %+v, %v", out, decoded)
				}
				if tc.name == "nodes" && (len(out.Nodes) != 2 || out.Nodes[0] == nil || out.Nodes[0].ID != "LIVE" || out.Nodes[1] != nil) {
					t.Fatalf("partial nodes changed: %+v", out.Nodes)
				}
			} else if decoded != err || out.Kept != "" || out.Nodes != nil {
				t.Fatalf("unsafe partial data accepted: %+v, %v", out, decoded)
			}
		})
	}
}
