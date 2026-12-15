package codemode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tracedCall is the part of structuredContent.calls that clients read to learn
// which inner tools ran and whether each succeeded.
type tracedCall struct {
	Tool    string `json:"tool"`
	IsError bool   `json:"is_error"`
}

func structuredCalls(t *testing.T, result *mcp.CallToolResult) []tracedCall {
	t.Helper()
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent: %v", err)
	}
	var payload struct {
		Calls []tracedCall `json:"calls"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal structuredContent %s: %v", raw, err)
	}
	if payload.Calls == nil {
		t.Fatalf("structuredContent %s has no calls list", raw)
	}
	return payload.Calls
}

func assertCalls(t *testing.T, got, want []tracedCall) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("calls = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("calls = %+v, want %+v", got, want)
		}
	}
}

func traceRegistry() *Registry {
	return NewRegistry([]ToolEntry{
		testToolEntry("get_ok", `{"ok":true}`),
		{
			Name: "get_fail",
			Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				return errResult("bad query syntax"), nil
			},
		},
	})
}

func TestExecuteCodeCallTraceSurvivesOutputBounds(t *testing.T) {
	const maxOutputBytes = 1024
	calls := `last9.get_ok({}); try { last9.get_fail({}); } catch (e) {} last9.get_ok({});`
	want := []tracedCall{{Tool: "get_ok"}, {Tool: "get_fail", IsError: true}, {Tool: "get_ok"}}
	cases := []struct {
		name      string
		code      string
		isError   bool
		truncated bool
	}{
		{name: "small output", code: calls + `return "done";`},
		{name: "cap-sized output", code: calls + `return "x".repeat(1024);`, truncated: true},
		{name: "small error", code: calls + `throw "small diagnostic";`, isError: true},
		{name: "cap-sized error", code: calls + `throw "x".repeat(1024);`, isError: true, truncated: true},
	}
	handler := NewExecuteCodeHandler(NewExecutor(traceRegistry(), Limits{MaxOutputBytes: maxOutputBytes}))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{Code: tc.code})
			if err != nil {
				t.Fatalf("execute code: %v", err)
			}
			if result.IsError != tc.isError {
				t.Fatalf("IsError = %v, want %v", result.IsError, tc.isError)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if len(text) > maxOutputBytes {
				t.Fatalf("text length = %d, want at most %d", len(text), maxOutputBytes)
			}
			if got := strings.Contains(text, "truncated at"); got != tc.truncated {
				t.Fatalf("text truncated = %v, want %v: %q", got, tc.truncated, text)
			}
			assertCalls(t, structuredCalls(t, result), want)
		})
	}
}

func TestExecuteCodeCallTraceOmitsCallsBeyondMaxCalls(t *testing.T) {
	handler := NewExecuteCodeHandler(NewExecutor(traceRegistry(), Limits{MaxCalls: 2}))

	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{
		Code: `for (let i = 0; i < 5; i++) { try { last9.get_ok({}); } catch (e) {} } return "done";`,
	})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	assertCalls(t, structuredCalls(t, result), []tracedCall{{Tool: "get_ok"}, {Tool: "get_ok"}})
}

func TestExecuteCodeTimeoutKeepsCompletedCallTrace(t *testing.T) {
	handler := NewExecuteCodeHandler(NewExecutor(traceRegistry(), Limits{Timeout: 500 * time.Millisecond}))

	result, _, err := handler(context.Background(), nil, ExecuteCodeArgs{
		Code: `last9.get_ok({}); try { last9.get_fail({}); } catch (e) {} while (true) {}`,
	})
	if err != nil {
		t.Fatalf("execute code: %v", err)
	}
	if !result.IsError {
		t.Fatal("timed-out script was not returned as a tool error")
	}
	if !utils.HasTimeoutGuidance(result) {
		t.Fatalf("timed-out script result meta = %v, want timeout guidance cause", result.Meta)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "timed out") || !strings.Contains(text, "[code_mode: 2 tool call(s)") {
		t.Fatalf("timeout text = %q, want timeout and call summary", text)
	}
	assertCalls(t, structuredCalls(t, result), []tracedCall{{Tool: "get_ok"}, {Tool: "get_fail", IsError: true}})
}
