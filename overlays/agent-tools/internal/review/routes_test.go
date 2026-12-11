package review

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/routes"
)

// The reply's routes are held to the routes a focused review exists for.
func TestSchemaRoutes(t *testing.T) {
	t.Parallel()
	var schema struct {
		Required   []string `json:"required"`
		Properties struct {
			Routes struct {
				Items struct {
					Properties struct {
						Route struct {
							Enum []string `json:"enum"`
						} `json:"route"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"routes"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(schema.Required, "routes") || !slices.Equal(schema.Properties.Routes.Items.Properties.Route.Enum, routes.Known) {
		t.Errorf("schema %+v, want routes required, of %v", schema, routes.Known)
	}
	if !strings.Contains(Contract, "## Routes") || !strings.Contains(Contract, `"routes": [`) {
		t.Error("the contract does not ask for routes")
	}
}
