package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func benchRegistry(n int) *Registry {
	entries := make([]ToolEntry, n)
	for i := range n {
		entries[i] = ToolEntry{
			Name:        fmt.Sprintf("get_observability_resource_%02d", i),
			Title:       fmt.Sprintf("Get Observability Resource %02d", i),
			Description: fmt.Sprintf("Query observability resource %02d across logs, traces, metrics, and alerts.\nDetailed usage instructions for filtering and pagination.", i),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []any{"service_name", "lookback_minutes"},
				"properties": map[string]any{
					"service_name":     map[string]any{"type": "string"},
					"env":              map[string]any{"type": "string"},
					"lookback_minutes": map[string]any{"type": "integer"},
					"limit":            map[string]any{"type": "integer"},
					"severity":         map[string]any{"type": "string", "enum": []any{"debug", "info", "warn", "error"}},
					"filters": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"key":   map[string]any{"type": "string"},
								"value": map[string]any{"type": "string"},
							},
						},
					},
				},
			},
			OutputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"count": map[string]any{"type": "integer"},
					"items": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
			},
			Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				return textResult(`{"ok":true}`), nil
			},
		}
	}
	return NewRegistry(entries)
}

func benchLogPayload1MiB() map[string]any {
	const rowCount = 2400
	rows := make([]any, rowCount)
	for i := range rowCount {
		row := map[string]any{
			"ts":      "2026-12-25T07:00:00Z",
			"level":   "info",
			"service": "checkout-api",
			"env":     "prod",
			"trace":   "0123456789abcdef0123456789abcdef",
			"span":    "0123456789abcdef",
			"body":    strings.Repeat("POST /v1/checkout/confirm 200 ok latency_ms=42 region=us-east-1 ", 4),
		}
		if i == 100 || i == 900 || i == 2100 {
			row["headers"] = map[string]any{
				"x-api-key":     "sk-secret-value-1234567890",
				"authorization": "Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
			}
		}
		rows[i] = row
	}
	return map[string]any{
		"total": rowCount,
		"rows":  rows,
	}
}

func benchLargeEvidence() ExecuteCodeEvidence {
	calls := make([]CallRecord, 20)
	for i := range calls {
		calls[i] = CallRecord{
			Sequence:   i + 1,
			Tool:       fmt.Sprintf("get_logs_%02d", i),
			Arguments:  map[string]any{"service_name": "checkout-api", "query": strings.Repeat("filter_expr_", 250)},
			Executed:   true,
			DurationMs: int64(15 + i),
			Evidence: map[string]any{
				"summary": strings.Repeat("log entry payload ", 180),
				"count":   float64(i + 10),
			},
			ReferenceURL: "https://app.last9.io/logs?service=checkout-api",
			Links:        []map[string]string{{"label": "Open logs", "url": "https://app.last9.io/logs?service=checkout-api"}},
		}
	}
	return ExecuteCodeEvidence{
		Version: "last9.execute_code/v1",
		Output:  strings.Repeat("aggregated output line\n", 1200),
		Calls:   calls,
	}
}

func BenchmarkCodeModeRegistrySearch(b *testing.B) {
	reg := benchRegistry(90)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		matches := reg.Search("logs traces lookback", 10, SearchDetailSignatures)
		if len(matches) == 0 {
			b.Fatal("expected matches")
		}
	}
}

func BenchmarkCodeModeSignatures(b *testing.B) {
	reg := benchRegistry(90)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		sigs := reg.Signatures()
		if len(sigs) != 90 {
			b.Fatalf("len(sigs) = %d, want 90", len(sigs))
		}
	}
}

func BenchmarkRedactAndBound_1MiB(b *testing.B) {
	payload := benchLogPayload1MiB()
	raw, err := json.Marshal(payload)
	if err != nil {
		b.Fatal(err)
	}
	if len(raw) < 900<<10 {
		b.Fatalf("payload size = %d bytes, want ~1 MiB", len(raw))
	}
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, truncated := redactAndBoundEvidenceForBench(payload, DefaultMaxEvidenceBytes)
		if !truncated || got == nil {
			b.Fatalf("expected truncated evidence, got truncated=%v val=%v", truncated, got)
		}
	}
}

// redactAndBoundEvidenceForBench delegates to the production path in invokeToolAt/parentRelay.
func redactAndBoundEvidenceForBench(value any, maxBytes int) (any, bool) {
	return redactAndBoundEvidence(value, maxBytes)
}

func BenchmarkBoundExecuteCodeEvidence(b *testing.B) {
	evidence := benchLargeEvidence()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, encoded, err := boundExecuteCodeEvidence(evidence, DefaultMaxOutputBytes)
		if err != nil {
			b.Fatal(err)
		}
		if len(encoded) > DefaultMaxOutputBytes {
			b.Fatalf("encoded = %d > %d", len(encoded), DefaultMaxOutputBytes)
		}
	}
}
