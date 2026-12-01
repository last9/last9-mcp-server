package traces

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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
