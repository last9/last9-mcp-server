package traces

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetTracesStopsLaunchingChunksAfterClientError(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.Error(w, `{"error":"parse error: invalid JSON pipeline"}`, code)
		}))

		handler := NewGetTracesHandler(server.Client(), testChunkTracesConfig(server.URL))
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{
			TracejsonQuery: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"ServiceName", ""}}},
			},
			StartTimeISO: "1970-01-01T00:00:00Z",
			EndTimeISO:   "1970-01-02T00:00:00Z",
			Limit:        10,
		})
		server.Close()
		if err != nil {
			t.Fatalf("HTTP %d: expected tool execution error, got protocol error: %v", code, err)
		}
		if result == nil || !result.IsError {
			t.Fatalf("HTTP %d: expected IsError=true, got %#v", code, result)
		}
		if n := requests.Load(); n > utils.ParallelCallsLimit {
			t.Fatalf("HTTP %d: %d upstream requests for 24 chunks, want at most %d", code, n, utils.ParallelCallsLimit)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "invalid JSON pipeline") || strings.Contains(text, "context canceled") {
			t.Fatalf("HTTP %d: expected the upstream client error, got %s", code, text)
		}
	}
}
