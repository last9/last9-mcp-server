package codemode

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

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
			name := fmt.Sprintf("success/%d_calls/delta_%d", callCount, delta)
			t.Run(name, func(t *testing.T) {
				got := formatExecuteCodeResponse(&RunResult{Output: strings.Repeat("x", wantInputBytes), Calls: calls}, nil, maxOutputBytes)
				wantLen := maxOutputBytes + delta
				if delta > 0 {
					wantLen = maxOutputBytes
				}
				if len(got) != wantLen {
					t.Fatalf("response length = %d, want %d", len(got), wantLen)
				}
			})

			name = fmt.Sprintf("error/%d_calls/delta_%d", callCount, delta)
			t.Run(name, func(t *testing.T) {
				got := formatExecuteCodeResponse(&RunResult{Calls: calls}, errors.New(strings.Repeat("x", wantInputBytes)), maxOutputBytes)
				wantLen := maxOutputBytes + delta
				if delta > 0 {
					wantLen = maxOutputBytes
				}
				if len(got) != wantLen {
					t.Fatalf("response length = %d, want %d", len(got), wantLen)
				}
			})
		}
	}
}
