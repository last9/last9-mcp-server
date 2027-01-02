package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mustUnmarshalJSON(t *testing.T, raw string) any {
	t.Helper()
	var out any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	return out
}

func TestAttachTimestampISOChangeEventsAndPrecision(t *testing.T) {
	raw := `{"change_events":[{"metric":{"event_type":"deployment","service_name":"api"},"values":[{"timestamp":1755273600,"value":1.0}]}]}`
	out := mustUnmarshalJSON(t, attachTimestampISO(raw)).(map[string]any)
	point := out["change_events"].([]any)[0].(map[string]any)["values"].([]any)[0].(map[string]any)
	if point["timestamp"] != float64(1755273600) {
		t.Fatalf("timestamp mutated: %v", point["timestamp"])
	}
	if point["timestamp_iso"] != "2025-08-15T16:00:00Z" {
		t.Fatalf("timestamp_iso = %v, want 2025-08-15T16:00:00Z", point["timestamp_iso"])
	}

	fracRaw := `{"values":[{"timestamp":1755273600.123456,"value":1.0},{"timestamp":1755273600123.456,"value":2.0}]}`
	fracOut := mustUnmarshalJSON(t, attachTimestampISO(fracRaw)).(map[string]any)
	vals := fracOut["values"].([]any)
	for i, item := range vals {
		got := item.(map[string]any)["timestamp_iso"]
		if got != "2025-08-15T16:00:00.123456Z" {
			t.Fatalf("vals[%d].timestamp_iso = %v, want 2025-08-15T16:00:00.123456Z", i, got)
		}
	}
}

func TestAttachTimestampISODoesNotClobberExisting(t *testing.T) {
	raw := `{"values":[{"timestamp":1755273600,"timestamp_iso":"already-set"}]}`
	if got := attachTimestampISO(raw); got != raw {
		t.Fatalf("got %q, want unchanged %q", got, raw)
	}
}

func TestAttachTimestampISOAlertRuleStateAndAllTimestampFields(t *testing.T) {
	raw := `{"rule-1":[{"timestamp":1755273600,"is_firing":1}],"rule-2":[{"timestamp":1755273660,"is_firing":0}],"item":{"created_at":1755273600,"id":1755273600,"count":1755273600,"time_range":[1755273600,1755277200]}}`
	out := mustUnmarshalJSON(t, attachTimestampISO(raw)).(map[string]any)
	if out["rule-1"].([]any)[0].(map[string]any)["timestamp_iso"] != "2025-08-15T16:00:00Z" {
		t.Fatalf("rule-1 missing timestamp_iso: %v", out["rule-1"])
	}
	if out["rule-2"].([]any)[0].(map[string]any)["timestamp_iso"] != "2025-08-15T16:01:00Z" {
		t.Fatalf("rule-2 missing timestamp_iso: %v", out["rule-2"])
	}
	item := out["item"].(map[string]any)
	if item["created_at_iso"] != "2025-08-15T16:00:00Z" {
		t.Fatalf("created_at_iso = %v, want 2025-08-15T16:00:00Z", item["created_at_iso"])
	}
	if _, ok := item["id_iso"]; ok {
		t.Fatalf("unexpected id_iso on non-timestamp field")
	}
	if _, ok := item["count_iso"]; ok {
		t.Fatalf("unexpected count_iso on non-timestamp field")
	}
	if _, ok := item["time_range_iso"]; ok {
		t.Fatalf("unexpected time_range_iso on window array")
	}
}

func TestAttachTimestampISOPrometheusRangeAndInstant(t *testing.T) {
	rangeRaw := `[{"metric":{"__name__":"up"},"values":[[1755273600.25,"1"],[1755273660,"0"]]}]`
	rangeOut := mustUnmarshalJSON(t, attachTimestampISO(rangeRaw)).([]any)[0].(map[string]any)
	gotISO := rangeOut["timestamp_iso"].([]any)
	if len(gotISO) != 2 || gotISO[0] != "2025-08-15T16:00:00.250000Z" || gotISO[1] != "2025-08-15T16:01:00Z" {
		t.Fatalf("unexpected range timestamp_iso: %v", gotISO)
	}

	malformed := `[{"metric":{"__name__":"up"},"values":[[1755273600,"1"],["not-a-timestamp","2"],[1755273720,"3"]]}]`
	if got := attachTimestampISO(malformed); got != malformed {
		t.Fatalf("malformed range received partial sidecar: %q", got)
	}

	instantRaw := `{"data":{"result":[{"metric":{"job":"api"},"value":[1755273600.5,"0.123"]}]}}`
	instantOut := mustUnmarshalJSON(t, attachTimestampISO(instantRaw)).(map[string]any)
	series := instantOut["data"].(map[string]any)["result"].([]any)[0].(map[string]any)
	if series["timestamp_iso"] != "2025-08-15T16:00:00.500000Z" {
		t.Fatalf("instant timestamp_iso = %v, want 2025-08-15T16:00:00.500000Z", series["timestamp_iso"])
	}

	existing := `{"metric":{"__name__":"up"},"values":[[1755273600,"1"]],"timestamp_iso":["already-set"]}`
	if got := attachTimestampISO(existing); got != existing {
		t.Fatalf("clobbered existing timestamp_iso: %q", got)
	}
}

func TestAttachTimestampISOLogNanoseconds(t *testing.T) {
	raw := `{"status":"success","data":{"result":[{"stream":{"component":"sghpdh"},"values":[["1787012100000000000","java.lang.OutOfMemoryError"],["1787012105000000000","worker restarted"]]}]}}`
	out := mustUnmarshalJSON(t, attachTimestampISO(raw)).(map[string]any)
	stream := out["data"].(map[string]any)["result"].([]any)[0].(map[string]any)
	gotISO := stream["timestamp_iso"].([]any)
	if len(gotISO) != 2 || gotISO[0] != "2026-08-18T00:15:00Z" || gotISO[1] != "2026-08-18T00:15:05Z" {
		t.Fatalf("log timestamp_iso = %v", gotISO)
	}

	bad := `{"data":{"result":[{"values":[["1787012100000000000","first"],["bad","second"]]}]}}`
	if got := attachTimestampISO(bad); got != bad {
		t.Fatalf("malformed log stream got partial sidecar: %q", got)
	}
}

func TestAttachTimestampISOInvalidAndDeeplyNested(t *testing.T) {
	cases := []string{
		`{"values":[{"timestamp":true,"value":1.0}]}`,
		`{"values":[{"timestamp":"1755273600","value":1.0}]}`,
		`{"values":[{"timestamp":42,"value":1.0}]}`,
		`{"values":[{"timestamp":4102444801,"value":1.0}]}`,
		`not json`,
	}
	for _, raw := range cases {
		if got := attachTimestampISO(raw); got != raw {
			t.Fatalf("expected unchanged for %q, got %q", raw, got)
		}
	}

	deep := strings.Repeat(`{"nested":`, 100) + `{"timestamp":1755273600}` + strings.Repeat(`}`, 100)
	if got := attachTimestampISO(deep); got != deep {
		t.Fatalf("expected deeply nested JSON beyond max depth to remain unchanged")
	}
}

func TestWithTimestampISOPreservesStructuredContentAndErrors(t *testing.T) {
	type outStruct struct {
		Timestamp int64 `json:"timestamp"`
	}
	handler := withTimestampISO(func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, outStruct, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: `{"timestamp":1755273600}`}},
		}, outStruct{Timestamp: 1755273600}, nil
	})
	res, out, err := handler(context.Background(), &mcp.CallToolRequest{}, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Timestamp != 1755273600 {
		t.Fatalf("structured out mutated: %+v", out)
	}
	parsed := mustUnmarshalJSON(t, res.Content[0].(*mcp.TextContent).Text).(map[string]any)
	if parsed["timestamp_iso"] != "2025-08-15T16:00:00Z" {
		t.Fatalf("missing timestamp_iso in TextContent: %v", parsed)
	}

	errHandler := withTimestampISO(func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: `{"timestamp":1755273600}`}},
		}, struct{}{}, nil
	})
	errRes, _, _ := errHandler(context.Background(), &mcp.CallToolRequest{}, struct{}{})
	if errRes.Content[0].(*mcp.TextContent).Text != `{"timestamp":1755273600}` {
		t.Fatalf("error result should not be modified")
	}
}

func TestAttachTimestampISOPreservesKeyOrderAndValues(t *testing.T) {
	raw := `{"zeta":9007199254740993,"message":"a<b && c>d","timestamp":1755273600,"alpha":{"to":1755277200,"note":"x"}}`
	want := `{"zeta":9007199254740993,"message":"a<b && c>d","timestamp":1755273600,"alpha":{"to":1755277200,"note":"x","to_iso":"2025-08-15T17:00:00Z"},"timestamp_iso":"2025-08-15T16:00:00Z"}`
	if got := attachTimestampISO(raw); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Enriched text is re-encoded: values survive, but whitespace and escapes
// take their compact, unescaped form.
func TestAttachTimestampISOReencodesWhitespaceAndEscapes(t *testing.T) {
	raw := "{ \"timestamp\": 1700000000, \"message\": \"\\u003cok\\u003e\" }"
	want := `{"timestamp":1700000000,"message":"<ok>","timestamp_iso":"2023-11-14T22:13:20Z"}`
	if got := attachTimestampISO(raw); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestAttachTimestampISOKeepsSurroundingWhitespace(t *testing.T) {
	// json.Encoder output (e.g. prometheus_* text) ends with a newline.
	raw := " \n[{\"value\":[1700000000,\"1\"]}]\n"
	want := " \n[{\"value\":[1700000000,\"1\"],\"timestamp_iso\":\"2023-11-14T22:13:20Z\"}]\n"
	if got := attachTimestampISO(raw); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestAttachTimestampISOLeavesTrailingDataUnchanged(t *testing.T) {
	raw := `{"timestamp":1755273600} {"timestamp":1755273600}`
	if got := attachTimestampISO(raw); got != raw {
		t.Fatalf("got %q, want unchanged", got)
	}
}

func TestWithTimestampISOKeepsResultWithinBudget(t *testing.T) {
	point := `["1787012100000000000","` + strings.Repeat("x", 60) + `"]`
	handlerFor := func(points int) mcp.ToolHandlerFor[struct{}, any] {
		text := `{"values":[` + strings.TrimSuffix(strings.Repeat(point+",", points), ",") + `]}`
		return withTimestampISO(func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		})
	}
	call := func(points int) string {
		res, _, err := handlerFor(points)(context.Background(), &mcp.CallToolRequest{}, struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}

	if !strings.Contains(call(10), "timestamp_iso") {
		t.Fatalf("small result missing sidecar")
	}
	// ~29 KB before enrichment: fits the 32,000-byte log budget, the sidecars would not.
	if strings.Contains(call(340), "timestamp_iso") {
		t.Fatalf("sidecar pushed a near-budget result over %d bytes", maxTimestampISOResultBytes)
	}
}
