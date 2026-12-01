package codemode

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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
