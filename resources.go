package main

import (
	"context"

	"last9-mcp/internal/prompts"
	"last9-mcp/internal/workflows"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	resourceURILogjson       = "last9://reference/logjson"
	resourceURITracejson     = "last9://reference/tracejson"
	resourceURIServiceLogs   = "last9://reference/service_logs"
	resourceURIMetrics       = "last9://reference/metrics"
	resourceURIInvestigation = "last9://reference/investigation"
	resourceURIAlerting      = "last9://reference/alerting"
	resourceURIToolRecipes   = "last9://reference/tool_recipes"
	resourceURIServerPolicy  = "last9://reference/server_policy"
)

// registerReferenceResources registers whale tool manuals as MCP resources.
// Always registered (not gated by toolsets) so a metrics-only session can still
// read last9://reference/logjson if needed.
func registerReferenceResources(server *last9mcp.Last9MCPServer) {
	refs := []struct {
		uri         string
		name        string
		description string
		body        string
	}{
		{"last9://reference/create_dashboard_guide", "create_dashboard_guide", workflows.CreateDashboardGuide.Description, prompts.CreateDashboardGuideWorkflow},
		{"last9://reference/dashboard_examples", "dashboard_examples", workflows.DashboardExamples.Description, prompts.DashboardExamplesWorkflow},
		{"last9://reference/query_guide", "query_guide", workflows.QueryGuide.Description, prompts.QueryGuideWorkflow},
		{resourceURILogjson, "logjson", "Full logjson pipeline reference for get_logs", prompts.LogjsonReference},
		{resourceURITracejson, "tracejson", "Full tracejson pipeline reference for get_traces", prompts.TracejsonReference},
		{resourceURIServiceLogs, "service_logs", "Extended guidance for get_service_logs", prompts.ServiceLogsReference},
		{resourceURIMetrics, "metrics", "Prometheus range-query usage guide for prometheus_range_query", prompts.MetricsReference},
		{resourceURIInvestigation, "investigation", "Service-scoped investigation orchestration: tri-state semantics, severity routing, profile bootstrap", prompts.InvestigationReference},
		{resourceURIAlerting, "alerting", "Alert authoring: expression grammar, static vs adaptive fields, units, validate_alert_expression behaviour, rule templates, dashboard-panel flow", prompts.AlertingReference},
		{resourceURIToolRecipes, "tool_recipes", "Worked investigation, interpretation, dashboard and alert-authoring recipes", prompts.ToolRecipesReference},
		{resourceURIServerPolicy, "server_policy", "Extended tool selection, query and write policy", prompts.ServerPolicyReference},
	}

	handler := func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		for _, ref := range refs {
			if req.Params.URI == ref.uri {
				return &mcp.ReadResourceResult{
					Contents: []*mcp.ResourceContents{{
						URI:      ref.uri,
						MIMEType: "text/markdown",
						Text:     ref.body,
					}},
				}, nil
			}
		}
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}

	for _, ref := range refs {
		server.Server.AddResource(&mcp.Resource{
			URI:         ref.uri,
			Name:        ref.name,
			Description: ref.description,
			MIMEType:    "text/markdown",
		}, handler)
	}
}
