package logs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/logindex"
	"last9-mcp/internal/models"
	"last9-mcp/internal/nameresolution"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ServiceLogsResponse represents the response structure for service logs
type ServiceLogsResponse struct {
	Service         string     `json:"service"`
	StartTime       string     `json:"start_time"`
	EndTime         string     `json:"end_time"`
	Count           int        `json:"count"`
	Logs            []LogEntry `json:"logs"`
	HTTPStatusField string     `json:"http_status_field,omitempty"`
	// Only the log search path produces these. Absent rather than zero-valued:
	// a count of 0 means nothing matched, absent means nobody counted.
	TotalMatchingLines *int           `json:"total_matching_lines,omitempty"`
	LogsTruncated      *bool          `json:"logs_truncated,omitempty"`
	SearchStats        map[string]any `json:"search_stats,omitempty"`
	RawLimit           map[string]any `json:"l9_raw_limit,omitempty"`
	OutcomeSummary     map[string]any `json:"l9_outcome_summary,omitempty"`
	Hint               string         `json:"hint,omitempty"`
	WindowSource       string         `json:"window_source,omitempty"`
	WindowMinutes      int            `json:"window_minutes,omitempty"`
	coverageStatus     string
	emptyVerified      bool
}

// LogEntry represents a single log entry
type LogEntry struct {
	Timestamp             string         `json:"timestamp"`
	Message               string         `json:"message"`
	Severity              string         `json:"severity"`
	ServiceName           string         `json:"service_name"`
	MatchedTerms          []string       `json:"matched_terms,omitempty"`
	Attributes            map[string]any `json:"attributes,omitempty"`
	suggestedMessageField string
	body                  *string
}

// A summary stays within maxSummaryChars whatever its line count, so summary
// mode fetches enough lines by default to pass maxRawLinesInSummaryMode.
const (
	defaultServiceLogsRawLimit     = 20
	defaultServiceLogsSummaryLimit = 100
	defaultServiceLogsLookback     = 60
)

// GetServiceLogsArgs represents the input arguments for the get_service_logs tool
type GetServiceLogsArgs struct {
	ServiceName       string                      `json:"service_name" jsonschema:"(Required) Name of the service to retrieve logs for (e.g. api)"`
	StartTimeISO      string                      `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339/ISO8601 format (e.g. 2023-10-01T10:00:00Z). If not provided lookback_minutes is used"`
	EndTimeISO        string                      `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339/ISO8601 format (e.g. 2023-10-01T11:00:00Z). If not provided current time is used"`
	LookbackMinutes   int                         `json:"lookback_minutes,omitempty" jsonschema:"Number of minutes to look back from current time if start_time_iso not provided (default: 60, minimum: 1)"`
	Limit             int                         `json:"limit,omitempty" jsonschema:"Maximum number of log entries to return (optional, default: 100; 20 in raw mode)"`
	SeverityFilters   []string                    `json:"severity_filters,omitempty" jsonschema:"Array of severity patterns to match (uses OR logic) (e.g. [error warn])"`
	BodyFilters       []string                    `json:"body_filters,omitempty" jsonschema:"Array of message content patterns to match (uses OR logic) (e.g. [timeout failed])"`
	HTTPStatusClass   string                      `json:"http_status_class,omitempty" jsonschema:"HTTP status class to match: 2xx, 3xx, 4xx, or 5xx. Discovers the status field unless http_status_field is set."`
	HTTPStatusCode    string                      `json:"http_status_code,omitempty" jsonschema:"Exact HTTP status code (e.g. 500, 401). Discovers the status field unless http_status_field is set. Takes precedence over http_status_class."`
	HTTPStatusField   string                      `json:"http_status_field,omitempty" jsonschema:"Explicit logjson field for HTTP status (e.g. attributes['http.status_code']). Required when discovery finds zero or multiple status-like fields."`
	AttributeFilters  []ServiceLogAttributeFilter `json:"attribute_filters,omitempty" jsonschema:"Equality filters on named log attributes. Each entry is field plus value. field uses logjson syntax such as attributes['user_id']. Unknown org fields are allowed; invalid syntax is rejected."`
	Env               string                      `json:"env,omitempty" jsonschema:"Environment to filter by. Empty string if environment is unknown (e.g. production)"`
	Index             string                      `json:"index,omitempty" jsonschema:"physical_index:<name> or rehydration_index:<block_name> from user or get_service_profile. Omit if unknown."`
	ResponseMode      string                      `json:"response_mode,omitempty" jsonschema:"summary (default) or raw"`
	Region            string                      `json:"region,omitempty" jsonschema:"Region override; defaults to configured region."`
	MessageField      string                      `json:"message_field,omitempty" jsonschema:"Message attribute with Body fallback"`
	IncludeAttributes []string                    `json:"include_attributes,omitempty" jsonschema:"Attributes included in raw rows (maximum: 10; maximum projected values: 4096 bytes per row)"`
}

// ServiceLogAttributeFilter is a structured equality filter compiled into logjson.
type ServiceLogAttributeFilter struct {
	Field string `json:"field" jsonschema:"(Required) logjson field, e.g. attributes['user_id'] or resources['k8s.namespace.name']"`
	Value string `json:"value" jsonschema:"(Required) exact value matched with $eq"`
}

// NewGetServiceLogsHandler creates a new handler for the get_service_logs tool
func NewGetServiceLogsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
		cfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}
		// Validate required parameters
		if args.ServiceName == "" {
			return nil, nil, fmt.Errorf("service_name is required")
		}
		if err := validateLogResponseMode(args.ResponseMode); err != nil {
			return nil, nil, err
		}
		projection, err := compileLogProjection(args.MessageField, args.IncludeAttributes)
		if err != nil {
			return nil, nil, err
		}
		if len(args.BodyFilters) > 0 && !hasExplicitLogWindow(args.StartTimeISO, args.LookbackMinutes) {
			return nil, nil, fmt.Errorf("body_filters requires an explicit window: set lookback_minutes or start_time_iso")
		}

		if err := logindex.Validate(args.Index); err != nil {
			return nil, nil, fmt.Errorf("invalid index: %w", err)
		}
		if err := validateServiceLogsStructuredFilters(args); err != nil {
			return nil, nil, err
		}

		// Set default values
		limit := args.Limit
		if limit == 0 {
			limit = defaultServiceLogsSummaryLimit
			if args.ResponseMode == logResponseModeRaw {
				limit = defaultServiceLogsRawLimit
			}
		}

		lookbackMinutes := args.LookbackMinutes
		if lookbackMinutes == 0 {
			lookbackMinutes = defaultServiceLogsLookback
		}

		// Convert args to map for GetTimeRange utility
		params := make(map[string]interface{})
		if args.StartTimeISO != "" {
			params["start_time_iso"] = args.StartTimeISO
		}
		if args.EndTimeISO != "" {
			params["end_time_iso"] = args.EndTimeISO
		}

		// Get time range using existing utility
		startTime, endTime, err := utils.GetTimeRangeAt(params, lookbackMinutes, utils.Now().UTC().Truncate(time.Second))
		if err != nil {
			return nil, nil, fmt.Errorf("invalid time range: %w", err)
		}
		if err := validateQueryWindow(startTime.UnixMilli(), endTime.UnixMilli()); err != nil {
			return nil, nil, err
		}

		resolvedIndex, err := logindex.Resolve(ctx, client, cfg, args.Index)
		if err != nil {
			return nil, nil, err
		}
		normalizedIndex := resolvedIndex.QueryParam

		extraConditions, parseStages, statusField, err := compileServiceLogsStructuredFilters(ctx, client, cfg, args, startTime, endTime, normalizedIndex)
		if err != nil {
			return nil, nil, err
		}
		logjsonQuery := buildServiceLogsQuery(args.ServiceName, args.SeverityFilters, args.BodyFilters)
		if args.Env != "" {
			logjsonQuery = addServiceLogsEnvFilter(logjsonQuery, args.Env)
		}
		logjsonQuery, err = applyServiceLogsStructuredFilters(logjsonQuery, extraConditions, parseStages)
		if err != nil {
			return nil, nil, err
		}

		// Fetch raw logs using the existing logs API approach. When index is omitted,
		// keep the query on the no-index path that matches the live dashboard/API.
		logs, err := fetchServiceLogs(ctx, client, cfg, args.ServiceName, startTime, endTime, limit, logjsonQuery, normalizedIndex, projection)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to fetch service logs: %w", err)
		}

		note := ""
		prepared, eligible := nameresolution.PrepareServicePipeline(logjsonQuery)
		var matchers []string
		if eligible {
			matchers, eligible = prepared.EnvironmentMatchers()
		}
		if eligible && cfg.PrometheusReadURL != "" && logs.Count == 0 && logs.emptyVerified && serviceDiscoveryIndex(normalizedIndex) {
			failed, coverageErr := logs.chunksFailed()
			if coverageErr == nil && failed == 0 && !logs.mayMissLines(limit) {
				lookup := nameresolution.ServiceLookup{Requested: args.ServiceName, Telemetry: "logs", Start: startTime.Unix(), End: endTime.Unix(), Index: normalizedIndex, Matchers: matchers}

				resolution, resolveErr := nameresolution.ResolveService(ctx, client, cfg, lookup)
				if resolveErr != nil {
					return nil, nil, resolveErr
				}
				if refusal := resolution.Result(); refusal != nil {
					return refusal, nil, nil
				}
				if resolution.Status == "closest" {
					args.ServiceName = resolution.Canonical
					logjsonQuery = buildServiceLogsQuery(args.ServiceName, args.SeverityFilters, args.BodyFilters)
					if args.Env != "" {
						logjsonQuery = addServiceLogsEnvFilter(logjsonQuery, args.Env)
					}
					logjsonQuery, err = applyServiceLogsStructuredFilters(logjsonQuery, extraConditions, parseStages)
					if err != nil {
						return nil, nil, err
					}
					logs, err = fetchServiceLogs(ctx, client, cfg, args.ServiceName, startTime, endTime, limit, logjsonQuery, normalizedIndex, projection)
					if err != nil {
						return nil, nil, fmt.Errorf("failed to fetch service logs: %w", err)
					}
					note = resolution.Note()
				}
			}
		}
		logs.HTTPStatusField = statusField
		matchedTermCounts := annotateBodyFilterMatches(logs.Logs, args.BodyFilters)
		if args.ResponseMode == logResponseModeRaw && statusField != "" {
			outcome := map[string]interface{}{}
			appendOutcomeSummary(ctx, client, cfg, outcomeSummaryRequest{query: logjsonQuery, field: statusField, index: normalizedIndex, startMs: startTime.UnixMilli(), endMs: endTime.UnixMilli(), result: outcome})
			if summary, ok := outcome["l9_outcome_summary"].(map[string]interface{}); ok {
				logs.OutcomeSummary = summary
			}
		}
		if args.StartTimeISO == "" && args.EndTimeISO == "" && args.LookbackMinutes == 0 {
			logs.WindowSource = "default"
			logs.WindowMinutes = defaultServiceLogsLookback
		}
		addServiceLogsGuidance(logs, args, limit)

		bounds := serviceLogsScope{startTime, endTime, normalizedIndex}
		meta := serviceLogsDeepLink(ctx, client, cfg, serviceLogsSearch{logjsonQuery, bounds, resolvedIndex.DashboardParam})
		if coverage := serviceLogsCoverage(logs, logjsonQuery, bounds); coverage != nil {
			if meta == nil {
				meta = mcp.Meta{}
			}
			meta["last9/coverage"] = coverage
		}
		var rawResponse, response any
		var rawMap map[string]any
		var rawRows []logTimeRow
		var rawRowsComplete bool
		var rawJSON []byte
		summarized := false
		if args.ResponseMode != logResponseModeRaw {
			rawResultOverBudget := false
			if summaryModeNeedsRawSize("streams", len(logs.Logs)) {
				rawMap, rawRows, rawRowsComplete = buildServiceLogsProjection(req, logs)
				rawResponse = rawMap
				var err error
				rawJSON, err = json.Marshal(rawResponse)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to format response: %w", err)
				}
				rawFull := &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: string(rawJSON)}}}
				rawSize, sizeErr := rawResultSize(rawFull, cfg.MCPServerInfo)
				rawResultOverBudget = sizeErr != nil || rawSize > maxRawResultBytes
			}
			scope := serviceLogsSummaryScope{bounds: bounds, limit: limit, unfiltered: serviceLogsIsUnfiltered(args), matchedTermCounts: matchedTermCounts, rawResultOverBudget: rawResultOverBudget}
			if summary, ok := summarizeServiceLogs(logs, scope); ok {
				response = summary
				projectSummaryTimes(req, summary)
				summarized = true
			}
		}
		var responseJSON []byte
		if !summarized && rawJSON != nil {
			responseJSON = rawJSON
		} else {
			if !summarized {
				if rawResponse == nil {
					rawMap, rawRows, rawRowsComplete = buildServiceLogsProjection(req, logs)
					rawResponse = rawMap
				}
				response = rawResponse
			}
			var err error
			responseJSON, err = json.Marshal(response)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to format response: %w", err)
			}
		}

		full := &mcp.CallToolResult{
			Meta: meta,
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(responseJSON),
				},
			},
		}
		if summarized {
			bounded, err := boundResult(full, cfg.MCPServerInfo)
			res, err := withResolutionNote(bounded, err)(note)
			return res, nil, err
		}
		bounded, err := boundServiceLogsRawResult(full, serviceLogsBoundRequest{
			req: req, logs: logs, rows: rawRows, rowsComplete: rawRowsComplete,
			meta: meta, query: logjsonQuery, bounds: bounds, limit: limit, info: cfg.MCPServerInfo, args: args,
		})
		res, err := withResolutionNote(bounded, err)(note)
		return res, nil, err
	}
}

type serviceLogsBoundRequest struct {
	req          *mcp.CallToolRequest
	logs         *ServiceLogsResponse
	rows         []logTimeRow
	rowsComplete bool
	meta         mcp.Meta
	query        []map[string]interface{}
	bounds       serviceLogsScope
	limit        int
	info         *mcp.Implementation
	args         GetServiceLogsArgs
}

func boundServiceLogsRawResult(full *mcp.CallToolResult, r serviceLogsBoundRequest) (*mcp.CallToolResult, error) {
	count := len(r.logs.Logs)
	upperBound := count
	if r.rowsComplete && len(r.rows) == count {
		sum := 0
		for i, row := range r.rows {
			sum += len(row.Message) + len(row.TimeUTC) + 2
			if sum > maxRawResultBytes {
				upperBound = max(i, 1)
				break
			}
		}
	}
	zone, loc := utils.RequestLocation(r.req)
	limitedMeta := r.meta
	if count > 0 {
		coverageProbe := *r.logs
		coverageProbe.Count = 1
		coverageProbe.coverageStatus = "partial"
		if coverage := serviceLogsCoverage(&coverageProbe, r.query, r.bounds); coverage != nil {
			limitedMeta = mapsClone(r.meta)
			limitedMeta["last9/coverage"] = coverage
		}
	}
	budget := rawResultBudget{count: count, responseMode: r.args.ResponseMode, upperBound: upperBound}
	return boundRawResult(full, budget, r.info, func(n int) (*mcp.CallToolResult, error) {
		limited := *r.logs
		limited.Logs = r.logs.Logs[:n]
		limited.Count = n
		truncated := true
		limited.LogsTruncated = &truncated
		limited.RawLimit = map[string]any{"returned_entries": n, "fetched_entries": count, "max_bytes": maxRawResultBytes}
		limited.Hint = withUnfilteredServiceLogsHint(rawLimitHint(n, count, r.limit), r.args)
		limited.coverageStatus = "partial"
		projected := serviceLogsMetadataMap(&limited)
		var rows []logTimeRow
		var metadata *logTimeMetadata
		if r.rowsComplete && len(r.rows) >= n {
			rows = r.rows[:n]
			metadata = projectedTimeMetadataForLocation(zone, loc, rows)
		} else {
			rows, metadata = projectEntries(r.req, limited.Logs)
		}
		projected["rows"] = rows
		if metadata != nil {
			projected["l9_time"] = metadata
		}
		encoded, err := json.Marshal(projected)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{Meta: limitedMeta, Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}, nil
	})
}

func serviceLogsMetadataMap(logs *ServiceLogsResponse) map[string]any {
	out := make(map[string]any, 13)
	out["service"] = logs.Service
	out["start_time"] = logs.StartTime
	out["end_time"] = logs.EndTime
	out["count"] = logs.Count
	if logs.HTTPStatusField != "" {
		out["http_status_field"] = logs.HTTPStatusField
	}
	if logs.TotalMatchingLines != nil {
		out["total_matching_lines"] = *logs.TotalMatchingLines
	}
	if logs.LogsTruncated != nil {
		out["logs_truncated"] = *logs.LogsTruncated
	}
	if len(logs.SearchStats) > 0 {
		out["search_stats"] = logs.SearchStats
	}
	if len(logs.RawLimit) > 0 {
		out["l9_raw_limit"] = logs.RawLimit
	}
	if len(logs.OutcomeSummary) > 0 {
		out["l9_outcome_summary"] = logs.OutcomeSummary
	}
	if logs.Hint != "" {
		out["hint"] = logs.Hint
	}
	if logs.WindowSource != "" {
		out["window_source"] = logs.WindowSource
	}
	if logs.WindowMinutes != 0 {
		out["window_minutes"] = logs.WindowMinutes
	}
	return out
}

func buildServiceLogsProjection(req *mcp.CallToolRequest, logs *ServiceLogsResponse) (map[string]any, []logTimeRow, bool) {
	projected := serviceLogsMetadataMap(logs)
	rows, metadata := projectEntries(req, logs.Logs)
	projected["rows"] = rows
	if metadata != nil {
		projected["l9_time"] = metadata
	}
	return projected, rows, len(rows) == len(logs.Logs)
}

func projectServiceLogsResponse(req *mcp.CallToolRequest, logs *ServiceLogsResponse) any {
	projected, _, _ := buildServiceLogsProjection(req, logs)
	return projected
}

type serviceLogsScope struct {
	start, end time.Time
	index      string
}

type serviceLogsSummaryScope struct {
	bounds              serviceLogsScope
	limit               int
	unfiltered          bool
	matchedTermCounts   map[string]int
	rawResultOverBudget bool
}

func summarizeServiceLogs(logs *ServiceLogsResponse, scope serviceLogsSummaryScope) (map[string]any, bool) {
	retained := serviceLogsMetadataMap(logs)
	// The top-level hint counts returned lines; summary.hint says what a summary covers.
	delete(retained, "hint")
	if hint := messageFieldHint(logs.Logs); hint != "" {
		retained["message_field_hint"] = hint
	}
	summaryScope := logSummaryScope{
		startMs:             scope.bounds.start.UnixMilli(),
		endMs:               scope.bounds.end.UnixMilli(),
		truncated:           logs.mayMissLines(scope.limit),
		unfiltered:          scope.unfiltered,
		matchedTermCounts:   scope.matchedTermCounts,
		rawResultOverBudget: scope.rawResultOverBudget,
	}
	return summarizeLogEntries(retained, logs.Logs, summaryScope)
}

func annotateBodyFilterMatches(entries []LogEntry, terms []string) map[string]int {
	terms = normalizeServiceLogsFilters(terms)
	if len(terms) < 2 {
		return nil
	}
	counts := make(map[string]int, len(terms))
	for _, term := range terms {
		counts[term] = 0
	}
	for i := range entries {
		message := entries[i].Message
		if entries[i].body != nil {
			message = *entries[i].body
		}
		body := strings.ToLower(message)
		for _, term := range terms {
			if strings.Contains(body, strings.ToLower(term)) {
				entries[i].MatchedTerms = append(entries[i].MatchedTerms, term)
				counts[term]++
			}
		}
	}
	return counts
}

func normalizeServiceLogsFilters(filters []string) []string {
	normalized := make([]string, 0, len(filters))
	seen := make(map[string]struct{}, len(filters))
	for _, filter := range filters {
		filter = strings.TrimSpace(filter)
		if filter == "" {
			continue
		}
		key := strings.ToLower(filter)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		normalized = append(normalized, filter)
	}
	return normalized
}

type serviceLogsSearch struct {
	query []map[string]interface{}
	serviceLogsScope
	dashboardIndex string
}

// serviceLogsDeepLink links the dashboard logs view for a search. An explicit
// index the dashboard cannot resolve gets no link: without it the view would
// show the default index's lines instead.
func serviceLogsDeepLink(ctx context.Context, client *http.Client, cfg models.Config, search serviceLogsSearch) mcp.Meta {
	dashboardIndex := search.dashboardIndex
	if dashboardIndex == "" && search.index != "" {
		resolved, err := logindex.ResolveDashboardParam(ctx, client, cfg, search.index)
		if err != nil || resolved == "" {
			return nil
		}
		dashboardIndex = resolved
	}
	dashboardURL := deeplink.NewBuilderForConfig(cfg).BuildLogsLink(search.start.UnixMilli(), search.end.UnixMilli(), cloneLogJSONQuery(search.query), dashboardIndex)
	return deeplink.ToMeta(dashboardURL)
}

func serviceLogsCoverage(logs *ServiceLogsResponse, query []map[string]interface{}, bounds serviceLogsScope) map[string]any {
	if logs.coverageStatus == "" || len(bounds.index) > 512 {
		return nil
	}
	encoded, err := json.Marshal(query)
	if err != nil {
		return nil
	}
	scope := map[string]any{
		"start_time_iso": bounds.start.UTC().Format(time.RFC3339Nano),
		"end_time_iso":   bounds.end.UTC().Format(time.RFC3339Nano),
		"query_sha256":   fmt.Sprintf("%x", sha256.Sum256(encoded)),
		"index":          bounds.index,
	}
	covered := map[string]any{}
	if logs.coverageStatus == "complete" {
		covered = scope
	}
	state := "empty"
	if logs.Count > 0 {
		state = "data"
	}
	return map[string]any{
		"version": 1, "subject": "logs", "attempted_scope": scope,
		"covered_scope": covered, "status": logs.coverageStatus, "result_state": state,
	}
}

type serviceLogsChunkResult struct {
	logs     []LogEntry
	verified bool
}

func serviceLogsResultVerified(result map[string]any, logs []LogEntry) bool {
	if result["status"] != "success" {
		return false
	}
	data, ok := result["data"].(map[string]any)
	if !ok {
		return false
	}
	if _, exists := data["result"]; !exists {
		return false
	}
	for _, key := range []string{"warnings", "error", "errors", "partial", "truncated", "logs_truncated"} {
		if value, exists := result[key]; exists && value != nil {
			switch value := value.(type) {
			case bool:
				if value {
					return false
				}
			case []any:
				if len(value) != 0 {
					return false
				}
			default:
				return false
			}
		}
	}
	kind, items, err := extractResultItems(result)
	return err == nil && kind == "streams" && countLogEntriesInResultItems(items) == len(logs)
}

func buildServiceLogsQuery(service string, severityFilters []string, bodyFilters []string) []map[string]interface{} {
	andConditions := []interface{}{
		map[string]interface{}{
			"$eq": []interface{}{"ServiceName", service},
		},
	}

	if severityCondition := buildServiceLogsORCondition("SeverityText", severityFilters, "$ieq"); severityCondition != nil {
		andConditions = append(andConditions, severityCondition)
	}
	if bodyCondition := buildServiceLogsORCondition("Body", bodyFilters, "$icontains"); bodyCondition != nil {
		andConditions = append(andConditions, bodyCondition)
	}

	return []map[string]interface{}{
		{
			"type": "filter",
			"query": map[string]interface{}{
				"$and": andConditions,
			},
		},
	}
}

func buildServiceLogsORCondition(field string, filters []string, operator string) map[string]interface{} {
	filters = normalizeServiceLogsFilters(filters)
	conditions := make([]interface{}, 0, len(filters))
	for _, filter := range filters {
		conditions = append(conditions, map[string]interface{}{
			operator: []interface{}{field, filter},
		})
	}

	switch len(conditions) {
	case 0:
		return nil
	case 1:
		condition, _ := conditions[0].(map[string]interface{})
		return condition
	default:
		return map[string]interface{}{
			"$or": conditions,
		}
	}
}

func cloneLogJSONQuery(query []map[string]interface{}) []map[string]interface{} {
	cloned := make([]map[string]interface{}, len(query))
	for i, stage := range query {
		cloned[i] = mapsClone(stage)
	}
	return cloned
}

func addServiceLogsEnvFilter(query []map[string]interface{}, env string) []map[string]interface{} {
	trimmedEnv := strings.TrimSpace(env)
	if trimmedEnv == "" || len(query) == 0 {
		return query
	}

	filterStage := mapsClone(query[0])
	queryMap, ok := filterStage["query"].(map[string]interface{})
	if !ok {
		return query
	}

	clonedQuery := mapsClone(queryMap)
	andConditions, ok := clonedQuery["$and"].([]interface{})
	if !ok {
		return query
	}

	clonedConditions := append([]interface{}(nil), andConditions...)
	clonedConditions = append(clonedConditions, map[string]interface{}{
		"$ieq": []interface{}{"resources['deployment.environment']", trimmedEnv},
	})
	clonedQuery["$and"] = clonedConditions
	filterStage["query"] = clonedQuery
	query[0] = filterStage
	return query
}

// fetchServiceLogs retrieves raw log entries for a specific service using utils package
func fetchServiceLogs(ctx context.Context, client *http.Client, cfg models.Config, service string, startTime, endTime time.Time, limit int, logjsonQuery []map[string]interface{}, index string, projections ...serviceLogProjection) (*ServiceLogsResponse, error) {
	projection := serviceLogProjection{}
	if len(projections) > 0 {
		projection = projections[0]
	}
	if cfg.UseLogSearchAPI {
		return fetchServiceLogsViaSearchAPI(ctx, client, cfg, service, startTime, endTime, limit, logjsonQuery, index, projection)
	}
	utils.TagLogSearchPath(ctx, utils.LogSearchPathChunked)

	startMs := startTime.UnixMilli()
	endMs := endTime.UnixMilli()
	// ShouldOptimizeLineFilterQuery is intentionally left at the zero value
	// (false). The frontend toggles it via a feature flag to engage Rule 0
	// (1–2 parallel chunks for expensive body searches with line-filter
	// optimization). MCP has no equivalent flag today, so Rule 0 is dormant
	// and expensive body-search queries fall through to the time-range rules.
	// If we ever want to match the frontend's most aggressive throttle, wire
	// a config / env var into this field and the adaptive cascade picks it up
	// without further changes.
	adaptiveCfg := utils.GetAdaptiveLoadingConfig(utils.AdaptiveLoadingInput{
		StartMs:  startMs,
		EndMs:    endMs,
		Pipeline: logjsonQuery,
	})
	chunks := utils.GetAdaptiveChunks(startMs, endMs, adaptiveCfg)
	chunkingDebug := chunkingDebugEnabled()

	if chunkingDebug {
		log.Printf(
			"[chunking] get_service_logs chunking enabled service=%q chunks=%d max_parallel=%d chunk_size_ms=%d start_ms=%d end_ms=%d limit=%d index=%q reason=%q",
			service,
			len(chunks),
			adaptiveCfg.MaxParallelChunks,
			adaptiveCfg.ChunkSizeMs,
			startMs,
			endMs,
			limit,
			index,
			adaptiveCfg.Reason,
		)
	}

	// Known over-fetch (regression from the pre-PR serial loop): each chunk
	// asks the upstream for the full limit, not "remaining = limit - len(logs)".
	// With parallel execution we can't know remaining until every chunk is
	// back, so the pre-PR per-chunk decrement doesn't translate. The merge
	// loop below truncates to limit post-merge. Trade-off: backend may scan
	// extra rows in later chunks already covered by earlier ones, in exchange
	// for honest coverage of the full time range and consistent wall-clock
	// regardless of where the data sits in the window.
	results := utils.RunChunksParallel(ctx, chunks, adaptiveCfg.MaxParallelChunks,
		func(ctx context.Context, _ int, chunk utils.TimeChunk) (serviceLogsChunkResult, error) {
			chunkCtx, cancel := context.WithTimeout(ctx, constants.PerChunkHTTPTimeout)
			defer cancel()
			return fetchServiceLogsChunk(chunkCtx, client, cfg, service, logjsonQuery, chunk.StartMs, chunk.EndMs, limit, index, projection)
		}, utils.StopOnClientError())

	logs := make([]LogEntry, 0, limit)
	verified := len(chunks) > 0 && startTime.Nanosecond() == 0 && endTime.Nanosecond() == 0
	bounded := false
	var (
		// partialErr carries chunk context (e.g. "chunk 3/6 failed: ...") and
		// is used both for the all-chunks-failed hard error and for the
		// partial-result annotation when some chunks succeeded. Wrapping the
		// underlying error via %w preserves errors.Is/As behaviour.
		partialErr error
	)

	for _, r := range results {
		chunkNum := r.Index + 1

		if errors.Is(r.Err, utils.ErrSiblingChunkFailed) {
			continue
		}
		if r.Err != nil {
			slog.Error("chunked service_logs query failed",
				"tool", "get_service_logs",
				"service", service,
				"chunk_index", chunkNum,
				"total_chunks", len(chunks),
				"start_ms", r.Chunk.StartMs,
				"end_ms", r.Chunk.EndMs,
				"err", r.Err,
			)
			if partialErr == nil {
				partialErr = fmt.Errorf("chunk %d/%d failed: %w", chunkNum, len(chunks), r.Err)
			}
			continue
		}

		remaining := limit - len(logs)
		chunkLogs := r.Value.logs
		verified = verified && r.Value.verified
		bounded = bounded || len(chunkLogs) >= limit || len(chunkLogs) > remaining
		// Track whether this chunk's results were fully truncated away so the
		// debug log records every successful chunk, not just the ones that
		// fit inside the limit.
		truncatedAtLimit := remaining <= 0
		if truncatedAtLimit {
			chunkLogs = nil
		} else if len(chunkLogs) > remaining {
			chunkLogs = chunkLogs[:remaining]
		}
		logs = append(logs, chunkLogs...)

		if chunkingDebug {
			log.Printf(
				"[chunking] get_service_logs chunk result service=%q chunk=%d/%d kept_entries=%d remaining_limit=%d truncated_at_limit=%t",
				service,
				chunkNum,
				len(chunks),
				len(chunkLogs),
				limit-len(logs),
				truncatedAtLimit,
			)
		}
	}

	if partialErr != nil {
		return nil, fmt.Errorf("%w (window start_ms=%d end_ms=%d)", partialErr, startMs, endMs)
	}

	if chunkingDebug {
		log.Printf(
			"[chunking] get_service_logs chunking complete service=%q returned_entries=%d start_ms=%d end_ms=%d",
			service,
			len(logs),
			startMs,
			endMs,
		)
	}

	coverageStatus := ""
	if verified {
		coverageStatus = "complete"
		if bounded {
			coverageStatus = "partial"
		}
	}
	return &ServiceLogsResponse{
		Service:        service,
		StartTime:      startTime.Format(time.RFC3339),
		EndTime:        endTime.Format(time.RFC3339),
		Count:          len(logs),
		Logs:           logs,
		coverageStatus: coverageStatus,
		emptyVerified:  verified && len(logs) == 0,
	}, nil
}

// Same hard-fail rule as get_logs: no retry through the chunked path, so the
// two stay separable and the chunked one can later be deleted. No aggregate
// branch — buildServiceLogsQuery only ever emits filter and parse stages.
func fetchServiceLogsViaSearchAPI(
	ctx context.Context, client *http.Client, cfg models.Config, service string,
	startTime, endTime time.Time, limit int, logjsonQuery []map[string]interface{}, index string, projection serviceLogProjection,
) (*ServiceLogsResponse, error) {
	result, err := searchLogsByWindow(ctx, client, cfg, utils.LogSearchRequest{
		Op:       "service logs query",
		Pipeline: logjsonQuery,
		StartMs:  startTime.UnixMilli(),
		EndMs:    endTime.UnixMilli(),
		Limit:    limit,
		Index:    index,
	})
	if err != nil {
		return nil, err
	}

	// query_result is lifted to the top level, so data.result sits exactly where
	// the chunked path's parser already reads it.
	logs := parseServiceLogEntries(result, service, projection)
	// The server bounds lines across the whole sample; this tool's contract is
	// an entry count, so hold it here too.
	if len(logs) > limit {
		logs = logs[:limit]
	}

	response := &ServiceLogsResponse{
		emptyVerified: nameresolution.VerifiedEmpty(result),
		Service:       service,
		StartTime:     startTime.Format(time.RFC3339),
		EndTime:       endTime.Format(time.RFC3339),
		Count:         len(logs),
		Logs:          logs,
	}
	if total, ok := result["total_matching_lines"].(int); ok {
		response.TotalMatchingLines = &total
	}
	if truncated, ok := result["logs_truncated"].(bool); ok {
		response.LogsTruncated = &truncated
	}
	if stats, ok := result["search_stats"].(map[string]any); ok {
		response.SearchStats = stats
	}
	return response, nil
}

func fetchServiceLogsChunk(ctx context.Context, client *http.Client, cfg models.Config, service string, logjsonQuery []map[string]interface{}, startTimeMs, endTimeMs int64, limit int, index string, projections ...serviceLogProjection) (serviceLogsChunkResult, error) {
	apiResponse, err := executeLogJSONQuery(ctx, client, cfg, logjsonQuery, startTimeMs, endTimeMs, limit, index)
	if err != nil {
		return serviceLogsChunkResult{}, fmt.Errorf("request failed: %w", err)
	}

	logs := parseServiceLogEntries(apiResponse, service, projections...)
	return serviceLogsChunkResult{logs: logs, verified: serviceLogsResultVerified(apiResponse, logs) && (len(logs) > 0 || nameresolution.VerifiedEmpty(apiResponse))}, nil
}

func parseServiceLogEntries(apiResponse map[string]any, service string, projections ...serviceLogProjection) []LogEntry {
	logs := make([]LogEntry, 0)
	projection := serviceLogProjection{}
	if len(projections) > 0 {
		projection = projections[0]
	}
	chunkingDebug := chunkingDebugEnabled()

	data, ok := apiResponse["data"].(map[string]any)
	if !ok {
		if chunkingDebug {
			log.Printf(
				"[chunking] get_service_logs parse missing data object service=%q response=%#v",
				service,
				apiResponse,
			)
		}
		return logs
	}

	resultType, _ := data["resultType"].(string)
	rawResult, exists := data["result"]
	if !exists || rawResult == nil {
		if resultType == "streams" {
			return logs
		}
		if chunkingDebug {
			log.Printf(
				"[chunking] get_service_logs parse missing result array service=%q data=%#v",
				service,
				data,
			)
		}
		return logs
	}

	result, ok := rawResult.([]any)
	if !ok {
		if chunkingDebug {
			log.Printf(
				"[chunking] get_service_logs parse missing result array service=%q data=%#v",
				service,
				data,
			)
		}
		return logs
	}

	for _, item := range result {
		streamData, ok := item.(map[string]any)
		if !ok {
			if chunkingDebug {
				log.Printf(
					"[chunking] get_service_logs parse skipped non-stream item service=%q item=%#v",
					service,
					item,
				)
			}
			continue
		}

		var streamMetadata map[string]any
		if stream, exists := streamData["stream"].(map[string]any); exists {
			streamMetadata = stream
		} else {
			if chunkingDebug {
				log.Printf(
					"[chunking] get_service_logs parse missing stream metadata service=%q item=%#v",
					service,
					item,
				)
			}
		}

		var severity any
		hasSeverity := false
		if streamMetadata != nil {
			severity, hasSeverity = streamMetadata["severity"]
			if !hasSeverity && chunkingDebug {
				log.Printf(
					"[chunking] get_service_logs parse missing severity service=%q stream=%#v",
					service,
					streamMetadata,
				)
			}
		}

		vals, ok := streamData["values"].([]any)
		if !ok {
			if chunkingDebug {
				log.Printf(
					"[chunking] get_service_logs parse missing values array service=%q item=%#v",
					service,
					item,
				)
			}
			continue
		}

		for _, val := range vals {
			valArray, ok := val.([]any)
			if !ok || len(valArray) < 2 {
				if chunkingDebug {
					log.Printf(
						"[chunking] get_service_logs parse skipped malformed value service=%q value=%#v",
						service,
						val,
					)
				}
				continue
			}

			body := fmt.Sprintf("%v", valArray[1])
			message := body
			if projection.messageField != "" {
				selected, found := streamMetadata[logProjectionLabel(projection.messageField)]
				if found && selected != nil {
					text := fmt.Sprint(selected)
					if strings.TrimSpace(text) != "" {
						message = text
					}
				}
			}
			entry := LogEntry{
				ServiceName: service,
				Timestamp:   utils.ConvertTimestamp(valArray[0]),
				Message:     message,
				Attributes:  projectStreamAttributes(streamMetadata, projection.attributes),
				body:        &body,
			}
			if projection.messageField == "" {
				entry.suggestedMessageField = suggestedMessageField(streamMetadata)
			}
			if hasSeverity {
				entry.Severity = fmt.Sprintf("%v", severity)
			}

			logs = append(logs, entry)
		}
	}

	return logs
}
