package dashboards

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDashboardDistinctIndexesSingleRateLimit(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("rate_limit=%t", failFirst), func(t *testing.T) {
			const targets = 10
			doc := benchLogUUIDDashboard(targets, "")
			indexes := make([]map[string]string, targets)
			for i, raw := range doc["panels"].([]any) {
				id := fmt.Sprintf("%08d-2222-3333-4444-555555555555", i+1)
				raw.(map[string]any)["queries"].([]any)[0].(map[string]any)["index_name"] = id
				indexes[i] = map[string]string{"id": id, "name": fmt.Sprintf("logs_%d", i)}
			}
			var lookups, queries atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/logs_settings/physical_indexes":
					if lookups.Add(1) == 1 && failFirst {
						time.Sleep(200 * time.Millisecond)
						http.Error(w, "brief rate limit", http.StatusTooManyRequests)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"properties": indexes})
				case r.Method == http.MethodPost:
					queries.Add(1)
					_, _ = w.Write([]byte(`{"data":{"result":[{"metric":{},"values":[[1,"2"]]}]}}`))
				default:
					http.Error(w, "unexpected", http.StatusNotFound)
				}
			}))
			defer srv.Close()
			handler := NewValidateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ValidateDashboardArgs{
				DashboardDefinition: doc,
				StartTimeISO:        "2026-09-10T08:00:00Z",
				EndTimeISO:          "2026-09-10T09:00:00Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			var report map[string]any
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
				t.Fatal(err)
			}
			withData := 0
			for _, raw := range report["panels"].([]any) {
				if raw.(map[string]any)["targets"].([]any)[0].(map[string]any)["status"] == "valid_with_data" {
					withData++
				}
			}
			want := targets
			if failFirst {
				want--
			}
			t.Logf("successful panels=%d queries=%d settings=%d", withData, queries.Load(), lookups.Load())
			if withData != want || queries.Load() != int32(want) {
				t.Fatalf("successful panels=%d queries=%d; want %d each after one temporary failure", withData, queries.Load(), want)
			}
		})
	}
}
