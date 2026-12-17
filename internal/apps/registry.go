// Package apps embeds and indexes MCP Apps UI resources served by last9-mcp.
package apps

import (
	_ "embed"
	"slices"
	"strings"
)

const (
	ExtensionID = "io.modelcontextprotocol/ui"
	MIMEType    = "text/html;profile=mcp-app"

	URIMetricChart       = "ui://last9/metric-chart"
	URIAlertsPanel       = "ui://last9/alerts-panel"
	URIExceptionsBoard   = "ui://last9/exceptions-board"
	URIFleetOverview     = "ui://last9/fleet-overview"
	URITraceWaterfall    = "ui://last9/trace-waterfall"
	URILogExplorer       = "ui://last9/log-explorer"
	URITraceList         = "ui://last9/trace-list"
	URIOperationsTable   = "ui://last9/operations-table"
	URIWorkspaceOverview = "ui://last9/workspace-overview"
	URIFlamegraph        = "ui://last9/flamegraph"
	URIDependencyMap     = "ui://last9/dependency-map"
	URIAlertBuilder      = "ui://last9/alert-builder"
	URIDashboardPreview  = "ui://last9/dashboard-preview"
	URIDropRuleBuilder   = "ui://last9/drop-rule-builder"
)

//go:embed ext-apps-2.0.4.js
var bridgeJS string

//go:embed tokens.css
var tokensCSS string

//go:embed metric_chart.html
var metricChartHTML string

//go:embed alerts_panel.html
var alertsPanelHTML string

//go:embed exceptions_board.html
var exceptionsBoardHTML string

//go:embed fleet_overview.html
var fleetOverviewHTML string

//go:embed trace_waterfall.html
var traceWaterfallHTML string

//go:embed log_explorer.html
var logExplorerHTML string

//go:embed trace_list.html
var traceListHTML string

//go:embed operations_table.html
var operationsTableHTML string

//go:embed workspace_overview.html
var workspaceOverviewHTML string

//go:embed flamegraph.html
var flamegraphHTML string

//go:embed dependency_map.html
var dependencyMapHTML string

//go:embed alert_builder.html
var alertBuilderHTML string

//go:embed dashboard_preview.html
var dashboardPreviewHTML string

//go:embed drop_rule_builder.html
var dropRuleBuilderHTML string

type AppSpec struct {
	Slug          string
	URI           string
	Name          string
	Title         string
	Description   string
	ToolNames     []string
	ActionTools   []string
	MaxHTMLBytes  int
	PrefersBorder bool
	HTML          string
}

var catalog = []AppSpec{
	{
		Slug:          "metric-chart",
		URI:           URIMetricChart,
		Name:          "metric-chart",
		Title:         "Metric chart",
		Description:   "Interactive chart for Prometheus range-query results",
		ToolNames:     []string{"prometheus_range_query"},
		ActionTools:   []string{"get_change_events"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          metricChartHTML,
	},
	{
		Slug:          "alerts-panel",
		URI:           URIAlertsPanel,
		Name:          "alerts-panel",
		Title:         "Alerts panel",
		Description:   "Interactive triage and acknowledgement panel for get_alerts results",
		ToolNames:     []string{"get_alerts"},
		ActionTools:   []string{"get_alerts", "acknowledge_alert", "mute_alert_group", "reassign_alert"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          alertsPanelHTML,
	},
	{
		Slug:          "exceptions-board",
		URI:           URIExceptionsBoard,
		Name:          "exceptions-board",
		Title:         "Exceptions board",
		Description:   "Interactive exception grouping and trace drill-down for get_exceptions results",
		ToolNames:     []string{"get_exceptions"},
		ActionTools:   []string{"get_service_traces", "get_trace_waterfall"},
		MaxHTMLBytes:  36 * 1024,
		PrefersBorder: true,
		HTML:          exceptionsBoardHTML,
	},
	{
		Slug:          "fleet-overview",
		URI:           URIFleetOverview,
		Name:          "fleet-overview",
		Title:         "Fleet overview",
		Description:   "Interactive Discover Services summary table and performance inspector",
		ToolNames:     []string{"get_service_summary"},
		ActionTools:   []string{"get_service_performance_details"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          fleetOverviewHTML,
	},
	{
		Slug:          "trace-waterfall",
		URI:           URITraceWaterfall,
		Name:          "trace-waterfall",
		Title:         "Trace waterfall",
		Description:   "Interactive span waterfall timeline with attribute and log drill-down",
		ToolNames:     []string{"get_trace_waterfall"},
		ActionTools:   []string{"get_trace_waterfall", "get_service_logs"},
		MaxHTMLBytes:  36 * 1024,
		PrefersBorder: true,
		HTML:          traceWaterfallHTML,
	},
	{
		Slug:          "log-explorer",
		URI:           URILogExplorer,
		Name:          "log-explorer",
		Title:         "Log explorer",
		Description:   "Interactive log severity triage and attribute inspector",
		ToolNames:     []string{"get_service_logs", "get_logs"},
		ActionTools:   []string{"get_service_logs", "get_trace_waterfall"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          logExplorerHTML,
	},
	{
		Slug:          "trace-list",
		URI:           URITraceList,
		Name:          "trace-list",
		Title:         "Trace list",
		Description:   "Interactive trace latency and error list with inline waterfall preview",
		ToolNames:     []string{"get_service_traces", "get_traces"},
		ActionTools:   []string{"get_trace_waterfall"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          traceListHTML,
	},
	{
		Slug:          "operations-table",
		URI:           URIOperationsTable,
		Name:          "operations-table",
		Title:         "Operations table",
		Description:   "Interactive Discover Services operations RPM, latency, and error view",
		ToolNames:     []string{"get_service_operations_summary"},
		ActionTools:   []string{"get_service_traces", "get_service_logs"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          operationsTableHTML,
	},
	{
		Slug:          "workspace-overview",
		URI:           URIWorkspaceOverview,
		Name:          "workspace-overview",
		Title:         "Workspace overview",
		Description:   "Cross-signal workspace telemetry health strip and drill-downs",
		ToolNames:     []string{"get_workspace_overview"},
		ActionTools:   []string{"get_alerts", "get_service_summary", "get_exceptions"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          workspaceOverviewHTML,
	},
	{
		Slug:          "flamegraph",
		URI:           URIFlamegraph,
		Name:          "flamegraph",
		Title:         "Flamegraph",
		Description:   "Interactive CPU, memory, and wall profile flamegraph with hotspot triage",
		ToolNames:     []string{"get_flamegraph"},
		ActionTools:   []string{"get_top_functions"},
		MaxHTMLBytes:  36 * 1024,
		PrefersBorder: true,
		HTML:          flamegraphHTML,
	},
	{
		Slug:          "dependency-map",
		URI:           URIDependencyMap,
		Name:          "dependency-map",
		Title:         "Dependency map",
		Description:   "Interactive service topology and RED edge inspector",
		ToolNames:     []string{"get_service_dependency_graph"},
		ActionTools:   []string{"get_service_performance_details", "get_service_operations_summary"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          dependencyMapHTML,
	},
	{
		Slug:          "alert-builder",
		URI:           URIAlertBuilder,
		Name:          "alert-builder",
		Title:         "Alert builder",
		Description:   "Interactive alert expression validator and draft creator",
		ToolNames:     []string{"recommend_alert_config"},
		ActionTools:   []string{"validate_alert_expression", "create_alert", "get_entity_kpis", "get_alert_groups"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          alertBuilderHTML,
	},
	{
		Slug:          "dashboard-preview",
		URI:           URIDashboardPreview,
		Name:          "dashboard-preview",
		Title:         "Dashboard preview",
		Description:   "Interactive panel validation grid for preview_dashboard output",
		ToolNames:     []string{"preview_dashboard"},
		ActionTools:   []string{"validate_dashboard", "create_dashboard", "patch_dashboard"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          dashboardPreviewHTML,
	},
	{
		Slug:          "drop-rule-builder",
		URI:           URIDropRuleBuilder,
		Name:          "drop-rule-builder",
		Title:         "Drop rule builder",
		Description:   "Interactive log pattern footprint viewer and drop-rule creator",
		ToolNames:     []string{"get_log_patterns"},
		ActionTools:   []string{"add_drop_rule", "get_drop_rules"},
		MaxHTMLBytes:  32 * 1024,
		PrefersBorder: true,
		HTML:          dropRuleBuilderHTML,
	},
}

// All returns a copy of all registered MCP App specs.
func All() []AppSpec {
	return slices.Clone(catalog)
}

// ByURI looks up an MCP App spec by its ui:// URI.
func ByURI(uri string) (AppSpec, bool) {
	for _, spec := range catalog {
		if spec.URI == uri {
			return spec, true
		}
	}
	return AppSpec{}, false
}

// ByTool looks up an MCP App spec attached to a tool name.
func ByTool(toolName string) (AppSpec, bool) {
	for _, spec := range catalog {
		if slices.Contains(spec.ToolNames, toolName) {
			return spec, true
		}
	}
	return AppSpec{}, false
}

// IsAppCallableTool reports whether toolName may be called from an app UI.
func IsAppCallableTool(toolName string) bool {
	for _, spec := range catalog {
		if slices.Contains(spec.ToolNames, toolName) || slices.Contains(spec.ActionTools, toolName) {
			return true
		}
	}
	return false
}

// RenderHTML returns the self-contained HTML document for spec.
func RenderHTML(spec AppSpec) string {
	html := strings.Replace(spec.HTML, "/*__MCP_APPS_TOKENS__*/", tokensCSS, 1)
	return strings.Replace(html, "/*__MCP_APPS_BRIDGE__*/", bridgeJS, 1)
}

// BridgeJS returns the embedded SEP-1865 bridge script.
func BridgeJS() string {
	return bridgeJS
}
