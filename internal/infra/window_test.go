package infra

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Both tools anchor their window to utils.Now so evals pinned with
// LAST9_FAKE_NOW_ISO resolve the same window as the rest of the server.
func TestInfraToolsAnchorWindowToQueryClock(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	t.Setenv(utils.FakeNowEnv, "2026-02-09T16:04:05Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	cfg := testInfraConfig(srv.URL)

	calls := map[string]func() (*mcp.CallToolResult, error){
		"get_hosts": func() (*mcp.CallToolResult, error) {
			res, _, err := NewGetHostsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{LookbackMinutes: 30})
			return res, err
		},
		"get_kubernetes_workloads": func() (*mcp.CallToolResult, error) {
			res, _, err := NewGetKubernetesWorkloadsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetKubernetesWorkloadsArgs{LookbackMinutes: 30})
			return res, err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			res, err := call()
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			var out struct {
				Window map[string]string `json:"window"`
			}
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if out.Window["start_time_iso"] != "2026-02-09T15:34:05Z" || out.Window["end_time_iso"] != "2026-02-09T16:04:05Z" {
				t.Fatalf("window = %v, want 15:34:05Z..16:04:05Z", out.Window)
			}
		})
	}
}
