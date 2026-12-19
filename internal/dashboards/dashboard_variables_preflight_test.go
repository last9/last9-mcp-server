package dashboards

import (
	"context"
	"encoding/json"
	"fmt"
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
		{"static without values", map[string]any{"target": "env", "type": "static"}, "values is required for type \"static\""},
		{"label without source", map[string]any{"target": "env", "type": "label"}, "source is required for type \"label\""},
		{"adhoc without telemetry", map[string]any{"target": "scope", "type": "adhoc"}, "telemetry must be \"metrics\" for type \"adhoc\""},
		{"adhoc with logs telemetry", map[string]any{"target": "scope", "type": "adhoc", "telemetry": "logs"}, "telemetry must be \"metrics\" for type \"adhoc\""},
		{"static values scalar", map[string]any{"target": "env", "type": "static", "values": "prod"}, "values: got string, want an array of strings"},
		{"static values non-string", map[string]any{"target": "env", "type": "static", "values": []any{1}}, "values[0]: got"},
		{"label source boolean", map[string]any{"target": "env", "type": "label", "source": true}, "source: got bool, want a string"},
		{"label matches scalar", map[string]any{"target": "env", "type": "label", "source": "env", "matches": "up"}, "matches: got string, want an array of strings"},
		{"label matches non-string", map[string]any{"target": "env", "type": "label", "source": "env", "matches": []any{1}}, "matches[0]: got"},
		{"label current values scalar", map[string]any{"target": "env", "type": "label", "source": "env", "current_values": "prod"}, "current_values: got string, want an array of strings"},
		{"label current values non-string", map[string]any{"target": "env", "type": "label", "source": "env", "current_values": []any{1}}, "current_values[0]: got"},
		{"adhoc telemetry boolean", map[string]any{"target": "scope", "type": "adhoc", "telemetry": true}, "telemetry: got bool, want a string"},
		{"query field", map[string]any{"type": "label", "target": "env", "source": "env", "query": "label_values(env)"}, "query is unsupported"},
		{"static unknown field", map[string]any{"target": "env", "type": "static", "values": []any{"prod"}, "options": []any{}}, "options is unsupported"},
		{"label unknown field", map[string]any{"target": "env", "type": "label", "source": "env", "regex": "prod.*"}, "regex is unsupported"},
		{"adhoc unknown field", map[string]any{"target": "scope", "type": "adhoc", "telemetry": "metrics", "hide": 1}, "hide is unsupported"},
		{"empty variable", map[string]any{}, "type is required"},
	}
	for _, tc := range tests {
		for _, operation := range []string{"create", "update", "patch", "preview"} {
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
				case "preview":
					args := previewTestArgs()
					args.Dashboard = map[string]any{"name": "Example", "panels": []any{previewTestPanel("p1", "up")}, "variables": []any{tc.variable}}
					result, _, previewErr := NewPreviewDashboardHandler(srv.Client(), cfg)(context.Background(), nil, args)
					if previewErr != nil {
						t.Fatal(previewErr)
					}
					var report map[string]any
					if unmarshalErr := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); unmarshalErr != nil {
						t.Fatal(unmarshalErr)
					}
					err = fmt.Errorf("%v", report["validation"].(map[string]any)["definition_error"])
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

func TestDashboardVariableShapesAreAccepted(t *testing.T) {
	for _, variable := range []map[string]any{
		{"target": "env", "type": "static", "values": []any{"prod"}, "current_values": []any{"prod"}},
		{"target": "env", "type": "label", "source": "env", "matches": []any{"up"}, "current_values": []any{"prod"}},
		{"target": "scope", "type": "adhoc", "telemetry": "metrics", "current_values": []any{"service"}},
	} {
		if err := validateDashboardVariable(variable, "variable"); err != nil {
			t.Errorf("validateDashboardVariable(%v) = %v", variable, err)
		}
	}
}
