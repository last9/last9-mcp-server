package codemode

import (
	"context"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// linkingTool returns linksPerCall deep links per call, as the []any a JSON
// decode yields or, when typed, as the []map[string]string Go tools set.
func linkingTool(linksPerCall int, typed bool, referenceURL string) ToolEntry {
	return ToolEntry{
		Name: "get_traces",
		Call: func(_ context.Context, args map[string]any) (*mcp.CallToolResult, error) {
			untypedLinks := make([]any, 0, linksPerCall)
			typedLinks := make([]map[string]string, 0, linksPerCall)
			for i := range linksPerCall {
				u := fmt.Sprintf("https://app.last9.io/traces?call=%v&trace=%d", args["call"], i)
				untypedLinks = append(untypedLinks, map[string]any{"label": "trace", "url": u})
				typedLinks = append(typedLinks, map[string]string{"label": "trace", "url": u})
			}
			meta := mcp.Meta{"links": untypedLinks}
			if typed {
				meta["links"] = typedLinks
			}
			if referenceURL != "" {
				meta["reference_url"] = fmt.Sprintf("%s?call=%v", referenceURL, args["call"])
			}
			return &mcp.CallToolResult{
				Meta:    meta,
				Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}},
			}, nil
		},
	}
}

// The caps are literal so that changing maxExecuteCodeLinks fails here.
func TestExecuteCodeBoundsDeepLinks(t *testing.T) {
	const referenceURL = "https://app.last9.io/traces/query"
	for _, tc := range []struct {
		name         string
		linksPerCall int
		typed        bool
		referenceURL string
		calls        int
		wantPerCall  int
		wantMeta     int
	}{
		{"one call below the cap", 24, false, "", 1, 24, 24},
		{"one call at the cap", 25, false, "", 1, 25, 25},
		{"one call over the cap", 26, false, "", 1, 25, 25},
		{"typed links over the cap", 26, true, "", 1, 25, 25},
		{"calls that together exceed the cap", 10, false, "", 4, 10, 25},
		{"reference_url beside links one below the cap", 24, false, referenceURL, 1, 24, 25},
		{"reference_url beside links at the cap", 25, false, referenceURL, 1, 25, 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := NewExecutor(NewRegistry([]ToolEntry{linkingTool(tc.linksPerCall, tc.typed, tc.referenceURL)}), Limits{})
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
