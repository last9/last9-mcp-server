package dashboards

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	plainAggregate   = `[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}]}]`
	windowAggregate  = `[{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["5","minutes"]}]`
	twoTotals        = `[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"n"},{"function":{"$avg":["Duration"]},"as":"avg"}]}]`
	filterOnlyStages = `[{"type":"filter","query":{"$and":[]}}]`
)

func rulePanel(name, viz, queryType, telemetry, expr string) map[string]any {
	visualization := map[string]any{"type": viz}
	if viz == "logs" {
		visualization["logs_config"] = map[string]any{"columns": []any{"body"}}
	}
	return map[string]any{
		"name": name, "version": float64(1),
		"layout":        map[string]any{"x": float64(0), "y": float64(0), "w": float64(6), "h": float64(6)},
		"visualization": visualization,
		"queries": []any{map[string]any{
			"name": "A", "type": "range", "expr": expr, "telemetry": telemetry, "query_type": queryType,
			"legend": map[string]any{"type": "auto", "value": ""},
		}},
	}
}

func ruleArgs(t *testing.T, panels ...map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"dashboard": map[string]any{"name": "Example", "panels": panels}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func preparedPanel(t *testing.T, panel map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	prepared, err := PrepareDashboardArguments(ruleArgs(t, panel))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Dashboard struct {
			Panels []map[string]any `json:"panels"`
		} `json:"dashboard"`
	}
	if err := json.Unmarshal(prepared, &doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Dashboard.Panels[0]
	return got["visualization"].(map[string]any), got["queries"].([]any)[0].(map[string]any)
}

func TestPrepareDashboardArgumentsDropsLogsConfigOutsideLogsPanels(t *testing.T) {
	for viz, keep := range map[string]bool{"table": false, "stat": false, "timeseries": false, "logs": true} {
		panel := rulePanel("p", viz, "log_raw", "logs", "[]")
		panel["visualization"].(map[string]any)["logs_config"] = map[string]any{"columns": []any{"body"}}
		visualization, _ := preparedPanel(t, panel)
		if _, got := visualization["logs_config"]; got != keep {
			t.Errorf("%s: logs_config kept = %v, want %v", viz, got, keep)
		}
	}
}

func TestPrepareDashboardArgumentsDropsIndexWithoutNameOutsideLogs(t *testing.T) {
	absent := struct{}{}
	for _, telemetry := range []string{"metrics", "traces"} {
		for _, indexType := range []string{"promql", "trace", "physical"} {
			for _, indexName := range []any{absent, nil, "", "  "} {
				panel := rulePanel("p", "stat", "promql", telemetry, "up")
				query := panel["queries"].([]any)[0].(map[string]any)
				query["index_type"] = indexType
				if indexName != absent {
					query["index_name"] = indexName
				}
				_, got := preparedPanel(t, panel)
				_, hasType := got["index_type"]
				_, hasName := got["index_name"]
				if hasType || hasName {
					t.Errorf("%s %s %#v: index fields kept: %v", telemetry, indexType, indexName, got)
				}
			}
		}
	}
}

func TestPrepareDashboardArgumentsKeepsIndexFieldsThatMatter(t *testing.T) {
	for name, tc := range map[string]struct {
		telemetry string
		indexName any
	}{
		"logs without name": {"logs", nil},
		"logs blank name":   {"logs", ""},
		"traces named":      {"traces", "example"},
	} {
		panel := rulePanel("p", "stat", "log_json", tc.telemetry, plainAggregate)
		query := panel["queries"].([]any)[0].(map[string]any)
		query["index_type"], query["index_name"] = "physical", tc.indexName
		_, got := preparedPanel(t, panel)
		if got["index_type"] != "physical" || got["index_name"] != tc.indexName {
			t.Errorf("%s: index fields changed: %v", name, got)
		}
	}
	panel := rulePanel("p", "stat", "log_json", "logs", plainAggregate)
	panel["queries"].([]any)[0].(map[string]any)["index_type"] = "physical"
	dashboard, _ := json.Marshal(map[string]any{"name": "Example", "panels": []any{panel}})
	if err := validateDashboardRequest(dashboard); err == nil || !strings.Contains(err.Error(), "index_name must be a nonempty name") {
		t.Errorf("logs index_type without name: err = %v", err)
	}
}

func TestDashboardWritesRejectPanelsTheAPIRefuses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s for a rejected panel", r.Method)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	cfg := testDashboardConfig(srv.URL)

	needsWindow := func(viz string) string {
		return viz + ` needs a window_aggregate stage, e.g. {"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["5","minutes"]}`
	}
	for name, tc := range map[string]struct {
		panel map[string]any
		want  string
	}{
		"timeseries log_json two totals": {rulePanel("Errors", "timeseries", "log_json", "logs", twoTotals), needsWindow("timeseries")},
		"line trace_json two totals":     {rulePanel("Errors", "line", "trace_json", "traces", twoTotals), needsWindow("line")},
		"bar no aggregate":               {rulePanel("Errors", "bar", "log_json", "logs", filterOnlyStages), needsWindow("bar")},
		"table no aggregate": {rulePanel("Errors", "table", "log_json", "logs", filterOnlyStages),
			`table needs an aggregate stage, e.g. {"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}]}`},
		"logs log_json": {rulePanel("Errors", "logs", "log_json", "logs", filterOnlyStages),
			`logs needs one log_raw or log_ql query, not log_json; use log_raw, or a table panel to aggregate`},
		"empty pipeline": {rulePanel("Errors", "table", "log_json", "logs", "[]"), "expr has no stages"},
		"non-object stage": {rulePanel("Errors", "bar", "trace_json", "traces", `[1,`+windowAggregate[1:]),
			`stage 0 is not an object with a "type"`},
		"stage without type": {rulePanel("Errors", "logs", "log_json", "logs", `[{"query":{}}]`),
			`stage 0 is not an object with a "type"`},
	} {
		good := rulePanel("ok", "stat", "promql", "metrics", "up")
		req := DashboardRequest{}
		dashboard, err := json.Marshal(map[string]any{"name": "Example", "panels": []any{good, tc.panel}})
		if err != nil {
			t.Fatal(err)
		}
		req.Dashboard = dashboard
		_, _, createErr := NewCreateDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, CreateDashboardArgs{DashboardRequest: req})
		_, _, updateErr := NewUpdateDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{ID: "dash-1", DashboardRequest: req})
		want := `panels[1] "Errors": ` + tc.want
		for tool, err := range map[string]error{"create": createErr, "update": updateErr} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: err = %v, want %q", name, tool, err, want)
			}
		}
	}
}

func TestDashboardPanelRulesReportEveryBadPanel(t *testing.T) {
	dashboard, _ := json.Marshal(map[string]any{"panels": []any{
		rulePanel("first", "line", "log_json", "logs", filterOnlyStages),
		rulePanel("second", "table", "log_json", "logs", filterOnlyStages),
	}})
	err := validateDashboardRequest(dashboard)
	for i, name := range []string{"first", "second"} {
		want := fmt.Sprintf("panels[%d] %q", i, name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err lacks %q: %v", want, err)
		}
	}
}

func TestCreateDashboardPassesValidPanelsThroughUnchanged(t *testing.T) {
	args := ruleArgs(t,
		rulePanel("a", "timeseries", "log_json", "logs", windowAggregate),
		rulePanel("b", "bar", "trace_json", "traces", `[{"type":"aggregate","aggregates":[],"groupby":{"__ts__":"ts"}}]`),
		rulePanel("c", "line", "log_json", "logs", `[{"type":"aggregate","groupby":["__ts__"]}]`),
		rulePanel("d", "table", "log_json", "logs", plainAggregate),
		rulePanel("e", "table", "trace_json", "traces", filterOnlyStages),
		rulePanel("f", "stat", "log_json", "logs", plainAggregate),
		rulePanel("g", "logs", "log_raw", "logs", "[]"),
		rulePanel("h", "timeseries", "log_json", "logs", `[{"type":"filter","query":$unquoted}]`),
		rulePanel("i", "timeseries", "promql", "metrics", "up"),
	)
	prepared, err := PrepareDashboardArguments(args)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	_ = json.Unmarshal(args, &before)
	_ = json.Unmarshal(prepared, &after)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("valid dashboard changed:\n%s", prepared)
	}

	var sent map[string]json.RawMessage
	srv := createDashboardAPI(t, `{"dashboard":{"id":"new-id"}}`, &sent)
	var create CreateDashboardArgs
	if err := json.Unmarshal(prepared, &create); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewCreateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))(context.Background(), &mcp.CallToolRequest{}, create); err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	_ = json.Unmarshal(sent["dashboard"], &stored)
	if !reflect.DeepEqual(stored, before["dashboard"]) {
		t.Errorf("sent dashboard changed:\n%s", sent["dashboard"])
	}
}

func TestPrepareDashboardArgumentsSplitsPrefixedIndexName(t *testing.T) {
	for _, tc := range []struct{ givenType, givenName, wantType, wantName any }{
		{"physical", "physical_index:default", nil, nil},
		{nil, "physical_index:default", nil, nil},
		{nil, "physical_index:example", "physical", "example"},
		{nil, "rehydration_index:block-1", "rehydration", "block-1"},
		{"rehydration", "physical_index:default", "rehydration", "physical_index:default"},
		{"physical", "physical_index:", "physical", "physical_index:"},
		{"physical", "default", nil, nil},
		{"rehydration", "default", "rehydration", "default"},
	} {
		panel := rulePanel("Errors", "table", "log_json", "logs", plainAggregate)
		query := panel["queries"].([]any)[0].(map[string]any)
		query["index_type"], query["index_name"] = tc.givenType, tc.givenName
		_, got := preparedPanel(t, panel)
		if got["index_type"] != tc.wantType || got["index_name"] != tc.wantName {
			t.Errorf("%v/%v: got %v/%v, want %v/%v", tc.givenType, tc.givenName, got["index_type"], got["index_name"], tc.wantType, tc.wantName)
		}
	}
}

func TestPrepareDashboardArgumentsStringifiesPipelines(t *testing.T) {
	const stages = `[{"query":{"$and":[{"$gt":["attributes['id']",9007199254740993]}]},"type":"filter"}]`
	for _, field := range []string{"stages", "expr"} {
		panel := rulePanel("Errors", "logs", "log_raw", "logs", "")
		given := panel["queries"].([]any)[0].(map[string]any)
		delete(given, "expr")
		given[field] = json.RawMessage(stages)
		_, query := preparedPanel(t, panel)
		if _, kept := query["stages"]; kept || query["expr"] != stages {
			t.Errorf("%s: query = %v, want only expr %s", field, query, stages)
		}
	}

	panel := rulePanel("Errors", "logs", "log_raw", "logs", "")
	query := panel["queries"].([]any)[0].(map[string]any)
	delete(query, "expr")
	query["stages"] = []any{}
	if _, err := PrepareDashboardArguments(ruleArgs(t, panel)); err == nil || !strings.Contains(err.Error(), "queries[0].expr: missing") {
		t.Errorf("empty stages without expr: err = %v", err)
	}
}

func TestPrepareDashboardArgumentsListsFilteredLogs(t *testing.T) {
	for _, tc := range []struct{ viz, expr, want string }{
		{"logs", filterOnlyStages, "log_raw"},
		{"logs", plainAggregate, "log_json"},
		{"logs", "[]", "log_json"},
		{"table", filterOnlyStages, "log_json"},
	} {
		if _, query := preparedPanel(t, rulePanel("Errors", tc.viz, "log_json", "logs", tc.expr)); query["query_type"] != tc.want {
			t.Errorf("%s %s: query_type = %v, want %s", tc.viz, tc.expr, query["query_type"], tc.want)
		}
	}
}

func TestPrepareDashboardArgumentsRefusesTextQueriesSentAsArrays(t *testing.T) {
	for _, tc := range []struct{ queryType, telemetry string }{
		{"promql", "metrics"}, {"log_ql", "logs"}, {"trace_ql", "traces"},
	} {
		panel := rulePanel("p", "stat", tc.queryType, tc.telemetry, "")
		panel["queries"].([]any)[0].(map[string]any)["expr"] = []any{"up"}
		_, err := PrepareDashboardArguments(ruleArgs(t, panel))
		if err == nil || !strings.Contains(err.Error(), "queries[0].expr: got array, want string") {
			t.Errorf("%s: err = %v", tc.queryType, err)
		}
	}
}

func TestPrepareDashboardArgumentsKeepsTextQueryWhenStagesSent(t *testing.T) {
	panel := rulePanel("p", "stat", "promql", "metrics", "up")
	panel["queries"].([]any)[0].(map[string]any)["stages"] = []any{map[string]any{"type": "filter", "query": map[string]any{"$and": []any{}}}}
	_, query := preparedPanel(t, panel)
	if _, kept := query["stages"]; kept || query["expr"] != "up" {
		t.Errorf("query = %v, want expr up and no stages", query)
	}
}
