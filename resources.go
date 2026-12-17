package main

import (
	"context"

	"last9-mcp/internal/apps"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/utils"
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
	resourceURIMetricChart   = apps.URIMetricChart
	mcpAppsExtension         = apps.ExtensionID
	mcpAppsMIMEType          = apps.MIMEType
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
	registerMCPApps(server)
}

func registerMCPApps(server *last9mcp.Last9MCPServer) {
	for _, spec := range apps.All() {
		appSpec := spec
		server.Server.AddResource(&mcp.Resource{
			URI: appSpec.URI, Name: appSpec.Name, Title: appSpec.Title,
			Description: appSpec.Description,
			MIMEType:    mcpAppsMIMEType, Meta: mcp.Meta{"ui": map[string]any{}},
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			if req.Params.URI != appSpec.URI {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
				URI: appSpec.URI, MIMEType: mcpAppsMIMEType, Text: apps.RenderHTML(appSpec),
				Meta: mcp.Meta{"ui": map[string]any{"prefersBorder": appSpec.PrefersBorder}},
			}}}, nil
		})
	}
	server.Server.AddReceivingMiddleware(mcpAppsMiddleware)
}

func mcpAppsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "resources/read" {
			read, ok := req.(*mcp.ReadResourceRequest)
			if ok && read.Params != nil {
				if _, isApp := apps.ByURI(read.Params.URI); isApp && !clientSupportsApps(ctx, req) {
					return nil, mcp.ResourceNotFoundError(read.Params.URI)
				}
			}
		}
		result, err := next(ctx, method, req)
		if err != nil {
			return result, err
		}
		if method != "tools/list" && method != "resources/list" {
			return result, nil
		}
		enabled := clientSupportsApps(ctx, req)
		switch result := result.(type) {
		case *mcp.ListToolsResult:
			if !enabled {
				break
			}
			for i, tool := range result.Tools {
				spec, hasApp := apps.ByTool(tool.Name)
				isAction := apps.IsAppCallableTool(tool.Name)
				if !hasApp && !isAction {
					continue
				}
				copyTool := *tool
				meta := make(mcp.Meta, len(tool.Meta)+2)
				for k, v := range tool.Meta {
					meta[k] = v
				}
				uiMeta := map[string]any{"visibility": []string{"model", "app"}}
				if hasApp {
					uiMeta["resourceUri"] = spec.URI
					meta["ui/resourceUri"] = spec.URI
				}
				meta["ui"] = uiMeta
				copyTool.Meta = meta
				result.Tools[i] = &copyTool
			}
		case *mcp.ListResourcesResult:
			if !enabled {
				resources := result.Resources[:0]
				for _, resource := range result.Resources {
					if _, isApp := apps.ByURI(resource.URI); !isApp {
						resources = append(resources, resource)
					}
				}
				result.Resources = resources
			}
		}
		return result, nil
	}
}

func clientSupportsApps(ctx context.Context, req mcp.Request) bool {
	if utils.RequestSupportsApps(ctx) {
		return true
	}
	if initialize, ok := req.(*mcp.InitializeRequest); ok && initialize.Params != nil {
		return hasAppsCapability(initialize.Params.Capabilities)
	}
	session, ok := req.GetSession().(*mcp.ServerSession)
	if !ok || session == nil {
		return false
	}
	params := session.InitializeParams()
	if params == nil {
		return false
	}
	return hasAppsCapability(params.Capabilities)
}

func hasAppsCapability(capabilities *mcp.ClientCapabilities) bool {
	if capabilities == nil {
		return false
	}
	value, ok := capabilities.Extensions[mcpAppsExtension]
	if !ok {
		return false
	}
	extension, ok := value.(map[string]any)
	if !ok {
		return false
	}
	mimeTypes, ok := extension["mimeTypes"].([]any)
	if !ok {
		return false
	}
	for _, mimeType := range mimeTypes {
		if mimeType == mcpAppsMIMEType {
			return true
		}
	}
	return false
}
