package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testExplainAlertConfig(serverURL string) models.Config {
	return models.Config{
		APIBaseURL:        serverURL,
		PrometheusReadURL: serverURL,
		Region:            "ap-south-1",
		OrgSlug:           "acme",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestExplainAlertHandler_ValidationError(t *testing.T) {
	handler := NewExplainAlertHandler(http.DefaultClient, testExplainAlertConfig("https://last9.example"))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected tool error when rule_id and rule_name are omitted")
	}
}

func TestExplainAlertHandler_ComposesTriageBundle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor/history") || strings.Contains(r.URL.Path, "alert_rules"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rule_id":   "rule-1",
				"rule_name": "High Error Rate",
				"state":     "firing",
			})
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": time.Now().Unix(),
				"window":    900,
				"alert_rules": []any{
					map[string]any{"rule_id": "rule-1", "rule_name": "High Error Rate", "state": "firing", "alerts": []any{map[string]any{"state": "firing"}}},
					map[string]any{"rule_id": "rule-2", "rule_name": "DB Latency", "state": "firing", "alerts": []any{map[string]any{"state": "firing"}}},
				},
			})
		case strings.Contains(r.URL.Path, "query_range") || strings.Contains(r.URL.Path, "/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "matrix",
					"result": []any{
						map[string]any{
							"metric": map[string]string{"event_name": "deploy", "summary": "v1.2.3"},
							"values": []any{[]any{float64(time.Now().Unix() - 60), "1"}},
						},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleID:          "rule-1",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %v", res.Content[0].(*mcp.TextContent).Text)
	}

	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if out["window"] == nil {
		t.Fatalf("expected window in response")
	}
	if _, ok := out["next_tools"]; !ok {
		t.Fatalf("expected next_tools in response")
	}
	siblings, _ := out["correlated_alerts"].([]any)
	if len(siblings) != 1 {
		t.Fatalf("expected 1 sibling alert (excluding rule-1), got %d (warnings=%v)", len(siblings), out["warnings"])
	}
}

func TestExplainAlertHandler_PartialFailureReturnsWarnings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/query") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream error"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"alert_rules": []any{}})
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleName:        "High Latency",
		LookbackMinutes: 30,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected partial response, got tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	warnings, _ := out["warnings"].([]any)
	if len(warnings) == 0 {
		t.Fatalf("expected warnings when change events endpoint failed")
	}
}

func TestExplainAlertHandler_AnchorsChangeEventsToFiringTime(t *testing.T) {
	firingTS := time.Date(2024, 6, 10, 6, 18, 20, 0, time.UTC).Unix()
	preTS := time.Date(2024, 6, 10, 6, 16, 40, 0, time.UTC).Unix()
	postTS := time.Date(2024, 6, 10, 6, 20, 0, 0, time.UTC).Unix()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor/history"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"start_time": preTS,
				"end_time":   postTS,
				"step":       60,
				"rules": map[string]any{
					"rule-1": []any{
						map[string]any{"timestamp": float64(firingTS), "is_firing": float64(1)},
					},
				},
			})
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			tsParam := r.URL.Query().Get("timestamp")
			state := "normal"
			if tsParam != "" {
				var tsInt int64
				if err := json.Unmarshal([]byte(tsParam), &tsInt); err == nil && tsInt >= firingTS {
					state = "firing"
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"alert_rules": []any{
					map[string]any{"rule_id": "rule-1", "state": state},
				},
			})
		default:
			// Return both pre-firing and post-firing samples; handler must filter via window [firing-2h, firing].
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{
					"metric": map[string]string{"event_name": "deploy"},
					"values": []any{
						[]any{float64(preTS), "1"},
						[]any{float64(postTS), "1"},
					},
				},
			})
		}
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleID:       "rule-1",
		StartTimeISO: "2024-06-10T06:13:20Z",
		EndTimeISO:   "2024-06-10T06:22:20Z",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ce, _ := out["change_events"].(map[string]any)
	win, _ := ce["window"].(map[string]any)
	if win["end_time_iso"] != "2024-06-10T06:18:20Z" {
		t.Fatalf("expected change_events window end anchored to firing time 2024-06-10T06:18:20Z, got %v", win["end_time_iso"])
	}
	events, _ := ce["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("expected 1 pre-firing change event series, got %d", len(events))
	}
	vals, _ := events[0].(map[string]any)["values"].([]any)
	if len(vals) != 1 {
		t.Fatalf("expected only pre-firing sample (post-firing excluded), got %d samples: %v", len(vals), vals)
	}
}

func TestExplainAlertHandler_ExcludesBusyTargetAndRuleNameOnly(t *testing.T) {
	targetInstances := make([]any, 11)
	for i := range targetInstances {
		targetInstances[i] = map[string]any{"state": "firing"}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"alert_rules": []any{
					map[string]any{"rule_id": "target-id", "rule_name": "Target", "state": "firing", "alerts": targetInstances},
					map[string]any{"rule_id": "sibling-id", "rule_name": "Sibling", "state": "firing", "alerts": []any{map[string]any{"state": "firing"}}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	for _, tc := range []struct {
		name string
		args ExplainAlertArgs
	}{
		{name: "by_id", args: ExplainAlertArgs{RuleID: "target-id", LookbackMinutes: 60}},
		{name: "by_name_only", args: ExplainAlertArgs{RuleName: "target", LookbackMinutes: 60}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, tc.args)
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			var out map[string]any
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			siblings, _ := out["correlated_alerts"].([]any)
			if len(siblings) != 1 {
				t.Fatalf("expected 1 sibling, got %d (%v)", len(siblings), siblings)
			}
			if siblings[0].(map[string]any)["rule_id"] != "sibling-id" {
				t.Fatalf("expected sibling-id, got %v", siblings[0])
			}
		})
	}
}

func TestExplainAlertHandler_RuleNameMatchingSeveralRulesExcludesAllByName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor/history"):
			// rule_name is a regex filter, so history can return several rules.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rules": map[string]any{
					"target-a": []any{map[string]any{"timestamp": float64(time.Now().Unix() - 60), "is_firing": float64(1)}},
					"target-b": []any{map[string]any{"timestamp": float64(time.Now().Unix() - 60), "is_firing": float64(1)}},
				},
			})
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"alert_rules": []any{
					map[string]any{"rule_id": "target-a", "rule_name": "Target", "state": "firing"},
					map[string]any{"rule_id": "target-b", "rule_name": "Target", "state": "firing"},
					map[string]any{"rule_id": "sibling-id", "rule_name": "Sibling", "state": "firing"},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	// Map iteration order picks the adopted key at random; repeat to expose it.
	for range 20 {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{RuleName: "Target", LookbackMinutes: 60})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		siblings, _ := out["correlated_alerts"].([]any)
		if len(siblings) != 1 || siblings[0].(map[string]any)["rule_id"] != "sibling-id" {
			t.Fatalf("expected only sibling-id, got %v", siblings)
		}
	}
}

func TestExplainAlertHandler_EmptyRuleStateMatchSurfacesNote(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor/history"):
			_ = json.NewEncoder(w).Encode(map[string]any{"rules": map[string]any{}})
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			_ = json.NewEncoder(w).Encode(map[string]any{"alert_rules": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{RuleName: "Missing", LookbackMinutes: 60})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	warnings, _ := out["warnings"].([]any)
	for _, w := range warnings {
		if strings.Contains(w.(string), "alert_rule_state: Note: No alert rules matched") {
			return
		}
	}
	t.Fatalf("expected empty-match note from alert_rule_state in warnings, got %v", warnings)
}

func TestExplainAlertHandler_CorrelatedAlertTimeoutSurfacesWarning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/alerts/monitor") {
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte("timed out"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{}}})
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleID:          "rule-1",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	warnings, _ := out["warnings"].([]any)
	found := false
	for _, w := range warnings {
		if strings.Contains(w.(string), "correlated_alerts:") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected correlated_alerts warning, got %v", warnings)
	}
}

func TestExplainAlertHandler_DecodeToolJSONResultPreservesExtraNotes(t *testing.T) {
	partialRes := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: `{"rule-1":[{"timestamp":1718000000,"is_firing":1}]}`},
			&mcp.TextContent{Text: "Partial history: 1 of 4 snapshots returned."},
		},
	}
	parsed, warnings := decodeToolJSONResult(partialRes, nil, "alert_rule_state")
	if parsed == nil || len(warnings) != 1 || !strings.Contains(warnings[0], "Partial history") {
		t.Fatalf("expected parsed JSON + partial history warning, got parsed=%v warnings=%v", parsed, warnings)
	}

	emptyRes := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "No evaluation history found for rule-1."},
		},
	}
	_, emptyWarnings := decodeToolJSONResult(emptyRes, nil, "alert_rule_state")
	if len(emptyWarnings) != 1 || !strings.Contains(emptyWarnings[0], "No evaluation history") {
		t.Fatalf("expected empty diagnostic warning, got %v", emptyWarnings)
	}
}

func TestExplainAlertHandler_BoundsChangeEventSamplesAndBytes(t *testing.T) {
	now := time.Now().Unix()
	values := make([]any, 2000)
	for i := range values {
		values[i] = []any{float64(now - int64(2000-i)), "1"}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			_ = json.NewEncoder(w).Encode(map[string]any{"alert_rules": []any{}})
		default:
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{
					"metric": map[string]string{"event_name": "deploy"},
					"values": values,
				},
			})
		}
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleID:          "rule-1",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	raw := res.Content[0].(*mcp.TextContent).Text
	if len(raw) > 20000 {
		t.Fatalf("expected bounded payload, got %d bytes", len(raw))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ce, _ := out["change_events"].(map[string]any)
	if ce["truncated"] != true {
		t.Fatalf("expected change_events.truncated=true, got %v", ce["truncated"])
	}
}

func TestExplainAlertHandler_DisclosesCorrelatedAlertWindowClamp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"alert_rules": []any{}})
	}))
	defer server.Close()

	handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleID:       "rule-1",
		StartTimeISO: "2024-06-10T04:22:20Z",
		EndTimeISO:   "2024-06-10T06:22:20Z",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out["correlated_alerts_window"] == nil {
		t.Fatalf("expected correlated_alerts_window when 2h range is clamped")
	}
	warnings, _ := out["warnings"].([]any)
	found := false
	for _, w := range warnings {
		if strings.Contains(w.(string), "correlated_alerts: requested window exceeded") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected clamp disclosure warning, got %v", warnings)
	}
}

func TestExplainAlertHandler_DisclosesCorrelatedAlertCaps(t *testing.T) {
	runWithSiblings := func(t *testing.T, siblingCount, instanceCount int) map[string]any {
		t.Helper()
		instances := make([]any, instanceCount)
		for i := range instances {
			instances[i] = map[string]any{"state": "firing"}
		}
		rules := make([]any, siblingCount)
		for i := range rules {
			rules[i] = map[string]any{"rule_id": fmt.Sprintf("sibling-%d", i), "rule_name": "Sibling", "state": "firing", "alerts": instances}
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"alert_rules": rules})
		}))
		defer server.Close()

		handler := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{RuleID: "rule-1", LookbackMinutes: 60})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out
	}

	t.Run("at caps", func(t *testing.T) {
		out := runWithSiblings(t, explainAlertMaxCorrelated, explainAlertMaxSiblingInstances)
		if siblings, _ := out["correlated_alerts"].([]any); len(siblings) != explainAlertMaxCorrelated {
			t.Fatalf("expected %d siblings, got %d", explainAlertMaxCorrelated, len(siblings))
		}
		if explainAlertHasWarning(out, "correlated_alerts: showing") {
			t.Fatalf("nothing was dropped; unexpected cap warning: %v", out["warnings"])
		}
	})

	t.Run("over caps", func(t *testing.T) {
		out := runWithSiblings(t, explainAlertMaxCorrelated+1, explainAlertMaxSiblingInstances+1)
		siblings, _ := out["correlated_alerts"].([]any)
		if len(siblings) != explainAlertMaxCorrelated {
			t.Fatalf("expected %d siblings, got %d", explainAlertMaxCorrelated, len(siblings))
		}
		if alerts, _ := siblings[0].(map[string]any)["alerts"].([]any); len(alerts) != explainAlertMaxSiblingInstances {
			t.Fatalf("expected %d instances per sibling, got %d", explainAlertMaxSiblingInstances, len(alerts))
		}
		if !explainAlertHasWarning(out, fmt.Sprintf("correlated_alerts: showing %d of %d firing rules", explainAlertMaxCorrelated, explainAlertMaxCorrelated+1)) {
			t.Fatalf("expected rule cap warning, got %v", out["warnings"])
		}
		if !explainAlertHasWarning(out, fmt.Sprintf("up to %d instances per rule", explainAlertMaxSiblingInstances)) {
			t.Fatalf("expected instance cap warning, got %v", out["warnings"])
		}
	})
}

func explainAlertSample(hh, mm int, firing float64) map[string]any {
	ts := time.Date(2024, 6, 10, hh, mm, 0, 0, time.UTC).Unix()
	return map[string]any{"timestamp": float64(ts), "is_firing": firing}
}

// runExplainAlertHistory calls explain_alert over 06:00–06:30 with the given rule history.
func runExplainAlertHistory(t *testing.T, rules map[string]any) map[string]any {
	t.Helper()
	return runExplainAlertHistoryWithChanges(t, rules, []any{})
}

// runExplainAlertHistoryWithChanges also serves changes as the change-event series.
func runExplainAlertHistoryWithChanges(t *testing.T, rules map[string]any, changes []any) map[string]any {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor/history"):
			_ = json.NewEncoder(w).Encode(map[string]any{"step": 60, "rules": rules})
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			_ = json.NewEncoder(w).Encode(map[string]any{"alert_rules": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(changes)
		}
	}))
	defer server.Close()

	res, _, err := NewExplainAlertHandler(server.Client(), testExplainAlertConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, ExplainAlertArgs{
		RuleName:     "cpu",
		StartTimeISO: "2024-06-10T06:00:00Z",
		EndTimeISO:   "2024-06-10T06:30:00Z",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func explainAlertChangeWindowEnd(out map[string]any) any {
	ce, _ := out["change_events"].(map[string]any)
	win, _ := ce["window"].(map[string]any)
	return win["end_time_iso"]
}

func explainAlertHasWarning(out map[string]any, substr string) bool {
	warnings, _ := out["warnings"].([]any)
	for _, w := range warnings {
		if s, _ := w.(string); strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

func TestExplainAlertHandler_AnchorsChangeEventsToLatestFiringEpisode(t *testing.T) {
	out := runExplainAlertHistory(t, map[string]any{
		"rule-1": []any{
			explainAlertSample(6, 0, 1),
			explainAlertSample(6, 10, 0),
			explainAlertSample(6, 20, 1),
			explainAlertSample(6, 25, 1),
		},
	})
	if got := explainAlertChangeWindowEnd(out); got != "2024-06-10T06:20:00Z" {
		t.Fatalf("change window end = %v, want start of latest episode 2024-06-10T06:20:00Z", got)
	}
	if explainAlertHasWarning(out, "already active at the first sample") {
		t.Fatalf("episode start is bounded by a normal sample; unexpected warning: %v", out["warnings"])
	}
	if fi := explainAlertFiringInterval(out); fi["after_iso"] != "2024-06-10T06:10:00Z" {
		t.Fatalf("firing_interval = %v, want after_iso 2024-06-10T06:10:00Z", fi)
	}
}

func TestExplainAlertHandler_AnchorsResolvedEpisodeAndUsesLatestAcrossRules(t *testing.T) {
	out := runExplainAlertHistory(t, map[string]any{
		"rule-a": []any{
			explainAlertSample(6, 25, 0),
			explainAlertSample(6, 5, 0),
			explainAlertSample(6, 15, 1),
			explainAlertSample(6, 20, 1),
		},
		"rule-b": []any{
			explainAlertSample(6, 5, 0),
			explainAlertSample(6, 10, 1),
			explainAlertSample(6, 25, 0),
		},
	})
	if got := explainAlertChangeWindowEnd(out); got != "2024-06-10T06:15:00Z" {
		t.Fatalf("change window end = %v, want latest episode start 2024-06-10T06:15:00Z", got)
	}
}

func TestExplainAlertHandler_WarnsWhenEpisodeStartPrecedesSamples(t *testing.T) {
	out := runExplainAlertHistory(t, map[string]any{
		"rule-1": []any{
			explainAlertSample(6, 0, 1),
			explainAlertSample(6, 10, 1),
		},
	})
	if got := explainAlertChangeWindowEnd(out); got != "2024-06-10T06:00:00Z" {
		t.Fatalf("change window end = %v, want first observed firing sample 2024-06-10T06:00:00Z", got)
	}
	if !explainAlertHasWarning(out, "already active at the first sample") {
		t.Fatalf("expected a warning that the episode start precedes the samples, got %v", out["warnings"])
	}
	fi := explainAlertFiringInterval(out)
	if _, ok := fi["after_iso"]; ok || fi["by_iso"] != "2024-06-10T06:00:00Z" {
		t.Fatalf("firing_interval = %v, want only by_iso 2024-06-10T06:00:00Z (no lower bound)", fi)
	}
}

func explainAlertFiringInterval(out map[string]any) map[string]any {
	ce, _ := out["change_events"].(map[string]any)
	fi, _ := ce["firing_interval"].(map[string]any)
	return fi
}

func TestExplainAlertHandler_EpisodeBoundaryBetweenSamplesIsUncertain(t *testing.T) {
	out := runExplainAlertHistory(t, map[string]any{"rule-1": []any{
		explainAlertSample(6, 0, 0), explainAlertSample(6, 10, 1),
	}})
	if !explainAlertHasWarning(out, "may have started earlier") {
		t.Fatalf("expected sampled-boundary uncertainty, got %v", out["warnings"])
	}
	fi := explainAlertFiringInterval(out)
	if fi["after_iso"] != "2024-06-10T06:00:00Z" || fi["by_iso"] != "2024-06-10T06:10:00Z" {
		t.Fatalf("firing_interval = %v, want after 06:00 and by 06:10", fi)
	}
}

func TestExplainAlertHandler_MarksChangesInsideFiringInterval(t *testing.T) {
	at := func(mm int) float64 { return float64(time.Date(2024, 6, 10, 6, mm, 0, 0, time.UTC).Unix()) }
	series := func(name string, ts float64) map[string]any {
		return map[string]any{"metric": map[string]string{"event_name": name}, "values": []any{[]any{ts, "1"}}}
	}
	// Repeated episodes: the latest starts between 06:20 (normal) and 06:25 (firing).
	out := runExplainAlertHistoryWithChanges(t, map[string]any{"rule-1": []any{
		explainAlertSample(6, 5, 0), explainAlertSample(6, 10, 1),
		explainAlertSample(6, 20, 0), explainAlertSample(6, 25, 1),
	}}, []any{
		series("before", at(19)),
		series("boundary", at(20)),
		series("inside", at(22)),
	})

	ce, _ := out["change_events"].(map[string]any)
	events, _ := ce["events"].([]any)
	marked := map[string]bool{}
	for _, e := range events {
		ev, _ := e.(map[string]any)
		metric, _ := ev["metric"].(map[string]any)
		name, _ := metric["event_name"].(string)
		marked[name], _ = ev["may_follow_firing"].(bool)
	}
	want := map[string]bool{"before": false, "boundary": false, "inside": true}
	if len(marked) != len(want) {
		t.Fatalf("events = %v, want %v", marked, want)
	}
	for name, w := range want {
		if marked[name] != w {
			t.Fatalf("may_follow_firing[%s] = %v, want %v (all: %v)", name, marked[name], w, marked)
		}
	}
	if got := ce["events_in_firing_interval"]; got != float64(1) {
		t.Fatalf("events_in_firing_interval = %v, want 1", got)
	}
}
