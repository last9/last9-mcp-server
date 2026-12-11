package dashboards

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDashboardWritesRejectInvalidVariablesBeforeIO(t *testing.T) {
	tests := []struct {
		name     string
		variable map[string]any
		want     string
	}{
		{"missing target", map[string]any{"type": "label", "source": "env"}, "target is required"},
		{"query field", map[string]any{"type": "label", "target": "env", "source": "env", "query": "label_values(env)"}, "query is unsupported"},
		{"empty variable", map[string]any{}, "type is required"},
	}
	for _, tc := range tests {
		for _, operation := range []string{"create", "update", "patch"} {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					t.Errorf("invalid variable made an API call: %s %s", r.Method, r.URL.Path)
				}))
				t.Cleanup(srv.Close)

				dashboard, err := json.Marshal(map[string]any{
					"name": "Example", "panels": []any{previewTestPanel("p1", "up")}, "variables": []any{tc.variable},
				})
				if err != nil {
					t.Fatal(err)
				}
				cfg := testDashboardConfig(srv.URL)
				switch operation {
				case "create":
					_, _, err = NewCreateDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, CreateDashboardArgs{DashboardRequest: DashboardRequest{Dashboard: dashboard}})
				case "update":
					_, _, err = NewUpdateDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{ID: "dash-1", DashboardRequest: DashboardRequest{Dashboard: dashboard}})
				case "patch":
					_, _, err = NewPatchDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, PatchDashboardArgs{ID: "dash-1", Ops: []PatchDashboardOp{{Op: "set_variable", Variable: tc.variable}}})
				}
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want diagnostic containing %q", err, tc.want)
				}
				if got := requests.Load(); got != 0 {
					t.Fatalf("upstream requests = %d, want 0", got)
				}
			})
		}
	}
}
