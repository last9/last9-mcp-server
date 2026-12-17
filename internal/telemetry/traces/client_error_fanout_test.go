package traces

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// Chunks 1–5 finish in order only once requests 6–10 have started, so a
// merge loop that refills a slot on each success before it reads chunk 6's
// 400 sends four more requests than the parallel limit.
func TestGetTracesDoesNotRefillAfterLaterClientError(t *testing.T) {
	const dayEndSec = 24 * 3600
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// The server only notices a cancelled client once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		end, _ := strconv.Atoi(r.URL.Query().Get("end"))
		chunkNum := int32((dayEndSec-end)/3600 + 1)
		switch {
		case chunkNum == 6:
			http.Error(w, `{"error":"parse error: invalid JSON pipeline"}`, http.StatusBadRequest)
			return
		case chunkNum < 6:
			deadline := time.After(2 * time.Second)
			for requests.Load() < chunkNum+5 {
				select {
				case <-r.Context().Done():
					return
				case <-deadline:
					t.Errorf("chunk %d: gave up waiting for request %d", chunkNum, chunkNum+5)
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(traceAPIResponse(1)))
	}))
	defer server.Close()

	handler := NewGetTracesHandler(server.Client(), testChunkTracesConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{
		TracejsonQuery: []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"ServiceName", ""}}},
		},
		StartTimeISO: "1970-01-01T00:00:00Z",
		EndTimeISO:   "1970-01-02T00:00:00Z",
		Limit:        10,
	})
	if err != nil {
		t.Fatalf("expected tool execution error, got protocol error: %v", err)
	}
	if n := requests.Load(); n > utils.ParallelCallsLimit {
		t.Fatalf("%d upstream requests after chunk 6 returned 400, want at most %d", n, utils.ParallelCallsLimit)
	}
	if result == nil || !result.IsError {
		t.Fatalf("expected IsError=true, got %#v", result)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "invalid JSON pipeline") || strings.Contains(text, "context canceled") {
		t.Fatalf("expected the upstream client error, got %s", text)
	}
}
