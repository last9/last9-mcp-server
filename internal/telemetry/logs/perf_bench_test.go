package logs

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	apilogs "last9-mcp/internal/last9api/logs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func benchServiceLogsResponse(n int) *ServiceLogsResponse {
	entries := make([]LogEntry, n)
	base := time.UnixMilli(summaryTestStartMs).UTC()
	for i := range entries {
		entries[i] = LogEntry{
			Timestamp:   base.Add(time.Duration(i) * time.Millisecond * 10).Format(time.RFC3339Nano),
			Message:     fmt.Sprintf(`{"level":"error","service":"api","req_id":"req-%06d","msg":"upstream timeout after %d ms for route /v1/orders/%d","code":504}`, i, 100+(i%400), i%50),
			Severity:    "ERROR",
			ServiceName: "api",
			Attributes:  map[string]any{"http.status_code": 504, "route": "/v1/orders", "req_id": fmt.Sprintf("req-%06d", i)},
		}
	}
	return &ServiceLogsResponse{
		Service:   "api",
		StartTime: base.Format(time.RFC3339),
		EndTime:   base.Add(10 * time.Minute).Format(time.RFC3339),
		Count:     n,
		Logs:      entries,
		SearchStats: map[string]any{
			"chunks_total":  4,
			"chunks_failed": 0,
			"scanned_bytes": 1234567,
		},
		WindowSource:  "default",
		WindowMinutes: 60,
	}
}

func benchUniqueJSONEntries(n int) []LogEntry {
	entries := make([]LogEntry, n)
	base := time.UnixMilli(summaryTestStartMs).UTC()
	for i := range entries {
		entries[i] = LogEntry{
			Timestamp:   base.Add(time.Duration(i) * time.Millisecond * 5).Format(time.RFC3339Nano),
			Message:     fmt.Sprintf(`{"timestamp":"2026-10-16T10:00:00Z","level":"error","logger":"checkout.worker","pod":"checkout-7f9b-%d","trace_id":"0123456789abcdef%04x","message":"payment attempt %d failed for order %d with status 502 from gateway-east"}`, i%17, i, i, 10000+i),
			Severity:    "ERROR",
			ServiceName: "checkout",
		}
	}
	return entries
}

func benchPlainEntries(n int) []LogEntry {
	entries := make([]LogEntry, n)
	base := time.UnixMilli(summaryTestStartMs).UTC()
	for i := range entries {
		entries[i] = LogEntry{
			Timestamp:   base.Add(time.Duration(i) * time.Millisecond * 5).Format(time.RFC3339Nano),
			Message:     fmt.Sprintf("pattern_%02d worker failed request %d after %d ms", i%12, i, 50+(i%200)),
			Severity:    []string{"ERROR", "WARN", "INFO"}[i%3],
			ServiceName: "api",
		}
	}
	return entries
}

func benchLargeMetadata() map[string]any {
	meta := make(map[string]any, 40)
	for i := range 32 {
		meta[fmt.Sprintf("meta_%02d", i)] = map[string]any{
			"description": strings.Repeat("metadata-value-", 20),
			"index":       i,
			"tags":        []string{"alpha", "beta", "gamma", "delta"},
		}
	}
	meta["total_matching_lines"] = 50000
	meta["window_source"] = "explicit"
	return meta
}

func benchAttributesList(n int) []string {
	attrs := make([]string, n)
	for i := range attrs {
		if i%3 == 0 {
			attrs[i] = fmt.Sprintf("resource_k8s_label_%05d", i)
		} else {
			attrs[i] = fmt.Sprintf("http_custom_attr_%05d", i)
		}
	}
	return attrs
}

func benchRelatedStreams(streamsCount, entriesPerStream int) []apilogs.RelatedLogStream {
	streams := make([]apilogs.RelatedLogStream, streamsCount)
	total := streamsCount * entriesPerStream
	for s := range streamsCount {
		vals := make([][]string, entriesPerStream)
		for j := range entriesPerStream {
			ts := int64(1_700_000_000_000_000_000) + int64(total-(j*streamsCount+s))*1000
			vals[j] = []string{strconv.FormatInt(ts, 10), fmt.Sprintf("log line %d from stream %d", j, s)}
		}
		streams[s] = apilogs.RelatedLogStream{
			Stream: map[string]string{"service.name": "api", "shard": strconv.Itoa(s)},
			Values: vals,
		}
	}
	return streams
}

func BenchmarkSummarizeServiceLogs5000(b *testing.B) {
	logs := benchServiceLogsResponse(5000)
	scope := serviceLogsSummaryScope{
		bounds: serviceLogsScope{
			start: time.UnixMilli(summaryTestStartMs).UTC(),
			end:   time.UnixMilli(summaryTestEndMs).UTC(),
		},
		limit: 5000,
	}
	b.ReportAllocs()
	for b.Loop() {
		out, ok := summarizeServiceLogs(logs, scope)
		if !ok || out["summary"] == nil {
			b.Fatal("expected summary")
		}
	}
}

func BenchmarkProjectServiceLogsResponse5000(b *testing.B) {
	logs := benchServiceLogsResponse(5000)
	req := &mcp.CallToolRequest{}
	b.ReportAllocs()
	for b.Loop() {
		out := projectServiceLogsResponse(req, logs)
		if out == nil {
			b.Fatal("expected projected response")
		}
	}
}

func BenchmarkBoundRawResultServiceLogs5000(b *testing.B) {
	logs := benchServiceLogsResponse(5000)
	req := &mcp.CallToolRequest{}
	query := buildServiceLogsQuery("api", []string{"ERROR"}, nil)
	bounds := serviceLogsScope{
		start: time.UnixMilli(summaryTestStartMs).UTC(),
		end:   time.UnixMilli(summaryTestEndMs).UTC(),
	}
	info := &mcp.Implementation{Name: "last9-mcp", Version: "1.0.0"}
	meta := mcp.Meta{"reference_url": "https://app.last9.io/v2/organizations/last9/logs"}
	rawMap, rawRows, rawRowsComplete := buildServiceLogsProjection(req, logs)
	rawJSON, err := json.MarshalIndent(rawMap, "", "  ")
	if err != nil {
		b.Fatal(err)
	}
	full := &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: string(rawJSON)}}}
	b.ReportAllocs()
	for b.Loop() {
		bounded, err := boundServiceLogsRawResult(full, serviceLogsBoundRequest{
			req: req, logs: logs, rows: rawRows, rowsComplete: rawRowsComplete,
			meta: meta, query: query, bounds: bounds, limit: 5000, info: info,
		})
		if err != nil || bounded == nil || bounded.IsError {
			b.Fatalf("unexpected boundServiceLogsRawResult outcome: %v %v", bounded, err)
		}
	}
}

func BenchmarkSummarizeLogEntries5000LargeMetadata(b *testing.B) {
	entries := benchPlainEntries(5000)
	templateMeta := benchLargeMetadata()
	scope := logSummaryScope{
		startMs: summaryTestStartMs,
		endMs:   summaryTestEndMs,
	}
	b.ReportAllocs()
	for b.Loop() {
		retained := mapsClone(templateMeta)
		out, ok := summarizeLogEntries(retained, entries, scope)
		if !ok || out["summary"] == nil {
			b.Fatal("expected summary")
		}
	}
}

func BenchmarkMineLogPatterns5000UniqueJSON(b *testing.B) {
	entries := benchUniqueJSONEntries(5000)
	b.ReportAllocs()
	for b.Loop() {
		patterns, err := mineLogPatterns(entries)
		if err != nil || len(patterns) == 0 {
			b.Fatalf("mineLogPatterns failed: %d %v", len(patterns), err)
		}
	}
}

func BenchmarkFormatLogAttributes5000(b *testing.B) {
	data := benchAttributesList(5000)
	startTime := int64(1_700_000_000)
	endTime := startTime + 900
	b.ReportAllocs()
	for b.Loop() {
		summary := formatLogAttributes(data, startTime, endTime)
		if len(summary) == 0 {
			b.Fatal("empty summary")
		}
	}
}

func BenchmarkFlattenRelatedLogStreams2000Across200(b *testing.B) {
	streams := benchRelatedStreams(200, 10)
	b.ReportAllocs()
	for b.Loop() {
		entries, err := flattenRelatedLogStreams(streams)
		if err != nil || len(entries) != 2000 {
			b.Fatalf("flattenRelatedLogStreams failed: %d %v", len(entries), err)
		}
	}
}
