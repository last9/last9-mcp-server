package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
		handler := withStructuredJSON[apm.PromqlRangeQueryArgs, []apm.PromRangeResponse](apm.NewPromqlRangeQueryHandler(http.DefaultClient, cfg))
		result, structured, err := handler(context.Background(), &mcp.CallToolRequest{}, apm.PromqlRangeQueryArgs{Query: "up", LookbackMinutes: 5, Datasource: "prod"})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		if got := toolResultText(result); got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		if len(structured) != 0 {
			t.Fatalf("structured content = %#v, want empty array", structured)
		}
	})

	t.Run("instant", func(t *testing.T) {
		handler := withStructuredJSON[apm.PromqlInstantQueryArgs, []apm.PromInstantResponse](apm.NewPromqlInstantQueryHandler(http.DefaultClient, cfg))
		result, structured, err := handler(context.Background(), &mcp.CallToolRequest{}, apm.PromqlInstantQueryArgs{Query: "up", Datasource: "prod"})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		if got := toolResultText(result); got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
		if len(structured) != 0 {
			t.Fatalf("structured content = %#v, want empty array", structured)
		}
	})
}

func TestCodeConsumedToolsDeclareObjectOutputSchemas(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, name := range typedOutputTools {
		tool := toolByName(t, tools, name)
		schema := schemaAsMap(t, tool.OutputSchema)
		typeOK := schema["type"] == "object" || schema["type"] == "array"
		if types, ok := schema["type"].([]any); ok {
			for _, typ := range types {
				typeOK = typeOK || typ == "object" || typ == "array"
			}
		}
		if !typeOK {
			t.Errorf("%s output schema = %#v, want object or array schema", name, tool.OutputSchema)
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

func assertRegisteredOutputContract[In, Out any](t *testing.T, name string, handler mcp.ToolHandlerFor[In, Out], args In) {
	t.Helper()
	direct, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		t.Fatalf("direct %s: %v", name, err)
	}
	tools, _ := servedSurface(t)
	tool := toolByName(t, tools, name)
	fixtureTool := *tool
	session := connectToolFixture(t, registeredToolFixture{tool: &fixtureTool, timeout: time.Second}, handler)
	result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: name, Arguments: args})
	if result.StructuredContent == nil {
		t.Fatalf("%s structured content is nil", name)
	}
	got := stableLegacyText(t, name, firstResultText(t, result))
	want := stableLegacyText(t, name, firstResultText(t, direct))
	if got != want {
		t.Fatalf("%s legacy text changed:\ngot  %q\nwant %q", name, got, want)
	}
}

func stableLegacyText(t *testing.T, name, text string) string {
	t.Helper()
	var volatile []string
	switch name {
	case "get_service_summary":
		volatile = []string{"start_time", "end_time"}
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
	assertRegisteredOutputContract(t, "prometheus_instant_query", withStructuredJSON[apm.PromqlInstantQueryArgs, []apm.PromInstantResponse](apm.NewPromqlInstantQueryHandler(server.Client(), cfg)), apm.PromqlInstantQueryArgs{Query: "up"})
	assertRegisteredOutputContract(t, "prometheus_range_query", withStructuredJSON[apm.PromqlRangeQueryArgs, []apm.PromRangeResponse](apm.NewPromqlRangeQueryHandler(server.Client(), cfg)), apm.PromqlRangeQueryArgs{Query: "up", LookbackMinutes: 5})
}

func testTypedServiceContracts(t *testing.T, populated bool) {
	t.Helper()
	server := typedPromServer(t, populated)
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	assertRegisteredOutputContract(t, "get_service_summary", withStructuredJSON[apm.ServiceSummaryArgs, apm.ServiceSummaryResult](apm.NewServiceSummaryHandler(server.Client(), cfg)), apm.ServiceSummaryArgs{LookbackMinutes: 5})
	assertRegisteredOutputContract(t, "get_service_operations_summary", withStructuredJSON[apm.ServiceOperationsSummaryArgs, apm.ServiceOperationsSummaryResponse](apm.NewServiceOperationsSummaryHandler(server.Client(), cfg)), apm.ServiceOperationsSummaryArgs{ServiceName: "checkout", LookbackMinutes: 5})
}

func testTypedAlertContract(t *testing.T, populated bool) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := alerting.AlertsResponse{Timestamp: 1700000000, Window: 900, AlertRules: []alerting.AlertRuleData{}}
		if populated {
			response.AlertRules = []alerting.AlertRuleData{{RuleID: "rule-1", RuleName: "High errors", RuleProperties: map[string]any{}}}
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	assertRegisteredOutputContract(t, "get_alerts", withStructuredJSON[alerting.GetAlertsArgs, alerting.AlertsResponse](alerting.NewGetAlertsHandler(server.Client(), cfg)), alerting.GetAlertsArgs{TimeISO: "2023-11-14T22:13:20Z"})
}

func testTypedExceptionsContract(t *testing.T, populated bool) {
	t.Helper()
	server := typedPromServer(t, populated)
	defer server.Close()
	cfg := typedOutputConfig(server.URL)
	start := "2023-11-14T22:08:20Z"
	args := traces.GetExceptionsArgs{StartTimeISO: &start, EndTimeISO: "2023-11-14T22:13:20Z"}
	assertRegisteredOutputContract(t, "get_exceptions", withStructuredJSON[traces.GetExceptionsArgs, traces.ExceptionsResult](traces.NewGetExceptionsHandler(server.Client(), cfg)), args)
}

func testTypedDatasourceContract(t *testing.T, populated bool) {
	t.Helper()
	cfg := models.Config{}
	if populated {
		cfg.Datasources = []models.DatasourceInfo{{Name: "prod", IsDefault: true}}
	}
	assertRegisteredOutputContract(t, "list_datasources", apm.NewListDatasourcesHandler(cfg), apm.ListDatasourcesArgs{})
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
	assertRegisteredOutputContract(t, "get_workspace_overview", workspace.NewGetWorkspaceOverviewHandler(server.Client(), cfg), workspace.GetWorkspaceOverviewArgs{})
}
