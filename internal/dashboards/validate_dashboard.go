package dashboards

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	validateDashboardMaxWindow = 24 * time.Hour
	validateMaxConcurrency     = 10
)

var noQueryVizTypes = map[string]struct{}{
	"section":  {},
	"markdown": {},
}

// ValidateDashboardArgs is the MCP input for validate_dashboard.
type ValidateDashboardArgs struct {
	DashboardID         *string        `json:"dashboard_id,omitempty"`
	DashboardDefinition map[string]any `json:"dashboard_definition,omitempty"`
	StartTimeISO        string         `json:"start_time_iso" jsonschema:"(Required) Start of the validation window in RFC3339/ISO8601"`
	EndTimeISO          string         `json:"end_time_iso" jsonschema:"(Required) End of the validation window in RFC3339/ISO8601"`
	Variables           map[string]any `json:"variables,omitempty"`
	Region              string         `json:"region,omitempty" jsonschema:"Region to query (optional). Defaults to configured region."`
}

// GetValidateDashboardInputSchema returns the MCP-facing schema so nested
// dashboard_definition / variables are JSON objects (not byte arrays).
func GetValidateDashboardInputSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"dashboard_id": map[string]any{
				"type":        "string",
				"description": "Saved UUID, excludes dashboard_definition",
			},
			"dashboard_definition": map[string]any{
				"type":        "object",
				"description": "Unsaved dashboard with name, panels and variables. Query type range/instant, query_type for language. Logs take index_type and bare index_name. Excludes dashboard_id.",
			},
			"start_time_iso": map[string]any{
				"type":        "string",
				"description": "(Required) Window start, RFC3339.",
			},
			"end_time_iso": map[string]any{
				"type":        "string",
				"description": "(Required) Window end, RFC3339. Window must be <= 24h.",
			},
			"variables": map[string]any{
				"type":        "object",
				"description": "Scalar variable overrides",
			},
			"region": map[string]any{
				"type": "string", "description": "Region to query. Defaults to the configured region.",
			},
		},
		"required": []string{"start_time_iso", "end_time_iso"},
	}
}

type validatedDashboardArgs struct {
	dashboardID *string
	definition  map[string]any
	window      map[string]string
	startTime   time.Time
	endTime     time.Time
	variables   map[string]any
}

func parseValidateISO(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UTC(), nil
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp")
}

func timestampArgError(name, value string) string {
	if strings.TrimSpace(value) == "" {
		return name + " is required (RFC3339)"
	}
	return name + " must be an RFC3339 timestamp"
}

func validateDashboardInput(args ValidateDashboardArgs) (*validatedDashboardArgs, []string) {
	var errors []string
	hasID := args.DashboardID != nil && strings.TrimSpace(*args.DashboardID) != ""
	hasDefinition := args.DashboardDefinition != nil
	if hasID == hasDefinition {
		errors = append(errors, "provide exactly one of dashboard_id or dashboard_definition")
	}

	start, startErr := parseValidateISO(args.StartTimeISO)
	if startErr != nil {
		errors = append(errors, timestampArgError("start_time_iso", args.StartTimeISO))
	}
	end, endErr := parseValidateISO(args.EndTimeISO)
	if endErr != nil {
		errors = append(errors, timestampArgError("end_time_iso", args.EndTimeISO))
	}
	if startErr == nil && endErr == nil {
		if !end.After(start) {
			errors = append(errors, "end_time_iso must be after start_time_iso")
		} else if end.Sub(start) > validateDashboardMaxWindow {
			errors = append(errors, "window must be 24 hours or less")
		}
	}

	callerVars := args.Variables
	if callerVars == nil {
		callerVars = map[string]any{}
	}
	for key, value := range callerVars {
		switch value.(type) {
		case map[string]any, []any:
			errors = append(errors, fmt.Sprintf("variables[%q] must be a scalar", key))
		}
	}

	if len(errors) > 0 {
		return nil, errors
	}
	out := &validatedDashboardArgs{
		window: map[string]string{
			"start": args.StartTimeISO,
			"end":   args.EndTimeISO,
		},
		startTime: start,
		endTime:   end,
		variables: callerVars,
	}
	if hasID {
		id := strings.TrimSpace(*args.DashboardID)
		out.dashboardID = &id
	} else {
		out.definition = args.DashboardDefinition
	}
	return out, nil
}

// NewValidateDashboardHandler returns the MCP tool handler for validate_dashboard.
func NewValidateDashboardHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ValidateDashboardArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ValidateDashboardArgs) (*mcp.CallToolResult, any, error) {
		definition, unwrapped, envelopeErr := unwrapDashboardEnvelope(args.DashboardDefinition)
		if envelopeErr != "" {
			return jsonToolResult(map[string]any{
				"success": false,
				"error":   "invalid_input",
				"detail":  []string{envelopeErr},
			})
		}
		args.DashboardDefinition = definition
		parsed, errs := validateDashboardInput(args)
		if len(errs) > 0 {
			return jsonToolResult(map[string]any{
				"success": false,
				"error":   "invalid_input",
				"detail":  errs,
			})
		}
		cfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}

		exec := &validateExecutor{client: client, cfg: cfg}
		result := runValidateDashboard(ctx, exec, parsed)
		if unwrapped {
			result["note"] = "dashboard_definition was a {dashboard, metadata} envelope; validated its inner dashboard object."
		}
		return jsonToolResult(result)
	}
}

// unwrapDashboardEnvelope accepts the {dashboard, metadata} envelope create_dashboard takes,
// which would otherwise read as a dashboard with no panels.
func unwrapDashboardEnvelope(definition map[string]any) (map[string]any, bool, string) {
	inner, wrapped := definition["dashboard"]
	if !wrapped {
		return definition, false, ""
	}
	dashboard, ok := inner.(map[string]any)
	if _, hasPanels := definition["panels"]; !ok || hasPanels {
		return nil, false, "dashboard_definition has a top-level dashboard key; pass the inner dashboard object (name, panels, variables), not the {dashboard, metadata} envelope"
	}
	return dashboard, true, ""
}

func jsonToolResult(report map[string]any) (*mcp.CallToolResult, any, error) {
	body, err := json.Marshal(report)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal report: %w", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
		IsError: report["error"] == "dashboard_fetch_failed",
	}, nil, nil
}

func runValidateDashboard(ctx context.Context, exec *validateExecutor, parsed *validatedDashboardArgs) map[string]any {
	var dashboard map[string]any
	var source string
	if parsed.dashboardID != nil {
		fetched, fetchErr := exec.fetchDashboard(ctx, *parsed.dashboardID)
		if fetchErr != "" {
			return map[string]any{
				"success": false,
				"error":   "dashboard_fetch_failed",
				"detail":  fetchErr,
			}
		}
		dashboard = fetched
		source = "saved"
	} else {
		dashboard = parsed.definition
		source = "inline"
	}

	defaults := dashboardDefaults(dashboard)
	window := parsed.window

	dashboardRef := "<inline>"
	if id, ok := dashboard["id"].(string); ok && id != "" {
		dashboardRef = id
	} else if parsed.dashboardID != nil {
		dashboardRef = *parsed.dashboardID
	}

	rawPanels := dashboard["panels"]
	var panels []any
	switch p := rawPanels.(type) {
	case nil:
		panels = []any{}
	case []any:
		panels = p
	case []map[string]any:
		panels = make([]any, len(p))
		for i, m := range p {
			panels[i] = m
		}
	default:
		return map[string]any{
			"success": false,
			"error":   "invalid_input",
			"detail":  []string{"dashboard.panels must be a list"},
		}
	}
	// Preview checks the whole candidate against the dashboard schema itself.
	if len(panels) == 0 && !exec.preview {
		detail := "dashboard has no panels to validate; dashboard_definition must be a dashboard object with a non-empty panels list"
		if source == "saved" {
			detail = fmt.Sprintf("saved dashboard %s has no panels to validate; add panels before validating it", dashboardRef)
		}
		return map[string]any{
			"success": false,
			"error":   "no_panels",
			"detail":  []string{detail},
		}
	}

	run := &validateRun{
		exec:       exec,
		window:     newParsedWindow(parsed),
		indexCache: newLogIndexCache(),
	}
	prepCfg := &panelPrepConfig{
		preview:    exec.preview,
		callerVars: parsed.variables,
		defaults:   defaults,
		builtins:   run.window.builtins,
	}
	panelRecords := make([]map[string]any, len(panels))
	panelRecordsAny := make([]any, len(panels))
	var jobs []targetJob
	for index, raw := range panels {
		panel, ok := raw.(map[string]any)
		if !ok {
			record := malformedPanelRecord(index, raw)
			panelRecords[index] = record
			panelRecordsAny[index] = record
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					record := panelFailureRecord(panel, fmt.Errorf("%v", r))
					panelRecords[index] = record
					panelRecordsAny[index] = record
				}
			}()
			record, panelJobs := preparePanel(panel, prepCfg)
			if !exec.preview {
				shaped := panel
				if source == "saved" {
					shaped = withoutNullQueries(panel)
				}
				if problems := checkPanelShape(shaped, fmt.Sprintf("panels[%d]", index)); len(problems) > 0 {
					record["shape_problems"] = problems
				}
			}
			panelRecords[index] = record
			panelRecordsAny[index] = record
			jobs = append(jobs, panelJobs...)
		}()
	}
	executeTargetJobs(ctx, run, jobs)

	summary := summarize(panelRecords)
	defaultsStr := map[string]string{}
	for k, v := range defaults {
		defaultsStr[k] = stringifyScalar(v)
	}

	var dashID any
	if id, ok := dashboard["id"]; ok && id != nil && id != "" {
		dashID = id
	} else if parsed.dashboardID != nil {
		dashID = *parsed.dashboardID
	} else {
		dashID = nil
	}

	out := map[string]any{
		"success":        true,
		"schema_version": schemaVersion,
		"dashboard": map[string]any{
			"source": source,
			"id":     dashID,
			"name":   dashboard["name"],
		},
		"window": window,
		"variables": map[string]any{
			"caller":             parsed.variables,
			"dashboard_defaults": defaultsStr,
		},
		"summary":   summary,
		"panels":    panelRecordsAny,
		"timestamp": utils.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}

	if violations := validateReport(out); len(violations) > 0 {
		return map[string]any{
			"success": false,
			"error":   "internal_invalid_report",
			"detail":  violations,
		}
	}
	return out
}

func panelVizType(panel map[string]any) string {
	viz, ok := panel["visualization"].(map[string]any)
	if !ok {
		return ""
	}
	t, _ := viz["type"].(string)
	return t
}

func failureTarget(index int, err error) map[string]any {
	note := fmt.Sprintf("validator error: %T: %s", err, err.Error())
	if len(note) > 200 {
		note = note[:200]
	}
	return map[string]any{
		"target_index": index,
		"query_type":   "unknown",
		"status":       "execution_error",
		"note":         note,
		"lint":         []any{},
		"execution":    nil,
		"evidence":     nil,
		"diagnosis":    nil,
	}
}

func panelFailureRecord(panel map[string]any, err error) map[string]any {
	name, _ := panel["name"].(string)
	return map[string]any{
		"panel_id":           panel["id"],
		"name":               name,
		"visualization_type": panelVizType(panel),
		"classification":     "query",
		"targets":            []map[string]any{failureTarget(0, err)},
	}
}

// withoutNullQueries drops a null queries list, which the API returns for saved panels
// without queries; write inputs stay strict and must send an array or omit it.
func withoutNullQueries(panel map[string]any) map[string]any {
	if queries, set := panel["queries"]; !set || queries != nil {
		return panel
	}
	trimmed := maps.Clone(panel)
	delete(trimmed, "queries")
	return trimmed
}

func malformedPanelRecord(index int, raw any) map[string]any {
	return map[string]any{
		"panel_id":           nil,
		"name":               nil,
		"visualization_type": nil,
		"classification":     "query",
		"targets": []map[string]any{invalidQueryTarget(
			0, fmt.Sprintf("panels[%d] must be an object, got %T", index, raw),
		)},
	}
}

func invalidQueryTarget(index int, note string) map[string]any {
	if len(note) > 200 {
		note = note[:200]
	}
	return map[string]any{
		"target_index": index,
		"query_type":   "unknown",
		"status":       "invalid_query",
		"note":         note,
		"lint":         []any{},
		"execution":    nil,
		"evidence":     nil,
		"diagnosis":    nil,
	}
}

func detectQueryType(query map[string]any) string {
	if qt, ok := query["query_type"].(string); ok {
		if isQueryType(qt) {
			return qt
		}
		if qt != "" {
			return "unknown"
		}
	}
	if telemetry, _ := query["telemetry"].(string); telemetry == "metrics" {
		return "promql"
	}
	return "unknown"
}

type panelPrepConfig struct {
	preview    bool
	vizType    string
	callerVars map[string]any
	defaults   map[string]any
	builtins   map[string]string
}

type targetJob struct {
	targets     []any
	targetIndex int
	target      map[string]any
	queryType   string
	resolved    any
	vizType     string
	logIndex    string
}

func preparePanel(panel map[string]any, cfg *panelPrepConfig) (map[string]any, []targetJob) {
	vizType := panelVizType(panel)
	record := map[string]any{
		"panel_id":           panel["id"],
		"name":               panel["name"],
		"visualization_type": nilIfEmpty(vizType),
		"classification":     "query",
		"targets":            []any{},
	}

	queries := asAnySlice(panel["queries"])
	_, isCSV := panel["csv"]
	if _, noQuery := noQueryVizTypes[vizType]; noQuery || isCSV || len(queries) == 0 {
		if rawQueries, present := panel["queries"]; present && rawQueries != nil && queries == nil {
			record["targets"] = []any{invalidQueryTarget(0, "queries must be a list of query objects")}
			return record, nil
		}
		record["classification"] = "no_query"
		reason := "no_queries_defined"
		if isCSV {
			reason = "csv_panel"
		} else if _, ok := noQueryVizTypes[vizType]; ok {
			reason = vizType + "_panel"
		}
		record["reason"] = reason
		return record, nil
	}

	targets := make([]any, len(queries))
	targetCfg := *cfg
	targetCfg.vizType = vizType
	var jobs []targetJob
	for index, raw := range queries {
		query, ok := raw.(map[string]any)
		if !ok {
			targets[index] = invalidQueryTarget(
				index, fmt.Sprintf("queries[%d] must be an object, got %T", index, raw),
			)
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					targets[index] = failureTarget(index, fmt.Errorf("%v", r))
				}
			}()
			target, job := prepareTarget(query, index, &targetCfg)
			targets[index] = target
			if job != nil {
				job.targets = targets
				jobs = append(jobs, *job)
			}
		}()
	}
	record["targets"] = targets
	return record, jobs
}

func prepareTarget(query map[string]any, index int, cfg *panelPrepConfig) (map[string]any, *targetJob) {
	vizType := cfg.vizType
	queryType := detectQueryType(query)
	expr := query["expr"]
	target := map[string]any{
		"target_index": index,
		"query_name":   query["name"],
		"query_type":   queryType,
		"telemetry":    query["telemetry"],
		"lint":         []any{},
		"execution":    nil,
		"evidence":     nil,
		"diagnosis":    nil,
	}

	if err := checkQueryMode(query); err != nil {
		target["status"] = "invalid_query"
		target["lint"] = []any{lintFinding("invalid_query_mode", severityError, err.Error())}
		return target, nil
	}

	// Checked before interpolation: an unknown type's pipeline operators ($and, $eq)
	// would otherwise be reported as unresolved dashboard variables.
	if err := checkQueryType(query); err != nil {
		target["status"] = "invalid_query"
		target["query_type"] = "unknown"
		target["lint"] = []any{lintFinding("unknown_query_type", severityError, err.Error())}
		return target, nil
	}

	logIndex, indexErr := dashboardLogIndex(query)
	if indexErr != nil {
		target["status"] = "invalid_query"
		target["lint"] = []any{lintFinding("invalid_log_index", severityError, indexErr.Error())}
		return target, nil
	}

	var resolved any
	var used map[string]map[string]any
	var unresolved []string

	if queryType == "log_json" || queryType == "trace_json" {
		pipeline := parsePipeline(expr)
		if pipeline != nil {
			resolved, used, unresolved = interpolatePipelineWithBuiltins(pipeline, cfg.callerVars, cfg.defaults, cfg.builtins)
		} else {
			resolved, used, unresolved = interpolatePipelineWithBuiltins(expr, cfg.callerVars, cfg.defaults, cfg.builtins)
		}
	} else {
		exprStr, _ := expr.(string)
		var s string
		s, used, unresolved = interpolateWithBuiltins(exprStr, cfg.callerVars, cfg.defaults, cfg.builtins)
		resolved = s
	}
	if len(used) > 0 {
		target["variables_used"] = used
	}
	if len(unresolved) > 0 {
		target["status"] = "unresolved_variable"
		target["unresolved_variables"] = unresolved
		return target, nil
	}

	if cfg.preview {
		encoded, err := json.Marshal(resolved)
		if err != nil || len(encoded) > previewInputBytes {
			target["status"] = "invalid_query"
			target["note"] = "resolved query exceeds 65536 bytes; shorten the query or variable values"
			return target, nil
		}
		target["resolved_query"] = resolved
	}

	findings := lintTarget(queryType, resolved, vizType)
	lintAny := make([]any, len(findings))
	for i, f := range findings {
		lintAny[i] = f
	}
	target["lint"] = lintAny
	if hasBlockingError(findings) {
		target["status"] = "invalid_query"
		return target, nil
	}
	if queryType != "promql" && queryType != "log_json" {
		target["status"] = "unsupported_execution"
		target["note"] = queryType + " execution is not supported; lint-only"
		return target, nil
	}
	return target, &targetJob{
		targetIndex: index,
		target:      target,
		queryType:   queryType,
		resolved:    resolved,
		vizType:     vizType,
		logIndex:    logIndex,
	}
}

func executeTargetJobs(ctx context.Context, run *validateRun, jobs []targetJob) {
	if len(jobs) == 0 {
		return
	}
	if len(jobs) == 1 {
		executeTargetJob(ctx, run, jobs[0])
		return
	}
	workers := min(validateMaxConcurrency, len(jobs))
	jobCh := make(chan targetJob, len(jobs))
	for _, job := range jobs {
		jobCh <- job
	}
	close(jobCh)

	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for job := range jobCh {
				executeTargetJob(ctx, run, job)
			}
		}()
	}
	wg.Wait()
}

func executeTargetJob(ctx context.Context, run *validateRun, job targetJob) {
	defer func() {
		if r := recover(); r != nil {
			job.targets[job.targetIndex] = failureTarget(job.targetIndex, fmt.Errorf("%v", r))
		}
	}()
	var outcome executionOutcome
	switch job.queryType {
	case "promql":
		exprStr, _ := job.resolved.(string)
		outcome = run.runPromQL(ctx, exprStr, job.vizType)
	case "log_json":
		outcome = run.runLogJSON(ctx, job.resolved, job.logIndex)
	}
	target := job.target
	target["execution"] = map[string]any{
		"tool":        outcome.tool,
		"duration_ms": outcome.durationMs,
		"error":       nilIfEmpty(outcome.errorText),
	}
	if outcome.status != "executed" {
		target["status"] = outcome.status
		return
	}
	target["evidence"] = boundedEvidence(outcome.payload)
	if run.exec.preview {
		boundPreviewEvidence(target)
	}
	if hasData(outcome.payload) {
		target["status"] = "valid_with_data"
	} else {
		// Day-1: no diagnose probes (ENG-1915 / U6).
		target["status"] = "valid_no_data"
		target["diagnosis"] = nil
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
