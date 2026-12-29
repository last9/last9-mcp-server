package codemode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func triageRegistry() *Registry {
	rows := `[` + strings.TrimSuffix(strings.Repeat(`{"ts":"2026-12-15T08:00:00Z","level":"info","body":"GET /checkout 200 312ms"},`, 40), ",") + `]`
	return NewRegistry([]ToolEntry{
		testToolEntry("get_service_summary", `{"service":"checkout","p95_ms":312,"error_rate":0.4}`),
		testToolEntry("get_service_logs", rows),
		testToolEntry("get_service_traces", rows),
		{
			Name: "get_alerts",
			Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				return errResult("alerts backend unavailable"), nil
			},
		},
	})
}

const triageScript = `
	const r = last9.parallel({
		summary: {tool: "get_service_summary", args: {service: "checkout"}},
		logs: {tool: "get_service_logs", args: {service: "checkout"}},
		traces: {tool: "get_service_traces", args: {service: "checkout"}},
	});
	let alerts = "unavailable";
	try { alerts = last9.get_alerts({}); } catch (e) {}
	return {p95_ms: r.summary.p95_ms, log_lines: r.logs.length, spans: r.traces.length, alerts};
`

func textEvidence(t *testing.T, result *mcp.CallToolResult) ExecuteCodeEvidence {
	t.Helper()
	var evidence ExecuteCodeEvidence
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &evidence); err != nil {
		t.Fatalf("text is not execute_code JSON: %v", err)
	}
	return evidence
}

func TestExecuteCodeTextOmitsSuccessfulCallEvidence(t *testing.T) {
	result, _, err := NewExecuteCodeHandler(NewExecutor(triageRegistry(), Limits{}))(
		context.Background(), nil, ExecuteCodeArgs{Code: triageScript})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text block %d bytes, structuredContent %d bytes", len(text), len(structured))

	full := result.StructuredContent.(ExecuteCodeEvidence)
	if len(full.Calls) != 4 {
		t.Fatalf("structured calls = %+v, want four", full.Calls)
	}
	for _, call := range full.Calls {
		if call.Evidence == nil {
			t.Fatalf("structuredContent lost evidence for %s", call.Tool)
		}
	}

	got := textEvidence(t, result)
	if got.Output != full.Output || len(got.Calls) != len(full.Calls) {
		t.Fatalf("text = %s, want structured output and every call", text)
	}
	for i, call := range got.Calls {
		want := full.Calls[i]
		if call.Sequence != want.Sequence || call.Tool != want.Tool || call.Executed != want.Executed ||
			call.DurationMs != want.DurationMs || call.IsError != want.IsError || len(call.Arguments) != len(want.Arguments) {
			t.Fatalf("text call %d = %+v, want metadata of %+v", i, call, want)
		}
		if call.IsError {
			if !strings.Contains(call.Evidence.(string), "alerts backend unavailable") {
				t.Fatalf("text dropped the failed call's evidence: %+v", call)
			}
		} else if call.Evidence != nil {
			t.Fatalf("text kept evidence for successful call %s", call.Tool)
		}
	}
	if len(text)*3 > len(structured) {
		t.Fatalf("text block %d bytes, want under a third of structuredContent %d bytes", len(text), len(structured))
	}
}

func TestExecuteCodeTextMatchesOutputSchema(t *testing.T) {
	schemaJSON, err := json.Marshal(ExecuteCodeOutputSchema())
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _, err := NewExecuteCodeHandler(NewExecutor(triageRegistry(), Limits{}))(
		context.Background(), nil, ExecuteCodeArgs{Code: triageScript})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	var value any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &value); err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(value); err != nil {
		t.Fatalf("text block does not match output schema: %v", err)
	}
}

func TestExecuteCodeTextKeepsEveryCallWhenEvidenceOverflows(t *testing.T) {
	const maxOutputBytes = 1024
	reg := NewRegistry([]ToolEntry{testToolEntry("get_test_data", `{"payload":"`+strings.Repeat("r", 900)+`"}`)})
	result, _, err := NewExecuteCodeHandler(NewExecutor(reg, Limits{MaxOutputBytes: maxOutputBytes}))(
		context.Background(), nil, ExecuteCodeArgs{Code: `for (let i = 0; i < 8; i++) last9.get_test_data({}); return "done";`})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if len(text) > maxOutputBytes {
		t.Fatalf("text length = %d, want at most %d", len(text), maxOutputBytes)
	}
	got := textEvidence(t, result)
	if len(got.Calls) != 8 || got.CallsTruncated || got.Output != "done" {
		t.Fatalf("text = %s, want all eight calls and the output untouched", text)
	}
	structured := result.StructuredContent.(ExecuteCodeEvidence)
	if !structured.CallsTruncated && !structured.OutputTruncated {
		t.Fatalf("structuredContent = %+v, want its own bound to cut calls or output", structured)
	}
}
