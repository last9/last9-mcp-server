package rum

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetRUMNetworkConcurrentAndSamplesWarning(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"p95"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"endpoint": "GET /orders/:id", "host": "api.example.com", "n": 20, "p95": 420000000.0},
				{"endpoint": "POST /pay", "host": "api.example.com", "n": 10, "p95": 800000000.0},
			}))
		case strings.Contains(body, `"skipped"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"endpoint": "POST /pay", "host": "api.example.com", "status": "STATUS_CODE_ERROR", "skipped": "cross_origin", "n": 3},
			}))
		default:
			http.Error(w, "samples failed", http.StatusGatewayTimeout)
		}
	})

	res, _, err := NewGetRUMNetworkHandler(client, cfg)(context.Background(), nil, GetRUMNetworkArgs{App: "web-app"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Endpoints []endpointStat `json:"endpoints"`
		Warnings  []string       `json:"_warnings"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Endpoints) != 2 || out.Endpoints[0].Endpoint != "POST /pay" || !out.Endpoints[0].CrossOrigin || out.Endpoints[0].ErrorRatePct != 30 {
		t.Fatalf("endpoints = %+v", out.Endpoints)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "sample_trace_id") {
		t.Fatalf("warnings = %v", out.Warnings)
	}
}
