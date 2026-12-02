package main

import (
	"context"
	"strings"
	"testing"

	"last9-mcp/internal/codemode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var typedOutputTools = []string{
	"get_alerts",
	"get_exceptions",
	"get_service_operations_summary",
	"get_service_summary",
	"get_workspace_overview",
	"list_datasources",
	"prometheus_instant_query",
	"prometheus_range_query",
}

func TestCodeModeSignaturesIncludeOutputTypes(t *testing.T) {
	entry := codemode.ToolEntry{
		Name:         "get_workspace_overview",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"lookback_minutes": map[string]any{"type": "integer"}}, "required": []any{"lookback_minutes"}},
	}
	signature := codemode.FormatSignature(entry)
	if !strings.Contains(signature, ") => { lookback_minutes: number }") {
		t.Fatalf("signature has no output type: %s", signature)
	}
}

func TestStructuredJSONPreservesLegacyText(t *testing.T) {
	type input struct{}
	type output struct {
		Count int `json:"count"`
	}
	const legacy = "{\n  \"count\": 3\n}"
	handler := func(context.Context, *mcp.CallToolRequest, input) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: legacy}}}, nil, nil
	}
	session := connectToolFixture(t, registeredToolFixture{tool: &mcp.Tool{Name: "get_typed_test"}}, withStructuredJSON[input, output](handler))
	result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_typed_test", Arguments: map[string]any{}})
	if got := toolResultText(result); got != legacy {
		t.Fatalf("text changed: got %q, want %q", got, legacy)
	}
	structured, ok := result.StructuredContent.(map[string]any)
	if !ok || structured["count"] != float64(3) {
		t.Fatalf("structured content = %#v", result.StructuredContent)
	}
}

func TestCodeConsumedToolsDeclareObjectOutputSchemas(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, name := range typedOutputTools {
		tool := toolByName(t, tools, name)
		schema := schemaAsMap(t, tool.OutputSchema)
		typeOK := schema["type"] == "object" || schema["type"] == "array"
		if types, ok := schema["type"].([]any); ok {
			for _, typ := range types {
				typeOK = typeOK || typ == "object" || typ == "array"
			}
		}
		if !typeOK {
			t.Errorf("%s output schema = %#v, want object or array schema", name, tool.OutputSchema)
		}
	}
}
