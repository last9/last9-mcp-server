package alerting

import (
	"context"
	"encoding/json"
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
