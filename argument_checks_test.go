package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const grafanaPanel = `{"title":"p","type":"timeseries","gridPos":{"x":0,"y":0,"w":24,"h":8},"queries":[{"legend":"l","query":"up","type":"prometheus"}]}`

func TestGetAlertsRangeGuidance(t *testing.T) {
	for _, history := range []bool{true, false} {
		cfg := testToolRegistrationConfig()
		cfg.ToolFilter.Tools = toolsets.Set{"get_alerts": {}}
		want := toolErrorExpectation{contains: []string{"time_iso", "end_time", "window", "seconds", "3600", "longer"}, absent: []string{"private-rule"}}
		if history {
			cfg.ToolFilter.Tools["get_alert_rule_state"] = struct{}{}
			want.contains = append(want.contains, "get_alert_rule_state", "start_time", "rule_name", "step")
		} else {
			want.absent = append(want.absent, "get_alert_rule_state")
		}
		session := connectTestSession(t, cfg, http.DefaultClient)
		for _, args := range []string{
			`{"start_time":10,"end_time":40}`,
			`{"start_time":10,"end_time":7210,"rule_name":"private-rule"}`,
		} {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_alerts", Arguments: json.RawMessage(args)})
			assertToolError(t, result, want)
		}
	}
}

func TestAlertsRangeGuidanceUsesWindowLimit(t *testing.T) {
	got := alertsRangeGuidance(42, true)
	for _, want := range []string{"1-42", "42-second limit", "instead of shortening or splitting", "rule_name as an optional filter"} {
		if !strings.Contains(got, want) {
			t.Errorf("alertsRangeGuidance() = %q, want it to contain %q", got, want)
		}
	}
}

func TestMetricStatusPatternGuidance(t *testing.T) {
	for _, discovery := range []bool{true, false} {
		cfg := testToolRegistrationConfig()
		cfg.ToolFilter.Tools = toolsets.Set{"get_metric_status": {}}
		want := toolErrorExpectation{contains: []string{"metric_name_pattern", "metric", `{__name__=~"example_.+"}`, "window_minutes", "narrower selector", "smaller window"}, absent: []string{"private-pattern"}}
		if discovery {
			cfg.ToolFilter.Tools["prometheus_label_values"] = struct{}{}
			want.contains = append(want.contains, "prometheus_label_values", "__name__", "match_query")
		} else {
			want.absent = append(want.absent, "prometheus_label_values")
		}
		session := connectTestSession(t, cfg, http.DefaultClient)
		result := callRegisteredTool(t, session, &mcp.CallToolParams{
			Name: "get_metric_status", Arguments: json.RawMessage(`{"metric_name_pattern":"private-pattern","window_minutes":15}`),
		})
		assertToolError(t, result, want)
	}
}

func TestMetricStatusMetricNameCorrectionAndRetry(t *testing.T) {
	var upstreamCalls atomic.Int32
	var query string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		var payload struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		query = payload.Query
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(api.Close)

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	cfg.ToolFilter.Tools = toolsets.Set{"get_metric_status": {}}
	session := connectTestSession(t, cfg, api.Client())
	result := callRegisteredTool(t, session, &mcp.CallToolParams{
		Name: "get_metric_status", Arguments: json.RawMessage(`{"metric_name":"up","window_minutes":5}`),
	})
	assertToolError(t, result, toolErrorExpectation{
		contains: []string{`unknown argument "metric_name"`, "Use metric for the metric name or PromQL selector"},
		absent:   []string{"up"},
	})
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("upstream calls after correction = %d, want 0", got)
	}

	result = callRegisteredTool(t, session, &mcp.CallToolParams{
		Name: "get_metric_status", Arguments: json.RawMessage(`{"metric":"up","window_minutes":5}`),
	})
	if result.IsError {
		t.Fatalf("corrected retry returned an error: %v", result.Content)
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("upstream calls after retry = %d, want 1", got)
	}
	if !strings.Contains(query, `count(last_over_time({__name__="up"}[5m]))`) {
		t.Errorf("retry query = %q, want corrected metric", query)
	}
}

func TestCodeModeMetricStatusMetricNameCorrectionAndRetry(t *testing.T) {
	var calls atomic.Int32
	var got apm.GetMetricStatusArgs
	handler := func(_ context.Context, _ *mcp.CallToolRequest, in apm.GetMetricStatusArgs) (*mcp.CallToolResult, any, error) {
		calls.Add(1)
		got = in
		return &mcp.CallToolResult{}, nil, nil
	}
	entry, err := buildCodeModeEntry(&mcp.Tool{Name: "get_metric_status"}, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}

	result, err := entry.Call(context.Background(), map[string]any{"metric_name": "up", "window_minutes": 5})
	if err != nil {
		t.Fatalf("Code Mode correction: %v", err)
	}
	if result == nil || !result.IsError {
		t.Fatalf("want Code Mode tool error, got %+v", result)
	}
	text := toolResultText(result)
	for _, want := range []string{`unknown argument "metric_name"`, "Use metric for the metric name or PromQL selector"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in Code Mode tool error %q", want, text)
		}
	}
	if strings.Contains(text, "up") {
		t.Errorf("Code Mode tool error leaked argument value: %q", text)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("handler calls after correction = %d, want 0", got)
	}

	result, err = entry.Call(context.Background(), map[string]any{"metric": "up", "window_minutes": 5})
	if err != nil {
		t.Fatalf("Code Mode corrected retry: %v", err)
	}
	if result.IsError {
		t.Fatalf("corrected retry returned an error: %v", result.Content)
	}
	if gotCalls := calls.Load(); gotCalls != 1 {
		t.Fatalf("handler calls after retry = %d, want 1", gotCalls)
	}
	if got.Metric != "up" || got.WindowMinutes != 5 {
		t.Errorf("handler args = %+v, want metric up and 5-minute window", got)
	}
}

func TestDescribeAlertChartRuleIDGuidance(t *testing.T) {
	session := newInMemoryClientSession(t)
	for _, args := range []string{
		`{"rule_id":"example-rule"}`,
		`{"rule_id":"example-rule","surface":"discover-service","chart_key":"apdex","service_name":"example"}`,
	} {
		result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "describe_alert_chart", Arguments: json.RawMessage(args)})
		assertToolError(t, result, toolErrorExpectation{
			contains: []string{"get_alert_config", "same rule_id", "surface", "chart_key", "service_name"},
			absent:   []string{"example-rule"},
		})
	}
}

func TestGetDashboardAcceptsEitherIDSpellingAndRejectsNeither(t *testing.T) {
	var upstreamCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/dash-1") {
			t.Errorf("path = %q, want dashboard dash-1", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"dashboard":{"id":"dash-1","name":"Example"}}`))
	}))
	t.Cleanup(api.Close)

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	session := connectTestSession(t, cfg, api.Client())
	for _, args := range []string{`{"id":"dash-1"}`, `{"dashboard_id":"dash-1"}`} {
		result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_dashboard", Arguments: json.RawMessage(args)})
		if result.IsError {
			t.Fatalf("get_dashboard(%s) returned an error: %v", args, result.Content)
		}
	}

	for _, args := range []string{`{}`, `{"id":""}`, `{"dashboard_id":""}`} {
		result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_dashboard", Arguments: json.RawMessage(args)})
		assertToolError(t, result, toolErrorExpectation{contains: []string{"id or dashboard_id is required"}})
	}
	if got := upstreamCalls.Load(); got != 2 {
		t.Errorf("upstream calls = %d, want 2", got)
	}
}

func TestEntityNameGuidanceNamesOnlyServedTools(t *testing.T) {
	for _, tc := range []struct {
		toolsets string
		tool     string
		contains []string
		absent   []string
	}{
		{
			toolsets: "alerts",
			tool:     "get_entity_kpis",
			contains: []string{"Call get_alert_groups with alert_group_name", "pass its id as entity_id to get_entity_kpis"},
		},
		{
			toolsets: "alerts",
			tool:     "get_entity_alert_rules",
			contains: []string{"Call get_alert_groups with alert_group_name", "select the intended group", "pass its id as entity_id to get_entity_alert_rules"},
		},
		{
			toolsets: "investigate",
			tool:     "get_entity_kpis",
			contains: []string{"Ask for the alert group ID", "pass it as entity_id to get_entity_kpis"},
			absent:   []string{"get_alert_groups"},
		},
	} {
		t.Run(tc.toolsets+"/"+tc.tool, func(t *testing.T) {
			filter, err := toolsets.NewFilter(tc.toolsets, false, "")
			if err != nil {
				t.Fatalf("NewFilter: %v", err)
			}
			cfg := testToolRegistrationConfig()
			cfg.ToolFilter = filter
			session := connectTestSession(t, cfg, http.DefaultClient)
			result := callRegisteredTool(t, session, &mcp.CallToolParams{
				Name:      tc.tool,
				Arguments: json.RawMessage(`{"entity_name":"example"}`),
			})
			assertToolError(t, result, toolErrorExpectation{contains: tc.contains, absent: tc.absent})
		})
	}
}

func TestGetLogsServiceLogArgumentsNameOnlyServedRetry(t *testing.T) {
	args := json.RawMessage(`{"service_name":"example-checkout","body_filters":["payment declined"],"limit":20,"lookback_minutes":60}`)
	for _, serviceLogs := range []bool{true, false} {
		cfg := testToolRegistrationConfig()
		cfg.ToolFilter.Tools = toolsets.Set{"get_logs": {}}
		want := toolErrorExpectation{contains: []string{`unexpected additional properties ["body_filters" "service_name"]`, "no discovery call is needed first"}}
		if serviceLogs {
			cfg.ToolFilter.Tools["get_service_logs"] = struct{}{}
			want.contains = append(want.contains, "Retry now with get_service_logs and the same arguments.")
		} else {
			want.contains = append(want.contains, "Retry now with get_logs", "logjson_query", "ServiceName", "$contains")
			want.absent = []string{"Retry now with get_service_logs"}
		}
		session := connectTestSession(t, cfg, http.DefaultClient)
		result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_logs", Arguments: args})
		assertToolError(t, result, want)
	}
}

func TestGetLogsArgumentCheckLeavesOtherShapesToTheSchema(t *testing.T) {
	for _, args := range []string{
		`{"logjson_query":[{"type":"filter","query":{"$eq":["ServiceName","api"]}}],"lookback_minutes":5}`,
		`{"logjson_query":[],"foo":1}`,
		`[]`,
	} {
		got, err := checkGetLogsArguments(json.RawMessage(args), func(string) bool { return true })
		if err != nil || string(got) != args {
			t.Errorf("checkGetLogsArguments(%s) = %s, %v; want arguments unchanged", args, got, err)
		}
	}
}

func TestSecretArgumentsAreRefusedWithoutTheirValue(t *testing.T) {
	session := connectTestSession(t, testToolRegistrationConfig(), http.DefaultClient)
	for _, tc := range []struct{ tool, args, want string }{
		{"create_notification_channel", `{"name":"n","type":"pagerduty","destination":{"key":"Zq7Vt2Lm9Xc4"}}`, `/properties/destination: type: value has type "object", want "string"`},
		{"create_notification_channel", `{"name":"n","type":"generic_webhook","destination":"https://relay.example","webhook_headers":"X-Relay: Zq7Vt2Lm9Xc4"}`, `/properties/webhook_headers: type: value has type "string", want "object"`},
		{"create_notification_channel", `{"name":"n","type":"generic_webhook","destination":"https://relay.example","webhook_headers":{"X-Relay":["Zq7Vt2Lm9Xc4"]}}`, `type: value has type "array", want "string"`},
		{"update_loop", `{"loop_id":"loop-1","params":["notify.url","https://relay.example/Zq7Vt2Lm9Xc4"]}`, `/properties/params: type: value has type "array", want "object"`},
		{"update_loop", `{"loop_id":"loop-1","params":"body has type a\nurl: https://relay.example/Zq7Vt2Lm9Xc4"}`, `/properties/params: type: value has type "string", want "object"`},
		{"preview_loop", `{"graph":"{\"nodes\":[{\"params\":{\"url\":\"https://relay.example/Zq7Vt2Lm9Xc4\"}}]}"}`, `/properties/graph: type: value has type "string", want "object"`},
	} {
		result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(tc.args)})
		assertToolError(t, result, toolErrorExpectation{contains: []string{tc.want}, absent: []string{"Zq7Vt2Lm9Xc4"}})
	}
}

func TestGetTracesResponseModeExplainsNeutralRecoveryBeforeSchemaValidation(t *testing.T) {
	var upstreamCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	t.Cleanup(api.Close)

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	session := connectTestSession(t, cfg, api.Client())
	result := callRegisteredTool(t, session, &mcp.CallToolParams{
		Name: "get_traces",
		Arguments: json.RawMessage(`{
			"tracejson_query":[{"type":"filter","query":{"$eq":["ServiceName","synthetic-service"]}}],
			"lookback_minutes":15,
			"response_mode":"do-not-echo-this"
		}`),
	})

	assertToolError(t, result, toolErrorExpectation{
		contains: []string{
			"omit response_mode",
			"preserve the existing tracejson_query stages and time bounds",
			"matching span rows",
			"append an aggregate stage",
			"count or percentile",
		},
		absent: []string{"do-not-echo-this"},
	})
	if got := upstreamCalls.Load(); got != 0 {
		t.Errorf("upstream calls = %d, want 0", got)
	}
}

// The served schema's per-stage oneOf rejects a malformed stage with an error that
// names no stage, key or fix; the pipeline sanitizer's diagnostic must win.
func TestGetTracesMalformedStageGetsStageHintBeforeSchemaValidation(t *testing.T) {
	var upstreamCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	t.Cleanup(api.Close)

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	session := connectTestSession(t, cfg, api.Client())
	filter := `{"type":"filter","query":{"$eq":["ServiceName","checkout"]}}`
	for _, tc := range []struct {
		name  string
		stage string
		want  []string
	}{
		{
			name:  "window_aggregate with aggregates",
			stage: `{"type":"window_aggregate","aggregates":[{"function":{"$count":[]},"as":"n"}],"window":["5","minutes"]}`,
			want:  []string{"tracejson_query[1]", `window_aggregate accepts only {"type":"window_aggregate","function":{...},"as":"...","window":["N","minutes"]}`},
		},
		{
			name:  "window_aggregate without window",
			stage: `{"type":"window_aggregate","function":{"$count":[]},"as":"n"}`,
			want:  []string{"tracejson_query[1]", `window_aggregate requires "function", "as", and "window"`},
		},
		{
			name:  "aggregate entry with alias",
			stage: `{"type":"aggregate","aggregates":[{"function":{"$count":[]},"alias":"n"}]}`,
			want:  []string{"tracejson_query[1].aggregates[0]", `use "as" instead`},
		},
		{
			name:  "aggregate function as string",
			stage: `{"type":"aggregate","aggregates":[{"function":"count","as":"n"}]}`,
			want:  []string{"tracejson_query[1].aggregates[0]", `"function" must be an object`, `{"$count": []}`},
		},
		{
			name:  "unknown stage type",
			stage: `{"type":"sort","by":"Duration"}`,
			want:  []string{"tracejson_query[1]", `unknown trace pipeline stage type "sort"`},
		},
		{
			name:  "filter without query",
			stage: `{"type":"filter"}`,
			want:  []string{`tracejson_query[1] (type "filter")`, `"query"`, `requires "type", "query"`},
		},
		{
			name:  "aggregate entry without as",
			stage: `{"type":"aggregate","aggregates":[{"function":{"$count":[]}}]}`,
			want:  []string{`tracejson_query[1] (type "aggregate")`, "/properties/aggregates/items", `missing properties: ["as"]`},
		},
		{
			name:  "parse with unknown parser",
			stage: `{"type":"parse","parser":"xml"}`,
			want:  []string{`tracejson_query[1] (type "parse")`, "/parser", "xml"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{
				Name:      "get_traces",
				Arguments: json.RawMessage(`{"tracejson_query":[` + filter + `,` + tc.stage + `],"lookback_minutes":15}`),
			})
			assertToolError(t, result, toolErrorExpectation{contains: tc.want, absent: []string{"oneOf", "anonymous schema"}})
		})
	}
	if got := upstreamCalls.Load(); got != 0 {
		t.Errorf("upstream calls = %d, want 0", got)
	}
}

func TestDashboardWritesNameEveryWrongFieldBeforeSchemaValidation(t *testing.T) {
	session := newInMemoryClientSession(t)
	for tool, args := range map[string]string{
		"create_dashboard": `{"dashboard":{"name":"x","panels":[` + grafanaPanel + `]},"metadata":{"_category":"custom","_type":"metrics"}}`,
		"update_dashboard": `{"id":"dash-1","dashboard":{"name":"x","panels":[` + grafanaPanel + `]}}`,
	} {
		t.Run(tool, func(t *testing.T) {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			assertToolError(t, result, toolErrorExpectation{
				contains: []string{
					"dashboard.panels[0].gridPos: unknown panel field; use layout {x, y, w, h}",
					"dashboard.panels[0].title: unknown panel field; use name",
					"dashboard.panels[0].queries[0].legend: got string, want object {type, value}",
					"dashboard does not match the dashboard schema; nothing was written",
				},
				absent: []string{"validating /properties"},
			})
		})
	}
}

func TestDashboardWritesNameEveryConditionallyRequiredField(t *testing.T) {
	session := newInMemoryClientSession(t)
	logsPanel := `{"name":"a","layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"logs"},"queries":[]}`
	panels := `"panels":[` + logsPanel + "," + logsPanel + `]`
	for tool, args := range map[string]string{
		"create_dashboard": `{"dashboard":{"name":"x",` + panels + `}}`,
		"update_dashboard": `{"id":"dash-1","dashboard":{"name":"x",` + panels + `}}`,
	} {
		t.Run(tool, func(t *testing.T) {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			assertToolError(t, result, toolErrorExpectation{
				contains: []string{
					"dashboard.panels[0].visualization.logs_config: missing; want object {columns}",
					"dashboard.panels[1].visualization.logs_config: missing; want object {columns}",
				},
				absent: []string{"validating /properties"},
			})
		})
	}
}

func TestDashboardWritesNameEveryFractionalIntegerField(t *testing.T) {
	session := newInMemoryClientSession(t)
	logsPanel := `{"name":"a","layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"logs","logs_config":{"columns":["body"],"row_limit":1.5}},"queries":[]}`
	panels := `"panels":[` + logsPanel + "," + logsPanel + `]`
	for tool, args := range map[string]string{
		"create_dashboard": `{"dashboard":{"name":"x",` + panels + `}}`,
		"update_dashboard": `{"id":"dash-1","dashboard":{"name":"x",` + panels + `}}`,
	} {
		t.Run(tool, func(t *testing.T) {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			assertToolError(t, result, toolErrorExpectation{
				contains: []string{
					"dashboard.panels[0].visualization.logs_config.row_limit: got number, want integer",
					"dashboard.panels[1].visualization.logs_config.row_limit: got number, want integer",
				},
				absent: []string{"validating /properties"},
			})
		})
	}
}

func TestDashboardArgumentCheckLeavesOtherShapesAndToolsToTheSchema(t *testing.T) {
	session := newInMemoryClientSession(t)
	badDashboard := `{"name":"x","panels":[` + grafanaPanel + `]}`
	for tool, args := range map[string]string{
		"create_dashboard": `{"dashboard":"x","metadata":{"_category":"custom","_type":"metrics"}}`,
		"patch_dashboard":  `{"id":"dash-1","ops":[],"dashboard":` + badDashboard + `}`,
	} {
		t.Run(tool, func(t *testing.T) {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			assertToolError(t, result, toolErrorExpectation{absent: []string{"does not match the dashboard schema"}})
		})
	}
}

// A strict --http server refuses a tokenless call before reading its arguments.
func TestStrictModeRefusesTokenlessDashboardWritesBeforeArgumentChecks(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.HTTPMode = true
	cfg.UserTokenFallback = false
	ts, _ := newToolsetHTTPServerFor(t, cfg, "all")
	for tool, args := range map[string]string{
		"create_dashboard": `{"dashboard":{"name":"x","panels":[` + grafanaPanel + `]}}`,
		"update_dashboard": `{"id":"dash-1","dashboard":{"name":"x","panels":[` + grafanaPanel + `]}}`,
	} {
		call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
		for _, header := range []string{"", "dashboards"} {
			if _, body := postRPC(t, ts, header, "", call, nil); !strings.Contains(body, "user token required") || strings.Contains(body, "gridPos") {
				t.Errorf("%s (toolsets header %q): tokenless call was not refused for its token: %s", tool, header, body)
			}
		}
	}
}

func TestDashboardArgumentCheckRunsAfterIntegerCoercion(t *testing.T) {
	session := newInMemoryClientSession(t)
	args := `{"dashboard":{"name":"x","panels":[{"name":"p","version":"1","gridPos":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"stat"},"queries":[]}]}}`
	result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "create_dashboard", Arguments: json.RawMessage(args)})
	assertToolError(t, result, toolErrorExpectation{
		contains: []string{"dashboard.panels[0].gridPos: unknown panel field; use layout"},
		absent:   []string{"version"},
	})
}

func TestRegisteredDashboardWritesAcceptRoundTripDefaults(t *testing.T) {
	var reads, writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reads.Add(1)
		} else {
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dashboard":{"id":"dash-1","name":"Example","created_by":"user-7"}}`))
	}))
	t.Cleanup(api.Close)
	session := connectTestSession(t, writeToolTestConfig(api.URL), api.Client())

	panels := map[string]string{
		"null layout":      `[{"name":"Overview","layout":null,"visualization":{"type":"section"}}]`,
		"null panels":      `null`,
		"null queries":     `[{"name":"Overview","visualization":{"type":"section"},"queries":null}]`,
		"empty legend":     `[{"name":"Chart","layout":{"x":0,"y":0,"w":12,"h":6},"visualization":{"type":"stat"},"queries":[{"name":"A","type":"range","query_type":"promql","telemetry":"metrics","expr":"up","legend":{"type":"","value":""}}]}]`,
		"empty sort order": `[{"name":"Logs","layout":{"x":0,"y":0,"w":12,"h":6},"visualization":{"type":"logs","logs_config":{"columns":["body"],"sort_order":""}},"queries":[]}]`,
	}
	for name, panelJSON := range panels {
		for _, tool := range []string{"create_dashboard", "update_dashboard"} {
			t.Run(name+"/"+tool, func(t *testing.T) {
				args := `{"dashboard":{"name":"Example","panels":` + panelJSON + `}}`
				if tool == "update_dashboard" {
					args = `{"id":"dash-1","dashboard":{"name":"Example","panels":` + panelJSON + `}}`
				}
				readsBefore := reads.Load()
				writesBefore := writes.Load()
				result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
				if result.IsError {
					t.Fatalf("write rejected: %s", toolResultText(result))
				}
				if got := writes.Load(); got != writesBefore+1 {
					t.Fatalf("upstream writes = %d, want %d", got, writesBefore+1)
				}
				wantReads := readsBefore
				if tool == "update_dashboard" {
					wantReads += 2
					if text := toolResultText(result); !strings.Contains(text, `"created_by":"user-7"`) {
						t.Fatalf("update result did not use stored dashboard: %s", text)
					}
				}
				if got := reads.Load(); got != wantReads {
					t.Fatalf("upstream reads = %d, want %d", got, wantReads)
				}
			})
		}
	}
}

// The SDK decodes patch ops into float64 maps, so a pipeline array must become its
// string before that, or a large number in a filter is saved rounded.
func TestRegisteredPatchDashboardKeepsLargeNumbersInPipelineArrays(t *testing.T) {
	const stages = `[{"query":{"$and":[{"$gt":["attributes['id']",9007199254740993]}]},"type":"filter"}]`
	var stored atomic.Value
	stored.Store(`{"dashboard":{"id":"dash-1","name":"Example","panels":[{"id":"p1","name":"Old","version":1,"visualization":{"type":"stat"},"queries":[]}]},"metadata":{}}`)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read PUT body: %v", err)
			}
			stored.Store(string(body))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(stored.Load().(string)))
	}))
	t.Cleanup(api.Close)
	session := connectTestSession(t, writeToolTestConfig(api.URL), api.Client())

	for name, op := range map[string]string{
		"update_panel expr":   `{"op":"update_panel","panel_id":"p1","fields":{` + patchQueries("expr", stages) + `}}`,
		"update_panel stages": `{"op":"update_panel","panel_id":"p1","fields":{` + patchQueries("stages", stages) + `}}`,
		"add_panel expr":      `{"op":"add_panel","panel":{"id":"p2","name":"New","version":1,"layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"stat"},` + patchQueries("expr", stages) + `}}`,
		"add_panel stages":    `{"op":"add_panel","panel":{"id":"p3","name":"New","version":1,"layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"stat"},` + patchQueries("stages", stages) + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			args := `{"id":"dash-1","ops":[` + op + `]}`
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "patch_dashboard", Arguments: json.RawMessage(args)})
			if result.IsError {
				t.Fatalf("patch rejected: %s", toolResultText(result))
			}
			var sent struct {
				Dashboard struct {
					Panels []struct {
						Queries []struct {
							Expr any `json:"expr"`
						} `json:"queries"`
					} `json:"panels"`
				} `json:"dashboard"`
			}
			if err := json.Unmarshal([]byte(stored.Load().(string)), &sent); err != nil {
				t.Fatal(err)
			}
			last := sent.Dashboard.Panels[len(sent.Dashboard.Panels)-1]
			if len(last.Queries) != 1 || last.Queries[0].Expr != stages {
				t.Errorf("stored expr = %#v, want the string %s", last.Queries, stages)
			}
		})
	}
}

func TestRegisteredDashboardWritesRefusePromQLArrays(t *testing.T) {
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dashboard":{"id":"dash-1","name":"Example","panels":[]},"metadata":{}}`))
	}))
	t.Cleanup(api.Close)
	session := connectTestSession(t, writeToolTestConfig(api.URL), api.Client())

	const panel = `{"id":"p1","name":"Chart","version":1,"layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"stat"},"queries":[{"name":"A","type":"range","query_type":"promql","telemetry":"metrics","expr":["up"],"legend":{"type":"auto","value":""}}]}`
	for tool, args := range map[string]string{
		"create_dashboard": `{"dashboard":{"name":"Example","panels":[` + panel + `]}}`,
		"update_dashboard": `{"id":"dash-1","dashboard":{"name":"Example","panels":[` + panel + `]}}`,
		"patch_dashboard":  `{"id":"dash-1","ops":[{"op":"add_panel","panel":` + panel + `}]}`,
	} {
		t.Run(tool, func(t *testing.T) {
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			if !result.IsError || !strings.Contains(toolResultText(result), "got array, want string") {
				t.Errorf("isError = %v, text = %s", result.IsError, toolResultText(result))
			}
			if got := writes.Load(); got != 0 {
				t.Errorf("upstream writes = %d, want 0", got)
			}
		})
	}
}

func patchQueries(field, pipeline string) string {
	return `"queries":[{"name":"A","type":"range","query_type":"log_json","telemetry":"logs","legend":{"type":"auto","value":""},"` + field + `":` + pipeline + `}]`
}

func TestRegisteredDashboardWritesAcceptVariablesAsReturned(t *testing.T) {
	var writes atomic.Int32
	var sent atomic.Value
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read body: %v", err)
			}
			sent.Store(body)
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dashboard":{"id":"dash-1","name":"Example"}}`))
	}))
	t.Cleanup(api.Close)
	session := connectTestSession(t, writeToolTestConfig(api.URL), api.Client())

	const variable = `{"current_values":[],"display_name":"env","internal":false,"matches":["up"],"multiple":false,"source":"env","target":"env","type":"label","values":null}`
	const dashboard = `"dashboard":{"name":"Example","panels":[],"variables":[` + variable + `]}`
	for tool, args := range map[string]string{
		"create_dashboard": `{` + dashboard + `}`,
		"update_dashboard": `{"id":"dash-1",` + dashboard + `}`,
	} {
		t.Run(tool, func(t *testing.T) {
			before := writes.Load()
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			if result.IsError {
				t.Fatalf("write rejected: %s", toolResultText(result))
			}
			if got := writes.Load(); got != before+1 {
				t.Fatalf("upstream writes = %d, want %d", got, before+1)
			}
			var body struct {
				Dashboard struct {
					Variables []map[string]any `json:"variables"`
				} `json:"dashboard"`
			}
			if err := json.Unmarshal(sent.Load().([]byte), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Dashboard.Variables) != 1 {
				t.Fatalf("sent variables = %v", body.Dashboard.Variables)
			}
			for _, field := range []string{"internal", "values"} {
				if _, ok := body.Dashboard.Variables[0][field]; ok {
					t.Errorf("sent variable contains %q", field)
				}
			}
		})
	}
}

// Query-free panels ignore targets, so it is flagged only where queries are required.
func TestDashboardToolsFlagTargetsOnlyOnQueryBackedPanels(t *testing.T) {
	session := newInMemoryClientSession(t)
	layout := `"layout":{"x":0,"y":0,"w":6,"h":4}`
	panels := map[string]string{
		"section":    `{"name":"s",` + layout + `,"visualization":{"type":"section"},"targets":[]}`,
		"markdown":   `{"name":"m",` + layout + `,"visualization":{"type":"markdown"},"targets":[]}`,
		"csv":        `{"name":"c",` + layout + `,"visualization":{"type":"table"},"csv":{},"targets":[]}`,
		"timeseries": `{"name":"t",` + layout + `,"visualization":{"type":"timeseries"},"targets":[]}`,
	}
	calls := map[string]func(panel string) string{
		"create_dashboard": func(p string) string { return `{"dashboard":{"name":"x","panels":[` + p + `]}}` },
		"update_dashboard": func(p string) string { return `{"id":"dash-1","dashboard":{"name":"x","panels":[` + p + `]}}` },
		"patch_dashboard":  func(p string) string { return `{"id":"dash-1","ops":[{"op":"add_panel","panel":` + p + `}]}` },
		"validate_dashboard": func(p string) string {
			return `{"start_time_iso":"2026-01-01T00:00:00Z","end_time_iso":"2026-01-01T01:00:00Z","dashboard_definition":{"name":"x","panels":[` + p + `]}}`
		},
	}
	for kind, panel := range panels {
		for tool, args := range calls {
			t.Run(kind+"/"+tool, func(t *testing.T) {
				result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args(panel))})
				flagged := strings.Contains(toolResultText(result), "targets: unknown panel field; use queries")
				if want := kind == "timeseries"; flagged != want {
					t.Errorf("targets flagged = %v, want %v: %s", flagged, want, toolResultText(result))
				}
			})
		}
	}
}

// Shape checks follow the input schema's anyOf branches, including properties only a branch declares.
func TestDashboardToolsCheckPanelsAgainstEveryAnyOfBranch(t *testing.T) {
	session := newInMemoryClientSession(t)
	panel := func(fields string) string { return `{"name":"p","layout":{"x":0,"y":0,"w":6,"h":4},` + fields + `}` }
	cases := map[string]struct{ panel, want string }{
		"section":                   {panel(`"visualization":{"type":"section"}`), ""},
		"markdown":                  {panel(`"visualization":{"type":"markdown"}`), ""},
		"csv object":                {panel(`"visualization":{"type":"table"},"csv":{}`), ""},
		"csv null":                  {panel(`"visualization":{"type":"table"},"csv":null`), "csv: got null, want object"},
		"csv string":                {panel(`"visualization":{"type":"table"},"csv":"data.csv"`), "csv: got string, want object"},
		"csv array":                 {panel(`"visualization":{"type":"table"},"csv":[]`), "csv: got array, want object"},
		"timeseries targets":        {panel(`"visualization":{"type":"timeseries"},"targets":[]`), "targets: unknown panel field; use queries"},
		"no visualization, targets": {panel(`"targets":[]`), "targets: unknown panel field; use queries"},
	}
	calls := map[string]func(panel string) string{
		"create_dashboard": func(p string) string { return `{"dashboard":{"name":"x","panels":[` + p + `]}}` },
		"update_dashboard": func(p string) string { return `{"id":"dash-1","dashboard":{"name":"x","panels":[` + p + `]}}` },
		"patch_dashboard":  func(p string) string { return `{"id":"dash-1","ops":[{"op":"add_panel","panel":` + p + `}]}` },
		"validate_dashboard": func(p string) string {
			return `{"start_time_iso":"2026-01-01T00:00:00Z","end_time_iso":"2026-01-01T01:00:00Z","dashboard_definition":{"name":"x","panels":[` + p + `]}}`
		},
	}
	shapeProblem := regexp.MustCompile(`panels?(\[0\])?[.\w\[\]]*: (got |unknown |missing;|want one of)`)
	for name, c := range cases {
		for tool, args := range calls {
			t.Run(name+"/"+tool, func(t *testing.T) {
				text := toolResultText(callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args(c.panel))}))
				if c.want == "" && shapeProblem.MatchString(text) {
					t.Errorf("valid panel got a shape problem: %s", text)
				}
				if c.want != "" && !strings.Contains(text, c.want) {
					t.Errorf("missing %q: %s", c.want, text)
				}
			})
		}
	}
}

func TestDashboardWritesNameEveryMistypedAlternativeField(t *testing.T) {
	session := newInMemoryClientSession(t)
	panel := func(name, fields string) string {
		return `{"name":"` + name + `","layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"stat"},` + fields + `}`
	}
	query := `{"name":"A","type":"range","expr":"1","telemetry":"metrics","query_type":"promql","legend":{"type":"auto","value":""}}`
	for tool, prefix := range map[string]string{
		"create_dashboard": `{"dashboard":`,
		"update_dashboard": `{"id":"dash-1","dashboard":`,
	} {
		t.Run(tool+"/invalid csv", func(t *testing.T) {
			args := prefix + `{"name":"x","panels":[` + panel("a", `"csv":"bad"`) + "," + panel("b", `"csv":"bad"`) + `]}}`
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
			assertToolError(t, result, toolErrorExpectation{
				contains: []string{
					"dashboard.panels[0].csv: got string, want object",
					"dashboard.panels[1].csv: got string, want object",
				},
				absent: []string{"validating /properties"},
			})
		})
		for name, fields := range map[string]string{
			"valid csv":         `"csv":{"columns":{}}`,
			"queries satisfied": `"csv":"bad","queries":[` + query + `]`,
		} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				args := prefix + `{"name":"x","panels":[` + panel("a", fields) + `]}}`
				result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
				if text := toolResultText(result); strings.Contains(text, "does not match the dashboard schema") || strings.Contains(text, "validating /properties") {
					t.Errorf("valid alternative refused: %s", text)
				}
			})
		}
	}
}

func TestServiceSummaryAcceptsEveryServiceArgumentSpelling(t *testing.T) {
	for _, name := range []string{"service_name", "service", "servicename", "Service", "service-name", "serviceName"} {
		got, err := prepareServiceSummaryArguments(json.RawMessage(fmt.Sprintf(`{%q:"example-checkout","lookback_minutes":30}`, name)))
		if err != nil {
			t.Fatalf("%s was refused: %v", name, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(got, &fields); err != nil {
			t.Fatal(err)
		}
		if want := map[string]any{"service_name": "example-checkout", "lookback_minutes": 30.0}; !reflect.DeepEqual(fields, want) {
			t.Errorf("%s: arguments = %v, want %v", name, fields, want)
		}
	}
	for _, raw := range []string{`{"sort_by":"request_count"}`, `{"lookback":30}`, `[]`} {
		if got, err := prepareServiceSummaryArguments(json.RawMessage(raw)); err != nil || string(got) != raw {
			t.Errorf("%s changed to %s, %v", raw, got, err)
		}
	}
}

func TestServiceSummaryRefusesDifferentServiceArguments(t *testing.T) {
	_, err := prepareServiceSummaryArguments(json.RawMessage(`{"service":"example-checkout","service_name":"example-payments"}`))
	if err == nil {
		t.Fatal("conflicting service arguments were accepted")
	}
	for _, want := range []string{`service "example-checkout"`, `service_name "example-payments"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %q", want, err)
		}
	}
	got, err := prepareServiceSummaryArguments(json.RawMessage(`{"service":"example-checkout","service_name":"example-checkout"}`))
	if want := `{"service_name":"example-checkout"}`; err != nil || string(got) != want {
		t.Errorf("matching service arguments = %s, %v; want %s", got, err, want)
	}
}

func TestLogDiscoveryRejectsLogJSONQueryWithHint(t *testing.T) {
	session := newInMemoryClientSession(t)
	result := callRegisteredTool(t, session, &mcp.CallToolParams{
		Name:      "get_log_attributes_for_pipeline",
		Arguments: json.RawMessage(`{"logjson_query":[{"type":"filter","query":{"$eq":["ServiceName","example"]}}]}`),
	})
	assertToolError(t, result, toolErrorExpectation{
		contains: []string{`unexpected additional properties ["logjson_query"]`, "Use pipeline for the filter stages that scope attribute discovery."},
	})
}

func TestPromqlRangeQueryAcceptsStepSecondsAlias(t *testing.T) {
	got, err := preparePromqlRangeArguments(json.RawMessage(`{"query":"up","step_seconds":60}`))
	if err != nil {
		t.Fatalf("preparePromqlRangeArguments returned error: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["step"] != float64(60) {
		t.Fatalf("step = %v, want 60", fields["step"])
	}
	if _, ok := fields["step_seconds"]; ok {
		t.Fatalf("step_seconds was not removed: %v", fields)
	}

	gotSame, err := preparePromqlRangeArguments(json.RawMessage(`{"query":"up","step":60,"step_seconds":60}`))
	if err != nil {
		t.Fatalf("matching step and step_seconds failed: %v", err)
	}
	var sameFields map[string]any
	if err := json.Unmarshal(gotSame, &sameFields); err != nil {
		t.Fatal(err)
	}
	if sameFields["step"] != float64(60) {
		t.Fatalf("step = %v, want 60", sameFields["step"])
	}

	_, err = preparePromqlRangeArguments(json.RawMessage(`{"query":"up","step":30,"step_seconds":60}`))
	if err == nil || !strings.Contains(err.Error(), `conflicting arguments "step_seconds" and "step"`) {
		t.Fatalf("expected conflict error, got %v", err)
	}
}

func TestPromqlLabelsMetricHint(t *testing.T) {
	session := newInMemoryClientSession(t)
	result := callRegisteredTool(t, session, &mcp.CallToolParams{
		Name:      "prometheus_labels",
		Arguments: json.RawMessage(`{"metric":"secret_metric_name"}`),
	})
	assertToolError(t, result, toolErrorExpectation{
		contains: []string{`unexpected additional properties ["metric"]`, "Use match_query with a PromQL selector instead"},
		absent:   []string{"secret_metric_name"},
	})
}
