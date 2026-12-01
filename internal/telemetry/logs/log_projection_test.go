package logs

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestParseServiceLogEntriesProjectsMessageAndAttributes(t *testing.T) {
	response := map[string]any{"data": map[string]any{"resultType": "streams", "result": []any{
		map[string]any{"stream": map[string]any{"severity": "INFO", "msg": "order 42 failed", "status": "500", "ignored": "secret"}, "values": []any{
			[]any{"1700000000000000000", "prod_api"},
		}},
		map[string]any{"stream": map[string]any{"msg": "", "status": "200"}, "values": []any{
			[]any{"1700000001000000000", "fallback body"},
		}},
	}}}

	entries := parseServiceLogEntries(response, "api", serviceLogProjection{
		messageField: `attributes['msg']`,
		attributes:   []string{"msg", "status"},
	})
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if entries[0].Message != "order 42 failed" || entries[1].Message != "fallback body" {
		t.Fatalf("messages = %q, %q", entries[0].Message, entries[1].Message)
	}
	if entries[0].Attributes["status"] != "500" || len(entries[0].Attributes) != 2 {
		t.Fatalf("attributes = %#v", entries[0].Attributes)
	}
}

func TestGetServiceLogsRejectsInvalidProjectionBeforeRequest(t *testing.T) {
	handler := NewGetServiceLogsHandler(nil, apiModeCfg("http://unused"))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:  "api",
		MessageField: `attributes["msg"]`,
	})
	if err == nil || !strings.Contains(err.Error(), "single quotes") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateIncludedAttributesBoundsProjection(t *testing.T) {
	tooMany := make([]string, maxIncludedLogAttributes+1)
	for i := range tooMany {
		tooMany[i] = "field"
	}
	if _, err := validateIncludedAttributes(tooMany); err == nil {
		t.Fatal("expected count limit error")
	}
	if _, err := validateIncludedAttributes([]string{strings.Repeat("x", maxIncludedLogAttributeBytes+1)}); err == nil {
		t.Fatal("expected byte limit error")
	}
}

func TestLogSummaryUsesMessageFieldAndSuggestsItByDefault(t *testing.T) {
	values := make([]any, 25)
	for i := range values {
		values[i] = []any{"1700000000000000000", "prod_api"}
	}
	result := map[string]any{"data": map[string]any{"resultType": "streams", "result": []any{
		map[string]any{"stream": map[string]any{"msg": "request 42 failed"}, "values": values},
	}}}

	defaultSummary := summarizeLogResultForWire(result, logSummaryScope{})
	if !strings.Contains(defaultSummary["message_field_hint"].(string), `attributes['msg']`) {
		t.Fatalf("hint = %#v", defaultSummary["message_field_hint"])
	}
	selected := summarizeLogResultForWire(result, logSummaryScope{messageField: `attributes['msg']`})
	summary := selected["summary"].(logSummary)
	if got := summary.Patterns[0].Template; got != "request <*> failed" {
		t.Fatalf("template = %q", got)
	}
}
