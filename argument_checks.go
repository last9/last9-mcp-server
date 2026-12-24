package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/dashboards"
	"last9-mcp/internal/suggest"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// argumentChecks run before the SDK validates a tool's arguments against its schema,
// which stops at the first violation; each check names every problem it finds.
var argumentChecks = map[string]argumentCheck{
	"get_metric_status":                 checkMetricStatusArguments,
	"get_service_environments":          withoutToolContext(checkServiceEnvironmentArguments),
	"get_logs":                          checkGetLogsArguments,
	"get_traces":                        withoutToolContext(checkGetTracesArguments),
	"get_trace_attributes_for_pipeline": withoutToolContext(checkTraceDiscoveryArguments),
	"get_service_traces":                withoutToolContext(checkServiceTraceArguments),
	"get_alerts":                        checkAlertsRangeArguments,
	"get_alert_rule_state":              withoutToolContext(alerting.PrepareAlertRuleStateArguments),
	"get_alert_config":                  withoutToolContext(alerting.PrepareAlertConfigArguments),
	"did_you_mean":                      withoutToolContext(suggest.PrepareArguments),
	"get_dashboard":                     withoutToolContext(dashboards.PrepareGetDashboardArguments),
	"get_alert_groups":                  withoutToolContext(checkAlertGroupArguments),
	"create_dashboard":                  withoutToolContext(dashboards.PrepareDashboardArguments),
	"update_dashboard":                  withoutToolContext(dashboards.PrepareDashboardArguments),
	"patch_dashboard":                   withoutToolContext(dashboards.PreparePatchDashboardArguments),
	"get_service_summary":               withoutToolContext(checkServiceSummaryArguments),
	"get_entity_kpis":                   checkEntityNameArguments("get_entity_kpis"),
	"get_entity_alert_rules":            checkEntityNameArguments("get_entity_alert_rules"),
	"prometheus_label_values":           withoutToolContext(checkLabelValueArguments),
	"describe_alert_chart":              checkDescribeAlertChartArguments,
}

func checkTraceDiscoveryArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	if _, exists := fields["tracejson_query"]; !exists {
		return raw, nil
	}

	allowed := map[string]bool{
		"pipeline":         true,
		"lookback_minutes": true,
		"start_time_iso":   true,
		"end_time_iso":     true,
		"region":           true,
	}
	unknown := make([]string, 0, len(fields))
	for field := range fields {
		if !allowed[field] {
			unknown = append(unknown, field)
		}
	}
	sort.Strings(unknown)
	encoded, _ := json.Marshal(unknown)
	return nil, fmt.Errorf("unexpected additional properties %s. Use pipeline for the filter stages that scope attribute discovery.", encoded)
}

func checkLabelValueArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	unknown := make([]string, 0, len(fields))
	argsType := reflect.TypeFor[apm.PromqlLabelValuesArgs]()
	for name := range fields {
		known := false
		for i := range argsType.NumField() {
			field := argsType.Field(i)
			jsonName, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if jsonName == name {
				known = true
				break
			}
		}
		if !known {
			unknown = append(unknown, name)
		}
	}
	slices.Sort(unknown)
	const labelHint = "Use label for the label name."
	const selectorHint = "Use match_query for a single PromQL selector string."
	switch {
	case fields["label_name"] != nil && fields["matches"] != nil:
		return nil, fmt.Errorf("unexpected additional properties %q. %s %s", unknown, labelHint, selectorHint)
	case fields["label_name"] != nil:
		return nil, fmt.Errorf("unexpected additional properties %q. %s", unknown, labelHint)
	case fields["matches"] != nil:
		return nil, fmt.Errorf("unexpected additional properties %q. %s", unknown, selectorHint)
	}
	return raw, nil
}

func checkDescribeAlertChartArguments(raw json.RawMessage, served func(string) bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields["rule_id"] != nil {
		hint := "Unknown argument rule_id. To inspect a chart, omit rule_id and supply surface, chart_key, and service_name."
		if served("get_alert_config") {
			hint += " To inspect an existing rule, call get_alert_config with the same rule_id."
		}
		return nil, errors.New(hint)
	}
	return raw, nil
}

func checkServiceTraceArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields["span_name"] != nil {
		return nil, errors.New(`unexpected additional properties ["span_name"]. Call get_traces with tracejson_query=[{"type":"filter","query":{"$and":[{"$eq":["ServiceName","<service_name>"]},{"$eq":["SpanName","<span_name>"]}]}}]. ` +
			`For trace_id, replace the ServiceName condition with {"$eq":["TraceId","<trace_id>"]}. If env was set, add {"$eq":["resources['deployment.environment']","<env>"]} to $and. ` +
			`Preserve the time window and limit. For omitted values, set lookback_minutes to 60 for service_name or 4320 for trace_id, and limit to 10.`)
	}
	return raw, nil
}

func checkAlertsRangeArguments(raw json.RawMessage, served func(string) bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && (fields["start_time"] != nil || fields["end_time"] != nil) {
		return nil, errors.New(alertsRangeGuidance(alerting.MaxAlertsMonitorWindowSeconds, served("get_alert_rule_state")))
	}
	return raw, nil
}

// The bare schema rejection sent models to discovery tools instead of the corrected read (#855).
func checkGetLogsArguments(raw json.RawMessage, served func(string) bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	logsProperties := logs.GetLogsInputSchema()["properties"].(map[string]any)
	serviceLogsProperties := logs.GetServiceLogsInputSchema()["properties"].(map[string]any)
	var unknown []string
	serviceLogsShaped, allServiceLogs := false, true
	for name := range fields {
		_, logsArg := logsProperties[name]
		_, serviceLogsArg := serviceLogsProperties[name]
		serviceLogsShaped = serviceLogsShaped || (!logsArg && serviceLogsArg)
		allServiceLogs = allServiceLogs && serviceLogsArg
		if !logsArg {
			unknown = append(unknown, name)
		}
	}
	if !serviceLogsShaped {
		return raw, nil
	}
	slices.Sort(unknown)
	retry := "Retry now with get_logs: drop them and pass logjson_query, filtering ServiceName with $eq and Body with $contains."
	switch {
	case served("get_service_logs") && allServiceLogs:
		retry = "Retry now with get_service_logs and the same arguments."
	case served("get_service_logs"):
		retry = "Retry now with get_service_logs and only the arguments it accepts."
	}
	return nil, fmt.Errorf(`validating "arguments": validating root: unexpected additional properties %q. These are get_service_logs arguments. %s `+
		"This rejection checked argument names only, not the service, so no discovery call is needed first.", unknown, retry)
}

func checkServiceSummaryArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	properties := apm.GetServiceSummaryInputSchema()["properties"].(map[string]any)
	var unknown, serviceArgs []string
	for name := range fields {
		if _, ok := properties[name]; !ok {
			unknown = append(unknown, name)
			if isServiceArgument(name) {
				serviceArgs = append(serviceArgs, name)
			}
		}
	}
	if len(serviceArgs) == 0 {
		return raw, nil
	}
	slices.Sort(unknown)
	slices.Sort(serviceArgs)
	rejection := fmt.Sprintf(`unexpected additional properties %q. get_service_summary ranks services across the fleet. For one service's performance, call get_service_performance_details with service_name.`, unknown)
	retry, err := scopedServiceRetry(fields, serviceArgs)
	if err != nil {
		return nil, fmt.Errorf("%s %w", rejection, err)
	}
	return nil, fmt.Errorf("%s Retry now with get_service_performance_details %s.", rejection, retry)
}

// isServiceArgument matches the spellings models use for a service filter: service, service_name, serviceName, Service-Name, ...
func isServiceArgument(name string) bool {
	folded := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
	return folded == "service" || folded == "servicename"
}

// scopedServiceRetry builds the call agents run verbatim, or says why it cannot.
// The window and env carry over: a retry without them silently answers for the last hour across every env.
func scopedServiceRetry(fields map[string]json.RawMessage, serviceArgs []string) (string, error) {
	service := compactJSON(fields[serviceArgs[0]])
	named := make([]string, len(serviceArgs))
	conflict := false
	for i, name := range serviceArgs {
		value := compactJSON(fields[name])
		named[i] = name + " " + value
		conflict = conflict || value != service
	}
	if conflict {
		return "", fmt.Errorf("The service arguments name different services (%s): call get_service_performance_details with service_name set to the one you meant.", strings.Join(named, ", "))
	}
	args := []string{`"service_name": ` + service}
	for _, name := range []string{"start_time_iso", "end_time_iso", "lookback_minutes", "env"} {
		if fields[name] != nil {
			args = append(args, fmt.Sprintf("%q: %s", name, compactJSON(fields[name])))
		}
	}
	retry := "{" + strings.Join(args, ", ") + "}"
	// A retry the target rejects is a second failure, so name the bad value instead.
	var details apm.ServicePerformanceDetailsArgs
	err := json.Unmarshal([]byte(retry), &details)
	if typeErr := (*json.UnmarshalTypeError)(nil); errors.As(err, &typeErr) {
		want := "number"
		if typeErr.Type.Kind() == reflect.String {
			want = "string"
		}
		err = fmt.Errorf("%s must be a %s, not a JSON %s", typeErr.Field, want, typeErr.Value)
	}
	if err == nil {
		err = apm.CheckServicePerformanceDetailsArgs(details)
	}
	if err != nil {
		return "", fmt.Errorf("Fix this before calling get_service_performance_details, which would reject %s: %w.", retry, err)
	}
	return retry, nil
}

func compactJSON(raw json.RawMessage) string {
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return string(raw)
	}
	return out.String()
}

func alertsRangeGuidance(maxWindowSeconds int64, historyToolServed bool) string {
	limit := fmt.Sprintf("%d-second limit", maxWindowSeconds)
	if maxWindowSeconds == int64(time.Hour/time.Second) {
		limit += " (one hour)"
	}
	hint := fmt.Sprintf("get_alerts takes a snapshot. For alert instances, set time_iso to end_time in RFC3339 and window to the interval length in seconds (1-%d). Explain the %s for longer intervals instead of shortening or splitting them.", maxWindowSeconds, limit)
	if historyToolServed {
		hint += " For sampled firing history, call get_alert_rule_state with the original start_time and end_time, a step in seconds, and rule_name as an optional filter."
	}
	return hint
}

func checkGetTracesArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields["response_mode"] != nil {
		return nil, errors.New("response_mode is not supported by get_traces. Do not infer which result was intended: to retrieve matching span rows, omit response_mode and preserve the existing tracejson_query stages and time bounds; to obtain a count or percentile, append an aggregate stage and preserve the existing filters and time bounds.")
	}
	return raw, nil
}

func checkMetricStatusArguments(raw json.RawMessage, served func(string) bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	if fields["metric_name"] != nil {
		return nil, errors.New(`unknown argument "metric_name". Use metric for the metric name or PromQL selector.`)
	}
	if fields["metric_name_pattern"] != nil {
		hint := `Unknown argument metric_name_pattern. To check status across matching series, put your regex in a PromQL selector in metric (for example {__name__=~"example_.+"}) and supply window_minutes. Use a narrower selector or smaller window if the query is too broad.`
		if served("prometheus_label_values") {
			hint += ` To list matching metric names, call prometheus_label_values with label "__name__" and the selector in match_query.`
		}
		return nil, errors.New(hint)
	}
	return raw, nil
}

func checkServiceEnvironmentArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields["service"] != nil {
		return nil, errors.New("unknown argument \"service\". Use service_name to filter environments by service.")
	}
	return raw, nil
}

func checkAlertGroupArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields["query"] != nil {
		return nil, errors.New(`validating "arguments": validating root: unexpected additional properties ["query"]. To search by group name, pass alert_group_name. For team or tier, use team or tier.`)
	}
	return raw, nil
}

func logPatternArgumentCheck(properties map[string]any) argumentCheck {
	return withoutToolContext(func(raw json.RawMessage) (json.RawMessage, error) {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return raw, nil
		}
		hasAlias := false
		for key := range fields {
			hasAlias = hasAlias || strings.EqualFold(key, "service") || strings.EqualFold(key, "body")
		}
		if !hasAlias {
			return raw, nil
		}
		var problems []string
		for key := range fields {
			switch strings.ToLower(key) {
			case "service":
				if fields["service_name"] != nil {
					problems = append(problems, fmt.Sprintf(`Unknown argument %q. service_name is already set; remove %s.`, key, key))
				} else {
					problems = append(problems, fmt.Sprintf(`Unknown argument %q. Use service_name to select the service.`, key))
				}
			case "body":
				if fields["body_filters"] != nil {
					problems = append(problems, fmt.Sprintf(`Unknown argument %q. body_filters is already set; remove %s.`, key, key))
				} else {
					problems = append(problems, fmt.Sprintf(`Unknown argument %q. Use body_filters with an array of message substrings, for example ["timeout"].`, key))
				}
			default:
				if _, known := properties[key]; !known {
					problems = append(problems, fmt.Sprintf("Unknown argument %q.", key))
				}
			}
		}
		sort.Strings(problems)
		return nil, errors.New(strings.Join(problems, " "))
	})
}

type argumentCheck func(json.RawMessage, func(string) bool) (json.RawMessage, error)

func withoutToolContext(check func(json.RawMessage) (json.RawMessage, error)) argumentCheck {
	return func(raw json.RawMessage, _ func(string) bool) (json.RawMessage, error) {
		return check(raw)
	}
}

func checkEntityNameArguments(tool string) argumentCheck {
	return func(raw json.RawMessage, served func(string) bool) (json.RawMessage, error) {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil && fields["entity_name"] != nil {
			if served("get_alert_groups") {
				return nil, errors.New("Unknown argument entity_name. Call get_alert_groups with alert_group_name, select the intended group, then pass its id as entity_id to " + tool + ".")
			}
			return nil, errors.New("Unknown argument entity_name. Ask for the alert group ID, then pass it as entity_id to " + tool + ".")
		}
		return raw, nil
	}
}

func argumentCheckMiddleware(tool string, check argumentCheck, served func(string) bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil && call.Params.Name == tool {
				args, err := check(call.Params.Arguments, served)
				if err != nil {
					return utils.ToolErrorResult(err.Error()), nil
				}
				call.Params.Arguments = args
			}
			return next(ctx, method, req)
		}
	}
}
