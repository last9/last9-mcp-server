package codemode

import (
	"context"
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
	if len(got) > maxOutputBytes+100 {
		t.Fatalf("large script error output length = %d, want bounded near %d", len(got), maxOutputBytes)
	}
	if !strings.Contains(got, "error truncated at 1024 bytes") {
		t.Fatalf("large script error output lacks truncation marker: %q", got)
	}
}
