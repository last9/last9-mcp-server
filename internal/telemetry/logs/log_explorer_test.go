package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func logExplorerResult(t *testing.T, text string) *mcp.CallToolResult {
	t.Helper()
	return &mcp.CallToolResult{
		Meta:    mcp.Meta{"reference_url": "https://app.last9.io/logs?x=1"},
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

func TestLogExplorerContentRows(t *testing.T) {
	text := `{"service":"api","start_time":"2026-01-01T00:00:00Z","end_time":"2026-01-01T01:00:00Z","count":2,
		"total_matching_lines":9,"logs_truncated":true,"l9_time":{"zone":"UTC"},
		"rows":[{"time_utc":"2026-01-01T00:00:01Z","severity":"ERROR","message":"boom","attributes":{"k":"v"}},
		        {"time_utc":"2026-01-01T00:00:02Z","severity":"INFO","message":"ok"}]}`
	got := LogExplorerContent(context.Background(), logExplorerResult(t, text))
	if got == nil {
		t.Fatal("LogExplorerContent() = nil, want rows envelope")
	}
	want := map[string]any{
		"mode": "rows", "service": "api", "start_time": "2026-01-01T00:00:00Z", "end_time": "2026-01-01T01:00:00Z",
		"count": float64(2), "total_matching_lines": float64(9), "logs_truncated": true,
		"l9_time": map[string]any{"zone": "UTC"}, "reference_url": "https://app.last9.io/logs?x=1",
	}
	for key, value := range want {
		if !reflect.DeepEqual(got[key], value) {
			t.Errorf("%s = %#v, want %#v", key, got[key], value)
		}
	}
	rows, _ := got["rows"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["message"] != "boom" {
		t.Errorf("rows = %#v, want both rows in order", got["rows"])
	}
	if _, ok := got["rows_truncated"]; ok {
		t.Errorf("rows_truncated set for %d rows", len(rows))
	}
}

func TestLogExplorerContentCapsRows(t *testing.T) {
	for _, n := range []int{maxLogExplorerRows - 1, maxLogExplorerRows, maxLogExplorerRows + 1} {
		rows := make([]string, n)
		for i := range rows {
			rows[i] = fmt.Sprintf(`{"time_utc":"t","message":"m%d"}`, i)
		}
		got := LogExplorerContent(context.Background(), logExplorerResult(t, `{"rows":[`+strings.Join(rows, ",")+`]}`))
		gotRows := got["rows"].([]any)
		wantLen := min(n, 500)
		if len(gotRows) != wantLen {
			t.Errorf("n=%d: len(rows) = %d, want %d", n, len(gotRows), wantLen)
		}
		if truncated := got["rows_truncated"] == true; truncated != (n > 500) {
			t.Errorf("n=%d: rows_truncated = %v", n, got["rows_truncated"])
		}
	}
}

func TestLogExplorerContentSummary(t *testing.T) {
	text := `{"service":"api","count":120,"summary":{"lines_summarized":120,"severity_counts":{"ERROR":3},
		"histogram":{"start":"2026-01-01T00:00:00Z","bucket_seconds":60,"counts":[1,2]},
		"patterns":[{"template":"boom <*>","count":3,"samples":[{"time":"t","text":"boom 1"}]}]}}`
	got := LogExplorerContent(context.Background(), logExplorerResult(t, text))
	if got["mode"] != "summary" {
		t.Fatalf("mode = %v, want summary", got["mode"])
	}
	summary := got["summary"].(map[string]any)
	if summary["histogram"] == nil || summary["patterns"] == nil || summary["severity_counts"] == nil {
		t.Errorf("summary = %#v, want histogram, patterns and severity_counts", summary)
	}
	if got["service"] != "api" || got["count"] != float64(120) {
		t.Errorf("metadata = %v/%v", got["service"], got["count"])
	}
}

func TestLogExplorerContentAggregate(t *testing.T) {
	cases := []struct {
		name        string
		data        string
		wantColumns []any
		wantRows    int
	}{
		{"dataframe", `{"resultType":"dataframe","result":[{"metric":{"level":"error","count":4},"values":[]},{"metric":{"level":"info","host":"a"},"values":[]}]}`, []any{"count", "host", "level"}, 2},
		{"empty dataframe", `{"resultType":"dataframe","result":[]}`, []any{}, 0},
		{"null dataframe", `{"resultType":"dataframe","result":null}`, []any{}, 0},
		{"matrix", `{"resultType":"matrix","result":[{"metric":{"a":"b"},"values":[[1,"2"]]}]}`, []any{}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := LogExplorerContent(context.Background(), logExplorerResult(t, `{"data":`+tc.data+`}`))
			if got["mode"] != "aggregate" {
				t.Fatalf("mode = %v, want aggregate", got["mode"])
			}
			var want map[string]any
			_ = json.Unmarshal([]byte(tc.data), &want)
			if got["result_type"] != want["resultType"] {
				t.Errorf("result_type = %v, want %v", got["result_type"], want["resultType"])
			}
			if !reflect.DeepEqual(got["columns"], tc.wantColumns) {
				t.Errorf("columns = %#v, want %#v", got["columns"], tc.wantColumns)
			}
			if rows := got["rows"].([]any); len(rows) != tc.wantRows {
				t.Errorf("len(rows) = %d, want %d", len(rows), tc.wantRows)
			}
		})
	}
}

// get_logs never renders its window, so the envelope takes the one the handler
// recorded, while the text every client reads stays without it.
func TestLogExplorerContentCarriesGetLogsWindow(t *testing.T) {
	srv, _ := streamSearchServer(t, []summaryTestLine{{severity: "ERROR", offset: time.Minute, message: "boom"}})
	ctx := WithLogExplorerWindow(context.Background())
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(ctx, &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
		StartTimeISO: "2023-11-14T22:13:20Z",
		EndTimeISO:   "2023-11-14T22:23:20Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if text := result.Content[0].(*mcp.TextContent).Text; strings.Contains(text, "start_time") || strings.Contains(text, "end_time") {
		t.Errorf("text gained window keys: %s", text)
	}
	got := LogExplorerContent(ctx, result)
	if got["mode"] != "rows" || got["start_time"] != "2023-11-14T22:13:20Z" || got["end_time"] != "2023-11-14T22:23:20Z" {
		t.Errorf("envelope = mode %v, window %v – %v; want rows over the requested ten minutes", got["mode"], got["start_time"], got["end_time"])
	}
	if got := LogExplorerContent(context.Background(), result); got["start_time"] != nil {
		t.Errorf("window without a recorder = %v, want none", got["start_time"])
	}
}

func TestLogExplorerContentSkipsUnrenderable(t *testing.T) {
	cases := map[string]*mcp.CallToolResult{
		"nil":       nil,
		"error":     {IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"rows":[]}`}}},
		"no text":   {},
		"not json":  {Content: []mcp.Content{&mcp.TextContent{Text: "no logs"}}},
		"no shape":  {Content: []mcp.Content{&mcp.TextContent{Text: `{"service":"api"}`}}},
		"json list": {Content: []mcp.Content{&mcp.TextContent{Text: `[]`}}},
	}
	for name, result := range cases {
		if got := LogExplorerContent(context.Background(), result); got != nil {
			t.Errorf("%s: LogExplorerContent() = %#v, want nil", name, got)
		}
	}
}
