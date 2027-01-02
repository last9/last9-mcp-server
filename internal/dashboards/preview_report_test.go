package dashboards

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestPreviewPanelsStatusesAndResolvedQueries(t *testing.T) {
	var queries []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/prom_query_instant" {
			t.Errorf("preview attempted %s", r.Method)
			http.Error(w, "write refused", 405)
			return
		}
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		query := body.Query
		mu.Lock()
		queries = append(queries, query)
		mu.Unlock()
		switch query {
		case `up{env="prod"}`:
			_, _ = io.WriteString(w, `{"status":"success","data":{"result":[{"metric":{"env":"prod"},"value":[1,"2"]}]}}`)
		case "empty":
			_, _ = io.WriteString(w, `{"status":"success","data":{"result":[]}}`)
		default:
			http.Error(w, "query failed", 500)
		}
	}))
	defer srv.Close()
	definition := map[string]any{"name": "Preview", "variables": []any{map[string]any{"target": "env", "type": "static", "values": []any{"dev"}}}, "panels": []any{
		previewTestPanel("data", `up{env="$env"}`), previewTestPanel("empty", "empty"), previewTestPanel("error", "broken"),
		map[string]any{"id": "section", "name": "Section", "layout": map[string]any{"x": 0, "y": 0, "w": 12, "h": 1}, "visualization": map[string]any{"type": "section"}},
	}}
	parsed, errs := validateDashboardInput(ValidateDashboardArgs{DashboardDefinition: definition, StartTimeISO: "2026-09-10T08:00:00Z", EndTimeISO: "2026-09-10T09:00:00Z", Variables: map[string]any{"env": "prod"}})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	report, err := previewPanels(context.Background(), &validateExecutor{client: srv.Client(), cfg: testDashboardConfig(srv.URL)}, parsed)
	if err != nil {
		t.Fatal(err)
	}
	panels := report["panels"].([]any)
	for i, want := range []string{"ok", "empty", "error", "ok"} {
		if got := panels[i].(map[string]any)["status"]; got != want {
			t.Errorf("panel %d status=%v want %s", i, got, want)
		}
	}
	first := panels[0].(map[string]any)["targets"].([]any)[0].(map[string]any)
	if first["resolved_query"] != `up{env="prod"}` {
		t.Fatalf("resolved query: %v", first)
	}
	mu.Lock()
	defer mu.Unlock()
	// Targets execute in parallel, so compare the executed set, not arrival order.
	slices.Sort(queries)
	if want := []string{"broken", "empty", `up{env="prod"}`}; !slices.Equal(queries, want) {
		t.Fatalf("executed queries=%v want %v", queries, want)
	}
	if report["validation"].(map[string]any)["overall"] != "fail" {
		t.Fatalf("validation=%v", report["validation"])
	}
}

func previewTestPanel(id, expr string) map[string]any {
	return map[string]any{"id": id, "name": id, "layout": map[string]any{"x": 0, "y": 0, "w": 12, "h": 4}, "visualization": map[string]any{"type": "stat"}, "queries": []any{map[string]any{"name": "A", "type": "range", "legend": map[string]any{"type": "auto", "value": ""}, "query_type": "promql", "telemetry": "metrics", "expr": expr}}}
}

func TestPreviewSampleBytesAreBounded(t *testing.T) {
	target := map[string]any{"evidence": map[string]any{"samples": []any{map[string]any{"labels": strings.Repeat("x", 5000)}}, "sample_count": 1, "total_count": 1, "truncated": false}}
	boundPreviewEvidence(target)
	raw, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > previewSampleBytes {
		t.Fatalf("sample retained %d bytes", len(raw))
	}
	evidence := target["evidence"].(map[string]any)
	if evidence["truncated"] != true || evidence["sample_count"] != 0 {
		t.Fatalf("missing truncation: %v", evidence)
	}
}

func TestPreviewPanelStatusFailsClosed(t *testing.T) {
	for _, status := range []string{"invalid_query", "execution_error", "source_unavailable", "unresolved_variable", "unsupported_execution", "future_status"} {
		t.Run(status, func(t *testing.T) {
			panel := map[string]any{"classification": "query", "targets": []any{map[string]any{"status": "valid_with_data"}, map[string]any{"status": status}}}
			if got := previewPanelStatus(panel); got != "error" {
				t.Fatalf("status=%s", got)
			}
		})
	}
}

func TestPreviewResultSizeBoundary(t *testing.T) {
	report := map[string]any{"value": ""}
	empty, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []int{-1, 0, 1} {
		report["value"] = strings.Repeat("x", previewResultBytes-len(empty)+extra)
		raw, err := previewResult(report)
		if extra > 0 {
			if err == nil {
				t.Fatal("oversized result accepted")
			}
		} else if err != nil || len(raw) != previewResultBytes+extra {
			t.Fatalf("boundary %d: bytes=%d err=%v", extra, len(raw), err)
		}
	}
}

func TestPreviewSampleByteBoundary(t *testing.T) {
	for _, extra := range []int{-1, 0, 1} {
		evidence := map[string]any{"samples": []any{strings.Repeat("x", previewSampleBytes-4+extra)}, "sample_count": 1, "total_count": 1, "truncated": false}
		boundPreviewEvidence(map[string]any{"evidence": evidence})
		raw, err := json.Marshal(evidence["samples"])
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > previewSampleBytes {
			t.Errorf("boundary %d retained %d bytes", extra, len(raw))
		}
		want := 1
		if extra > 0 {
			want = 0
		}
		if evidence["sample_count"] != want {
			t.Errorf("boundary %d sample_count=%v want %d", extra, evidence["sample_count"], want)
		}
	}
}

func TestPreviewPanelsNormalizesDashboardShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prom_query_instant":
			_, _ = io.WriteString(w, `{"status":"success","data":{"result":[{"metric":{},"value":[1,"2"]}]}}`)
		case "/logs/api/v2/query_range/json":
			_, _ = io.WriteString(w, `{"status":"success","data":{"result":[]}}`)
		default:
			http.Error(w, "unexpected path", 404)
		}
	}))
	defer srv.Close()

	definition := map[string]any{
		"name": "Normalized Preview",
		"variables": []any{
			map[string]any{
				"target":   "env",
				"type":     "label",
				"source":   "env",
				"internal": false,
				"values":   nil,
			},
		},
		"panels": []any{
			map[string]any{
				"id":     "stat-with-logs-cfg",
				"name":   "Stat",
				"layout": map[string]any{"x": 0, "y": 0, "w": 12, "h": 4},
				"visualization": map[string]any{
					"type":        "stat",
					"logs_config": map[string]any{"sort_order": "desc"},
				},
				"queries": []any{
					map[string]any{
						"name":       "A",
						"type":       "range",
						"query_type": "promql",
						"telemetry":  "metrics",
						"legend":     map[string]any{"type": "auto", "value": ""},
						"expr":       "up",
						"index_type": "physical",
						"index_name": "",
					},
				},
			},
			map[string]any{
				"id":            "logs-with-stages",
				"name":          "Logs",
				"layout":        map[string]any{"x": 0, "y": 4, "w": 12, "h": 6},
				"visualization": map[string]any{"type": "logs", "logs_config": map[string]any{"columns": []any{"body"}, "sort_order": ""}},
				"queries": []any{
					map[string]any{
						"name":       "B",
						"type":       "range",
						"query_type": "log_json",
						"telemetry":  "logs",
						"legend":     map[string]any{"type": "auto", "value": ""},
						"expr": []any{
							map[string]any{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}},
						},
						"index_type": "physical",
						"index_name": "physical_index:foo",
					},
				},
			},
		},
	}

	parsed, errs := validateDashboardInput(ValidateDashboardArgs{
		DashboardDefinition: definition,
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	report, err := previewPanels(context.Background(), &validateExecutor{client: srv.Client(), cfg: testDashboardConfig(srv.URL)}, parsed)
	if err != nil {
		t.Fatal(err)
	}
	validation := report["validation"].(map[string]any)
	if defErr := validation["definition_error"]; defErr != nil {
		t.Fatalf("expected nil dashboard definition_error, got %v", defErr)
	}
	for i, raw := range report["panels"].([]any) {
		p := raw.(map[string]any)
		if defErr := p["definition_error"]; defErr != nil {
			t.Errorf("panel %d definition_error=%v", i, defErr)
		}
	}
	// Ensure previewPanels did not mutate the caller's definition map.
	vars := parsed.definition["variables"].([]any)[0].(map[string]any)
	if _, hasInternal := vars["internal"]; !hasInternal {
		t.Errorf("previewPanels mutated caller variables map")
	}
}
