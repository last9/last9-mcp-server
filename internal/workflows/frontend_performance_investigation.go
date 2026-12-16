package workflows

import (
	"context"

	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	frontendPerfName        = "frontend-performance-investigation"
	frontendPerfTitle       = "Investigate Frontend Performance"
	frontendPerfDescription = "Diagnose slow Web Vitals, degraded browser routes, and correlated backend traces for a RUM app."
)

var frontendPerfArgs = []*mcp.PromptArgument{
	{Name: "app", Description: "RUM application name from list_rum_applications", Required: true},
	{Name: "time", Description: "Time window to investigate, e.g. 1h or an absolute range", Required: true},
	{Name: "env", Description: "Deployment environment; all environments if omitted", Required: false},
	{Name: "vital", Description: "Specific vital to inspect (lcp, inp, cls, fcp, ttfb)", Required: false},
}

func frontendPerfHandler(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	var args map[string]string
	if req.Params != nil {
		args = req.Params.Arguments
	}
	return renderWorkflow(frontendPerfName, frontendPerfDescription,
		prompts.FrontendPerformanceInvestigationWorkflow, args, frontendPerfArgs)
}

var FrontendPerformanceInvestigation = Workflow{
	Name:        frontendPerfName,
	Title:       frontendPerfTitle,
	Description: frontendPerfDescription,
	Arguments:   frontendPerfArgs,
	Handler:     frontendPerfHandler,
}
