package codemode

import (
	"context"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func linkingTool(linksPerCall int) ToolEntry {
	return ToolEntry{
		Name: "get_traces",
		Call: func(_ context.Context, args map[string]any) (*mcp.CallToolResult, error) {
			links := make([]any, 0, linksPerCall)
			for i := range linksPerCall {
				links = append(links, map[string]any{"label": "trace", "url": fmt.Sprintf("https://app.last9.io/traces?call=%v&trace=%d", args["call"], i)})
			}
			return &mcp.CallToolResult{
				Meta:    mcp.Meta{"links": links},
				Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}},
			}, nil
		},
	}
}

func TestExecuteCodeBoundsDeepLinks(t *testing.T) {
	for _, tc := range []struct {
		name         string
		linksPerCall int
		calls        int
		wantPerCall  int
		wantMeta     int
	}{
		{"one call below the cap", maxExecuteCodeLinks - 1, 1, maxExecuteCodeLinks - 1, maxExecuteCodeLinks - 1},
		{"one call at the cap", maxExecuteCodeLinks, 1, maxExecuteCodeLinks, maxExecuteCodeLinks},
		{"one call over the cap", maxExecuteCodeLinks + 1, 1, maxExecuteCodeLinks, maxExecuteCodeLinks},
		{"calls that together exceed the cap", 10, 4, 10, maxExecuteCodeLinks},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := NewExecutor(NewRegistry([]ToolEntry{linkingTool(tc.linksPerCall)}), Limits{})
			code := fmt.Sprintf(`for (let i = 0; i < %d; i++) { last9.get_traces({call: i}); } return 1;`, tc.calls)
			run, err := exec.runInProcess(context.Background(), code)
			if err != nil {
				t.Fatalf("execute code: %v", err)
			}
			if len(run.Calls) != tc.calls {
				t.Fatalf("calls = %d, want %d", len(run.Calls), tc.calls)
			}
			for _, call := range run.Calls {
				if len(call.Links) != tc.wantPerCall {
					t.Errorf("call %d carries %d links, want %d", call.Sequence, len(call.Links), tc.wantPerCall)
				}
			}
			links, _ := buildExecuteCodeMeta(nil, run)["links"].([]map[string]string)
			if len(links) != tc.wantMeta {
				t.Errorf("_meta.links has %d links, want %d", len(links), tc.wantMeta)
			}
		})
	}
}
