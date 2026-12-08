package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/databases"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GetDatabasesArgs struct {
	DBSystem        string  `json:"db_system,omitempty" jsonschema:"Exact database system to include. Omit to include all database systems."`
	Env             string  `json:"env,omitempty" jsonschema:"(Optional) Regular expression over deployment environment, e.g. prod|staging matches either. Default all environments. For one exact environment use get_database_queries or get_service_performance_details, which take a literal name."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back (default: 60, minimum: 1, maximum window: 7 days)"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339 format"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339 format"`
}

// Metric fields are pointers so a row that never had the signal omits the key rather than
// reporting a zero a model would read as "no traffic" or "instant".
type DatabaseSummary struct {
	DBSystem       string              `json:"db_system"`
	Host           string              `json:"host"`
	Throughput     *float64            `json:"throughput_rpm,omitempty"`
	P95LatencyMs   *float64            `json:"p95_latency_ms,omitempty"`
	ErrorRate      *float64            `json:"error_rate_pct,omitempty"`
	ServiceCount   *int                `json:"service_count,omitempty"`
	ID             string              `json:"id,omitempty"`
	Env            string              `json:"env,omitempty"`
	Sources        []string            `json:"sources,omitempty"`
	Capabilities   []string            `json:"capabilities,omitempty"`
	MetricsOnly    bool                `json:"metrics_only"`
	Activity       *databases.Activity `json:"activity,omitempty"`
	ActivitySource string              `json:"activity_source,omitempty"`
	ResolvedLabels map[string]string   `json:"resolved_labels,omitempty"`
}

func NewGetDatabasesHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetDatabasesArgs) (*mcp.CallToolResult, databasesResult, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetDatabasesArgs) (*mcp.CallToolResult, databasesResult, error) {
		in, err := discoverInputFor(args)
		if err != nil {
			return nil, databasesResult{}, err
		}

		resp, fieldErrs, err := databases.DiscoverDatabases(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			return nil, databasesResult{}, err
		}

		meta := deeplink.ToMeta(deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildDatabasesLink())
		if args.DBSystem != "" {
			resp.Databases = slices.DeleteFunc(resp.Databases, func(row databases.DatabaseEntity) bool { return row.DBSystem != args.DBSystem })
		}
		if len(resp.Databases) == 0 && len(fieldErrs) == 0 {
			return &mcp.CallToolResult{Meta: meta, Content: noDatabasesContent(args, in.TimeRange.From, in.TimeRange.To)}, databasesResult{Databases: []DatabaseSummary{}}, nil
		}

		view := buildPayload(resp.Databases, fieldErrs)
		payload, err := json.Marshal(view)
		if err != nil {
			return nil, databasesResult{}, fmt.Errorf("failed to marshal response: %w", err)
		}
		return &mcp.CallToolResult{
			Meta:    meta,
			Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
		}, view, nil
	}
}

func discoverInputFor(args GetDatabasesArgs) (databases.DiscoverDatabasesInput, error) {
	startTime, endTime, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
	if err != nil {
		return databases.DiscoverDatabasesInput{}, err
	}
	in := databases.DiscoverDatabasesInput{
		DBSystem:  args.DBSystem,
		TimeRange: databases.TimeRange{From: startTime, To: endTime},
	}
	if args.Env != "" {
		in.Filters = append(in.Filters, databases.EnvFilter(args.Env))
	}
	return in, nil
}

func noDatabasesContent(args GetDatabasesArgs, startUnix, endUnix int64) []mcp.Content {
	return []mcp.Content{&mcp.TextContent{
		Text: apmEmptyAdvice(
			"databases",
			apmGuidanceArgs{dbSystem: args.DBSystem, env: args.Env, startUnix: startUnix, endUnix: endUnix},
			"verify OpenTelemetry database client spans or infrastructure metrics are being sent",
		),
	}}
}

// Order comes from the API so this tool and the Databases dashboard cannot drift.
type databasesResult struct {
	Count     int               `json:"count"`
	Databases []DatabaseSummary `json:"databases"`
	Warnings  []string          `json:"_warnings,omitempty"`
}

func buildPayload(rows []databases.DatabaseEntity, fieldErrs []databases.FieldError) databasesResult {
	summaries := make([]DatabaseSummary, 0, len(rows))
	for _, row := range rows {
		summaries = append(summaries, toDatabaseSummary(row))
	}
	payload := databasesResult{Count: len(summaries), Databases: summaries}
	if len(fieldErrs) > 0 {
		payload.Warnings = warningsFrom(fieldErrs)
	}
	return payload
}

func warningsFrom(fieldErrs []databases.FieldError) []string {
	warnings := make([]string, 0, len(fieldErrs))
	for _, fe := range fieldErrs {
		warnings = append(warnings, fmt.Sprintf("%s: %s", fe.Field, fe.Reason))
	}
	return warnings
}

func toDatabaseSummary(row databases.DatabaseEntity) DatabaseSummary {
	return DatabaseSummary{
		DBSystem:       row.DBSystem,
		Host:           row.Host,
		Throughput:     row.Throughput,
		P95LatencyMs:   row.P95LatencyMs,
		ErrorRate:      row.ErrorRate,
		ServiceCount:   row.ServiceCount,
		ID:             row.ID,
		Env:            row.Env,
		Sources:        row.Sources,
		Capabilities:   row.Capabilities,
		MetricsOnly:    row.MetricsOnly,
		Activity:       row.Activity,
		ActivitySource: row.ActivitySource,
		ResolvedLabels: row.ResolvedLabels,
	}
}
