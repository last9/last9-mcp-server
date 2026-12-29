package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRawLogResponseByteBudget(t *testing.T) {
	for _, service := range []bool{false, true} {
		for _, oversized := range []bool{false, true} {
			name := "get_logs"
			if service {
				name = "get_service_logs"
			}
			if oversized {
				name += "/oversized-entry"
			}
			t.Run(name, func(t *testing.T) {
				count, width := 30, 2000
				if oversized {
					count, width = 1, 50000
				}
				lines := repeatedLines(count, "ERROR", func(int) string { return strings.Repeat("é\"\\\n", width) })
				srv, _ := streamSearchServer(t, lines)
				var result *mcp.CallToolResult
				var err error
				if service {
					result, _, err = NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{ServiceName: "api", Limit: 50, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
				} else {
					result, _, err = NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, Limit: 50, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
				}
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				if len(encoded) > 32000 {
					t.Fatalf("serialized response %d bytes exceeds 32000", len(encoded))
				}
				if oversized {
					if !result.IsError {
						t.Fatal("oversized first entry must return an explicit error")
					}
					return
				}
				if result.IsError {
					t.Fatal("fitting prefix should return entries")
				}
				var out map[string]any
				if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
					t.Fatal(err)
				}
				if out["logs_truncated"] != true {
					t.Fatal("missing truncation marker")
				}
				if service {
					entries := out["rows"].([]any)
					kept := len(entries)
					if kept == 0 || kept >= count || out["count"] != float64(kept) {
						t.Fatalf("incorrect count: %v", out["count"])
					}
					if entries[0].(map[string]any)["message"] != lines[0].message {
						t.Fatal("message clipped")
					}
					limit := out["l9_raw_limit"].(map[string]any)
					if limit["returned_entries"] != float64(kept) || limit["fetched_entries"] != float64(count) || limit["max_bytes"] != float64(maxRawResultBytes) {
						t.Fatalf("incorrect service-log byte-limit metadata: %v", limit)
					}
					coverage := result.Meta["last9/coverage"].(map[string]any)
					if coverage["status"] != "partial" || len(coverage["covered_scope"].(map[string]any)) != 0 {
						t.Fatalf("truncated coverage must be partial: %v", coverage)
					}
				} else {
					items := out["rows"].([]any)
					kept := len(items)
					if kept == 0 || kept >= count {
						t.Fatalf("invalid count %d", kept)
					}
					if items[0].(map[string]any)["message"] != lines[0].message {
						t.Fatal("message clipped")
					}
				}
			})
		}
	}
}

func TestOversizedFirstLogEntryGuidance(t *testing.T) {
	for _, service := range []bool{false, true} {
		for _, count := range []int{1, 4} {
			name := fmt.Sprintf("get_logs/%d_fetched", count)
			if service {
				name = fmt.Sprintf("get_service_logs/%d_fetched", count)
			}
			t.Run(name, func(t *testing.T) {
				lines := repeatedLines(count, "ERROR", func(int) string { return strings.Repeat("x", 50000) })
				srv, _ := streamSearchServer(t, lines)
				var result *mcp.CallToolResult
				var err error
				if service {
					result, _, err = NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{ServiceName: "api", Limit: 4, ResponseMode: logResponseModeRaw, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:13:50Z"})
				} else {
					result, _, err = NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, Limit: 4, ResponseMode: logResponseModeRaw, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:13:50Z"})
				}
				if err != nil {
					t.Fatal(err)
				}
				if !result.IsError {
					t.Fatal("oversized first entry must return an explicit error")
				}
				text := result.Content[0].(*mcp.TextContent).Text
				for _, want := range []string{"single", fmt.Sprintf("fetched entries: %d", count), "get_logs", "parses and aggregates", "selects specific fields"} {
					if !strings.Contains(text, want) {
						t.Errorf("guidance %q missing %q", text, want)
					}
				}
				if strings.Contains(strings.ToLower(text), "narrow") {
					t.Errorf("guidance cannot be fixed by narrowing: %q", text)
				}
				if !strings.Contains(text, `response_mode: "summary"`) {
					t.Errorf("raw-mode guidance missing summary recovery: %q", text)
				}
				encoded, err := json.Marshal(result)
				if err != nil || len(encoded) > maxRawResultBytes {
					t.Fatalf("serialized fallback is %d bytes: %v", len(encoded), err)
				}
			})
		}
	}
}

func TestRawLimitHintPreservesFetchLimitGuidance(t *testing.T) {
	hint := rawLimitHint(20, 5000, 5000)
	for _, want := range []string{"returned 20 of 5000 fetched", "lower limit", "more results may match"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint %q missing %q", hint, want)
		}
	}

	belowLimit := rawLimitHint(20, 30, 5000)
	if strings.Contains(belowLimit, "more results may match") {
		t.Fatalf("hint claims backend truncation below the fetch limit: %q", belowLimit)
	}
}

func TestBoundRawResultPreservesSmallAndRejectsOversizedMetadata(t *testing.T) {
	small := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "small"}}}
	got, err := boundRawResult(small, rawResultBudget{count: 1}, nil, func(int) (*mcp.CallToolResult, error) { t.Fatal("small result changed"); return nil, nil })
	if err != nil || got != small {
		t.Fatalf("small result changed: %v", err)
	}
	huge := &mcp.CallToolResult{Meta: mcp.Meta{"key": strings.Repeat("x", 40000)}, Content: small.Content}
	got, err = boundRawResult(huge, rawResultBudget{count: 1}, nil, func(int) (*mcp.CallToolResult, error) { return huge, nil })
	if err != nil || !got.IsError || got.Meta != nil {
		t.Fatal("oversized metadata must produce compact error")
	}
}

func TestDefaultSmallOversizedResponsesAreSummarized(t *testing.T) {
	lines := repeatedLines(2, "ERROR", func(int) string { return strings.Repeat("x", 20000) })
	srv, _ := streamSearchServer(t, lines)
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > 32000 {
		t.Fatalf("default raw result exceeds budget: %d: %v", len(data), err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	summary, ok := out["summary"].(map[string]any)
	if !ok || summary["lines_summarized"] != float64(2) {
		t.Fatalf("missing two-line summary: %v", out)
	}
}

func TestRawServiceLogsByteLimitKeepsUnfilteredHint(t *testing.T) {
	for _, tt := range []struct {
		name     string
		severity []string
		wantHint bool
	}{
		{name: "unfiltered", wantHint: true},
		{name: "severity filter", severity: []string{"ERROR"}, wantHint: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lines := repeatedLines(30, "ERROR", func(int) string { return strings.Repeat("x", 2000) })
			srv, _ := streamSearchServer(t, lines)
			result, _, err := NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{ServiceName: "api", SeverityFilters: tt.severity, Limit: 50, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(result)
			if err != nil || len(encoded) > maxRawResultBytes || result.IsError {
				t.Fatalf("invalid bounded result: %d bytes, %v", len(encoded), err)
			}
			var out struct {
				Rows []any  `json:"rows"`
				Hint string `json:"hint"`
			}
			if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Rows) == 0 || len(out.Rows) >= len(lines) {
				t.Fatalf("returned %d of %d rows, want a byte-trimmed prefix", len(out.Rows), len(lines))
			}
			if !strings.Contains(out.Hint, "Response limited to 32000 bytes") {
				t.Fatalf("hint %q missing the byte-limit advice", out.Hint)
			}
			if got := strings.Contains(out.Hint, unfilteredServiceLogsHint); got != tt.wantHint {
				t.Fatalf("hint %q: contains unfiltered hint = %v, want %v", out.Hint, got, tt.wantHint)
			}
		})
	}
}

func TestRawDefaultFiveThousandLines(t *testing.T) {
	lines := repeatedLines(5000, "ERROR", func(int) string { return strings.Repeat("x", 100) })
	srv, _ := streamSearchServer(t, lines)
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
	if err != nil {
		t.Fatal(err)
	}
	entryPayload, err := json.Marshal(rawBudgetPayload(result))
	if err != nil || len(entryPayload)+sdkResultTypeBytes > maxRawResultBytes || result.IsError {
		t.Fatalf("invalid bounded result: %d entry bytes, %v", len(entryPayload), err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	limit := out["l9_raw_limit"].(map[string]any)
	if limit["fetched_entries"] != float64(5000) || limit["returned_entries"].(float64) >= 5000 {
		t.Fatalf("incorrect fetched/returned counts: %v", limit)
	}
}

func TestRawStreamPrefixPreservesTotals(t *testing.T) {
	lines := repeatedLines(30, "ERROR", func(i int) string { return fmt.Sprintf("%d-%s", i, strings.Repeat("x", 4000)) })
	for i := 3; i < len(lines); i++ {
		lines[i].severity = "INFO"
	}
	original := streamsResult(lines)
	body, err := json.Marshal(map[string]any{"query_result": original, "total_matching_lines": 1000})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, Limit: 50, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	rows := out["rows"].([]any)
	entries := parseServiceLogEntries(original, "")
	kept := len(rows)
	for i, rowValue := range rows {
		row := rowValue.(map[string]any)
		if row["message"] != entries[i].Message {
			t.Fatal("returned rows differ from the whole-entry prefix")
		}
	}
	if out["total_matching_lines"] != float64(1000) {
		t.Fatalf("total matching lines changed: %v", out["total_matching_lines"])
	}
	limit := out["l9_raw_limit"].(map[string]any)
	if limit["returned_entries"] != float64(kept) || limit["fetched_entries"] != float64(30) {
		t.Fatalf("wrong byte-limit counts: %v", limit)
	}
}

func TestSmallSummaryResponsesOverRawBudgetAreSummarized(t *testing.T) {
	cases := []struct {
		name      string
		lines     []summaryTestLine
		summarize bool
	}{
		{name: "small", lines: repeatedLines(4, "ERROR", func(int) string { return "request failed" })},
		{name: "wire-oversized", summarize: true, lines: repeatedLines(1, "ERROR", func(int) string { return strings.Repeat("x", 31300) })},
		{name: "oversized", summarize: true, lines: repeatedLines(4, "ERROR", func(int) string { return strings.Repeat("x", 40000) })},
		{name: "mixed", summarize: true, lines: repeatedLines(4, "ERROR", func(i int) string {
			if i == 2 {
				return strings.Repeat("x", 40000)
			}
			return "request failed"
		})},
	}
	for _, tc := range cases {
		for _, service := range []bool{false, true} {
			tool := "get_logs"
			if service {
				tool = "get_service_logs"
			}
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				srv, _ := streamSearchServer(t, tc.lines)
				cfg := apiModeCfg(srv.URL)
				cfg.MCPServerInfo = &mcp.Implementation{Name: "last9-mcp", Version: strings.Repeat("v", 300)}
				var result *mcp.CallToolResult
				var err error
				if service {
					result, _, err = NewGetServiceLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{ServiceName: "api", Limit: 4, ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:13:50Z"})
				} else {
					result, _, err = NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, Limit: 4, ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:13:50Z"})
				}
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(result)
				if err != nil || len(encoded) > maxRawResultBytes || result.IsError {
					t.Fatalf("invalid summary result: %d bytes, %v", len(encoded), err)
				}
				var out map[string]any
				if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
					t.Fatal(err)
				}
				summary, ok := out["summary"].(map[string]any)
				if tc.summarize && (!ok || summary["lines_summarized"] != float64(len(tc.lines))) {
					t.Fatalf("missing %d-line summary in %d-byte result", len(tc.lines), len(encoded))
				}
				if !tc.summarize && (ok || len(out["rows"].([]any)) != 4) {
					t.Fatalf("small response did not pass through as four raw rows: %v", out)
				}
			})
		}
	}
}

// Summary mode passes raw rows through only while their wire size is within
// maxRawResultBytes; the passthrough must be byte-identical to raw mode.
func TestGetLogsSummaryModeRawBudgetBoundary(t *testing.T) {
	call := func(t *testing.T, messageLen int, mode string) *mcp.CallToolResult {
		t.Helper()
		srv, _ := streamSearchServer(t, repeatedLines(1, "ERROR", func(int) string { return strings.Repeat("x", messageLen) }))
		result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, Limit: 4, ResponseMode: mode, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:13:50Z"})
		if err != nil || result.IsError {
			t.Fatalf("get_logs %s: %v %v", mode, err, result)
		}
		return result
	}
	// Count serializations per output so a passthrough that re-formats the
	// payload already measured for the budget check fails below.
	formatted := map[string]int{}
	marshal := marshalJSON
	marshalJSON = func(v any) ([]byte, error) {
		b, err := marshal(v)
		formatted[string(b)]++
		return b, err
	}
	t.Cleanup(func() { marshalJSON = marshal })
	const probeLen = 20000
	probeSize, err := rawResultSize(call(t, probeLen, logResponseModeRaw), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("limit%+d", delta), func(t *testing.T) {
			messageLen := probeLen + maxRawResultBytes - probeSize + delta
			clear(formatted)
			summary := call(t, messageLen, "summary")
			text := summary.Content[0].(*mcp.TextContent).Text
			if n := formatted[text]; delta <= 0 && n != 1 {
				t.Fatalf("summary-mode passthrough serialized its %d-byte payload %d times, want 1", maxRawResultBytes+delta, n)
			}
			if delta > 0 {
				if !strings.Contains(text, `"summary"`) {
					t.Fatalf("%d-byte raw result was not summarized", maxRawResultBytes+delta)
				}
				return
			}
			raw := call(t, messageLen, logResponseModeRaw)
			if size, err := rawResultSize(raw, nil); err != nil || size != maxRawResultBytes+delta {
				t.Fatalf("bad boundary fixture: %d bytes, %v", size, err)
			}
			if text != raw.Content[0].(*mcp.TextContent).Text {
				t.Fatalf("summary-mode passthrough at %d bytes differs from raw mode", maxRawResultBytes+delta)
			}
		})
	}
}

func TestRawHandlerOversizedMetadataReturnsError(t *testing.T) {
	srv, _ := streamSearchServer(t, timeoutLines(1))
	cfg := apiModeCfg(srv.URL)
	result, _, err := NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", strings.Repeat("x", 40000)}}}}, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || !result.IsError || result.Meta != nil || len(encoded) > maxRawResultBytes {
		t.Fatal("oversized metadata must return a compact error")
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, "single fetched log entry") || strings.Contains(text, `response_mode: "summary"`) || strings.Contains(text, "pipeline") {
		t.Fatalf("metadata overflow returned entry-specific recovery guidance: %q", text)
	}
}

func TestSummaryModeStillBoundsOversizedMetadata(t *testing.T) {
	for _, service := range []bool{false, true} {
		tool := "get_logs"
		if service {
			tool = "get_service_logs"
		}
		t.Run(tool, func(t *testing.T) {
			srv, _ := streamSearchServer(t, timeoutLines(1))
			cfg := apiModeCfg(srv.URL)
			cfg.OrgSlug = strings.Repeat("x", 40000)
			var result *mcp.CallToolResult
			var err error
			if service {
				result, _, err = NewGetServiceLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{ServiceName: "api", ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
			} else {
				result, _, err = NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(result)
			if err != nil || !result.IsError || result.Meta != nil || len(encoded) > maxRawResultBytes {
				t.Fatalf("oversized summary metadata must return a compact error: %d bytes, %v", len(encoded), err)
			}
		})
	}
}

func TestAggregateResultIsNotRawBudgeted(t *testing.T) {
	body, err := json.Marshal(map[string]any{"query_result": map[string]any{"data": map[string]any{"resultType": "matrix", "result": []any{map[string]any{"metric": map[string]any{"label": strings.Repeat("x", 40000)}, "values": []any{}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "aggregate", "aggregates": []any{map[string]any{"function": map[string]any{"$count": []any{}}, "as": "count"}}}}, ResponseMode: "raw", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || result.IsError || len(encoded) <= maxRawResultBytes {
		t.Fatalf("aggregate was capped: %d bytes, %v", len(encoded), err)
	}
}

func TestRawBudgetIncludesSDKWireResultType(t *testing.T) {
	full := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 31900)}}}
	encoded, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	full.Content[0].(*mcp.TextContent).Text += strings.Repeat("x", maxRawResultBytes-len(encoded)-sdkResultTypeBytes-1)
	encoded, err = json.Marshal(full)
	if err != nil || len(encoded) != maxRawResultBytes-sdkResultTypeBytes-1 {
		t.Fatalf("bad near-boundary fixture: %d %v", len(encoded), err)
	}
	info := &mcp.Implementation{Name: "last9-mcp", Version: "v1.123.456-long-\"build\\version"}
	server := mcp.NewServer(info, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "bounded"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		bounded, err := boundRawResult(full, rawResultBudget{count: 1}, info, func(int) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "truncated"}}}, nil
		})
		return bounded, nil, err
	})
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "budget-client", Version: "1"}, nil).Connect(ctx, clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "bounded", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(result)
	if err != nil || len(encoded) > maxRawResultBytes {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(encoded, &fields)
		for k, v := range fields {
			t.Logf("field %s: %d bytes", k, len(v))
			if k == "_meta" {
				t.Logf("meta: %s", v)
			}
		}
		t.Fatalf("wire result exceeds cap: %d %v", len(encoded), err)
	}
	if result.Content[0].(*mcp.TextContent).Text != "truncated" {
		t.Fatal("near-boundary result was not bounded before SDK added metadata")
	}
	if !strings.Contains(string(encoded), `"resultType":"complete"`) {
		t.Fatal("test did not exercise the latest protocol resultType")
	}
}

func BenchmarkSummaryModeLargeResults(b *testing.B) {
	lines := repeatedLines(100, "ERROR", func(int) string { return strings.Repeat("x", 100000) })
	streamBody, err := json.Marshal(map[string]any{"query_result": streamsResult(lines)})
	if err != nil {
		b.Fatal(err)
	}
	aggregateBody, err := json.Marshal(map[string]any{"query_result": map[string]any{"data": map[string]any{"resultType": "matrix", "result": []any{map[string]any{"metric": map[string]any{"label": strings.Repeat("x", 10000000)}, "values": []any{}}}}}})
	if err != nil {
		b.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		body []byte
		call func(*httptest.Server) error
	}{
		{name: "get_logs", body: streamBody, call: func(srv *httptest.Server) error {
			_, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}}, ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
			return err
		}},
		{name: "get_service_logs", body: streamBody, call: func(srv *httptest.Server) error {
			_, _, err := NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{ServiceName: "api", ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
			return err
		}},
		{name: "get_logs_aggregate", body: aggregateBody, call: func(srv *httptest.Server) error {
			_, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{LogjsonQuery: []map[string]interface{}{{"type": "aggregate", "aggregates": []any{map[string]any{"function": map[string]any{"$count": []any{}}, "as": "count"}}}}, ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z"})
			return err
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tc.body) }))
			defer srv.Close()
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.body)))
			b.ResetTimer()
			for range b.N {
				if err := tc.call(srv); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkSummaryMessageDiversity(b *testing.B) {
	for _, distinct := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("%d_distinct", distinct), func(b *testing.B) {
			lines := repeatedLines(1000, "ERROR", func(i int) string {
				const message = "worker failed to open connection to 127.0.0.1:443 due to timeout after 30s"
				if distinct == 1 {
					return message
				}
				return message + " id=" + time.Unix(int64(i%distinct), 0).UTC().Format(time.RFC3339Nano)
			})
			body, err := json.Marshal(map[string]any{"query_result": streamsResult(lines)})
			if err != nil {
				b.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
			defer srv.Close()
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(b.Context(), &mcp.CallToolRequest{}, GetLogsArgs{
					LogjsonQuery: []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}}},
					ResponseMode: "summary", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
				})
				if err != nil {
					b.Fatal(err)
				}
				if result == nil || result.IsError || len(result.Content) == 0 {
					b.Fatal("expected a log summary")
				}
			}
		})
	}
}
