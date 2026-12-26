package loops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testToolText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatal("expected non-empty tool content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestGetLoopRunSummaryAndDrilldown(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if strings.Contains(gotQuery, "stepId=slack_1") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run": map[string]any{"id": "run_1", "status": "completed", "dryRun": true},
				"step": map[string]any{
					"id": "stp_1", "seq": 1, "nodeId": "slack_1", "status": "simulated",
					"input":  map[string]any{"channel": "#ops"},
					"output": map[string]any{"text": "full payload"},
				},
			})
			return
		}
		if strings.Contains(gotQuery, "stepId=missing") {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"templateName": "Daily Digest",
			"run":          map[string]any{"id": "run_1", "status": "completed", "dryRun": true, "durationMs": 500},
			"steps": []map[string]any{
				{"id": "stp_1", "seq": 1, "nodeId": "slack_1", "status": "simulated", "durationMs": 120, "outputPreview": "{\"text\":\"hi\"}"},
			},
		})
	}))
	defer srv.Close()

	h := NewGetLoopRunHandler(srv.Client(), testCfg(srv.URL))

	res, _, err := h(context.Background(), nil, GetLoopRunArgs{RunID: "run_1"})
	if err != nil || res.IsError {
		t.Fatalf("summary failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(gotQuery, "view=summary") {
		t.Fatalf("expected view=summary, got %q", gotQuery)
	}
	if !strings.Contains(testToolText(t, res), `"output_preview"`) {
		t.Fatalf("expected output_preview in summary: %s", testToolText(t, res))
	}

	stepRes, _, err := h(context.Background(), nil, GetLoopRunArgs{RunID: "run_1", StepID: "slack_1"})
	if err != nil || stepRes.IsError {
		t.Fatalf("drilldown failed: res=%+v err=%v", stepRes, err)
	}
	if !strings.Contains(gotQuery, "stepId=slack_1") {
		t.Fatalf("expected stepId=slack_1, got %q", gotQuery)
	}
	if !strings.Contains(testToolText(t, stepRes), `"full payload"`) {
		t.Fatalf("expected full payload in drilldown: %s", testToolText(t, stepRes))
	}

	missRes, _, err := h(context.Background(), nil, GetLoopRunArgs{RunID: "run_1", StepID: "missing"})
	if err != nil || !missRes.IsError {
		t.Fatalf("expected error result for missing step, got res=%+v err=%v", missRes, err)
	}
}
