package traces

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetTracesProjectsDecodedRowsIntoCallerTimezone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"success","data":{"result":[{"Timestamp":1761550000123456789}]}}`)
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL: server.URL,
		Region:     "ap-south-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	result, _, err := NewGetTracesHandler(server.Client(), cfg)(context.Background(), req, GetTracesArgs{
		TracejsonQuery: []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "svc"}}}},
		StartTimeISO:   "2025-10-27T07:00:00Z",
		EndTimeISO:     "2025-10-27T08:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(io.NopCloser(strings.NewReader(utils.GetTextContent(t, result))))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		t.Fatal(err)
	}
	row := payload["data"].(map[string]any)["result"].([]any)[0].(map[string]any)
	if row["Timestamp"] != json.Number("1761550000123456789") || row["Timestamp_local"] != "2025-10-27T12:56:40+05:30" {
		t.Fatalf("projected row = %v", row)
	}
}

func TestProjectTraceTimesAddsLocalSiblingAndPreservesUTC(t *testing.T) {
	result := map[string]any{"data": []any{map[string]any{"Timestamp": "2026-10-16T19:00:00Z"}}}
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}

	projectTraceTimes(req, result)

	row := result["data"].([]any)[0].(map[string]any)
	if row["Timestamp"] != "2026-10-16T19:00:00Z" || row["Timestamp_local"] != "2026-10-17T00:30:00+05:30" {
		t.Fatalf("projected row = %v", row)
	}
	metadata := result["l9_time"].(map[string]any)
	if metadata["zone"] != "Asia/Kolkata" || metadata["utc_offset"] != "+05:30" {
		t.Fatalf("metadata = %v", metadata)
	}
}

func TestProjectTraceTimesWithoutValidTimezoneIsUnchanged(t *testing.T) {
	for _, req := range []*mcp.CallToolRequest{nil, {}, {Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "not/a-zone"}}}} {
		result := map[string]any{"Timestamp": "2026-10-16T19:00:00Z"}
		projectTraceTimes(req, result)
		if len(result) != 1 || result["Timestamp"] != "2026-10-16T19:00:00Z" {
			t.Fatalf("result = %v", result)
		}
	}
}
