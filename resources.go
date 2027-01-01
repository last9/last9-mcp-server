package main

import (
	"context"
	_ "embed"
	"maps"
	"slices"
	"strings"

	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"
	"last9-mcp/internal/workflows"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	resourceURILogjson        = "last9://reference/logjson"
	resourceURITracejson      = "last9://reference/tracejson"
	resourceURIServiceLogs    = "last9://reference/service_logs"
	resourceURIMetrics        = "last9://reference/metrics"
	resourceURIInvestigation  = "last9://reference/investigation"
	resourceURIAlerting       = "last9://reference/alerting"
	resourceURIToolRecipes    = "last9://reference/tool_recipes"
	resourceURIEvents         = "last9://reference/events"
	resourceURIMetricChart    = "ui://last9/metric-chart"
	resourceURILogTable       = "ui://last9/log-table"
	resourceURITraceWaterfall = "ui://last9/trace-waterfall"
	mcpAppsExtension          = "io.modelcontextprotocol/ui"
	mcpAppsMIMEType           = "text/html;profile=mcp-app"
)

//go:embed internal/apps/metric_chart.html
var metricChartHTML string

//go:embed internal/apps/log_table.html
var logTableHTML string

//go:embed internal/apps/trace_waterfall.html
var traceWaterfallHTML string

//go:embed internal/apps/ext-apps-2.0.4.js
var mcpAppsBridge string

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
		{resourceURIEvents, "events", "SEP-3415 MCP Events guide: discovery, delivery modes, cursor bootstrap/backfill, routing, and untrusted payload isolation", prompts.EventsReference},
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

type mcpApp struct {
	uri, name, title, description string
	html                          string
	tools                         []string
}

var mcpApps = []mcpApp{
	{uri: resourceURIMetricChart, name: "metric-chart", title: "Metric chart", description: "Interactive chart for Prometheus range-query results", html: metricChartHTML, tools: []string{"prometheus_range_query"}},
	{uri: resourceURILogTable, name: "log-table", title: "Log explorer", description: "Interactive explorer for get_logs and get_service_logs results", html: logTableHTML, tools: []string{"get_logs", "get_service_logs"}},
	{uri: resourceURITraceWaterfall, name: "trace-waterfall", title: "Trace waterfall", description: "Interactive span waterfall for get_trace_waterfall results", html: traceWaterfallHTML, tools: []string{"get_trace_waterfall"}},
}

func mcpAppForURI(uri string) (mcpApp, bool) {
	for _, app := range mcpApps {
		if app.uri == uri {
			return app, true
		}
	}
	return mcpApp{}, false
}

func mcpAppForTool(name string) (mcpApp, bool) {
	for _, app := range mcpApps {
		if slices.Contains(app.tools, name) {
			return app, true
		}
	}
	return mcpApp{}, false
}

// registerMCPApps registers the views of apps with a tool in served, the
// directly served tools (nil: all), so no listed app lacks a tool linked to it.
func registerMCPApps(server *last9mcp.Last9MCPServer, served toolsets.Set) {
	for _, app := range mcpApps {
		if !slices.ContainsFunc(app.tools, served.Allows) {
			continue
		}
		body := strings.Replace(app.html, "/*__MCP_APPS_BRIDGE__*/", mcpAppsBridge, 1)
		server.Server.AddResource(&mcp.Resource{
			URI: app.uri, Name: app.name, Title: app.title, Description: app.description,
			MIMEType: mcpAppsMIMEType, Meta: mcp.Meta{"ui": map[string]any{}},
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			if req.Params.URI != app.uri {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
				URI: app.uri, MIMEType: mcpAppsMIMEType, Text: body,
				Meta: mcp.Meta{"ui": map[string]any{"prefersBorder": true}},
			}}}, nil
		})
	}
	server.Server.AddReceivingMiddleware(mcpAppsMiddleware)
}

// mcpAppsMiddleware shows MCP Apps resources, and the ui metadata linking tools
// to them, only to clients that negotiated the Apps extension.
func mcpAppsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "resources/read" {
			read, ok := req.(*mcp.ReadResourceRequest)
			if ok && read.Params != nil && !clientSupportsApps(ctx, req) {
				if _, isApp := mcpAppForURI(read.Params.URI); isApp {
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
				app, ok := mcpAppForTool(tool.Name)
				if !ok {
					continue
				}
				// Copy before writing: the tool and its Meta are the server's registered values.
				linked := *tool
				linked.Meta = maps.Clone(tool.Meta)
				if linked.Meta == nil {
					linked.Meta = mcp.Meta{}
				}
				linked.Meta["ui"] = map[string]any{"resourceUri": app.uri, "visibility": []string{"model", "app"}}
				result.Tools[i] = &linked
			}
		case *mcp.ListResourcesResult:
			if !enabled {
				resources := result.Resources[:0]
				for _, resource := range result.Resources {
					if _, isApp := mcpAppForURI(resource.URI); !isApp {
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
