package workflows

import (
	"context"

	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	otelAuditName        = "otel-instrumentation-audit"
	otelAuditTitle       = "Audit OpenTelemetry Instrumentation"
	otelAuditDescription = "Audit a backend service's OpenTelemetry setup against what Last9 reads, then confirm each finding against received telemetry."
)

var otelAuditArgs = []*mcp.PromptArgument{
	{Name: "service", Description: "Service name to audit, as set in service.name", Required: false},
	{Name: "env", Description: "Deployment environment to check received telemetry in", Required: false},
}

func otelAuditHandler(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	var args map[string]string
	if req.Params != nil {
		args = req.Params.Arguments
	}
	return renderWorkflow(otelAuditName, otelAuditDescription, prompts.OTelInstrumentationAuditWorkflow, args, otelAuditArgs)
}

var OTelInstrumentationAudit = Workflow{
	Name:        otelAuditName,
	Title:       otelAuditTitle,
	Description: otelAuditDescription,
	Arguments:   otelAuditArgs,
	Handler:     otelAuditHandler,
}
