package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newInMemoryClientSession builds the full last9 MCP server (all tools
// registered) and connects an in-memory client to it, so tool calls exercise
// the SDK's real pre-handler schema-validation path.
func newInMemoryClientSession(t *testing.T) *mcp.ClientSession {
	t.Helper()

	cfg := testToolRegistrationConfig()
	server, err := last9mcp.NewServerWithOptions("last9-mcp-test", "test", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatalf("NewServerWithOptions error = %v", err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })

	if _, err := registerAllTools(server, cfg); err != nil {
		t.Fatalf("registerAllTools error = %v", err)
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	ctx := context.Background()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect error = %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect error = %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	return session
}

// TestSchemaValidationSurfacesAsToolError is the ENG-1319 regression guard:
// per MCP spec (SEP-1303), input-validation failures must reach the model as a
// CallToolResult{IsError:true} — NOT as a JSON-RPC -32602 protocol error the
// client swallows. CallTool must therefore return (result, nil) with
// result.IsError == true, never (nil, err).
func TestSchemaValidationSurfacesAsToolError(t *testing.T) {
	session := newInMemoryClientSession(t)
	ctx := context.Background()

	cases := []struct {
		name      string
		tool      string
		arguments map[string]any
		wantText  string // substring the surfaced error content should contain
	}{
		{name: "pattern body correction", tool: "get_log_patterns", arguments: map[string]any{"service_name": "example", "body": "timeout"}, wantText: `Use body_filters with an array of message substrings, for example ["timeout"]`},
		{name: "pattern service correction", tool: "get_log_patterns", arguments: map[string]any{"service": "example"}, wantText: "Use service_name"},
		{name: "pattern service case correction", tool: "get_log_patterns", arguments: map[string]any{"Service": "example"}, wantText: `Unknown argument "Service". Use service_name`},
		{name: "pattern redundant service alias", tool: "get_log_patterns", arguments: map[string]any{"service": "example", "service_name": "example"}, wantText: `Unknown argument "service". service_name is already set; remove service.`},
		{name: "pattern redundant body alias", tool: "get_log_patterns", arguments: map[string]any{"service_name": "example", "body": "timeout", "body_filters": []string{"timeout"}}, wantText: `Unknown argument "body". body_filters is already set; remove body.`},
		{name: "all pattern corrections", tool: "get_log_patterns", arguments: map[string]any{"service": "example", "body": "timeout", "other": 1}, wantText: `Use body_filters with an array of message substrings, for example ["timeout"]. Unknown argument "other". Unknown argument "service". Use service_name`},
		{
			name:      "service summary single-service route",
			tool:      "get_service_summary",
			arguments: map[string]any{"service_name": "example-service", "lookback_minutes": 5},
			wantText:  "call get_service_performance_details with service_name",
		},
		{
			name:      "alert group query names supported filters",
			tool:      "get_alert_groups",
			arguments: map[string]any{"query": "example-group"},
			wantText:  `validating "arguments": validating root: unexpected additional properties ["query"]. To search by group name, pass alert_group_name. For team or tier, use team or tier.`,
		},
		{
			name:      "label values label name",
			tool:      "prometheus_label_values",
			arguments: map[string]any{"label_name": "job", "match_query": "up"},
			wantText:  "unexpected additional properties [\"label_name\"]. Use label for the label name.",
		},
		{
			name:      "label values selector",
			tool:      "prometheus_label_values",
			arguments: map[string]any{"label": "job", "matches": []string{"up"}},
			wantText:  "unexpected additional properties [\"matches\"]. Use match_query for a single PromQL selector string.",
		},
		{
			name:      "label values both keys",
			tool:      "prometheus_label_values",
			arguments: map[string]any{"label_name": "job", "matches": "up"},
			wantText:  "Use label for the label name. Use match_query for a single PromQL selector string.",
		},
		{
			name:      "label values hints preserve other unknown keys",
			tool:      "prometheus_label_values",
			arguments: map[string]any{"label_name": "job", "matches": "up", "foo": true},
			wantText:  `unexpected additional properties ["foo" "label_name" "matches"]`,
		},
		{
			name:      "service trace span name correction",
			tool:      "get_service_traces",
			arguments: map[string]any{"service_name": "example", "span_name": "example-operation"},
			wantText:  `get_traces with tracejson_query=[{"type":"filter","query":{"$and":[{"$eq":["ServiceName","<service_name>"]},{"$eq":["SpanName","<span_name>"]}]}}]`,
		},
		{
			name:      "service environment filter correction",
			tool:      "get_service_environments",
			arguments: map[string]any{"service": "example"},
			wantText:  "Use service_name to filter environments by service",
		},
		{
			name:      "suggestion service name recovery",
			tool:      "did_you_mean",
			arguments: map[string]any{"service_name": "example"},
			wantText:  `To look up a service name, pass it as query with type "service". To find a log attribute within a service, pass the attribute as query with type "log_attribute" and the service name as service.`,
		},
		{
			name:      "trace discovery pipeline correction",
			tool:      "get_trace_attributes_for_pipeline",
			arguments: map[string]any{"tracejson_query": []any{}},
			wantText:  "Use pipeline for the filter stages that scope attribute discovery.",
		},
		{
			name:      "trace discovery reports every unknown parameter",
			tool:      "get_trace_attributes_for_pipeline",
			arguments: map[string]any{"tracejson_query": []any{}, "unknown": true},
			wantText:  `["tracejson_query","unknown"]`,
		},
		{
			name:      "unknown parameter name",
			tool:      "prometheus_labels",
			arguments: map[string]any{"selector": "up"},
			wantText:  "selector",
		},
		{
			name:      "alert history start time correction",
			tool:      "get_alert_rule_state",
			arguments: map[string]any{"start_time_iso": "2024-01-01T00:00:00Z", "end_time": "2024-01-01T00:01:00Z", "step": 60},
			wantText:  "Use start_time for the beginning of the alert-history window. You can pass the same RFC3339 timestamp.",
		},
		{
			name:      "KPI group name recovery",
			tool:      "get_entity_kpis",
			arguments: map[string]any{"entity_name": "example"},
			wantText:  "Call get_alert_groups with alert_group_name, select the intended group, then pass its id as entity_id to get_entity_kpis.",
		},
		{
			name:      "wrong value type",
			tool:      "prometheus_instant_query",
			arguments: map[string]any{"query": 123},
			wantText:  "query",
		},
		{
			name:      "metric name correction",
			tool:      "get_metric_status",
			arguments: map[string]any{"metric_name": "up", "window_minutes": 5},
			wantText:  "Use metric for the metric name or PromQL selector",
		},
		{
			name:      "get_logs service-log arguments retry as get_service_logs",
			tool:      "get_logs",
			arguments: map[string]any{"service_name": "example-checkout", "body_filters": []string{"payment declined"}, "limit": 20, "lookback_minutes": 60},
			wantText:  `validating "arguments": validating root: unexpected additional properties ["body_filters" "service_name"]. These are get_service_logs arguments. Retry now with get_service_logs and the same arguments. This rejection checked argument names only, not the service, so no discovery call is needed first.`,
		},
		{
			name:      "get_logs service-log arguments keep other unknown keys",
			tool:      "get_logs",
			arguments: map[string]any{"service_name": "example-checkout", "foo": 1},
			wantText:  `unexpected additional properties ["foo" "service_name"]. These are get_service_logs arguments. Retry now with get_service_logs and only the arguments it accepts.`,
		},
		{
			name:      "get_logs response_mode unknown value",
			tool:      "get_logs",
			arguments: map[string]any{"logjson_query": []any{map[string]any{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}}}, "response_mode": "bogus"},
			wantText:  "response_mode",
		},
		{
			name:      "get_logs response_mode wrong case",
			tool:      "get_logs",
			arguments: map[string]any{"logjson_query": []any{map[string]any{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}}}, "response_mode": "RAW"},
			wantText:  "response_mode",
		},
		{
			name:      "get_logs response_mode wrong type",
			tool:      "get_logs",
			arguments: map[string]any{"logjson_query": []any{map[string]any{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}}}, "response_mode": 123},
			wantText:  "response_mode",
		},
		{
			name:      "get_service_logs response_mode unknown value",
			tool:      "get_service_logs",
			arguments: map[string]any{"service_name": "api", "response_mode": "bogus"},
			wantText:  "response_mode",
		},
		{
			name:      "get_service_logs response_mode wrong type",
			tool:      "get_service_logs",
			arguments: map[string]any{"service_name": "api", "response_mode": 123},
			wantText:  "response_mode",
		},
	}

	// Each call fails a required-argument check in the handler, so reaching
	// that error proves response_mode was accepted, without any upstream call.
	for _, accepted := range []struct {
		tool, arg string
		empty     any
		wantText  string
	}{
		{"get_logs", "logjson_query", []any{}, "logjson_query parameter is required"},
		{"get_service_logs", "service_name", "", "service_name is required"},
	} {
		for _, mode := range []any{nil, ""} {
			t.Run(fmt.Sprintf("%s response_mode %#v means default", accepted.tool, mode), func(t *testing.T) {
				res, err := session.CallTool(ctx, &mcp.CallToolParams{
					Name:      accepted.tool,
					Arguments: map[string]any{accepted.arg: accepted.empty, "response_mode": mode},
				})
				if err != nil {
					t.Fatalf("CallTool: %v", err)
				}
				var sb strings.Builder
				for _, c := range res.Content {
					if tc, ok := c.(*mcp.TextContent); ok {
						sb.WriteString(tc.Text)
					}
				}
				if got := sb.String(); !strings.Contains(got, accepted.wantText) {
					t.Fatalf("want the handler's %s error, got a response_mode rejection: %s", accepted.arg, got)
				}
			})
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      tc.tool,
				Arguments: tc.arguments,
			})
			if err != nil {
				t.Fatalf("CallTool returned a protocol error (wrong channel — model can't see it): %v", err)
			}
			if res == nil {
				t.Fatalf("CallTool returned nil result")
			}
			if !res.IsError {
				t.Fatalf("want IsError=true (model-visible validation error), got IsError=false; content=%+v", res.Content)
			}

			var sb strings.Builder
			for _, c := range res.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					sb.WriteString(tc.Text)
				}
			}
			if got := sb.String(); !strings.Contains(got, tc.wantText) {
				t.Fatalf("surfaced error content missing %q: %s", tc.wantText, got)
			}
		})
	}
}
