package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/dashboards"
	"last9-mcp/internal/loops"
	"last9-mcp/internal/suggest"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/telemetry/traces"

	"github.com/google/jsonschema-go/jsonschema"
)

// argumentChecks run before the SDK validates a tool's arguments against its schema,
// which stops at the first violation; each check names every problem it finds.
var argumentChecks = map[string]argumentCheck{
	"get_metric_status":                 checkMetricStatusArguments,
	"get_service_environments":          withoutToolContext(checkServiceEnvironmentArguments),
	"get_logs":                          checkGetLogsArguments,
	"get_log_attributes_for_pipeline":   withoutToolContext(checkLogDiscoveryArguments),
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
	"get_service_summary":               withoutToolContext(prepareServiceSummaryArguments),
	"get_entity_kpis":                   checkEntityNameArguments("get_entity_kpis"),
	"get_entity_alert_rules":            checkEntityNameArguments("get_entity_alert_rules"),
	"prometheus_label_values":           withoutToolContext(checkLabelValueArguments),
	"prometheus_labels":                 withoutToolContext(checkPromqlLabelsArguments),
	"prometheus_range_query":            withoutToolContext(preparePromqlRangeArguments),
	"describe_alert_chart":              checkDescribeAlertChartArguments,
	"create_notification_channel":       refuseWithoutValue(alerting.CreateNotificationChannelInputSchema()),
	"update_loop":                       refuseWithoutValue(loops.UpdateLoopInputSchema()),
	"preview_loop":                      refuseWithoutValue(loops.PreviewLoopInputSchema()),
}

func checkDiscoveryArguments(raw json.RawMessage, wrongKey string, allowed map[string]bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	if _, exists := fields[wrongKey]; !exists {
		return raw, nil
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

func checkTraceDiscoveryArguments(raw json.RawMessage) (json.RawMessage, error) {
	return checkDiscoveryArguments(raw, "tracejson_query", map[string]bool{
		"pipeline": true, "lookback_minutes": true, "start_time_iso": true, "end_time_iso": true, "region": true,
	})
}

func checkLogDiscoveryArguments(raw json.RawMessage) (json.RawMessage, error) {
	return checkDiscoveryArguments(raw, "logjson_query", map[string]bool{
		"pipeline": true, "lookback_minutes": true, "start_time_iso": true, "end_time_iso": true, "region": true, "index": true,
	})
}

func structArgKeys[T any]() map[string]struct{} {
	argsType := reflect.TypeFor[T]()
	keys := make(map[string]struct{}, argsType.NumField())
	for i := range argsType.NumField() {
		jsonName, _, _ := strings.Cut(argsType.Field(i).Tag.Get("json"), ",")
		keys[jsonName] = struct{}{}
	}
	return keys
}

var (
	labelValueArgKeys     = sync.OnceValue(structArgKeys[apm.PromqlLabelValuesArgs])
	promqlLabelsArgKeys   = sync.OnceValue(structArgKeys[apm.PromqlLabelsArgs])
	getLogsArgKeys        = sync.OnceValue(func() map[string]struct{} { return schemaPropertyKeys(logs.GetLogsInputSchema()) })
	getServiceLogsArgKeys = sync.OnceValue(func() map[string]struct{} { return schemaPropertyKeys(logs.GetServiceLogsInputSchema()) })
)

func schemaPropertyKeys(schema map[string]any) map[string]struct{} {
	props := schema["properties"].(map[string]any)
	keys := make(map[string]struct{}, len(props))
	for name := range props {
		keys[name] = struct{}{}
	}
	return keys
}

func unknownArgKeys(fields map[string]json.RawMessage, known map[string]struct{}) []string {
	unknown := make([]string, 0, len(fields))
	for name := range fields {
		if _, ok := known[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	slices.Sort(unknown)
	return unknown
}

func checkLabelValueArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	hasLabelName := fields["label_name"] != nil
	hasMatches := fields["matches"] != nil
	if !hasLabelName && !hasMatches {
		return raw, nil
	}
	unknown := unknownArgKeys(fields, labelValueArgKeys())
	const labelHint = "Use label for the label name."
	const selectorHint = "Use match_query for a single PromQL selector string."
	switch {
	case hasLabelName && hasMatches:
		return nil, fmt.Errorf("unexpected additional properties %q. %s %s", unknown, labelHint, selectorHint)
	case hasLabelName:
		return nil, fmt.Errorf("unexpected additional properties %q. %s", unknown, labelHint)
	default:
		return nil, fmt.Errorf("unexpected additional properties %q. %s", unknown, selectorHint)
	}
}

func checkPromqlLabelsArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	if fields["metric"] == nil {
		return raw, nil
	}
	unknown := unknownArgKeys(fields, promqlLabelsArgKeys())
	return nil, fmt.Errorf(`unexpected additional properties %q. Use match_query with a PromQL selector instead, for example "{__name__=\"http_requests_total\"}" or "http_requests_total".`, unknown)
}

func preparePromqlRangeArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	rawStepSeconds, ok := fields["step_seconds"]
	if !ok {
		return raw, nil
	}
	if rawStep, exists := fields["step"]; exists {
		var a, b any
		if json.Unmarshal(rawStepSeconds, &a) != nil || json.Unmarshal(rawStep, &b) != nil || !reflect.DeepEqual(a, b) {
			return nil, errors.New(`conflicting arguments "step_seconds" and "step": pass only step (in seconds)`)
		}
	}
	fields["step"] = rawStepSeconds
	delete(fields, "step_seconds")
	return json.Marshal(fields)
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
	logsProperties := getLogsArgKeys()
	serviceLogsProperties := getServiceLogsArgKeys()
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

// prepareServiceSummaryArguments renames every spelling of the service filter to service_name.
func prepareServiceSummaryArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	var spellings []string
	for name := range fields {
		if isServiceArgument(name) {
			spellings = append(spellings, name)
		}
	}
	if len(spellings) == 0 {
		return raw, nil
	}
	slices.Sort(spellings)
	service := fields[spellings[0]]
	named := make([]string, len(spellings))
	conflict := false
	for i, name := range spellings {
		named[i] = fmt.Sprintf("%s %s", name, fields[name])
		conflict = conflict || !bytes.Equal(fields[name], service)
		delete(fields, name)
	}
	if conflict {
		return nil, fmt.Errorf("The service arguments name different services (%s). Pass only service_name, set to the one you meant.", strings.Join(named, ", "))
	}
	fields["service_name"] = service
	return json.Marshal(fields)
}

// isServiceArgument matches the spellings models use for a service filter: service, service_name, serviceName, Service-Name, ...
func isServiceArgument(name string) bool {
	folded := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
	return folded == "service" || folded == "servicename"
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
	// The schema's per-stage oneOf names no stage or key, so report the handler's
	// stage-specific fix first, then any schema violation on an unnormalized copy
	// (the sanitizer rewrites in place). Well-formed args reach the schema unchanged.
	var stages, asSent []map[string]interface{}
	if json.Unmarshal(fields["tracejson_query"], &stages) == nil {
		if err := traces.SanitizeTraceJSONQuery(stages); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(fields["tracejson_query"], &asSent)
		if err := traces.ValidateTraceStageShapes(asSent); err != nil {
			return nil, err
		}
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

var refusedValue = regexp.MustCompile(`(?s)type: .* has type`)

// refuseWithoutValue validates arguments against their schema before the SDK does. The SDK's
// type error quotes the refused value, which can be the secret in a tool that takes one.
func refuseWithoutValue(schema *jsonschema.Schema) argumentCheck {
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("resolve input schema: %v", err))
	}
	return withoutToolContext(func(raw json.RawMessage) (json.RawMessage, error) {
		var args any
		if json.Unmarshal(raw, &args) != nil {
			return raw, nil
		}
		if err := resolved.Validate(args); err != nil {
			return nil, errors.New(`validating "arguments": ` + refusedValue.ReplaceAllString(err.Error(), "type: value has type"))
		}
		return raw, nil
	})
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
