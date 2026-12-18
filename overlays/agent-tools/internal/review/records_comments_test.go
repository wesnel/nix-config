package review

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/record"
)

func TestFindingComments(t *testing.T) {
	t.Parallel()
	t.Run("deleted node preserves readable sibling", func(t *testing.T) {
		t.Parallel()
		// GitHub is external; its response may contain data and node errors together.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":{"nodes":[null,{"id":"LIVE","body":"Edited in GitHub","url":"https://github.com/o/r/pull/1#discussion_r2","pullRequestReview":{"state":"PENDING"}}]},"errors":[{"type":"NOT_FOUND","path":["nodes",0],"message":"Could not resolve node"}]}`)
		}))
		t.Cleanup(server.Close)
		ctx := gh.WithAPI(env.With(t.Context(), env.New(t.TempDir(), "GH_TOKEN=test-token")), server.URL)
		comments := map[string]*ShowFindingComment{
			"DELETED": {ID: "DELETED", State: "unknown"},
			"LIVE":    {ID: "LIVE", State: "unknown"},
		}
		readFindingComments(ctx, []string{"DELETED", "LIVE"}, comments)
		if got := comments["DELETED"]; got.State != "deleted" || got.Body != "" {
			t.Errorf("deleted comment = %+v; want deleted", got)
		}
		if got := comments["LIVE"]; got.State != "pending" || got.Body != "Edited in GitHub" || got.URL != "https://github.com/o/r/pull/1#discussion_r2" {
			t.Errorf("live comment = %+v; want pending with live body and URL", got)
		}
	})
}

func TestFindingCommentBatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ ids, calls int }{{0, 0}, {1, 1}, {100, 1}, {101, 2}} {
		t.Run(fmt.Sprint(tc.ids), func(t *testing.T) {
			t.Parallel()
			r := &ShowRange{Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
			p := &record.PR{}
			for i := 0; i < tc.ids; i++ {
				finding, comment := fmt.Sprintf("F%d", i), fmt.Sprintf("C%d", i)
				r.Findings = append(r.Findings, ShowFinding{Finding: finding})
				p.Threads = append(p.Threads, record.Thread{Finding: r.Base + ".." + r.Head + " " + finding, Comment: comment})
			}
			if tc.ids > 0 {
				r.Findings = append(r.Findings, ShowFinding{Finding: "duplicate"})
				p.Threads = append(p.Threads, record.Thread{Finding: r.Base + ".." + r.Head + " duplicate", Comment: "C0"})
			}
			r.Findings = append(r.Findings, ShowFinding{Finding: "foreign"})
			p.Threads = append(p.Threads, record.Thread{Finding: strings.Repeat("c", 40) + ".." + r.Head + " foreign", Comment: "FOREIGN"})
			calls := 0
			seen := map[string]bool{}
			s := productionSeams()
			// GitHub is external; count the requested IDs without a network request.
			s.graphQL = func(_ context.Context, _ string, variables map[string]any, _ any) error {
				calls++
				ids := variables["ids"].([]string)
				if len(ids) == 0 || len(ids) > 100 {
					t.Errorf("batch contains %d IDs", len(ids))
				}
				for _, id := range ids {
					if seen[id] || id == "FOREIGN" {
						t.Errorf("duplicate or foreign ID requested: %s", id)
					}
					seen[id] = true
				}
				return nil
			}
			showFindingComments(context.WithValue(t.Context(), seamsKey{}, s), r, p)
			if calls != tc.calls || len(seen) != tc.ids {
				t.Errorf("got %d requests for %d distinct IDs; want %d requests for %d IDs", calls, len(seen), tc.calls, tc.ids)
			}
			if r.Findings[len(r.Findings)-1].Comment != nil {
				t.Error("foreign range linked")
			}
		})
	}
}
