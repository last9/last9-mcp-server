package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestExecuteCodeBoundsSuccessfulResponseAfterCallSummary(t *testing.T) {
	const maxOutputBytes = 1024
	reg := NewRegistry([]ToolEntry{{
		Name: "get_test_data",
		Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			return textResult(`{"ok":true}`), nil
		},
	}})
	handler := NewExecuteCodeHandler(NewExecutor(reg, Limits{MaxOutputBytes: maxOutputBytes}))

	code := `
		for (let i = 0; i < 20; i++) last9.get_test_data({});
		return "x".repeat(1024);
	`
	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{Code: code})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	got := result.Content[0].(*mcp.TextContent).Text
	if len(got) > maxOutputBytes {
		t.Fatalf("successful response length = %d, want at most %d\n%s", len(got), maxOutputBytes, fmt.Sprintf("suffix: %q", got[len(got)-100:]))
	}
	calls := result.StructuredContent.(map[string]any)["calls"].([]CallRecord)
	wantSuffix := "\n\n" + formatCallSummary(calls)
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("successful response suffix = %q, want %q", got[len(got)-100:], wantSuffix)
	}
}

func TestExecuteCodeUsesStructuredContent(t *testing.T) {
	reg := NewRegistry([]ToolEntry{{
		Name: "get_test_data",
		Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				Content:           []mcp.Content{&mcp.TextContent{Text: "legacy text"}},
				StructuredContent: map[string]any{"count": 3},
			}, nil
		},
	}})
	result, _, err := NewExecuteCodeHandler(NewExecutor(reg, Limits{}))(
		context.Background(), nil, ExecuteCodeArgs{Code: `return last9.get_test_data({}).count;`})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Content[0].(*mcp.TextContent).Text; !strings.HasPrefix(got, "3") {
		t.Fatalf("execute_code output = %q, want structured count", got)
	}
}

func TestExecuteCodeBoundsScriptErrorOutput(t *testing.T) {
	const maxOutputBytes = 1024
	handler := NewExecuteCodeHandler(NewExecutor(NewRegistry(nil), Limits{MaxOutputBytes: maxOutputBytes}))

	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{Code: `throw "small diagnostic";`})
	if err != nil {
		t.Fatalf("small script error: %v", err)
	}
	if got := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, "small diagnostic") {
		t.Fatalf("small script error output = %q, want diagnostic", got)
	}

	result, _, err = handler(context.Background(), nil, ExecuteCodeArgs{Code: `throw "x".repeat(64 * 1024);`})
	if err != nil {
		t.Fatalf("large script error: %v", err)
	}
	got := result.Content[0].(*mcp.TextContent).Text
	if len(got) > maxOutputBytes {
		t.Fatalf("large script error output length = %d, want at most %d", len(got), maxOutputBytes)
	}
	if !strings.Contains(got, "error truncated at 1024 bytes") {
		t.Fatalf("large script error output lacks truncation marker: %q", got)
	}
}

func TestFormatExecuteCodeResponseBoundsCompleteResponse(t *testing.T) {
	const maxOutputBytes = 1024
	for _, callCount := range []int{0, 1, 20} {
		calls := make([]CallRecord, callCount)
		for i := range calls {
			calls[i] = CallRecord{Tool: "get_test_data"}
		}
		summaryBytes := 0
		if callCount > 0 {
			summaryBytes = len("\n\n" + formatCallSummary(calls))
		}
		for _, delta := range []int{-1, 0, 1} {
			wantInputBytes := maxOutputBytes + delta - summaryBytes
			if wantInputBytes < 1 {
				t.Fatalf("invalid test input for %d calls and delta %d", callCount, delta)
			}
			for _, encoding := range []string{"ascii", "utf8"} {
				for _, response := range []string{"success", "error"} {
					name := fmt.Sprintf("%s/%s/%d_calls/delta_%d", response, encoding, callCount, delta)
					t.Run(name, func(t *testing.T) {
						label := "output"
						if response == "error" {
							label = "error"
						}
						input := strings.Repeat("x", wantInputBytes)
						if encoding == "utf8" {
							cutAt := maxOutputBytes - len(fmt.Sprintf("\n... [%s truncated at %d bytes]", label, maxOutputBytes))
							input = utf8Text(wantInputBytes, cutAt)
						}
						var got string
						if response == "error" {
							got = formatExecuteCodeResponse(&RunResult{Calls: calls}, errors.New(input), maxOutputBytes)
						} else {
							got = formatExecuteCodeResponse(&RunResult{Output: input, Calls: calls}, nil, maxOutputBytes)
						}
						if !utf8.ValidString(got) {
							t.Fatalf("response is not valid UTF-8: %q", got)
						}
						if len(got) > maxOutputBytes {
							t.Fatalf("response length = %d, want at most %d", len(got), maxOutputBytes)
						}
						if delta <= 0 && len(got) != maxOutputBytes+delta {
							t.Fatalf("response length = %d, want %d", len(got), maxOutputBytes+delta)
						}
						if callCount > 0 {
							wantSuffix := "\n\n" + formatCallSummary(calls)
							if !strings.HasSuffix(got, wantSuffix) {
								t.Fatalf("response suffix = %q, want %q", got[len(got)-len(wantSuffix):], wantSuffix)
							}
						}
					})
				}
			}
		}
	}
}

func TestFormatExecuteCodeResponseBoundsSummaryLargerThanLimit(t *testing.T) {
	const maxOutputBytes = 40
	got := formatExecuteCodeResponse(&RunResult{
		Output: "output",
		Calls:  []CallRecord{{Tool: "get_test_data"}},
	}, nil, maxOutputBytes)
	if len(got) > maxOutputBytes {
		t.Fatalf("response length = %d, want at most %d", len(got), maxOutputBytes)
	}
}

func utf8Text(size, boundary int) string {
	const emoji = "🙂"
	prefix := 0
	if boundary >= 1 && boundary+len(emoji)-1 <= size {
		prefix = boundary - 1
	}
	return strings.Repeat("x", prefix) + emoji + strings.Repeat("x", size-prefix-len(emoji))
}

func TestExecuteCodeStructuredContentCarriesCallArgs(t *testing.T) {
	reg := NewRegistry([]ToolEntry{{
		Name: "get_test_data",
		Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			return textResult(`{"ok":true}`), nil
		},
	}})
	handler := NewExecuteCodeHandler(NewExecutor(reg, Limits{}))

	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{
		Code: `return last9.get_test_data({service_name: "checkout"});`,
	})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	if result.StructuredContent == nil {
		t.Fatal("successful execute_code result has no structuredContent")
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent: %v", err)
	}
	var payload struct {
		Calls []CallRecord `json:"calls"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal structuredContent: %v", err)
	}
	if len(payload.Calls) != 1 {
		t.Fatalf("calls length = %d, want 1", len(payload.Calls))
	}
	call := payload.Calls[0]
	if call.Tool != "get_test_data" {
		t.Fatalf("call tool = %q, want get_test_data", call.Tool)
	}
	if call.Args["service_name"] != "checkout" {
		t.Fatalf("call args = %v, want service_name checkout", call.Args)
	}
}

func TestExecuteCodeRecordedArgsBounded(t *testing.T) {
	reg := NewRegistry([]ToolEntry{{
		Name: "get_test_data",
		Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			return textResult(`{"ok":true}`), nil
		},
	}})
	handler := NewExecuteCodeHandler(NewExecutor(reg, Limits{}))

	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{
		Code: `return last9.get_test_data({big: "x".repeat(64 * 1024)});`,
	})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(raw), "_truncated") {
		t.Fatalf("oversized call args not marked truncated: %s", raw)
	}
}

func TestExecuteCodeStructuredContentCarriesFailedInnerCall(t *testing.T) {
	reg := NewRegistry([]ToolEntry{{
		Name: "get_test_data",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			return errResult("bad query syntax"), nil
		},
	}})
	handler := NewExecuteCodeHandler(NewExecutor(reg, Limits{}))

	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{
		Code: `return last9.get_test_data({service_name: "checkout"});`,
	})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	if !result.IsError {
		t.Fatal("script failure was not returned as a tool error")
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent: %v", err)
	}
	var payload struct {
		Calls []CallRecord `json:"calls"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal structuredContent: %v", err)
	}
	if len(payload.Calls) != 1 {
		t.Fatalf("calls = %+v, want one failed inner call", payload.Calls)
	}
	call := payload.Calls[0]
	if call.Tool != "get_test_data" || !call.IsError || call.ResultPreview != "bad query syntax" {
		t.Fatalf("call = %+v, want failed get_test_data call with its result preview", call)
	}
}

func testToolEntry(name, result string) ToolEntry {
	return ToolEntry{
		Name: name,
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			return textResult(result), nil
		},
	}
}

func TestSearchToolsListsWholeRegistry(t *testing.T) {
	entries := make([]ToolEntry, 0, 120)
	for i := 0; i < 120; i++ {
		entries = append(entries, ToolEntry{Name: fmt.Sprintf("tool_%03d", i), Description: "read tool", InputSchema: map[string]any{"type": "object"}, Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			return textResult("{}"), nil
		}})
	}
	reg := NewRegistry(entries)
	handler := NewSearchToolsHandler(reg)
	result, _, err := handler(context.Background(), nil, SearchToolsArgs{Limit: 500, IncludeSchema: true})
	if err != nil {
		t.Fatalf("search_tools: %v", err)
	}
	var payload struct {
		TotalAvailable int            `json:"total_available"`
		Matches        []SearchResult `json:"matches"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &payload); err != nil {
		t.Fatalf("unmarshal search_tools result: %v", err)
	}
	if payload.TotalAvailable != 120 || len(payload.Matches) != 120 {
		t.Fatalf("total=%d matches=%d, want 120/120", payload.TotalAvailable, len(payload.Matches))
	}
	if payload.Matches[0].InputSchema == nil {
		t.Fatal("include_schema did not attach input schemas")
	}
}

func TestSearchToolsNamesOnlyAndCompactJSON(t *testing.T) {
	reg := testRegistry(t)
	handler := NewSearchToolsHandler(reg)
	result, _, err := handler(context.Background(), nil, SearchToolsArgs{
		IncludeSchema: true,
		DetailLevel:   SearchDetailNames,
	})
	if err != nil {
		t.Fatalf("search_tools: %v", err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, "\n") || strings.Contains(text, `"signature"`) || strings.Contains(text, `"summary"`) {
		t.Fatalf("names-only response contains extra detail or whitespace: %s", text)
	}
	var payload struct {
		Matches []SearchResult `json:"matches"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("unmarshal search_tools result: %v", err)
	}
	if len(payload.Matches) != 3 || payload.Matches[0].Name != "failing_tool" {
		t.Fatalf("matches = %+v, want three name-sorted tools", payload.Matches)
	}
}

func TestSearchToolsRejectsInvalidDetailLevel(t *testing.T) {
	handler := NewSearchToolsHandler(testRegistry(t))
	result, _, err := handler(context.Background(), nil, SearchToolsArgs{DetailLevel: "summary"})
	if err == nil || err.Error() != "detail_level must be one of names, signatures, or full" {
		t.Fatalf("search_tools error = %v, want invalid detail_level diagnostic", err)
	}
	if result != nil {
		t.Fatalf("search_tools result = %+v, want nil", result)
	}
}

func TestSearchToolsResponseSizes(t *testing.T) {
	reg := testRegistry(t)
	handler := NewSearchToolsHandler(reg)
	for _, query := range []string{"", "logs"} {
		result, _, err := handler(context.Background(), nil, SearchToolsArgs{Query: query})
		if err != nil {
			t.Fatalf("search_tools default: %v", err)
		}
		compact := result.Content[0].(*mcp.TextContent).Text
		var payload any
		if err := json.Unmarshal([]byte(compact), &payload); err != nil {
			t.Fatalf("unmarshal default result: %v", err)
		}
		before, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			t.Fatalf("marshal old result: %v", err)
		}
		namesResult, _, err := handler(context.Background(), nil, SearchToolsArgs{Query: query, DetailLevel: SearchDetailNames})
		if err != nil {
			t.Fatalf("search_tools names: %v", err)
		}
		names := namesResult.Content[0].(*mcp.TextContent).Text
		if len(names) >= len(compact) {
			t.Errorf("query=%q names response = %d bytes, want less than compact response %d", query, len(names), len(compact))
		}
		if len(compact) >= len(before) {
			t.Errorf("query=%q compact response = %d bytes, want less than indented response %d", query, len(compact), len(before))
		}
	}
}

func TestLimitsFromEnvOutputOverride(t *testing.T) {
	get := func(v string) func(string) string {
		return func(string) string { return v }
	}
	if got := LimitsFromEnv(get("")).MaxOutputBytes; got != 0 {
		t.Fatalf("unset env MaxOutputBytes = %d, want 0 (default applied later)", got)
	}
	if got := LimitsFromEnv(get("262144")).MaxOutputBytes; got != 262144 {
		t.Fatalf("override MaxOutputBytes = %d, want 262144", got)
	}
	if got := LimitsFromEnv(get("99999999")).MaxOutputBytes; got != maxEnvOutputBytes {
		t.Fatalf("oversized override clamped to %d, want %d", got, maxEnvOutputBytes)
	}
	if got := LimitsFromEnv(get("not-a-number")).MaxOutputBytes; got != 0 {
		t.Fatalf("invalid override MaxOutputBytes = %d, want 0", got)
	}
}
