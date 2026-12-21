package workflows

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRUMWorkflowsRender(t *testing.T) {
	res, err := RUMSetup.Handler(context.Background(), &mcp.GetPromptRequest{
		Params: &mcp.GetPromptParams{Name: RUMSetup.Name, Arguments: map[string]string{"app": "web-app", "framework": "react"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(text, "get_rum_setup") || !strings.Contains(text, "web-app") {
		t.Fatalf("unexpected rum-setup prompt text: %s", text)
	}

	perfRes, err := FrontendPerformanceInvestigation.Handler(context.Background(), &mcp.GetPromptRequest{
		Params: &mcp.GetPromptParams{Name: FrontendPerformanceInvestigation.Name, Arguments: map[string]string{"app": "web-app", "time": "1h"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	perfText := perfRes.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(perfText, "get_rum_summary") || !strings.Contains(perfText, "get_trace_waterfall") {
		t.Fatalf("unexpected frontend-performance-investigation prompt text: %s", perfText)
	}
}
