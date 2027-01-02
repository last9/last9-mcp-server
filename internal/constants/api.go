package constants

import "time"

// API Endpoints
const (
	// Traces API endpoints
	EndpointTracesQueryRange = "/cat/api/traces/v2/query_range/json"
	EndpointTracesSeries     = "/cat/api/traces/v2/series/json"
	EndpointTraceDetails     = "/cat/api/traces/%s"
	EndpointTraceTagValues   = "/cat/api/traces/v2/label/json/%s/values"
	// EndpointTraceTags is the global trace tag catalog (scopes with prefixes stripped).
	EndpointTraceTags = "/cat/api/search/tags"

	// Logs API endpoints
	EndpointLogsQueryRange = "/logs/api/v2/query_range/json"
	// EndpointLogsSeries returns the label-sets present for a given log pipeline.
	// Used for pipeline-scoped attribute discovery.
	EndpointLogsSeries = "/logs/api/v2/series/json"
	// EndpointLogSearch answers a whole LogJSON search in one call: the API
	// plans, probes and fetches server-side. Sibling of EndpointLogsQueryRange,
	// which answers exactly one time range.
	EndpointLogSearch = "/logs/query"

	// Profiles API endpoints (continuous profiling / flamegraphs).
	EndpointProfilesQueryRange = "/profiles/api/v1/query_range/json"

	// Prometheus API endpoints
	EndpointPromQueryInstant = "/prom_query_instant"
	EndpointPromQuery        = "/prom_query"
	EndpointPromLabelValues  = "/prom_label_values"
	EndpointPromLabels       = "/prom_labels"
	EndpointAPMLabels        = "/apm/labels"

	// Organization and configuration endpoints
	EndpointDatasources          = "/datasources"
	EndpointOAuthAccessToken     = "/api/v4/oauth/access_token"
	EndpointOTelSettingsDrop     = "/otel_settings/drop"
	EndpointAlertRules           = "/alert-rules"
	EndpointAlertsMonitor        = "/alerts/monitor"
	EndpointEntitiesList         = "/entities/list"
	EndpointEntityKPI            = "/entities/%s/kpis/%s"
	EndpointEntityAlertRules     = "/entities/%s/alert-rules"
	EndpointNotificationSettings = "/notification_settings"
	// EndpointSuggest returns fuzzy entity-name suggestions for the did_you_mean tool.
	EndpointSuggest = "/suggest"

	// Dashboard API endpoints (v4)
	EndpointDashboards            = "/dashboards"
	EndpointDashboardByID         = "/dashboards/%s" // fmt with id; GET requires ?region=
	EndpointDashboardSnapshots    = "/dashboards/snapshots"
	EndpointDashboardSnapshotByID = "/dashboards/snapshots/%s"

	// DefaultHTTPTimeout is the fixed timeout used for outbound API calls and HTTP server read/write operations.
	DefaultHTTPTimeout = 3 * time.Minute

	// LogToolTimeoutBudget leaves the caller time to receive the tool result.
	LogToolTimeoutBudget = 55 * time.Second

	// PerChunkHTTPTimeout bounds a single chunked upstream call so one slow
	// chunk can't stall the whole tool invocation.
	PerChunkHTTPTimeout = LogSearchTimeout - 20*time.Second

	// ToolCallTimeout is the overall deadline of one tool call, across every
	// upstream request it makes (chunks, probes, follow-ups).
	ToolCallTimeout = DefaultHTTPTimeout

	// HTTPWriteTimeout starts when request headers are read, so it must outlive
	// ToolCallTimeout for the server to write the deadline error response.
	HTTPWriteTimeout = ToolCallTimeout + 15*time.Second

	// LogSearchTimeout bounds one server-side log search. Well under
	// LogToolTimeoutBudget so a slow body search fails fast with narrowing advice
	// instead of holding the agent for the full client timeout.
	LogSearchTimeout = LogToolTimeoutBudget - 5*time.Second
)

// HTTP Headers
const (
	HeaderAccept          = "Accept"
	HeaderContentType     = "Content-Type"
	HeaderXLast9APIToken  = "X-LAST9-API-TOKEN"
	HeaderXLast9Deadline  = "X-Last9-Deadline-Ms"
	HeaderUserAgent       = "User-Agent"
	HeaderContentTypeJSON = "application/json"
	HeaderAcceptJSON      = "application/json"
)

// Bearer token prefix
const BearerPrefix = "Bearer "

// User Agent
const UserAgentLast9MCP = "Last9-MCP-Server/1.0"
