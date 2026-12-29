package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/telemetry/guardrail/guardrailtest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetLogsRawAggregateSkipsOutcomeSummary(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// A failed series call cancels the concurrent body sample, so an
		// invalid series reply makes the request count racy.
		if r.URL.Path == constants.EndpointLogsSeries {
			_, _ = w.Write([]byte(`{"status":"success","data":[{"status_code":"200"}]}`))
			return
		}
		rows := streamsResult([]summaryTestLine{{severity: "INFO", message: "served"}})
		items := rows["data"].(map[string]interface{})["result"].([]interface{})
		items[0].(map[string]interface{})["stream"].(map[string]interface{})["status_code"] = "200"
		_ = json.NewEncoder(w).Encode(map[string]any{"query_result": rows})
	}))
	t.Cleanup(srv.Close)

	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}},
			{"type": "aggregate", "aggregates": []interface{}{map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"}}, "groupby": map[string]interface{}{"attributes['status_code']": "status_code"}},
		},
		ResponseMode: logResponseModeRaw, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got < 2 || got > 3 {
		t.Fatalf("upstream requests = %d, want attribute discovery and aggregate query, with optional body sampling", got)
	}
	if _, ok := parseToolJSONResult(t, result)["l9_outcome_summary"]; ok {
		t.Fatal("aggregate response has l9_outcome_summary")
	}
}

func TestGetServiceLogsRawWithoutStatusFilterSkipsDiscovery(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"query_result": streamsResult(nil)})
	}))
	t.Cleanup(srv.Close)

	_, _, err := NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName: "api", ResponseMode: logResponseModeRaw,
		StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want only the raw log query", got)
	}
}

func TestGetLogsRawAddsLocalTimestampAndOutcomeSummary(t *testing.T) {
	srv := outcomeWiringServer(t)
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), timezoneRequest(), GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
		ResponseMode: logResponseModeRaw, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	assertRawOutcomeWiring(t, parseToolJSONResult(t, result), true)
}

func TestGetLogsRawOutcomeFieldMatchesAdmittedPlan(t *testing.T) {
	for _, tt := range []struct {
		name, mode, returnedField, wantField string
		wantEstimates, wantAggregates        int
	}{
		{name: "off bare", mode: guardrail.ModeOff, returnedField: "status_code", wantField: "attributes['status_code']", wantAggregates: 1},
		{name: "off dotted", mode: guardrail.ModeOff, returnedField: "http.response.status_code", wantField: "attributes['http.response.status_code']", wantAggregates: 1},
		{name: "shadow bare", mode: guardrail.ModeShadow, returnedField: "status_code", wantEstimates: 1},
		{name: "shadow dotted", mode: guardrail.ModeShadow, returnedField: "http.response.status_code", wantEstimates: 1},
		{name: "enforce bare", mode: guardrail.ModeEnforce, returnedField: "status_code", wantEstimates: 1},
		{name: "enforce dotted", mode: guardrail.ModeEnforce, returnedField: "http.response.status_code", wantEstimates: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var estimateFields, aggregateFields []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Query []map[string]any `json:"pipeline"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				field := ""
				if len(body.Query) > 0 && body.Query[len(body.Query)-1]["type"] == "aggregate" {
					groupBy, _ := body.Query[len(body.Query)-1]["groupby"].(map[string]any)
					for key := range groupBy {
						field = key
					}
				}
				if strings.HasSuffix(r.URL.Path, "/estimate") {
					estimateFields = append(estimateFields, field)
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"bytes": 10}})
					return
				}
				if field != "" {
					aggregateFields = append(aggregateFields, field)
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"resultType": "matrix", "result": []any{
						map[string]any{"metric": map[string]any{"outcome": "200", "count": "7"}, "values": []any{}},
					}}})
					return
				}
				rows := streamsResult([]summaryTestLine{{severity: "INFO", message: "served"}})
				items := rows["data"].(map[string]interface{})["result"].([]interface{})
				items[0].(map[string]interface{})["stream"].(map[string]interface{})[tt.returnedField] = "200"
				_ = json.NewEncoder(w).Encode(map[string]any{"query_result": rows})
			}))
			defer srv.Close()

			cfg := apiModeCfg(srv.URL)
			cfg.QueryGuardrail = guardrailtest.Limits(tt.mode)
			result, _, err := NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
				ResponseMode: logResponseModeRaw, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(estimateFields) != tt.wantEstimates || len(aggregateFields) != tt.wantAggregates {
				t.Fatalf("estimate fields=%v aggregate fields=%v, want counts %d and %d", estimateFields, aggregateFields, tt.wantEstimates, tt.wantAggregates)
			}
			if tt.wantEstimates == 2 && estimateFields[1] != "attributes['status_code']" {
				t.Fatalf("outcome estimate field = %q", estimateFields[1])
			}
			summary, _ := parseToolJSONResult(t, result)["l9_outcome_summary"].(map[string]any)
			if tt.wantField == "" {
				if summary != nil {
					t.Fatalf("outcome summary = %#v, want omitted", summary)
				}
			} else if summary["field"] != tt.wantField || aggregateFields[0] != tt.wantField {
				t.Fatalf("aggregate fields=%v outcome summary=%#v", aggregateFields, summary)
			}
		})
	}
}

func TestGetLogsGuardrailDoesNotAdmitSkippedOutcomeScan(t *testing.T) {
	var estimates, scans atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/estimate") {
			n := estimates.Add(1)
			bytes := int64(10)
			if n > 1 {
				bytes = 1 << 30
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"bytes": bytes}})
			return
		}
		scans.Add(1)
		rows := streamsResult([]summaryTestLine{{severity: "INFO", message: "served"}})
		items := rows["data"].(map[string]interface{})["result"].([]interface{})
		items[0].(map[string]interface{})["stream"].(map[string]interface{})["http.response.status_code"] = "200"
		_ = json.NewEncoder(w).Encode(map[string]any{"query_result": rows})
	}))
	t.Cleanup(srv.Close)

	cfg := apiModeCfg(srv.URL)
	cfg.QueryGuardrail = guardrailtest.Limits(guardrail.ModeEnforce)
	cfg.QueryGuardrail.QueryBudgetBytes = 100
	result, _, err := NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
		ResponseMode: logResponseModeRaw, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := estimates.Load(); got != 1 {
		t.Fatalf("estimate requests = %d, want only the primary scan", got)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("scan requests = %d, want only the primary scan", got)
	}
	if _, ok := parseToolJSONResult(t, result)["l9_outcome_summary"]; ok {
		t.Fatal("guarded raw response has l9_outcome_summary")
	}
}

func TestGetServiceLogsRawAddsLocalTimestampAndOutcomeSummary(t *testing.T) {
	srv := outcomeWiringServer(t)
	result, _, err := NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), timezoneRequest(), GetServiceLogsArgs{
		ServiceName: "api", ResponseMode: logResponseModeRaw,
		HTTPStatusCode: "500", HTTPStatusField: "attributes['status_code']",
		StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	assertRawOutcomeWiring(t, parseToolJSONResult(t, result), false)
}

func outcomeWiringServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query []map[string]any `json:"pipeline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(body.Query) > 0 && body.Query[len(body.Query)-1]["type"] == "aggregate" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"resultType": "matrix", "result": []any{
				map[string]any{"metric": map[string]any{"outcome": "500", "count": "3"}, "values": []any{}},
			}}})
			return
		}
		rows := streamsResult([]summaryTestLine{{severity: "ERROR", message: "failed"}})
		items := rows["data"].(map[string]interface{})["result"].([]interface{})
		stream := items[0].(map[string]interface{})
		stream["stream"].(map[string]interface{})["status_code"] = "500"
		stream["stream"].(map[string]interface{})["ServiceName"] = "api"
		stream["values"].([]interface{})[0].([]interface{})[0] = "1699999999123456789"
		_ = json.NewEncoder(w).Encode(map[string]any{"query_result": rows})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func timezoneRequest() *mcp.CallToolRequest {
	return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{clientTimezoneMetaKey: "Asia/Kolkata"}}}
}

func assertRawOutcomeWiring(t *testing.T, response map[string]any, streams bool) {
	t.Helper()
	if streams {
		row := response["rows"].([]any)[0].(map[string]any)
		if row["time"] == "" {
			t.Fatal("raw row has no local time")
		}
		if row["time_utc"] != "2023-11-14T22:13:19.123456789Z" || row["labels"].(map[string]any)["ServiceName"] != "api" {
			t.Fatalf("raw row lost timestamp precision or labels: %#v", row)
		}
	} else {
		entry := response["rows"].([]any)[0].(map[string]any)
		if entry["time"] == "" {
			t.Fatal("service log has no local time")
		}
	}
	summary, _ := response["l9_outcome_summary"].(map[string]any)
	counts, _ := summary["counts"].(map[string]any)
	if counts["500"] != float64(3) {
		t.Fatalf("outcome summary = %#v, want 500 count 3", summary)
	}
}
