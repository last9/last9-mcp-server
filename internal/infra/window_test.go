package infra

import (
	"context"
	"encoding/json"
	"fmt"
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

// Out-of-range lookbacks, negatives included, must fail loudly rather than
// silently fall back to the default window. Zero means "not set".
func TestInfraToolsRejectOutOfRangeLookback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	cfg := testInfraConfig(srv.URL)

	calls := map[string]func(lookback float64) (*mcp.CallToolResult, error){
		"get_hosts": func(lookback float64) (*mcp.CallToolResult, error) {
			res, _, err := NewGetHostsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{LookbackMinutes: lookback})
			return res, err
		},
		"get_kubernetes_workloads": func(lookback float64) (*mcp.CallToolResult, error) {
			res, _, err := NewGetKubernetesWorkloadsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetKubernetesWorkloadsArgs{LookbackMinutes: lookback})
			return res, err
		},
	}
	cases := []struct {
		lookback float64
		wantErr  bool
	}{
		{-5, true},
		{-1, true},
		{0, false},
		{0.5, true},
		{1, false},
		{1440, false},
		{1441, true},
	}
	for name, call := range calls {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s/%v", name, tc.lookback), func(t *testing.T) {
				res, err := call(tc.lookback)
				if err != nil {
					t.Fatalf("handler error: %v", err)
				}
				if res.IsError != tc.wantErr {
					t.Fatalf("IsError = %v, want %v (%s)", res.IsError, tc.wantErr, res.Content[0].(*mcp.TextContent).Text)
				}
			})
		}
	}
}
