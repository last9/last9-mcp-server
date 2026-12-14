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
	ResourceType    string  `json:"resource_type" jsonschema:"(Required) Last9 resource type: trace, logs, exception, exceptions, metrics, service, database, databases, alert_monitor, alert_rule, alert_group, alert_groups, notification_channels, drop_rules, remapping_rules, dashboard, dashboards, dashboard_snapshot, loop, loops, profile, grafana, overview."`
	TraceID         string  `json:"trace_id,omitempty" jsonschema:"32-hex OpenTelemetry trace ID. Required when resource_type is trace."`
	SpanID          string  `json:"span_id,omitempty" jsonschema:"Optional 16-hex span ID to select inside trace."`
	Service         string  `json:"service,omitempty" jsonschema:"Service name for service, exceptions, or profile links."`
	Env             string  `json:"env,omitempty" jsonschema:"Environment filter for service, exception, exceptions, or profile links."`
	Tab             string  `json:"tab,omitempty" jsonschema:"Optional APM service panel tab for service links."`
	Query           string  `json:"query,omitempty" jsonschema:"PromQL query expression for metrics links."`
	Index           string  `json:"index,omitempty" jsonschema:"Log index name for logs links."`
	PipelineJSON    string  `json:"pipeline_json,omitempty" jsonschema:"Optional JSON array string of pipeline filter/query stages for logs or trace links."`
	ExceptionID     string  `json:"exception_id,omitempty" jsonschema:"Exception row ID. Required when resource_type is exception."`
	DatabaseID      string  `json:"database_id,omitempty" jsonschema:"Database identifier. Required when resource_type is database."`
	RuleID          string  `json:"rule_id,omitempty" jsonschema:"Alert rule ID for alert_rule or alert_monitor links."`
	GroupID         string  `json:"group_id,omitempty" jsonschema:"Alert group ID for alert_rule links."`
	GroupName       string  `json:"group_name,omitempty" jsonschema:"Alert group name for alert_group links."`
	Severity        string  `json:"severity,omitempty" jsonschema:"Alert severity filter for alert_monitor links."`
	DashboardID     string  `json:"dashboard_id,omitempty" jsonschema:"Dashboard UUID. Required when resource_type is dashboard."`
	SnapshotID      string  `json:"snapshot_id,omitempty" jsonschema:"Dashboard snapshot ID. Required when resource_type is dashboard_snapshot."`
	LoopID          string  `json:"loop_id,omitempty" jsonschema:"Loop ID. Required when resource_type is loop."`
	GrafanaPath     string  `json:"grafana_path,omitempty" jsonschema:"Grafana path starting with / (e.g. /d/<uid> or /dashboards). Defaults to /dashboards for grafana."`
	ProfileType     string  `json:"profile_type,omitempty" jsonschema:"Optional profile type filter for profile links."`
	ProfileTab      string  `json:"profile_tab,omitempty" jsonschema:"Optional profile tab for profile links."`
	Namespace       string  `json:"namespace,omitempty" jsonschema:"Optional Kubernetes namespace for profile links."`
	Cluster         string  `json:"cluster,omitempty" jsonschema:"Optional Kubernetes cluster name for profile links."`
	Runtime         string  `json:"runtime,omitempty" jsonschema:"Optional runtime filter for profile links."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Lookback duration in minutes (>= 1, default: 60) for time-windowed links."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Optional RFC3339 start timestamp for time-windowed links."`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"Optional RFC3339 end timestamp for time-windowed links."`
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

func buildResourceLinkURL(builder *Builder, args GetResourceLinkArgs) (string, string, error) {
	resourceType := strings.ToLower(strings.TrimSpace(args.ResourceType))
	if resourceType == "" {
		return "", "", fmt.Errorf("resource_type is required")
	}

	fromMs, toMs, err := parseResourceTimeWindow(args)
	if err != nil {
		return "", "", err
	}

	var targetURL string
	switch resourceType {
	case "trace":
		targetURL, err = buildTraceResourceURL(builder, args, timeRangeMs{fromMs: fromMs, toMs: toMs})
	case "logs":
		pipeline, pErr := parseOptionalPipeline(args.PipelineJSON)
		if pErr != nil {
			return "", "", pErr
		}
		targetURL = builder.BuildLogsLink(fromMs, toMs, pipeline, strings.TrimSpace(args.Index))
	case "exception":
		targetURL, err = buildExceptionResourceURL(builder, args, timeRangeMs{fromMs: fromMs, toMs: toMs})
	case "exceptions":
		targetURL, err = buildExceptionsResourceURL(builder, args, timeRangeMs{fromMs: fromMs, toMs: toMs})
	case "metrics":
		targetURL = builder.BuildMetricsLink(fromMs, toMs, strings.TrimSpace(args.Query))
	case "service":
		targetURL, err = buildServiceResourceURL(builder, args, timeRangeMs{fromMs: fromMs, toMs: toMs})
	case "database":
		databaseID := strings.TrimSpace(args.DatabaseID)
		if databaseID == "" {
			return "", "", fmt.Errorf("database_id is required when resource_type is database")
		}
		targetURL = builder.BuildDatabaseLink(databaseID)
	case "databases":
		targetURL = builder.BuildDatabasesLink()
	case "alert_monitor":
		targetURL = builder.BuildAlertingLink(fromMs, toMs, strings.TrimSpace(args.Severity), strings.TrimSpace(args.RuleID))
	case "alert_rule":
		ruleID := strings.TrimSpace(args.RuleID)
		groupID := strings.TrimSpace(args.GroupID)
		if ruleID == "" && groupID == "" {
			return "", "", fmt.Errorf("rule_id or group_id is required when resource_type is alert_rule")
		}
		targetURL = builder.BuildAlertRuleLink(ruleID, groupID)
	case "alert_group":
		groupName := strings.TrimSpace(args.GroupName)
		if groupName == "" {
			return "", "", fmt.Errorf("group_name is required when resource_type is alert_group")
		}
		targetURL = builder.BuildAlertGroupLink(groupName)
	case "alert_groups":
		targetURL = builder.BuildAlertingGroupsLink()
	case "notification_channels":
		targetURL = builder.BuildNotificationChannelsLink()
	case "drop_rules":
		targetURL = builder.BuildDropRulesLink()
	case "remapping_rules":
		targetURL = builder.BuildRemappingLink()
	case "dashboard":
		dashboardID := strings.TrimSpace(args.DashboardID)
		if dashboardID == "" {
			return "", "", fmt.Errorf("dashboard_id is required when resource_type is dashboard")
		}
		targetURL = builder.BuildDashboardLink(dashboardID)
	case "dashboards":
		targetURL = builder.BuildDashboardsIndexLink()
	case "dashboard_snapshot":
		snapshotID := strings.TrimSpace(args.SnapshotID)
		if snapshotID == "" {
			return "", "", fmt.Errorf("snapshot_id is required when resource_type is dashboard_snapshot")
		}
		targetURL = builder.BuildDashboardSnapshotLink(snapshotID)
	case "loop":
		loopID := strings.TrimSpace(args.LoopID)
		if loopID == "" {
			return "", "", fmt.Errorf("loop_id is required when resource_type is loop")
		}
		targetURL = builder.BuildLoopLink(loopID)
	case "loops":
		targetURL = builder.BuildLoopsLink()
	case "profile":
		targetURL = builder.BuildProfilesLink(fromMs, toMs, ProfilesLinkParams{
			Service:     strings.TrimSpace(args.Service),
			Env:         strings.TrimSpace(args.Env),
			Cluster:     strings.TrimSpace(args.Cluster),
			Namespace:   strings.TrimSpace(args.Namespace),
			Runtime:     strings.TrimSpace(args.Runtime),
			ProfileType: strings.TrimSpace(args.ProfileType),
			ProfileTab:  strings.TrimSpace(args.ProfileTab),
		})
	case "grafana":
		grafanaPath := strings.TrimSpace(args.GrafanaPath)
		if grafanaPath == "" {
			grafanaPath = "/dashboards"
		}
		if !strings.HasPrefix(grafanaPath, "/") {
			return "", "", fmt.Errorf("grafana_path must start with '/'")
		}
		targetURL = builder.BuildGrafanaLink(grafanaPath)
	case "overview":
		targetURL = builder.BuildWorkspaceOverviewLink()
	default:
		return "", "", fmt.Errorf("unsupported resource_type %q", args.ResourceType)
	}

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

func buildTraceResourceURL(builder *Builder, args GetResourceLinkArgs, win timeRangeMs) (string, error) {
	traceID, err := otelids.NormalizeTraceID(args.TraceID)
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
	exceptionID := strings.TrimSpace(args.ExceptionID)
	if exceptionID == "" {
		return "", fmt.Errorf("exception_id is required when resource_type is exception")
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
	return builder.BuildAPMServiceLink(win.fromMs, win.toMs, service, env, strings.TrimSpace(args.Tab)), nil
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
