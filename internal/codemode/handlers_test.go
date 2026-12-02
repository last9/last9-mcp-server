package codemode

import (
	"context"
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
					})
				}
			}
		}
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
