package deeplink

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"last9-mcp/internal/models"
	"last9-mcp/internal/otelids"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetResourceLinkArgs holds input arguments for get_resource_link.
type GetResourceLinkArgs struct {
	ResourceType    string            `json:"resource_type" jsonschema:"(Required) Resource type"`
	ID              string            `json:"id,omitempty" jsonschema:"Resource ID"`
	TraceID         string            `json:"trace_id,omitempty" jsonschema:"32-hex trace ID"`
	SpanID          string            `json:"span_id,omitempty" jsonschema:"16-hex span ID"`
	Service         string            `json:"service,omitempty" jsonschema:"Service"`
	Env             string            `json:"env,omitempty" jsonschema:"Environment"`
	Query           string            `json:"query,omitempty" jsonschema:"PromQL query"`
	Index           string            `json:"index,omitempty" jsonschema:"Log index"`
	PipelineJSON    string            `json:"pipeline_json,omitempty" jsonschema:"Pipeline JSON array"`
	StartTimeISO    string            `json:"start_time_iso,omitempty" jsonschema:"Start RFC3339"`
	EndTimeISO      string            `json:"end_time_iso,omitempty" jsonschema:"End RFC3339"`
	LookbackMinutes float64           `json:"lookback_minutes,omitempty" jsonschema:"Minutes >= 1, default 60"`
	Params          map[string]string `json:"params,omitempty" jsonschema:"group_id, group_name, severity, tab, grafana_path, profile_type, profile_tab, namespace, cluster, runtime"`
}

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
		encoded, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return nil, nil, fmt.Errorf("encode resource link: %w", err)
		}
		return &mcp.CallToolResult{
			Meta:    ToMeta(targetURL),
			Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		}, nil, nil
	}
}

func validateResourceLinkParams(params map[string]string) error {
	for key := range params {
		if !allowedResourceLinkParams[key] {
			return fmt.Errorf("unsupported params key %q", key)
		}
	}
	return nil
}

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
	resourceType := strings.ToLower(strings.TrimSpace(args.ResourceType))
	if resourceType == "" {
		return "", "", fmt.Errorf("resource_type is required")
	}
	if err := validateResourceLinkParams(args.Params); err != nil {
		return "", "", err
	}

	fromMs, toMs, err := parseResourceTimeWindow(args)
	if err != nil {
		return "", "", err
	}

	win := timeRangeMs{fromMs: fromMs, toMs: toMs}
	targetURL, err := resolveResourceURL(builder, args, resourceType, win)
	if err != nil {
		return "", "", err
	}
	if targetURL == "" {
		return "", "", fmt.Errorf("could not build link for resource_type %q", resourceType)
	}
	return resourceType, targetURL, nil
}

type timeRangeMs struct {
	fromMs int64
	toMs   int64
}

func resolveResourceURL(builder *Builder, args GetResourceLinkArgs, resourceType string, win timeRangeMs) (string, error) {
	switch resourceType {
	case "trace":
		return buildTraceResourceURL(builder, args, win)
	case "logs":
		pipeline, err := parseOptionalPipeline(args.PipelineJSON)
		if err != nil {
			return "", err
		}
		return builder.BuildLogsLink(win.fromMs, win.toMs, pipeline, strings.TrimSpace(args.Index)), nil
	case "exception":
		return buildExceptionResourceURL(builder, args, win)
	case "exceptions":
		return buildExceptionsResourceURL(builder, args, win)
	case "metrics":
		return builder.BuildMetricsLink(win.fromMs, win.toMs, strings.TrimSpace(args.Query)), nil
	case "service":
		return buildServiceResourceURL(builder, args, win)
	case "database":
		databaseID := strings.TrimSpace(args.ID)
		if databaseID == "" {
			return "", fmt.Errorf("id is required when resource_type is database")
		}
		return builder.BuildDatabaseLink(databaseID), nil
	case "databases":
		return builder.BuildDatabasesLink(), nil
	case "alert_monitor":
		return builder.BuildAlertingLink(win.fromMs, win.toMs, paramValue(args.Params, "severity"), strings.TrimSpace(args.ID)), nil
	case "alert_rule":
		ruleID := strings.TrimSpace(args.ID)
		groupID := paramValue(args.Params, "group_id")
		if ruleID == "" && groupID == "" {
			return "", fmt.Errorf("id or params.group_id is required when resource_type is alert_rule")
		}
		return builder.BuildAlertRuleLink(ruleID, groupID), nil
	case "alert_group":
		groupName := firstNonEmpty(paramValue(args.Params, "group_name"), args.ID)
		if groupName == "" {
			return "", fmt.Errorf("id or params.group_name is required when resource_type is alert_group")
		}
		return builder.BuildAlertGroupLink(groupName), nil
	case "alert_groups":
		return builder.BuildAlertingGroupsLink(), nil
	case "notification_channels":
		return builder.BuildNotificationChannelsLink(), nil
	case "drop_rules":
		return builder.BuildDropRulesLink(), nil
	case "remapping_rules":
		return builder.BuildRemappingLink(), nil
	case "dashboard":
		dashboardID := strings.TrimSpace(args.ID)
		if dashboardID == "" {
			return "", fmt.Errorf("id is required when resource_type is dashboard")
		}
		return builder.BuildDashboardLink(dashboardID), nil
	case "dashboards":
		return builder.BuildDashboardsIndexLink(), nil
	case "dashboard_snapshot":
		snapshotID := strings.TrimSpace(args.ID)
		if snapshotID == "" {
			return "", fmt.Errorf("id is required when resource_type is dashboard_snapshot")
		}
		return builder.BuildDashboardSnapshotLink(snapshotID), nil
	case "loop":
		loopID := strings.TrimSpace(args.ID)
		if loopID == "" {
			return "", fmt.Errorf("id is required when resource_type is loop")
		}
		return builder.BuildLoopLink(loopID), nil
	case "loops":
		return builder.BuildLoopsLink(), nil
	case "profile":
		return builder.BuildProfilesLink(win.fromMs, win.toMs, ProfilesLinkParams{
			Service:     strings.TrimSpace(args.Service),
			Env:         strings.TrimSpace(args.Env),
			Cluster:     paramValue(args.Params, "cluster"),
			Namespace:   paramValue(args.Params, "namespace"),
			Runtime:     paramValue(args.Params, "runtime"),
			ProfileType: paramValue(args.Params, "profile_type"),
			ProfileTab:  paramValue(args.Params, "profile_tab"),
		}), nil
	case "grafana":
		grafanaPath := firstNonEmpty(paramValue(args.Params, "grafana_path"), "/dashboards")
		if !strings.HasPrefix(grafanaPath, "/") {
			return "", fmt.Errorf("params.grafana_path must start with '/'")
		}
		return builder.BuildGrafanaLink(grafanaPath), nil
	case "overview":
		return builder.BuildWorkspaceOverviewLink(), nil
	default:
		return "", fmt.Errorf("unsupported resource_type %q", args.ResourceType)
	}
}

func buildTraceResourceURL(builder *Builder, args GetResourceLinkArgs, win timeRangeMs) (string, error) {
	traceID, err := otelids.NormalizeTraceID(firstNonEmpty(args.TraceID, args.ID))
	if err != nil {
		return "", err
	}
	var spanID string
	if strings.TrimSpace(args.SpanID) != "" {
		spanID, err = otelids.NormalizeSpanID(args.SpanID)
		if err != nil {
			return "", err
		}
	}
	pipeline, err := parseOptionalPipeline(args.PipelineJSON)
	if err != nil {
		return "", err
	}
	return builder.BuildTracesLink(win.fromMs, win.toMs, pipeline, traceID, spanID), nil
}

func buildExceptionResourceURL(builder *Builder, args GetResourceLinkArgs, win timeRangeMs) (string, error) {
	exceptionID := strings.TrimSpace(args.ID)
	if exceptionID == "" {
		return "", fmt.Errorf("id is required when resource_type is exception")
	}
	env := strings.TrimSpace(args.Env)
	if env != "" && safeFilterValue(env) == "" {
		return "", fmt.Errorf("invalid env filter value")
	}
	link := builder.BuildExceptionLink(win.fromMs, win.toMs, ExceptionRow{ID: exceptionID, Env: env})
	if link == "" {
		return "", fmt.Errorf("invalid exception filter parameters")
	}
	return link, nil
}

func buildExceptionsResourceURL(builder *Builder, args GetResourceLinkArgs, win timeRangeMs) (string, error) {
	service := strings.TrimSpace(args.Service)
	env := strings.TrimSpace(args.Env)
	if service != "" && safeFilterValue(service) == "" {
		return "", fmt.Errorf("invalid service filter value")
	}
	if env != "" && safeFilterValue(env) == "" {
		return "", fmt.Errorf("invalid env filter value")
	}
	link := builder.BuildExceptionsLink(ExceptionsLinkOptions{
		FromMs:      win.fromMs,
		ToMs:        win.toMs,
		ServiceName: service,
		Env:         env,
	})
	if link == "" {
		return "", fmt.Errorf("invalid exceptions filter parameters")
	}
	return link, nil
}

func buildServiceResourceURL(builder *Builder, args GetResourceLinkArgs, win timeRangeMs) (string, error) {
	service := strings.TrimSpace(args.Service)
	env := strings.TrimSpace(args.Env)
	if env != "" && safeFilterValue(env) == "" {
		return "", fmt.Errorf("invalid env filter value")
	}
	return builder.BuildAPMServiceLink(win.fromMs, win.toMs, service, env, paramValue(args.Params, "tab")), nil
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