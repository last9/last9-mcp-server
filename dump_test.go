package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/toolsets"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestServedQueryToolSchemas(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		valid          map[string]any
		invalid        []map[string]any
		requiredFields []string
	}{
		"get_logs": {valid: map[string]any{"logjson_query": []any{map[string]any{"type": "filter", "query": map[string]any{"$and": []any{map[string]any{"$eq": []any{"ServiceName", "api"}}}}}}}, invalid: []map[string]any{
			{"logjson_query": []any{}, "unexpected": true}, {},
		}, requiredFields: []string{"logjson_query"}},
		"get_service_logs": {valid: map[string]any{"service_name": "api", "attribute_filters": []any{map[string]any{"field": "attributes['id']", "value": "1"}}}, invalid: []map[string]any{
			{"service_name": "api", "attribute_filters": []any{map[string]any{"field": "id", "value": "1", "unexpected": true}}},
			{}, {"service_name": 1},
			{"service_name": "api", "attribute_filters": []any{map[string]any{"field": "id"}}},
		}, requiredFields: []string{"service_name"}},
		"get_service_traces": {valid: map[string]any{"trace_id": "0123456789abcdef0123456789abcdef"}, invalid: []map[string]any{
			{"service_name": "api", "unexpected": true}, {"trace_id": 1},
		}},
		"prometheus_range_query": {valid: map[string]any{"query": "up", "lookback_minutes": 5.5, "step": 120}, invalid: []map[string]any{
			{"query": "up", "step": 1.5}, {"query": "up", "unexpected": true}, {}, {"query": 1},
		}, requiredFields: []string{"query"}},
		"prometheus_instant_query": {valid: map[string]any{"query": "up", "lookback_minutes": 5.5}, invalid: []map[string]any{
			{"promql": "up"}, {}, {"query": 1},
		}, requiredFields: []string{"query"}},
		"get_metric_status": {valid: map[string]any{"metric": "up", "window_minutes": 60}, invalid: []map[string]any{
			{"metric": "up", "unexpected": true}, {}, {"metric": 1},
		}, requiredFields: []string{"metric", "window_minutes"}},
		"update_loop": {valid: map[string]any{"loop_id": "loop-1", "params": map[string]any{"cron": "0 9 * * 1", "url": "https://hooks.example.test/x", "notify.URL": "https://hooks.example.test/y", "config.headers": "X-Relay: k"}}, invalid: []map[string]any{
			{"loop_id": "loop-1", "unexpected": true},
		}, requiredFields: []string{"loop_id"}},
	}
	for _, tool := range out.Tools {
		test, ok := tests[tool.Name]
		if !ok {
			continue
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s schema: %v", tool.Name, err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatalf("%s resolve: %v", tool.Name, err)
		}
		if err := resolved.Validate(test.valid); err != nil {
			t.Errorf("%s rejected valid input: %v", tool.Name, err)
		}
		for _, invalid := range test.invalid {
			if err := resolved.Validate(invalid); err == nil {
				t.Errorf("%s accepted invalid input %#v", tool.Name, invalid)
			}
		}
		for _, required := range test.requiredFields {
			missing := make(map[string]any, len(test.valid))
			for key, value := range test.valid {
				if key != required {
					missing[key] = value
				}
			}
			if err := resolved.Validate(missing); err == nil {
				t.Errorf("%s accepted input missing required field %q", tool.Name, required)
			}
		}
		delete(tests, tool.Name)
	}
	if len(tests) != 0 {
		t.Fatalf("tools missing from served schema: %v", tests)
	}
}

func TestAttributeToolSchemasDocumentRehydrationIDForm(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	wantTools := map[string]bool{
		"get_log_attributes":              false,
		"get_log_attributes_for_pipeline": false,
	}
	for _, tool := range out.Tools {
		if _, ok := wantTools[tool.Name]; !ok {
			continue
		}
		wantTools[tool.Name] = true
		for source, text := range map[string]string{
			"description":              tool.Description,
			"index schema description": tool.InputSchema.Properties["index"].Description,
		} {
			for _, want := range []string{"physical:<id>", "rehydration:<id>"} {
				if !strings.Contains(text, want) {
					t.Errorf("%s %s missing %q: %q", tool.Name, source, want, text)
				}
			}
		}
	}
	for name, found := range wantTools {
		if !found {
			t.Errorf("served tools missing %s", name)
		}
	}
}

func TestGetDatabasesDescriptionFollowUpContract(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	tools := map[string]struct {
		description string
		properties  map[string]any
	}{}
	for _, tool := range out.Tools {
		tools[tool.Name] = struct {
			description string
			properties  map[string]any
		}{tool.Description, tool.InputSchema.Properties}
	}

	for tool, fields := range map[string]map[string]bool{
		"get_database_slow_queries": {
			"id": false, "database_id": false, "db_system": true, "env": true, "host": true,
			"lookback_minutes": true, "start_time_iso": true, "end_time_iso": true,
		},
		"get_database_server_metrics": {
			"id": false, "database_id": false, "db_system": true, "env": false, "host": false,
			"lookback_minutes": true, "start_time_iso": true, "end_time_iso": true,
		},
	} {
		properties := tools[tool].properties
		for field, want := range fields {
			_, got := properties[field]
			if got != want {
				t.Errorf("%s schema field %q present = %t, want %t", tool, field, got, want)
			}
		}
	}

	description := tools["get_databases"].description
	for _, want := range []string{
		"The `id` can repeat across environments",
		"Follow-up tools do not accept `id` or `database_id`",
		"Omit the discovery row's `host`",
		"`get_database_server_metrics` scopes instances only by `db_system`",
		"`lookback_minutes`, `start_time_iso`, or `end_time_iso`",
		"When `resolved_labels` is present",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("get_databases description missing %q", want)
		}
	}
	if strings.HasSuffix(description, "\n") {
		t.Error("get_databases description gained a trailing newline")
	}
}

func TestDumpTools(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}

	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema any    `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}

	// All registered tools must be covered — the whole point of dump-tools.
	// A loose floor would let a regression silently drop tools. Tighten this
	// when the committed snapshot + CI equality gate supersedes it.
	if len(out.Tools) < 45 {
		t.Fatalf("expected at least 45 tools, got %d", len(out.Tools))
	}
	if !sort.SliceIsSorted(out.Tools, func(i, j int) bool { return out.Tools[i].Name < out.Tools[j].Name }) {
		t.Fatal("tools are not sorted by name (output must be deterministic for snapshot diffing)")
	}

	byName := make(map[string]int)
	for i, tool := range out.Tools {
		if _, exists := byName[tool.Name]; exists {
			t.Fatalf("duplicate tool name %q in dump", tool.Name)
		}
		byName[tool.Name] = i
	}
	for _, name := range []string{"get_traces", "get_service_summary", "prometheus_label_values", "get_logs", "get_alert_groups", "validate_alert_expression", "mute_alert_group", "acknowledge_alert", "reassign_alert", "create_notification_channel", "attach_notification_channel", "detach_notification_channel", "delete_notification_channel", "get_entity_kpis"} {
		i, ok := byName[name]
		if !ok {
			t.Fatalf("tool %q missing from dump", name)
		}
		if strings.TrimSpace(out.Tools[i].Description) == "" {
			t.Fatalf("tool %q has empty description", name)
		}
		if out.Tools[i].InputSchema == nil {
			t.Fatalf("tool %q has no inputSchema", name)
		}
	}
	labelValuesDesc := out.Tools[byName["prometheus_label_values"]].Description
	if !strings.Contains(labelValuesDesc, "5760") {
		t.Fatal("prometheus_label_values description must document a wide lookback (5760) for daily/sparse metrics")
	}
	if !strings.Contains(strings.ToLower(labelValuesDesc), "sparse") && !strings.Contains(strings.ToLower(labelValuesDesc), "daily") {
		t.Fatal("prometheus_label_values description must warn that daily/sparse metrics need a widened lookback")
	}
	for _, tool := range out.Tools {
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		schemaBytes, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal %s inputSchema: %v", tool.Name, err)
		}
		if err := json.Unmarshal(schemaBytes, &schema); err != nil {
			t.Fatalf("unmarshal %s inputSchema: %v", tool.Name, err)
		}
		// These tools share resolveLabelWindow: explicit 60 retries like an omitted value.
		switch tool.Name {
		case "prometheus_labels", "prometheus_label_values", "get_log_services":
			if lookback := schema.Properties["lookback_minutes"].Description; !strings.Contains(lookback, "At 60") || !strings.Contains(lookback, "5760 (4 days)") {
				t.Fatalf("%s lookback_minutes must document the 4-day retry at 60: %q", tool.Name, lookback)
			}
		}
		for name, property := range schema.Properties {
			if strings.TrimSpace(property.Description) == "" {
				t.Fatalf("%s schema property %q is missing a description", tool.Name, name)
			}
		}
		for _, name := range schema.Required {
			property, ok := schema.Properties[name]
			if !ok {
				t.Fatalf("%s required schema property %q is missing", tool.Name, name)
			}
			if !strings.HasPrefix(property.Description, "(Required)") {
				t.Fatalf("%s required schema property %q description must start with (Required): %q", tool.Name, name, property.Description)
			}
		}
	}

	summary := out.Tools[byName["get_service_summary"]]
	if strings.Contains(summary.Description, "ErrorRate") {
		t.Fatal("get_service_summary description still mentions ErrorRate")
	}
	if !strings.Contains(summary.Description, "last9://reference/tool_recipes") {
		t.Fatal("get_service_summary must point at deferred interpretation recipes")
	}
	if !strings.Contains(summary.Description, "http_5xx_count") {
		t.Fatal("get_service_summary description missing http_5xx_count language map")
	}
	summarySchema, err := json.Marshal(summary.InputSchema)
	if err != nil {
		t.Fatalf("marshal get_service_summary inputSchema: %v", err)
	}
	var summaryProps struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(summarySchema, &summaryProps); err != nil {
		t.Fatalf("unmarshal get_service_summary inputSchema: %v", err)
	}
	for _, name := range []string{"sort_by", "limit"} {
		if _, ok := summaryProps.Properties[name]; !ok {
			t.Fatalf("get_service_summary schema missing %q", name)
		}
	}
	sortBy, _ := summaryProps.Properties["sort_by"].(map[string]any)
	enum, _ := sortBy["enum"].([]any)
	wantKeys := []string{"request_count", "throughput_rpm", "http_4xx_count", "http_5xx_count", "grpc_error_count"}
	if len(enum) != len(wantKeys) {
		t.Fatalf("sort_by enum = %#v, want %v", enum, wantKeys)
	}
	for i, want := range wantKeys {
		got, _ := enum[i].(string)
		if got != want {
			t.Fatalf("sort_by enum[%d] = %q, want %q (full=%#v)", i, got, want, enum)
		}
	}
	limitProp, _ := summaryProps.Properties["limit"].(map[string]any)
	if _, ok := limitProp["minimum"]; ok {
		t.Fatalf("limit must not set schema minimum (handler defaults 0); got %#v", limitProp["minimum"])
	}
	if _, ok := limitProp["maximum"]; ok {
		t.Fatalf("limit must not set schema maximum (handler clamps); got %#v", limitProp["maximum"])
	}

	// Org attribute catalogs must never appear as {{labels}} placeholders.
	if strings.Contains(out.Tools[byName["get_logs"]].Description, "{{labels}}") {
		t.Fatal("get_logs description still contains unsubstituted {{labels}} placeholder")
	}
	// Size budgets live in tool_metadata_test.go.
	for _, whale := range []string{"get_logs", "get_traces", "get_service_logs"} {
		if !strings.Contains(out.Tools[byName[whale]].Description, "last9://reference/") {
			t.Fatalf("%s description missing resource URI pointer", whale)
		}
	}
	if !strings.Contains(out.Tools[byName["prometheus_range_query"]].Description, "last9://reference/metrics") {
		t.Fatal("prometheus_range_query description missing metrics resource URI pointer")
	}

	logsDesc := out.Tools[byName["get_logs"]].Description
	if !strings.Contains(logsDesc, `[{"type":"filter","query":{"$and":[{"$eq":["SeverityText","ERROR"]}]}}]`) {
		t.Fatal("get_logs served description missing canonical JSON stage-array example")
	}
	if strings.Contains(logsDesc, "window_minutes") {
		t.Fatal("get_logs description must not teach window_minutes; window_aggregate uses function/as/window")
	}
	for _, needle := range []string{`"function"`, `"as"`, `"window"`} {
		if !strings.Contains(logsDesc, needle) {
			t.Fatalf("get_logs description missing last9/api window_aggregate key %s", needle)
		}
	}

	tracesDesc := out.Tools[byName["get_traces"]].Description
	if !strings.Contains(tracesDesc, `[{"type":"filter","query":{"$and":[{"$eq":["StatusCode","STATUS_CODE_ERROR"]}]}}]`) {
		t.Fatal("get_traces served description missing canonical JSON stage-array example")
	}
	if strings.Contains(tracesDesc, "window_minutes") {
		t.Fatal("get_traces description must not teach window_minutes; window_aggregate uses function/as/window")
	}
	for _, needle := range []string{`"function"`, `"as"`, `"window"`} {
		if !strings.Contains(tracesDesc, needle) {
			t.Fatalf("get_traces description missing last9/api window_aggregate key %s", needle)
		}
	}
	for name, desc := range map[string]string{"get_logs": logsDesc, "get_traces": tracesDesc} {
		const aggregateExample = `{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}]}`
		if !strings.Contains(desc, aggregateExample) {
			t.Fatalf("%s served description missing canonical aggregate example", name)
		}
		var decoded any
		if err := json.Unmarshal([]byte(aggregateExample), &decoded); err != nil {
			t.Fatalf("%s canonical aggregate example is not valid JSON: %v", name, err)
		}
	}
	if strings.Contains(tracesDesc, "default **5**") {
		t.Fatal("get_traces lookback default must match GetTracesArgs (60), not 5")
	}
	if !strings.Contains(tracesDesc, "default **60**") {
		t.Fatal("get_traces description missing lookback default 60")
	}
	if !strings.Contains(tracesDesc, "Trace ID substring → `$contains` on `TraceId`") {
		t.Fatal("get_traces description must distinguish trace ID substring searches from regex patterns")
	}
	for _, name := range []string{"get_log_attributes_for_pipeline", "get_trace_attributes_for_pipeline", "get_trace_attribute_values"} {
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		schemaBytes, err := json.Marshal(out.Tools[byName[name]].InputSchema)
		if err != nil {
			t.Fatalf("marshal %s inputSchema: %v", name, err)
		}
		if err := json.Unmarshal(schemaBytes, &schema); err != nil {
			t.Fatalf("unmarshal %s inputSchema: %v", name, err)
		}
		if !strings.Contains(schema.Properties["pipeline"].Description, `"$and"`) {
			t.Fatalf("%s pipeline schema must show the canonical $and filter shape", name)
		}
	}

	svcLogsDesc := out.Tools[byName["get_service_logs"]].Description
	if strings.Contains(svcLogsDesc, "Prefer `get_logs` instead when") {
		t.Fatal("get_service_logs must not tell agents to prefer get_logs for HTTP status")
	}
	if strings.Contains(strings.ToLower(svcLogsDesc), "use `get_logs` + discovered status") {
		t.Fatal("get_service_logs must not send HTTP-status search to get_logs")
	}
	if !strings.Contains(svcLogsDesc, "http_status") {
		t.Fatal("get_service_logs description must document HTTP status filters")
	}
	if !strings.Contains(svcLogsDesc, "attributes['rpc.grpc.status_code']") {
		t.Fatal("get_service_logs description must document the canonical gRPC status attribute")
	}

	excIdx, ok := byName["get_exceptions"]
	if !ok {
		t.Fatal("tool \"get_exceptions\" missing from dump")
	}
	excDesc := out.Tools[excIdx].Description
	if !strings.Contains(excDesc, "get_service_logs") || !strings.Contains(excDesc, "http_status") {
		t.Fatal("get_exceptions must route HTTP-status log search to get_service_logs")
	}
	if strings.Contains(excDesc, "write a `get_logs` pipeline") && !strings.Contains(excDesc, "Do not write a `get_logs` pipeline") {
		t.Fatal("get_exceptions must not send HTTP-status log search to get_logs")
	}
	if !strings.Contains(excDesc, "aggregate server-side exception heat") {
		t.Fatal("get_exceptions must describe its aggregate heat semantics")
	}
	if !strings.Contains(excDesc, "not verified samples") {
		t.Fatal("get_exceptions must prevent exact-trace inference")
	}
	for _, phrase := range []string{
		"hashing `exception_type:service_name:span_name`, identical to the fingerprint Discover Exceptions shows",
		"stays stable across deploys",
		"plus `-<env>` only when `env` is not given",
		"summed from trace-derived exception counters",
		"first and last query step inside the window",
		"Base steps round up to whole minutes",
		"tail bucket is evaluated at the window end",
	} {
		if !strings.Contains(excDesc, phrase) {
			t.Fatalf("get_exceptions must document its row identity and time semantics: missing %q", phrase)
		}
	}

	if !strings.Contains(logsDesc, "get_service_logs") {
		t.Fatal("get_logs whale must name get_service_logs as the structured HTTP-status alternative")
	}

	perfIdx, ok := byName["get_service_performance_details"]
	if !ok {
		t.Fatal("tool \"get_service_performance_details\" missing from dump")
	}
	perfDesc := out.Tools[perfIdx].Description
	if strings.Contains(perfDesc, "get_service_operation_details") {
		t.Fatal("get_service_performance_details names nonexistent get_service_operation_details")
	}
	if !strings.Contains(perfDesc, "get_service_operations_summary") {
		t.Fatal("get_service_performance_details must point at get_service_operations_summary")
	}

	deviationsIndex, ok := byName["get_apm_service_deviations"]
	if !ok {
		t.Fatal("tool \"get_apm_service_deviations\" missing from dump")
	}
	deviations := out.Tools[deviationsIndex]
	if strings.TrimSpace(deviations.Description) == "" {
		t.Fatal("get_apm_service_deviations has an empty description")
	}
	servedSchema, err := json.Marshal(deviations.InputSchema)
	if err != nil {
		t.Fatalf("marshal get_apm_service_deviations inputSchema: %v", err)
	}
	var served map[string]interface{}
	if err := json.Unmarshal(servedSchema, &served); err != nil {
		t.Fatalf("unmarshal served get_apm_service_deviations inputSchema: %v", err)
	}
	wantBytes, err := json.Marshal(apm.GetAPMServiceDeviationsInputSchema())
	if err != nil {
		t.Fatalf("marshal canonical get_apm_service_deviations inputSchema: %v", err)
	}
	var want map[string]interface{}
	if err := json.Unmarshal(wantBytes, &want); err != nil {
		t.Fatalf("unmarshal canonical get_apm_service_deviations inputSchema: %v", err)
	}
	if !reflect.DeepEqual(served, want) {
		t.Fatalf("served get_apm_service_deviations schema differs from canonical schema\nserved: %#v\nwant: %#v", served, want)
	}
	if served["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", served["additionalProperties"])
	}
	if _, exists := served["required"]; exists {
		t.Fatal("served schema must not have a top-level required list")
	}
	properties := served["properties"].(map[string]interface{})
	if len(properties) != 10 {
		t.Fatalf("served schema has %d properties, want 10", len(properties))
	}
	for name, value := range properties {
		property := value.(map[string]interface{})
		if description, _ := property["description"].(string); strings.TrimSpace(description) == "" {
			t.Errorf("served property %q has an empty description", name)
		}
	}
	for _, name := range []string{"start_time_iso", "end_time_iso", "baseline_start_time_iso", "baseline_end_time_iso"} {
		if properties[name].(map[string]interface{})["format"] != "date-time" {
			t.Errorf("served property %q is missing date-time format", name)
		}
	}
	for _, name := range []string{"max_services", "max_operations"} {
		property := properties[name].(map[string]interface{})
		if property["minimum"] != float64(1) || property["maximum"] != float64(10) || property["default"] != float64(10) {
			t.Errorf("served property %q has incorrect bounds/default: %#v", name, property)
		}
	}
	if properties["lookback_minutes"].(map[string]interface{})["minimum"] != float64(1) {
		t.Error("served lookback_minutes minimum must be 1")
	}
	wantDependent := map[string]interface{}{
		"start_time_iso":          []interface{}{"end_time_iso"},
		"end_time_iso":            []interface{}{"start_time_iso"},
		"baseline_start_time_iso": []interface{}{"baseline_end_time_iso"},
		"baseline_end_time_iso":   []interface{}{"baseline_start_time_iso"},
	}
	if !reflect.DeepEqual(served["dependentRequired"], wantDependent) {
		t.Fatalf("served dependentRequired = %#v, want %#v", served["dependentRequired"], wantDependent)
	}
	if _, exists := served["allOf"]; exists {
		t.Fatal("served schema must omit provider-incompatible allOf")
	}
}

func TestDeleteDashboardSnapshotDescriptionExplainsDiscoveryInput(t *testing.T) {
	description := servedDescriptions(t, "")["delete_dashboard_snapshot"]
	if !strings.Contains(description, "dashboard_id") {
		t.Fatal("delete_dashboard_snapshot description must say list_dashboard_snapshots requires dashboard_id")
	}
}

func TestDumpToolsCodeModeDirectTools(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpToolsWithCodeMode(
		&buf,
		toolsets.Filter{},
		codeModeOptions{enabled: true, directTools: toolsets.Set{"list_datasources": {}}},
	); err != nil {
		t.Fatalf("dumpToolsWithCodeMode failed: %v", err)
	}

	var out struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	served := make(map[string]bool, len(out.Tools))
	for _, tool := range out.Tools {
		served[tool.Name] = true
	}
	for _, want := range []string{"execute_code", "list_datasources", "search_tools"} {
		if !served[want] {
			t.Errorf("code-mode dump missing %q", want)
		}
	}
}

func TestDumpToolsCodeModeOmitsDirectNoteWhenConfiguredToolIsFiltered(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpToolsWithCodeMode(
		&buf,
		toolsets.Filter{Tools: toolsets.Set{"get_logs": {}}},
		codeModeOptions{enabled: true, directTools: toolsets.Set{"list_datasources": {}}},
	); err != nil {
		t.Fatalf("dumpToolsWithCodeMode failed: %v", err)
	}

	var out struct {
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if strings.Contains(out.Instructions, "Configured direct tools") {
		t.Error("instructions claim a configured direct tool remains after toolset filtering")
	}
}

func TestDumpToolsHonorsToolsetsFilter(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{Tools: toolsets.Set{"get_exceptions": {}}}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if len(out.Tools) != 1 || out.Tools[0].Name != "get_exceptions" {
		t.Fatalf("filtered dump = %+v, want exactly [get_exceptions]", out.Tools)
	}
}

func TestDumpToolsTracesToolsetIncludesExceptions(t *testing.T) {
	allowed, err := toolsets.Parse("traces")
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range dumpServedTools(t, toolsets.Filter{Tools: allowed}) {
		if tool.Name == "get_exceptions" {
			return
		}
	}
	t.Fatal("traces toolset does not serve get_exceptions")
}

func TestDumpToolsRUMToolset(t *testing.T) {
	want := map[string]string{
		"list_rum_applications":    prompts.ListRUMApplicationsDescription,
		"get_rum_summary":          prompts.GetRUMSummaryDescription,
		"get_rum_errors":           prompts.GetRUMErrorsDescription,
		"get_rum_setup":            prompts.GetRUMSetupDescription,
		"get_rum_vitals_breakdown": prompts.GetRUMVitalsBreakdownDescription,
		"search_rum_sessions":      prompts.SearchRUMSessionsDescription,
		"get_rum_session":          prompts.GetRUMSessionDescription,
		"get_rum_network":          prompts.GetRUMNetworkDescription,
	}
	for _, spec := range []string{"rum", "logs"} {
		t.Run(spec, func(t *testing.T) {
			allowed, err := toolsets.Parse(spec)
			if err != nil {
				t.Fatal(err)
			}
			tools := dumpServedTools(t, toolsets.Filter{Tools: allowed})
			found := make(map[string]bool, len(want))
			for _, tool := range tools {
				description, isRUMTool := want[tool.Name]
				if !isRUMTool {
					continue
				}
				if spec == "logs" {
					t.Errorf("logs dump includes %s", tool.Name)
					continue
				}
				found[tool.Name] = true
				if tool.Description != description {
					t.Errorf("%s description differs from its embedded description", tool.Name)
				}
				if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
					t.Errorf("%s must be read-only", tool.Name)
				}
			}
			if spec == "rum" && len(found) != len(want) {
				t.Errorf("rum dump found %d/%d RUM tools", len(found), len(want))
			}
		})
	}
}

func TestDumpToolsLoopsToolset(t *testing.T) {
	wantRead := map[string]string{
		"get_loop":            prompts.GetLoopDescription,
		"get_loop_run":        prompts.GetLoopRunDescription,
		"get_loops_status":    prompts.GetLoopsStatusDescription,
		"list_loop_templates": prompts.ListLoopTemplatesDescription,
		"list_loops":          prompts.ListLoopsDescription,
		"list_loop_runbooks":  prompts.ListLoopRunbooksDescription,
	}
	wantWrite := map[string]string{
		"create_loop":                     prompts.CreateLoopDescription,
		"create_alert_investigation_loop": prompts.CreateAlertInvestigationLoopDescription,
		"create_dashboard_report_loop":    prompts.CreateDashboardReportLoopDescription,
		"create_alert_health_loop":        prompts.CreateAlertHealthLoopDescription,
		"update_loop":                     prompts.UpdateLoopDescription,
		"set_loop_lifecycle":              prompts.SetLoopLifecycleDescription,
		"preview_loop":                    prompts.PreviewLoopDescription,
		"run_loop":                        prompts.RunLoopDescription,
		"run_loop_runbook":                prompts.RunLoopRunbookDescription,
		"delete_loop":                     prompts.DeleteLoopDescription,
	}
	for _, spec := range []string{"loops", "logs"} {
		t.Run(spec, func(t *testing.T) {
			allowed, err := toolsets.Parse(spec)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
				t.Fatalf("dumpTools failed: %v", err)
			}
			var out struct {
				Tools []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Annotations struct {
						ReadOnlyHint bool `json:"readOnlyHint"`
					} `json:"annotations"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			foundRead := make(map[string]bool, len(wantRead))
			foundWrite := make(map[string]bool, len(wantWrite))
			for _, tool := range out.Tools {
				if description, ok := wantRead[tool.Name]; ok {
					if spec == "logs" {
						t.Errorf("logs dump includes %s", tool.Name)
						continue
					}
					foundRead[tool.Name] = true
					if tool.Description != description {
						t.Errorf("%s description differs from its embedded description", tool.Name)
					}
					if !tool.Annotations.ReadOnlyHint {
						t.Errorf("%s must be served read-only", tool.Name)
					}
					continue
				}
				if description, ok := wantWrite[tool.Name]; ok {
					if spec == "logs" {
						t.Errorf("logs dump includes %s", tool.Name)
						continue
					}
					foundWrite[tool.Name] = true
					if tool.Description != description {
						t.Errorf("%s description differs from its embedded description", tool.Name)
					}
					if tool.Annotations.ReadOnlyHint {
						t.Errorf("%s must be served as a write tool", tool.Name)
					}
				}
			}
			if spec == "loops" {
				if len(foundRead) != len(wantRead) {
					t.Errorf("loops dump read tools %v, want all %v", foundRead, wantRead)
				}
				if len(foundWrite) != len(wantWrite) {
					t.Errorf("loops dump write tools %v, want all %v", foundWrite, wantWrite)
				}
			}
		})
	}
}

func TestDumpToolsIncludesServedInstructions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		filter toolsets.Filter
	}{
		{"all", toolFilter(t, "", false, "")},
		{"logs", toolFilter(t, "logs", false, "")},
		{"investigate", toolFilter(t, "investigate", false, "")},
		{"alerts read-only", toolFilter(t, "alerts", true, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := dumpTools(&buf, tc.filter); err != nil {
				t.Fatalf("dumpTools failed: %v", err)
			}
			var out struct {
				Instructions string `json:"instructions"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatalf("output is not valid JSON: %v", err)
			}
			want, _ := initializeWith(t, tc.filter)
			if want == "" {
				t.Fatal("initialize returned no instructions")
			}
			if out.Instructions != want {
				t.Fatalf("dump instructions differ from initialize's:\n got: %q\nwant: %q", out.Instructions, want)
			}
		})
	}
}

// Snapshot consumers read the tools array; instructions must not change it or
// precede it.
func TestDumpToolsKeepsToolsFirst(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("{\n  \"tools\": [")) {
		t.Fatalf("dump must open with the tools array, got %q", buf.String()[:min(40, buf.Len())])
	}
}

func TestDumpToolsLogsIncludesServiceProfile(t *testing.T) {
	allowed, err := toolsets.Parse("logs")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	byName := make(map[string]bool, len(out.Tools))
	for _, tool := range out.Tools {
		byName[tool.Name] = true
		if tool.Name == "get_service_profile" {
			for _, want := range []string{"`domains`", "`domain_envs`", "`log_indexes`", "`log_index_envs`", "physical_index:<name>", "Query each matching index separately", "never infer their environments from `deployment.envs`"} {
				if !strings.Contains(tool.Description, want) {
					t.Errorf("served profile description missing %q", want)
				}
			}
		}
	}
	if !byName["get_service_profile"] {
		t.Error("logs dump missing get_service_profile (required by profile-first firing rules on get_exceptions)")
	}
	if !byName["get_exceptions"] {
		t.Error("logs dump missing get_exceptions")
	}
	if !byName["did_you_mean"] {
		t.Error("logs dump missing did_you_mean (required by log tool name-discovery guidance)")
	}
}

func TestDumpToolsServesReadOnlyAlertCoverage(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want bool
	}{
		{"alerts", true},
		{"investigate", true},
		{"logs", false},
		{"dashboards", false},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			allowed, err := toolsets.Parse(tc.spec)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
				t.Fatalf("dumpTools failed: %v", err)
			}
			var out struct {
				Tools []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Annotations struct {
						ReadOnlyHint bool `json:"readOnlyHint"`
					} `json:"annotations"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatalf("output is not valid JSON: %v", err)
			}
			for _, tool := range out.Tools {
				if tool.Name != "get_alert_coverage" {
					continue
				}
				if !tc.want {
					t.Fatalf("%s dump should exclude get_alert_coverage", tc.spec)
				}
				if !tool.Annotations.ReadOnlyHint {
					t.Error("get_alert_coverage must be served read-only")
				}
				served := map[string]bool{}
				for _, other := range out.Tools {
					served[other.Name] = true
				}
				if want := prompts.TrimRoutes(prompts.GetAlertCoverageDescription, func(n string) bool { return served[n] }); tool.Description != want {
					t.Error("served get_alert_coverage description != embed trimmed to the served tools")
				}
				return
			}
			if tc.want {
				t.Fatalf("%s dump missing get_alert_coverage", tc.spec)
			}
		})
	}
}

func TestDumpToolsLogPatternToolsServedInLogsAndInvestigate(t *testing.T) {
	patternTools := []string{"get_log_patterns", "get_emerging_log_patterns"}
	for spec, want := range map[string]bool{"logs": true, "investigate": true, "": true, "metrics": false, "alerts": false} {
		allowed, err := toolsets.Parse(spec)
		if err != nil {
			t.Fatalf("Parse(%q): %v", spec, err)
		}
		var buf bytes.Buffer
		if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
			t.Fatalf("dumpTools(%q) failed: %v", spec, err)
		}
		for _, tool := range patternTools {
			if got := strings.Contains(buf.String(), `"name": "`+tool+`"`); got != want {
				t.Errorf("toolset %q serves %s = %v, want %v", spec, tool, got, want)
			}
		}
	}
}

func TestDumpToolsRelatedLogsIsScopedToLogs(t *testing.T) {
	for spec, want := range map[string]bool{"logs": true, "": true, "metrics": false} {
		allowed, err := toolsets.Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(buf.String(), `"name": "get_related_logs"`); got != want {
			t.Errorf("toolset %q serves get_related_logs = %v, want %v", spec, got, want)
		}
		if want && !strings.Contains(buf.String(), "get_related_logs") {
			t.Error("instructions omit get_related_logs")
		}
	}
}

func TestDumpToolsEmergingLogPatternsCouplesBaselineTimes(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties        map[string]any      `json:"properties"`
				DependentRequired map[string][]string `json:"dependentRequired"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	for _, tool := range out.Tools {
		if tool.Name != "get_emerging_log_patterns" {
			continue
		}
		want := map[string][]string{
			"baseline_start_time_iso": {"baseline_end_time_iso"},
			"baseline_end_time_iso":   {"baseline_start_time_iso"},
		}
		if !reflect.DeepEqual(tool.InputSchema.DependentRequired, want) {
			t.Errorf("dependentRequired = %v, want %v", tool.InputSchema.DependentRequired, want)
		}
		for _, name := range []string{"service_name", "sample_size", "baseline_start_time_iso", "min_count", "change_factor"} {
			if _, ok := tool.InputSchema.Properties[name]; !ok {
				t.Errorf("served schema lost property %q", name)
			}
		}
		return
	}
	t.Fatal("get_emerging_log_patterns missing from dump")
}

// Optional pointer arguments must keep their released scalar type: widening
// it to ["null","number"] is a breaking change for strict contract clients.
func TestDumpToolsTraceDeviationsServeScalarLatencySelectors(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	for _, tool := range out.Tools {
		if tool.Name != "get_trace_attribute_deviations" {
			continue
		}
		for _, name := range []string{"latency_threshold_ms", "latency_percentile"} {
			if got := tool.InputSchema.Properties[name]["type"]; got != "number" {
				t.Errorf("%s type = %v, want number", name, got)
			}
		}
		return
	}
	t.Fatal("get_trace_attribute_deviations missing from dump")
}

func TestDumpToolsLogPatternToolsServeScopeSchemaHints(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	properties := map[string]map[string]map[string]any{}
	for _, tool := range out.Tools {
		properties[tool.Name] = tool.InputSchema.Properties
	}
	for tool, times := range map[string][]string{
		"get_log_patterns":          {"start_time_iso", "end_time_iso"},
		"get_emerging_log_patterns": {"start_time_iso", "end_time_iso", "baseline_start_time_iso", "baseline_end_time_iso"},
	} {
		for _, name := range times {
			if got := properties[tool][name]["format"]; got != "date-time" {
				t.Errorf("%s property %q format = %v, want date-time", tool, name, got)
			}
		}
		// Callers outside the triage prompts must still learn that severity
		// filters drop body-level severities on none/partial services.
		if got, _ := properties[tool]["severity_filters"]["description"].(string); !strings.Contains(got, `only when get_service_profile reports severity_set "all"`) {
			t.Errorf("%s severity_filters description = %q, want the severity_set routing rule", tool, got)
		}
		// A capped sample's first_seen is not the window start.
		if got, _ := properties[tool]["sample_size"]["description"].(string); !strings.Contains(got, "newest first") {
			t.Errorf("%s sample_size description = %q, want it to say lines are sampled newest first", tool, got)
		}
	}
}

func TestDumpToolsLogPatternToolsServeTheirExplicitSchemas(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	served := map[string]json.RawMessage{}
	for _, tool := range out.Tools {
		served[tool.Name] = tool.InputSchema
	}
	for name, schema := range map[string]any{
		"get_log_patterns":          logs.GetLogPatternsInputSchema(),
		"get_emerging_log_patterns": logs.GetEmergingLogPatternsInputSchema(),
	} {
		wantBytes, err := json.Marshal(schema)
		if err != nil {
			t.Fatalf("marshal %s canonical schema: %v", name, err)
		}
		var got, want map[string]any
		if err := json.Unmarshal(served[name], &got); err != nil {
			t.Fatalf("%s served schema: %v", name, err)
		}
		if err := json.Unmarshal(wantBytes, &want); err != nil {
			t.Fatalf("%s canonical schema: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("served %s schema differs from its explicit schema\nserved: %v\nwant: %v", name, got, want)
		}
		if got["additionalProperties"] != false {
			t.Errorf("%s additionalProperties = %v, want false", name, got["additionalProperties"])
		}
	}
}

// Clients hide writeOnly arguments when they show a call for approval.
func TestDumpToolsMarksSecretArguments(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string            `json:"name"`
			InputSchema jsonschema.Schema `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	marked := map[string][]string{}
	for _, tool := range out.Tools {
		for name, property := range tool.InputSchema.Properties {
			if property.WriteOnly {
				marked[tool.Name] = append(marked[tool.Name], name)
			}
		}
		slices.Sort(marked[tool.Name])
	}
	// All of update_loop params: scoped keys (notify.url, config.headers) and key
	// spellings that differ in case or separators reach the same graph fields.
	want := map[string][]string{
		"create_notification_channel": {"destination", "webhook_headers"},
		"update_loop":                 {"params"},
		"preview_loop":                {"graph"},
	}
	if !reflect.DeepEqual(marked, want) {
		t.Errorf("writeOnly arguments = %v, want %v", marked, want)
	}
}

// Unavailable alert API tools must not be served in any toolset or mode.
func TestDumpToolsUnavailableAlertAPIsAreNotServed(t *testing.T) {
	for _, spec := range []string{"all", "alerts", "investigate"} {
		allowed, err := toolsets.Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		for _, readOnly := range []bool{false, true} {
			t.Run(spec+"/read-only="+strconv.FormatBool(readOnly), func(t *testing.T) {
				var buf bytes.Buffer
				if err := dumpTools(&buf, toolsets.Filter{Tools: allowed, ReadOnly: readOnly}); err != nil {
					t.Fatalf("dumpTools failed: %v", err)
				}
				for _, name := range []string{"get_alert_hygiene", "get_alert_operations_summary"} {
					if strings.Contains(buf.String(), name) {
						t.Errorf("dump includes unavailable tool %q", name)
					}
				}
			})
		}
	}
}

func TestDumpToolsDataToolsetsIncludeNameDiscovery(t *testing.T) {
	for _, spec := range []string{"traces", "metrics"} {
		allowed, err := toolsets.Parse(spec)
		if err != nil {
			t.Fatalf("Parse(%q): %v", spec, err)
		}
		if !allowed.Allows("did_you_mean") {
			t.Errorf("%s toolset excludes did_you_mean", spec)
		}
	}
}

func TestDumpToolsInvestigate(t *testing.T) {
	allowed, err := toolsets.Parse("investigate")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema any    `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	byName := make(map[string]int, len(out.Tools))
	byTool := make(map[string]any, len(out.Tools))
	for _, tool := range out.Tools {
		byName[tool.Name]++
		byTool[tool.Name] = tool.InputSchema
	}
	for _, want := range []string{"get_logs", "get_traces", "get_trace_attribute_deviations", "get_trace_waterfall", "prometheus_instant_query", "get_metric_status", "did_you_mean", "search_docs", "get_resource_link", "get_service_profile", "list_datasources", "get_entity_kpis"} {
		if byName[want] != 1 {
			t.Errorf("investigate dump contains %q %d times, want exactly once", want, byName[want])
		}
	}
	for _, deny := range []string{"get_alerts", "get_alert_groups", "get_alert_hygiene", "get_alert_operations_summary", "validate_alert_expression", "mute_alert_group", "acknowledge_alert", "reassign_alert", "create_notification_channel", "attach_notification_channel", "detach_notification_channel", "delete_notification_channel", "list_dashboards", "create_dashboard", "add_drop_rule", "list_dashboard_snapshots", "validate_dashboard", "create_kpi", "create_alert_group"} {
		if byName[deny] != 0 {
			t.Errorf("investigate dump should exclude %q", deny)
		}
	}
	var all bytes.Buffer
	if err := dumpTools(&all, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools(all) failed: %v", err)
	}
	var full struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(all.Bytes(), &full); err != nil {
		t.Fatalf("full output is not valid JSON: %v", err)
	}
	if len(out.Tools) >= len(full.Tools) {
		t.Fatalf("investigate should expose fewer than full surface; got %d of %d", len(out.Tools), len(full.Tools))
	}
	schemaBytes, err := json.Marshal(byTool["get_trace_attribute_deviations"])
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schemaBytes, &schema); err != nil {
		t.Fatal(err)
	}
	for _, property := range []string{"population", "latency_percentile"} {
		if schema.Properties[property] == nil {
			t.Fatalf("get_trace_attribute_deviations input schema missing %q", property)
		}
	}
}

func TestDumpToolsAnalyzeChangeImpactToolsets(t *testing.T) {
	for spec, want := range map[string]bool{
		"investigate": true, "metrics": true, "alerts": true,
		"logs": false, "traces": false, "dashboards": false,
	} {
		allowed, err := toolsets.Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
			t.Fatalf("dumpTools(%s) failed: %v", spec, err)
		}
		var out struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Annotations struct {
					ReadOnlyHint bool `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		served, servesChangeEvents := false, false
		for _, tool := range out.Tools {
			if tool.Name == "get_change_events" {
				servesChangeEvents = true
			}
			if tool.Name != "analyze_change_impact" {
				continue
			}
			served = true
			if tool.Description != prompts.AnalyzeChangeImpactDescription || !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s: analyze_change_impact must serve its embedded description and be read-only", spec)
			}
		}
		if served != want {
			t.Errorf("%s toolset serves analyze_change_impact = %v, want %v", spec, served, want)
		}
		// Its documented input is a get_change_events element.
		if served && !servesChangeEvents {
			t.Errorf("%s toolset serves analyze_change_impact without get_change_events", spec)
		}
	}
}

func TestDumpToolsRegistersAIKnowledgeSearch(t *testing.T) {
	for _, tt := range []struct {
		toolset string
		want    bool
	}{
		{toolset: "logs", want: true},
		{toolset: "investigate", want: false},
	} {
		t.Run(tt.toolset, func(t *testing.T) {
			allowed, err := toolsets.Parse(tt.toolset)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
				t.Fatalf("dumpTools(%s) failed: %v", tt.toolset, err)
			}
			var out struct {
				Tools []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Annotations struct {
						ReadOnlyHint bool `json:"readOnlyHint"`
					} `json:"annotations"`
				} `json:"tools"`
				Instructions string `json:"instructions"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatal(err)
			}

			served := false
			for _, tool := range out.Tools {
				if tool.Name != "search_ai_knowledge" {
					continue
				}
				served = true
				if tool.Description != prompts.SearchAIKnowledgeDescription || !tool.Annotations.ReadOnlyHint {
					t.Errorf("served tool must use its embedded description and remain read-only")
				}
			}
			if served != tt.want {
				t.Errorf("served = %t, want %t", served, tt.want)
			}
			guidance := "Search organization-provided AI knowledge with `search_ai_knowledge`"
			if got := strings.Contains(out.Instructions, guidance); got != tt.want {
				t.Errorf("instructions contain AI knowledge guidance = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestDumpToolsPatchDashboardToolsets(t *testing.T) {
	for spec, want := range map[string]bool{
		"all": true, "dashboards": true,
		"investigate": false, "metrics": false, "alerts": false, "logs": false, "traces": false, "grafana": false,
	} {
		allowed, err := toolsets.Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
			t.Fatalf("dumpTools(%s) failed: %v", spec, err)
		}
		var out struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		served := false
		for _, tool := range out.Tools {
			if tool.Name != "patch_dashboard" {
				continue
			}
			served = true
			if tool.Description != prompts.PatchDashboardDescription {
				t.Errorf("%s: patch_dashboard must serve its embedded description", spec)
			}
		}
		if served != want {
			t.Errorf("%s toolset serves patch_dashboard = %v, want %v", spec, served, want)
		}
	}
}

func TestDumpToolsServesCoreToolsUnderEveryToolset(t *testing.T) {
	for _, spec := range append(toolsets.ValidNames(), "") {
		t.Run("toolsets="+spec, func(t *testing.T) {
			allowed, err := toolsets.Parse(spec)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
				t.Fatalf("dumpTools failed: %v", err)
			}
			var out struct {
				Tools []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					InputSchema struct {
						Properties map[string]struct {
							Description string `json:"description"`
						} `json:"properties"`
					} `json:"inputSchema"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatalf("output is not valid JSON: %v", err)
			}
			descriptions := map[string]string{}
			var currentTimeTimezoneSchema string
			for _, tool := range out.Tools {
				descriptions[tool.Name] = tool.Description
				if tool.Name == "get_current_time" {
					currentTimeTimezoneSchema = tool.InputSchema.Properties["timezone"].Description
				}
			}
			wants := map[string][]string{
				"get_current_time":       {"`range`", "`timezone`", "since <point>", "IST = Asia/Kolkata", "epoch_seconds", "Omitting it uses `_meta.last9/client-timezone`; UTC is the fallback"},
				"get_workspace_overview": {"Recommended first call when a request names no service or tool", "names a service, signal or tool: call its tool directly", "`telemetry`", "`errors`", "`null`, which means unknown"},
				"search_docs":            {"Searches Last9 product docs", "cite only URLs returned by this tool"},
			}
			for tool, phrases := range wants {
				for _, want := range phrases {
					if !strings.Contains(descriptions[tool], want) {
						t.Errorf("%s description missing %q", tool, want)
					}
				}
			}
			if want := "Omitting it uses _meta.last9/client-timezone; UTC is the fallback"; !strings.Contains(currentTimeTimezoneSchema, want) {
				t.Errorf("get_current_time timezone schema missing %q", want)
			}
		})
	}
}

func TestDumpToolsDashboardWriteSteer(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	byName := make(map[string]string, len(out.Tools))
	for _, tool := range out.Tools {
		byName[tool.Name] = tool.Description
	}
	if got, want := byName["create_dashboard"], prompts.CreateDashboardDescription; got != want {
		t.Errorf("served create_dashboard description != embed\ngot:  %q\nwant: %q", got, want)
	}
	if got, want := byName["update_dashboard"], prompts.UpdateDashboardDescription; got != want {
		t.Errorf("served update_dashboard description != embed\ngot:  %q\nwant: %q", got, want)
	}
	for _, name := range []string{"create_dashboard", "update_dashboard"} {
		if !strings.Contains(byName[name], "not a plain `aggregate`") {
			t.Errorf("%s description must distinguish window_aggregate from aggregate", name)
		}
	}
	if !strings.Contains(byName["create_dashboard"], "use it without calling `get_service_profile`, `get_service_environments`, or `did_you_mean`") {
		t.Error("create_dashboard description must avoid rediscovering a service the user already supplied")
	}
}

func TestOnCallRunbookRoutesHTTPStatusToServiceLogs(t *testing.T) {
	runbook := prompts.OnCallRunbookWorkflow
	if !strings.Contains(runbook, "get_service_logs") {
		t.Fatal("on_call_runbook must name get_service_logs for status-class log search")
	}
	if !strings.Contains(runbook, "http_status_class") {
		t.Fatal("on_call_runbook must send HTTP-status log search to get_service_logs, not logjson")
	}
	if strings.Contains(runbook, "write logjson") && !strings.Contains(runbook, "do not write logjson") {
		t.Fatal("on_call_runbook must not tell the agent to write logjson for service 5xx")
	}
}

func TestDumpToolsPreviewDashboardReadOnly(t *testing.T) {
	for _, spec := range toolsets.ValidNames() {
		for _, readOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/read_only=%t", spec, readOnly), func(t *testing.T) {
				allowed, err := toolsets.Parse(spec)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, tool := range dumpServedTools(t, toolsets.Filter{Tools: allowed, ReadOnly: readOnly}) {
					if tool.Name != "preview_dashboard" {
						continue
					}
					found = true
					if tool.Description != prompts.PreviewDashboardDescription {
						t.Error("preview description differs from embedded Markdown")
					}
					if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
						t.Fatal("preview must be annotated read-only")
					}
				}
				want := spec == "all" || spec == "dashboards"
				if found != want {
					t.Fatalf("preview served=%t want %t", found, want)
				}
			})
		}
	}
}
