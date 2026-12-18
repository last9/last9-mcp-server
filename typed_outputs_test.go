package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/codemode"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/telemetry/traces"
	"last9-mcp/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var typedOutputTools = []string{
	"get_alerts",
	"get_exceptions",
	"get_service_operations_summary",
	"get_service_summary",
	"get_workspace_overview",
	"list_datasources",
	"prometheus_instant_query",
	"prometheus_range_query",
}

func TestStructuredRangeOutputSchemaIsCached(t *testing.T) {
	first, err := structuredRangeOutputSchema()
	if err != nil {
		t.Fatal(err)
	}
	second, err := structuredRangeOutputSchema()
	if err != nil {
		t.Fatal(err)
	}
	if reflect.ValueOf(first).Pointer() != reflect.ValueOf(second).Pointer() {
		t.Fatal("structured range output schema was rebuilt")
	}
}

func TestCodeModeSignaturesIncludeOutputTypes(t *testing.T) {
	entry := codemode.ToolEntry{
		Name:         "get_workspace_overview",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"lookback_minutes": map[string]any{"type": "integer"}}, "required": []any{"lookback_minutes"}},
	}
	signature := codemode.FormatSignature(entry)
	if !strings.Contains(signature, ") => { lookback_minutes: number }") {
		t.Fatalf("signature has no output type: %s", signature)
	}
}

func TestStructuredJSONPreservesLegacyText(t *testing.T) {
	type input struct{}
	type output struct {
		Count int `json:"count"`
	}
	const legacy = "{\n  \"count\": 3\n}"
	handler := func(context.Context, *mcp.CallToolRequest, input) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: legacy}}}, nil, nil
	}
	session := connectToolFixture(t, registeredToolFixture{tool: &mcp.Tool{Name: "get_typed_test"}}, withStructuredJSON[input, output](handler))
	result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_typed_test", Arguments: map[string]any{}})
	if got := toolResultText(result); got != legacy {
		t.Fatalf("text changed: got %q, want %q", got, legacy)
	}
	// Compare wire JSON: the client may decode numbers as float64 or json.Number.
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil || string(structured) != `{"count":3}` {
		t.Fatalf("structured content = %s (%v), want {\"count\":3}", structured, err)
	}
}

func TestTypedPrometheusQueriesPreserveAmbiguousDatasourceCandidates(t *testing.T) {
	cfg := models.Config{Datasources: []models.DatasourceInfo{{Name: "prod-eu"}, {Name: "prod-us"}}}
	want := `datasource "prod" is not an exact name. No query was run; retry with one of these as datasource: prod-eu, prod-us.`

	t.Run("range", func(t *testing.T) {
		handler := withStructuredSeries[apm.PromqlRangeQueryArgs, apm.PromRangeResponse](apm.NewPromqlRangeQueryHandler(http.DefaultClient, cfg))
		result, structured, err := handler(context.Background(), &mcp.CallToolRequest{}, apm.PromqlRangeQueryArgs{Query: "up", LookbackMinutes: 5, Datasource: "prod"})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		if got := toolResultText(result); got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		if len(structured.Series) != 0 {
			t.Fatalf("structured content = %#v, want empty array", structured)
		}
	})

	t.Run("instant", func(t *testing.T) {
		handler := withStructuredSeries[apm.PromqlInstantQueryArgs, apm.PromInstantResponse](apm.NewPromqlInstantQueryHandler(http.DefaultClient, cfg))
		result, structured, err := handler(context.Background(), &mcp.CallToolRequest{}, apm.PromqlInstantQueryArgs{Query: "up", Datasource: "prod"})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		if got := toolResultText(result); got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		if len(structured.Series) != 0 {
			t.Fatalf("structured content = %#v, want empty array", structured)
		}
	})
}

func TestCodeConsumedToolsDeclareObjectOutputSchemas(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, name := range typedOutputTools {
		tool := toolByName(t, tools, name)
		schema := schemaAsMap(t, tool.OutputSchema)
		if schema["type"] != "object" {
			t.Errorf("%s output schema = %#v, want object schema", name, tool.OutputSchema)
		}
	}
}

func TestCodeConsumedToolOutputContracts(t *testing.T) {
	for _, populated := range []bool{false, true} {
		name := "empty"
		if populated {
			name = "populated"
		}
		t.Run(name, func(t *testing.T) {
			testTypedPrometheusContracts(t, populated)
			testTypedServiceContracts(t, populated)
			testTypedAlertContract(t, populated)
			testTypedExceptionsContract(t, populated)
			testTypedDatasourceContract(t, populated)
			testTypedWorkspaceContract(t, populated)
		})
	}
}

func TestTypedAlertsDisabledStateAcrossCodeModeRelays(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error_details":{"code":"alerting_not_enabled"}}`)
	}))
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	handler := withStructuredJSON[alerting.GetAlertsArgs, alerting.AlertsResponse](alerting.NewGetAlertsHandler(server.Client(), cfg))
	tools, _ := servedSurface(t)
	tool := *toolByName(t, tools, "get_alerts")
	entry, err := buildCodeModeEntry(&tool, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("build Code Mode entry: %v", err)
	}

	result, err := entry.Call(context.Background(), map[string]any{"time_iso": "2023-11-14T22:13:20Z"})
	if err != nil {
		t.Fatalf("call Code Mode entry: %v", err)
	}
	assertEmptyAlertRules(t, result.StructuredContent)

	execute := codemode.NewExecuteCodeHandler(codemode.NewExecutor(codemode.NewRegistry([]codemode.ToolEntry{entry}), codemode.Limits{}))
	result, _, err = execute(context.Background(), nil, codemode.ExecuteCodeArgs{Code: `return last9.get_alerts({time_iso: "2023-11-14T22:13:20Z"}).alert_rules.length;`})
	if err != nil {
		t.Fatalf("execute Code Mode script: %v", err)
	}
	var evidence codemode.ExecuteCodeEvidence
	if err := json.Unmarshal([]byte(firstResultText(t, result)), &evidence); err != nil {
		t.Fatalf("decode Code Mode result: %v", err)
	}
	if !strings.HasPrefix(evidence.Output, "0") {
		t.Fatalf("Code Mode output = %q, want empty alert_rules array", evidence.Output)
	}
}

func assertEmptyAlertRules(t *testing.T, structured any) {
	t.Helper()
	raw, err := json.Marshal(structured)
	if err != nil {
		t.Fatalf("marshal structured alerts: %v", err)
	}
	var alerts struct {
		AlertRules []json.RawMessage `json:"alert_rules"`
	}
	if err := json.Unmarshal(raw, &alerts); err != nil {
		t.Fatalf("decode structured alerts: %v", err)
	}
	if alerts.AlertRules == nil || len(alerts.AlertRules) != 0 {
		t.Fatalf("structured alerts = %s, want empty alert_rules array", raw)
	}
}

type registeredOutputContract[In, Out any] struct {
	name    string
	handler mcp.ToolHandlerFor[In, Out]
	args    In
}

func assertRegisteredOutputContract[In, Out any](t *testing.T, fixture registeredOutputContract[In, Out]) {
	t.Helper()
	direct, _, err := fixture.handler(context.Background(), &mcp.CallToolRequest{}, fixture.args)
	if err != nil {
		t.Fatalf("direct %s: %v", fixture.name, err)
	}
	tools, _ := servedSurface(t)
	tool := toolByName(t, tools, fixture.name)
	fixtureTool := *tool
	session := connectToolFixture(t, registeredToolFixture{tool: &fixtureTool, timeout: time.Second}, fixture.handler)
	result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: fixture.name, Arguments: fixture.args})
	if result.StructuredContent == nil {
		t.Fatalf("%s structured content is nil", fixture.name)
	}
	got := stableLegacyText(t, fixture.name, firstResultText(t, result))
	want := stableLegacyText(t, fixture.name, firstResultText(t, direct))
	if got != want {
		t.Fatalf("%s legacy text changed:\ngot  %q\nwant %q", fixture.name, got, want)
	}
	if len(result.Content) != len(direct.Content) {
		t.Fatalf("%s content blocks = %d, want %d", fixture.name, len(result.Content), len(direct.Content))
	}
}

func stableLegacyText(t *testing.T, name, text string) string {
	t.Helper()
	var volatile []string
	switch name {
	case "get_workspace_overview":
		volatile = []string{"current_time"}
	default:
		return text
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatalf("decode %s legacy text: %v", name, err)
	}
	for _, field := range volatile {
		delete(body, field)
	}
	stable, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s stable legacy text: %v", name, err)
	}
	return string(stable)
}

func firstResultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) == 0 {
		t.Fatalf("tool result has no content: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("first content is %T, want text", result.Content[0])
	}
	return text.Text
}

func typedOutputConfig(url string) models.Config {
	return models.Config{
		APIBaseURL: url, PrometheusReadURL: url,
		PrometheusUsername: "user", PrometheusPassword: "pass", Region: "us-east-1",
		OrgSlug: "acme", ClusterID: "cluster-1",
		TokenManager: &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)},
	}
}

func typedPromServer(t *testing.T, populated bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case constants.EndpointPromQueryInstant:
			if populated {
				_, _ = io.WriteString(w, `[{"metric":{"service_name":"checkout","env":"prod","span_name":"GET /orders","span_kind":"SPAN_KIND_SERVER","exception_type":"Error"},"value":[1700000000,"4"]}]`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case constants.EndpointPromQuery:
			if populated {
				_, _ = io.WriteString(w, `[{"metric":{"service_name":"checkout","env":"prod"},"values":[[1700000000,"4"]]}]`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	}))
}

func testTypedPrometheusContracts(t *testing.T, populated bool) {
	t.Helper()
	server := typedPromServer(t, populated)
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	assertRegisteredOutputContract(t, registeredOutputContract[apm.PromqlInstantQueryArgs, structuredSeries[apm.PromInstantResponse]]{
		name: "prometheus_instant_query", handler: withStructuredSeries[apm.PromqlInstantQueryArgs, apm.PromInstantResponse](apm.NewPromqlInstantQueryHandler(server.Client(), cfg)), args: apm.PromqlInstantQueryArgs{Query: "up"},
	})
	rangeHandler := withStructuredRangeSeries(apm.NewPromqlRangeQueryHandler(server.Client(), cfg))
	assertRegisteredOutputContract(t, registeredOutputContract[apm.PromqlRangeQueryArgs, structuredRangeSeries]{
		name: "prometheus_range_query", handler: rangeHandler, args: apm.PromqlRangeQueryArgs{Query: "up", LookbackMinutes: 5},
	})
	result, _, err := rangeHandler(context.Background(), &mcp.CallToolRequest{}, apm.PromqlRangeQueryArgs{Query: "up", LookbackMinutes: 5})
	if err != nil {
		t.Fatal(err)
	}
	chart, ok := result.StructuredContent.(apm.MetricChartResult)
	if !ok || chart.Query != "up" || chart.StartTime == 0 || chart.EndTime == 0 {
		t.Fatalf("registered range chart fields = %#v", result.StructuredContent)
	}
}

func testTypedServiceContracts(t *testing.T, populated bool) {
	t.Helper()
	server := typedPromServer(t, populated)
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	assertRegisteredOutputContract(t, registeredOutputContract[apm.ServiceSummaryArgs, apm.ServiceSummaryResult]{
		name: "get_service_summary", handler: withStructuredJSON[apm.ServiceSummaryArgs, apm.ServiceSummaryResult](apm.NewServiceSummaryHandler(server.Client(), cfg)), args: apm.ServiceSummaryArgs{StartTimeISO: "2023-11-14T22:08:20Z", EndTimeISO: "2023-11-14T22:13:20Z"},
	})
	assertRegisteredOutputContract(t, registeredOutputContract[apm.ServiceOperationsSummaryArgs, apm.ServiceOperationsSummaryResponse]{
		name: "get_service_operations_summary", handler: withStructuredJSON[apm.ServiceOperationsSummaryArgs, apm.ServiceOperationsSummaryResponse](apm.NewServiceOperationsSummaryHandler(server.Client(), cfg)), args: apm.ServiceOperationsSummaryArgs{ServiceName: "checkout", LookbackMinutes: 5},
	})
}

func testTypedAlertContract(t *testing.T, populated bool) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if populated {
			_, _ = io.WriteString(w, `{"timestamp":1700000000,"window":900,"alert_rules":[{"rule_id":"rule-1","rule_name":"High errors","state":"firing","rule_properties":null,"alerts":[{"state":"firing","annotations":null,"group_labels":null}]}]}`)
			return
		}
		_ = json.NewEncoder(w).Encode(alerting.AlertsResponse{Timestamp: 1700000000, Window: 900, AlertRules: []alerting.AlertRuleData{}})
	}))
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	handler := withStructuredJSON[alerting.GetAlertsArgs, alerting.AlertsResponse](alerting.NewGetAlertsHandler(server.Client(), cfg))
	args := alerting.GetAlertsArgs{TimeISO: "2023-11-14T22:13:20Z"}
	assertRegisteredOutputContract(t, registeredOutputContract[alerting.GetAlertsArgs, alerting.AlertsResponse]{
		name: "get_alerts", handler: handler, args: args,
	})
	if !populated {
		return
	}
	_, out, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		t.Fatalf("populated alerts: %v", err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, field := range []string{`"rule_properties":{}`, `"annotations":{}`, `"group_labels":{}`} {
		if !strings.Contains(text, field) {
			t.Fatalf("populated alerts missing %s: %s", field, text)
		}
	}
}

func testTypedExceptionsContract(t *testing.T, populated bool) {
	t.Helper()
	server := typedPromServer(t, populated)
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	start := "2023-11-14T22:08:20Z"
	args := traces.GetExceptionsArgs{StartTimeISO: &start, EndTimeISO: "2023-11-14T22:13:20Z"}
	assertRegisteredOutputContract(t, registeredOutputContract[traces.GetExceptionsArgs, traces.ExceptionsResult]{
		name: "get_exceptions", handler: withStructuredJSON[traces.GetExceptionsArgs, traces.ExceptionsResult](traces.NewGetExceptionsHandler(server.Client(), cfg)), args: args,
	})
}

func testTypedDatasourceContract(t *testing.T, populated bool) {
	t.Helper()
	cfg := models.Config{}
	if populated {
		cfg.Datasources = []models.DatasourceInfo{{Name: "prod", IsDefault: true}}
	}
	assertRegisteredOutputContract(t, registeredOutputContract[apm.ListDatasourcesArgs, any]{
		name: "list_datasources", handler: apm.NewListDatasourcesHandler(cfg), args: apm.ListDatasourcesArgs{},
	})
}

func testTypedWorkspaceContract(t *testing.T, populated bool) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case constants.EndpointPromQueryInstant:
			if populated {
				_, _ = io.WriteString(w, `[{"metric":{"service_name":"checkout"},"value":[1700000000,"1"]}]`)
			} else {
				_, _ = io.WriteString(w, `[]`)
			}
		case "/logs/api/v1/labels":
			data := `[]`
			if populated {
				data = `["service"]`
			}
			_, _ = io.WriteString(w, `{"status":"success","data":`+data+`}`)
		case "/cat/api/search/tags":
			if populated {
				_, _ = io.WriteString(w, `{"scopes":[{"name":"span","tags":["service.name"]}]}`)
			} else {
				_, _ = io.WriteString(w, `{"scopes":[]}`)
			}
		case "/alerts/monitor":
			_ = json.NewEncoder(w).Encode(alerting.AlertsResponse{Timestamp: 1700000000, Window: 900, AlertRules: []alerting.AlertRuleData{}})
		default:
			if strings.Contains(r.URL.Path, "/label/") {
				if populated {
					_, _ = io.WriteString(w, `["prod"]`)
				} else {
					_, _ = io.WriteString(w, `[]`)
				}
				return
			}
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	}))
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	assertRegisteredOutputContract(t, registeredOutputContract[workspace.GetWorkspaceOverviewArgs, any]{
		name: "get_workspace_overview", handler: workspace.NewGetWorkspaceOverviewHandler(server.Client(), cfg), args: workspace.GetWorkspaceOverviewArgs{},
	})
}

func TestTypedTraceWaterfallContract(t *testing.T) {
	tools, _ := servedSurface(t)
	if wfTool := toolByName(t, tools, "get_trace_waterfall"); wfTool.OutputSchema != nil {
		t.Fatalf("get_trace_waterfall OutputSchema = %#v, want nil to stay within tools/list token budget", wfTool.OutputSchema)
	}
	fixture, err := os.ReadFile("contracts/fixtures/evidence-trace-waterfall.json")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	handler := withStructuredContent[traces.GetTraceWaterfallArgs, traces.TraceWaterfallResult](traces.NewGetTraceWaterfallHandler(server.Client(), cfg))
	assertRegisteredOutputContract(t, registeredOutputContract[traces.GetTraceWaterfallArgs, any]{
		name:    "get_trace_waterfall",
		handler: handler,
		args:    traces.GetTraceWaterfallArgs{TraceID: "0123456789abcdef0123456789abcdef"},
	})
}

func TestTypedTraceWaterfallPreservesFractionalMilliseconds(t *testing.T) {
	fixture, err := os.ReadFile("contracts/fixtures/evidence-trace-waterfall.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture = bytes.Replace(fixture, []byte(`"duration_ms": 1450`), []byte(`"duration_ms": 1450.25`), 1)
	fixture = bytes.Replace(fixture, []byte(`"start_offset_ms": 120`), []byte(`"start_offset_ms": 120.5`), 1)
	fixture = bytes.Replace(fixture, []byte(`"self_time_ms": 820`), []byte(`"self_time_ms": 819.75`), 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer server.Close()

	handler := withStructuredContent[traces.GetTraceWaterfallArgs, traces.TraceWaterfallResult](traces.NewGetTraceWaterfallHandler(server.Client(), typedOutputConfig(server.URL)))
	result, structuredValue, err := handler(context.Background(), &mcp.CallToolRequest{}, traces.GetTraceWaterfallArgs{TraceID: "0123456789abcdef0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("result is error: %#v", result.Content)
	}
	structured, ok := structuredValue.(traces.TraceWaterfallResult)
	if !ok {
		t.Fatalf("structured content type = %T, want traces.TraceWaterfallResult", structuredValue)
	}
	raw, err := json.Marshal(structured)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]byte{[]byte(`"duration_ms":1450.25`), []byte(`"start_offset_ms":120.5`), []byte(`"self_time_ms":819.75`)} {
		if !bytes.Contains(raw, want) {
			t.Fatalf("structured content = %s, want %s", raw, want)
		}
	}
}
