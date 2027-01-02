package deeplink

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"last9-mcp/internal/models"
	"last9-mcp/internal/otelids"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetResourceLinkArgs holds input arguments for get_resource_link.
type GetResourceLinkArgs struct {
	ResourceType    string            `json:"resource_type,omitempty" jsonschema:"Resource type"`
	Target          string            `json:"target,omitempty" jsonschema:"v1 target"`
	ID              string            `json:"id,omitempty" jsonschema:"Resource ID"`
	TraceID         string            `json:"trace_id,omitempty" jsonschema:"32-hex trace ID"`
	SpanID          string            `json:"span_id,omitempty" jsonschema:"16-hex span ID"`
	Service         string            `json:"service,omitempty" jsonschema:"Service"`
	Env             string            `json:"env,omitempty" jsonschema:"Environment"`
	Query           string            `json:"query,omitempty" jsonschema:"PromQL query"`
	Index           string            `json:"index,omitempty" jsonschema:"Log index"`
	PipelineJSON    string            `json:"pipeline_json,omitempty" jsonschema:"Pipeline JSON array"`
	StartTimeISO    string            `json:"start_time_iso,omitempty" jsonschema:"RFC3339"`
	EndTimeISO      string            `json:"end_time_iso,omitempty" jsonschema:"RFC3339"`
	LookbackMinutes float64           `json:"lookback_minutes,omitempty" jsonschema:"Min 1, max 527040"`
	Params          map[string]string `json:"params,omitempty" jsonschema:"Params"`
}

// allowedResourceLinkParams are the params keys resource_type links read.
var allowedResourceLinkParams = map[string]bool{
	"group_id":     true,
	"group_name":   true,
	"severity":     true,
	"tab":          true,
	"grafana_path": true,
	"profile_type": true,
	"profile_tab":  true,
	"namespace":    true,
	"cluster":      true,
	"runtime":      true,
}

// targetResourceLinkParams are the params keys target links pass to /open/v1;
// BuildOpenV1Link then rejects any key the target's catalog entry does not allow.
var targetResourceLinkParams = map[string]bool{
	"cluster":            true,
	"operation":          true,
	"chart":              true,
	"signal":             true,
	"series":             true,
	"operation_type":     true,
	"operation_name":     true,
	"operation_value":    true,
	"net_peer_name":      true,
	"db_system":          true,
	"host":               true,
	"source":             true,
	"check_id":           true,
	"agent":              true,
	"exception_type":     true,
	"exception_type_ref": true,
}

// ResourceLinkResult is returned by get_resource_link.
type ResourceLinkResult struct {
	ResourceType string `json:"resource_type"`
	URL          string `json:"url"`
}

// NewGetResourceLinkHandler returns a zero-network MCP handler building Last9 URLs.
func NewGetResourceLinkHandler(cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetResourceLinkArgs) (*mcp.CallToolResult, any, error) {
	return func(_ context.Context, _ *mcp.CallToolRequest, args GetResourceLinkArgs) (*mcp.CallToolResult, any, error) {
		builder := NewBuilderForConfig(cfg)
		resourceType, targetURL, err := buildResourceLinkURL(builder, args)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}
		payload := ResourceLinkResult{
			ResourceType: resourceType,
			URL:          targetURL,
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, fmt.Errorf("encode resource link: %w", err)
		}
		return &mcp.CallToolResult{
			Meta:    ToMeta(targetURL),
			Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		}, nil, nil
	}
}

func validateResourceLinkParams(params map[string]string, allowed map[string]bool) error {
	for key := range params {
		if allowed[key] {
			continue
		}
		if topLevelResourceLinkArgs[key] {
			return fmt.Errorf("unsupported params key %q; pass %s as a top-level argument", key, key)
		}
		return fmt.Errorf("unsupported params key %q", key)
	}
	return nil
}

// topLevelResourceLinkArgs are the JSON names of GetResourceLinkArgs fields.
var topLevelResourceLinkArgs = func() map[string]bool {
	names := map[string]bool{}
	fields := reflect.TypeFor[GetResourceLinkArgs]()
	for i := range fields.NumField() {
		name, _, _ := strings.Cut(fields.Field(i).Tag.Get("json"), ",")
		names[name] = true
	}
	return names
}()

func paramValue(params map[string]string, key string) string {
	if params == nil {
		return ""
	}
	return strings.TrimSpace(params[key])
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func buildResourceLinkURL(builder *Builder, args GetResourceLinkArgs) (string, string, error) {
	if target := strings.TrimSpace(args.Target); target != "" {
		return buildTargetResourceLinkURL(builder, target, args)
	}
	resourceType := strings.ToLower(strings.TrimSpace(args.ResourceType))
	if resourceType == "" {
		return "", "", fmt.Errorf("resource_type or target is required")
	}
	if err := validateResourceLinkParams(args.Params, allowedResourceLinkParams); err != nil {
		return "", "", err
	}

	fromMs, toMs, err := parseResourceTimeWindow(args)
	if err != nil {
		return "", "", err
	}

	req := resourceLinkRequest{
		builder:      builder,
		args:         args,
		resourceType: resourceType,
		win:          timeRangeMs{fromMs: fromMs, toMs: toMs},
	}
	targetURL, err := req.url()
	if err != nil {
		return "", "", err
	}
	if targetURL == "" {
		return "", "", fmt.Errorf("could not build link for resource_type %q", resourceType)
	}
	return resourceType, targetURL, nil
}

func buildTargetResourceLinkURL(builder *Builder, target string, args GetResourceLinkArgs) (string, string, error) {
	if err := validateResourceLinkParams(args.Params, targetResourceLinkParams); err != nil {
		return "", "", err
	}
	fromMs, toMs, err := parseOptionalResourceTimeWindow(args)
	if err != nil {
		return "", "", err
	}
	params := nonEmptyMap(map[string]string{
		"service":            args.Service,
		"env":                APMCatalogEnvExact(args.Env),
		"operation":          paramValue(args.Params, "operation"),
		"chart":              paramValue(args.Params, "chart"),
		"signal":             paramValue(args.Params, "signal"),
		"cluster":            paramValue(args.Params, "cluster"),
		"operation_type":     paramValue(args.Params, "operation_type"),
		"operation_name":     paramValue(args.Params, "operation_name"),
		"operation_value":    paramValue(args.Params, "operation_value"),
		"net_peer_name":      paramValue(args.Params, "net_peer_name"),
		"db_system":          paramValue(args.Params, "db_system"),
		"host":               paramValue(args.Params, "host"),
		"source":             paramValue(args.Params, "source"),
		"check_id":           paramValue(args.Params, "check_id"),
		"agent":              paramValue(args.Params, "agent"),
		"exception_type":     paramValue(args.Params, "exception_type"),
		"exception_type_ref": paramValue(args.Params, "exception_type_ref"),
	})
	var series []string
	if rawSeries := paramValue(args.Params, "series"); rawSeries != "" {
		for _, item := range strings.Split(rawSeries, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				series = append(series, trimmed)
			}
		}
	}
	targetURL, err := builder.BuildOpenV1Link(OpenV1Request{
		Target: target,
		Params: params,
		Series: series,
		FromMs: fromMs,
		ToMs:   toMs,
	})
	if err != nil {
		return "", "", err
	}
	return target, targetURL, nil
}

func parseOptionalResourceTimeWindow(args GetResourceLinkArgs) (int64, int64, error) {
	if strings.TrimSpace(args.StartTimeISO) == "" &&
		strings.TrimSpace(args.EndTimeISO) == "" &&
		args.LookbackMinutes == 0 {
		return 0, 0, nil
	}
	return parseResourceTimeWindow(args)
}

type timeRangeMs struct {
	fromMs int64
	toMs   int64
}

type resourceLinkRequest struct {
	builder      *Builder
	args         GetResourceLinkArgs
	resourceType string
	win          timeRangeMs
}

func (r resourceLinkRequest) url() (string, error) {
	switch r.resourceType {
	case "trace":
		return r.traceURL()
	case "logs":
		pipeline, err := parseOptionalPipeline(r.args.PipelineJSON)
		if err != nil {
			return "", err
		}
		return r.builder.BuildLogsLink(r.win.fromMs, r.win.toMs, pipeline, strings.TrimSpace(r.args.Index)), nil
	case "exception":
		return r.exceptionURL()
	case "exceptions":
		return r.exceptionsURL()
	case "metrics":
		return r.builder.BuildMetricsLink(r.win.fromMs, r.win.toMs, strings.TrimSpace(r.args.Query)), nil
	case "service":
		return r.serviceURL()
	case "database":
		databaseID := strings.TrimSpace(r.args.ID)
		if databaseID == "" {
			return "", fmt.Errorf("id is required when resource_type is database")
		}
		return r.builder.BuildDatabaseLink(databaseID), nil
	case "databases":
		return r.builder.BuildDatabasesLink(), nil
	case "alert_monitor":
		return r.builder.BuildAlertingLink(r.win.fromMs, r.win.toMs, paramValue(r.args.Params, "severity"), strings.TrimSpace(r.args.ID)), nil
	case "alert_rule":
		ruleID := strings.TrimSpace(r.args.ID)
		groupID := paramValue(r.args.Params, "group_id")
		if ruleID == "" && groupID == "" {
			return "", fmt.Errorf("id or params.group_id is required when resource_type is alert_rule")
		}
		return r.builder.BuildAlertRuleLink(ruleID, groupID), nil
	case "alert_group":
		groupName := firstNonEmpty(paramValue(r.args.Params, "group_name"), r.args.ID)
		if groupName == "" {
			return "", fmt.Errorf("id or params.group_name is required when resource_type is alert_group")
		}
		return r.builder.BuildAlertGroupLink(groupName), nil
	case "alert_groups":
		return r.builder.BuildAlertingGroupsLink(), nil
	case "notification_channels":
		return r.builder.BuildNotificationChannelsLink(), nil
	case "drop_rules":
		return r.builder.BuildDropRulesLink(), nil
	case "remapping_rules":
		return r.builder.BuildRemappingLink(), nil
	case "dashboard":
		dashboardID := strings.TrimSpace(r.args.ID)
		if dashboardID == "" {
			return "", fmt.Errorf("id is required when resource_type is dashboard")
		}
		return r.builder.BuildDashboardLink(dashboardID), nil
	case "dashboards":
		return r.builder.BuildDashboardsIndexLink(), nil
	case "dashboard_snapshot":
		snapshotID := strings.TrimSpace(r.args.ID)
		if snapshotID == "" {
			return "", fmt.Errorf("id is required when resource_type is dashboard_snapshot")
		}
		return r.builder.BuildDashboardSnapshotLink(snapshotID), nil
	case "loop":
		loopID := strings.TrimSpace(r.args.ID)
		if loopID == "" {
			return "", fmt.Errorf("id is required when resource_type is loop")
		}
		return r.builder.BuildLoopLink(loopID), nil
	case "loops":
		return r.builder.BuildLoopsLink(), nil
	case "profile":
		return r.builder.BuildProfilesLink(r.win.fromMs, r.win.toMs, ProfilesLinkParams{
			Service:     strings.TrimSpace(r.args.Service),
			Env:         strings.TrimSpace(r.args.Env),
			Cluster:     paramValue(r.args.Params, "cluster"),
			Namespace:   paramValue(r.args.Params, "namespace"),
			Runtime:     paramValue(r.args.Params, "runtime"),
			ProfileType: paramValue(r.args.Params, "profile_type"),
			ProfileTab:  paramValue(r.args.Params, "profile_tab"),
		}), nil
	case "grafana":
		grafanaPath := firstNonEmpty(paramValue(r.args.Params, "grafana_path"), "/dashboards")
		if !strings.HasPrefix(grafanaPath, "/") {
			return "", fmt.Errorf("params.grafana_path must start with '/'")
		}
		return r.builder.BuildGrafanaLink(grafanaPath), nil
	case "overview":
		return r.builder.BuildWorkspaceOverviewLink(), nil
	default:
		return "", fmt.Errorf("unsupported resource_type %q", r.args.ResourceType)
	}
}

func (r resourceLinkRequest) traceURL() (string, error) {
	traceID, err := otelids.NormalizeTraceID(firstNonEmpty(r.args.TraceID, r.args.ID))
	if err != nil {
		return "", err
	}
	var spanID string
	if strings.TrimSpace(r.args.SpanID) != "" {
		spanID, err = otelids.NormalizeSpanID(r.args.SpanID)
		if err != nil {
			return "", err
		}
	}
	pipeline, err := parseOptionalPipeline(r.args.PipelineJSON)
	if err != nil {
		return "", err
	}
	return r.builder.BuildTracesLink(r.win.fromMs, r.win.toMs, pipeline, traceID, spanID), nil
}

func (r resourceLinkRequest) exceptionURL() (string, error) {
	exceptionID := strings.TrimSpace(r.args.ID)
	if exceptionID == "" {
		return "", fmt.Errorf("id is required when resource_type is exception")
	}
	env := strings.TrimSpace(r.args.Env)
	if env != "" && safeFilterValue(env) == "" {
		return "", fmt.Errorf("invalid env filter value")
	}
	link := r.builder.BuildExceptionLink(r.win.fromMs, r.win.toMs, ExceptionRow{ID: exceptionID, Env: env})
	if link == "" {
		return "", fmt.Errorf("invalid exception filter parameters")
	}
	return link, nil
}

func (r resourceLinkRequest) exceptionsURL() (string, error) {
	service := strings.TrimSpace(r.args.Service)
	env := strings.TrimSpace(r.args.Env)
	if service != "" && safeFilterValue(service) == "" {
		return "", fmt.Errorf("invalid service filter value")
	}
	if env != "" && safeFilterValue(env) == "" {
		return "", fmt.Errorf("invalid env filter value")
	}
	link := r.builder.BuildExceptionsLink(ExceptionsLinkOptions{
		FromMs:      r.win.fromMs,
		ToMs:        r.win.toMs,
		ServiceName: service,
		Env:         env,
	})
	if link == "" {
		return "", fmt.Errorf("invalid exceptions filter parameters")
	}
	return link, nil
}

func (r resourceLinkRequest) serviceURL() (string, error) {
	service := strings.TrimSpace(r.args.Service)
	env := strings.TrimSpace(r.args.Env)
	if env != "" && safeFilterValue(env) == "" {
		return "", fmt.Errorf("invalid env filter value")
	}
	return r.builder.BuildAPMServiceLink(r.win.fromMs, r.win.toMs, service, env, paramValue(r.args.Params, "tab")), nil
}

func parseResourceTimeWindow(args GetResourceLinkArgs) (int64, int64, error) {
	params := map[string]any{}
	if strings.TrimSpace(args.StartTimeISO) != "" {
		params["start_time_iso"] = strings.TrimSpace(args.StartTimeISO)
	}
	if strings.TrimSpace(args.EndTimeISO) != "" {
		params["end_time_iso"] = strings.TrimSpace(args.EndTimeISO)
	}
	if args.LookbackMinutes != 0 {
		params["lookback_minutes"] = args.LookbackMinutes
	}
	startTime, endTime, err := utils.GetTimeRange(params, 60)
	if err != nil {
		return 0, 0, err
	}
	return startTime.UnixMilli(), endTime.UnixMilli(), nil
}

func parseOptionalPipeline(raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var stages []any
	if err := json.Unmarshal([]byte(trimmed), &stages); err != nil {
		return nil, fmt.Errorf("pipeline_json must be a JSON array string: %w", err)
	}
	return stages, nil
}
