package models

import (
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/signingkeys"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const DefaultMaxGetLogsEntries = 5000
const DefaultMaxGetTracesEntries = 5000

// DatasourceInfo holds resolved credentials for a named datasource.
// Populated at startup from the /datasources API response and cached in Config.Datasources.
type DatasourceInfo struct {
	Name      string
	ReadURL   string
	Username  string
	Password  string
	Region    string
	ClusterID string
	IsDefault bool
}

// Config holds the server configuration parameters
type Config struct {
	MCPServerInfo *mcp.Implementation `json:"-"`
	// Last9 connection settings
	RefreshToken string // Refresh token for authentication
	Region       string // AWS region (e.g., us-east-1, ap-south-1)

	SigningKeys signingkeys.Keys `json:"-"`

	// Rate limiting configuration
	RequestRateLimit    float64 // Maximum requests per second
	RequestRateBurst    int     // Maximum burst capacity for requests
	MaxGetLogsEntries   int     // Maximum number of entries returned by chunked raw get_logs requests
	MaxGetTracesEntries int     // Maximum number of traces returned by chunked get_traces requests

	// UseLogSearchAPI routes get_logs through the server-side log search
	// endpoint instead of the client-side chunk sweep. Off by default; the
	// chunked path is deleted once this is proven in production.
	UseLogSearchAPI bool
	// LogSearchTimeout bounds one log search call; zero means
	// constants.LogSearchTimeout.
	LogSearchTimeout time.Duration

	// HTTP server configuration
	HTTPMode            bool         // Enable HTTP server mode instead of STDIO
	CodeMode            bool         // Serve search_tools + execute_code for read-only tools
	CodeModeDirectTools toolsets.Set // Read tools also served directly while Code Mode is enabled
	DisableElicitation  bool         // Disable server-initiated user questions
	UserTokenFallback   bool         // Validate user tokens without using them for tool calls
	Port                string       // HTTP server port
	Host                string       // HTTP server host

	OrgSlug    string // Organization slug for multi-tenant support
	ActionURL  string
	APIBaseURL string // Base URL for API requests
	// GrafanaAPIBaseURL is the base URL for the Grafana API proxy:
	// https://{api-host}/gp/v1/organizations/{org-slug}/api
	GrafanaAPIBaseURL string
	// Datasource configuration
	DatasourceName    string // Datasource name to use (overrides default datasource)
	APIHost           string // API host (defaults to app.last9.io)
	DisableTelemetry  bool   // Disable OpenTelemetry tracing/metrics
	ReportToolSignals bool   // Report content-free per-session tool struggle signals
	// Prometheus configuration
	PrometheusReadURL  string // URL for Prometheus read API
	PrometheusUsername string // Username for Prometheus authentication
	PrometheusPassword string // Password for Prometheus authentication

	ClusterID string // Cluster ID from datasource (for dashboard deep links)

	ServerVersion string // This binary's release version, sent with feedback

	// Datasources holds all available datasources fetched at startup.
	// Used to resolve per-query datasource credentials without an extra API call.
	Datasources []DatasourceInfo

	TokenManager *auth.TokenManager // Manages authentication tokens

	// Toolsets is the raw CLI/env spec (comma-separated). Empty means all tools.
	Toolsets string
	// ToolFilter decides which tools are served: Toolsets expanded, plus
	// read-only mode and its write-tool allow list. The zero value serves all.
	ToolFilter toolsets.Filter

	QueryGuardrail QueryGuardrail
}

// QueryGuardrail bounds how much a log or trace query may scan. The zero value
// (empty Mode) turns the guardrail off.
type QueryGuardrail struct {
	Mode string // off, shadow or enforce
	// RangeCap is the longest window a query without a service or stream filter may span.
	RangeCap time.Duration
	// ScopeThresholdBytes is the estimated scan above which a service or stream filter is required.
	ScopeThresholdBytes int64
	// QueryBudgetBytes is the estimated scan above which any query is rejected.
	QueryBudgetBytes int64
	// SessionBudgetBytes is the cumulative estimate per MCP session that warns at 80%; 0 disables it.
	SessionBudgetBytes int64
}

// ResolveDatasource looks up a datasource by name from the cached list.
// Returns the zero value and false when name is empty or not found.
func (cfg Config) ResolveDatasource(name string) (DatasourceInfo, bool) {
	if name == "" {
		return DatasourceInfo{}, false
	}
	for _, ds := range cfg.Datasources {
		if ds.Name == name {
			return ds, true
		}
	}
	return DatasourceInfo{}, false
}
