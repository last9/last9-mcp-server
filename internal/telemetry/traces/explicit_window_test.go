package traces

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetTracesIDFilterRequiresExplicitWindow(t *testing.T) {
	handler := NewGetTracesHandler(http.DefaultClient, models.Config{})
	query := []map[string]interface{}{{
		"type": "filter",
		"query": map[string]interface{}{
			"$eq": []interface{}{"TraceId", "0123456789abcdef0123456789abcdef"},
		},
	}}

	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{TracejsonQuery: query})
	if err == nil {
		t.Fatal("expected TraceId filter without a window to fail")
	}
	for _, parameter := range []string{"lookback_minutes", "start_time_iso"} {
		if !strings.Contains(err.Error(), parameter) {
			t.Errorf("error %q does not name %s", err, parameter)
		}
	}
}

func TestGetTracesIDFilterRejectsNegativeLookback(t *testing.T) {
	handler := NewGetTracesHandler(http.DefaultClient, models.Config{})
	query := []map[string]interface{}{{
		"type": "filter",
		"query": map[string]interface{}{
			"$eq": []interface{}{"TraceId", "0123456789abcdef0123456789abcdef"},
		},
	}}

	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{
		TracejsonQuery: query, LookbackMinutes: -5,
	})
	if err == nil || !strings.Contains(err.Error(), "lookback_minutes must be at least 1") {
		t.Fatalf("error = %v, want minimum lookback error", err)
	}
}

func TestGetTracesRejectsLookbackWithAbsoluteWindow(t *testing.T) {
	handler := NewGetTracesHandler(nil, models.Config{})
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{
		TracejsonQuery: []map[string]any{{"type": "filter", "query": map[string]any{"$and": []any{}}}},
		StartTimeISO:   "2026-03-01T00:00:00Z", EndTimeISO: "2026-03-01T06:00:00Z", LookbackMinutes: 30,
	})
	if err == nil || !strings.Contains(err.Error(), "omit lookback_minutes") {
		t.Fatalf("expected correction to omit lookback_minutes, got %v", err)
	}
}

func TestTraceIDFilterWindowValidationScope(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query []map[string]interface{}
		want  bool
	}{
		{"nested TraceId", []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$and": []interface{}{map[string]interface{}{"$eq": []interface{}{"TraceId", "abc"}}}}}}, true},
		{"SpanId", []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"SpanId", "abc"}}}}, false},
		{"TraceId outside filter", []map[string]interface{}{{"type": "transform", "expression": []interface{}{"TraceId"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pipelineHasTraceIDFilter(tc.query); got != tc.want {
				t.Fatalf("pipelineHasTraceIDFilter() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGetTracesDefaultWindowMetadata(t *testing.T) {
	result := emptyTracesResponse()
	addDefaultTraceWindowMetadata(result, GetTracesArgs{})
	if result["window_source"] != "default" || result["window_minutes"] != 60 {
		t.Fatalf("window metadata = %#v", result)
	}
}
