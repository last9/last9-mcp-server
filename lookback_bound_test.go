package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/signingkeys"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Issue #496: an oversized lookback must reach the client as a prompt isError result,
// with no upstream request, through the registered tool rather than the bare handler.
func TestRegisteredServiceLogsRejectsOversizedLookbackWithoutUpstreamCall(t *testing.T) {
	cases := []struct {
		name     string
		lookback float64
		wantErr  bool
		wantText string
		wantReqs int32
	}{
		{name: "valid", lookback: 60, wantText: `"count":1`, wantReqs: 1},
		{name: "oversized", lookback: 10000000, wantErr: true, wantText: "between 1 and 527040 (366 days)", wantReqs: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != constants.EndpointLogSearch {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected request", http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"query_result": map[string]any{"status": "success", "data": map[string]any{"resultType": "streams", "result": []any{
					map[string]any{"stream": map[string]any{}, "values": []any{[]any{"1700000000000000000", "line"}}},
				}}}})
			}))
			t.Cleanup(upstream.Close)

			server := newRegisterTestServer(t)
			cfg := models.Config{
				APIBaseURL:      upstream.URL,
				UseLogSearchAPI: true,
				TokenManager:    &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
				ToolFilter:      toolsets.Filter{Tools: toolsets.Set{"get_service_logs": {}}},
				SigningKeys:     signingkeys.Keys{Confirmation: signingkeys.Key{Bytes: []byte("test-confirmation-key")}},
			}
			if _, err := registerTools(server, cfg, upstream.Client()); err != nil {
				t.Fatal(err)
			}
			clientTransport, serverTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = serverSession.Close() })
			session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			result, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "get_service_logs",
				Arguments: map[string]any{"service_name": "checkout-api", "lookback_minutes": tc.lookback},
			})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if result.IsError != tc.wantErr || !strings.Contains(toolResultText(result), tc.wantText) {
				t.Fatalf("isError = %v, text = %q; want isError %v containing %q", result.IsError, toolResultText(result), tc.wantErr, tc.wantText)
			}
			if got := requests.Load(); got != tc.wantReqs {
				t.Fatalf("upstream requests = %d, want %d", got, tc.wantReqs)
			}
		})
	}
}
