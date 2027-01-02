package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectBudgetSession serves one registered tool against a fake upstream,
// so the response budget runs exactly as it does in production.
func connectBudgetSession(t *testing.T, tool string, upstream http.HandlerFunc) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)

	server := newRegisterTestServer(t)
	cfg := models.Config{
		APIBaseURL:        srv.URL,
		GrafanaAPIBaseURL: srv.URL,
		TokenManager:      &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
		ToolFilter:        toolsets.Filter{Tools: toolsets.Set{tool: {}}},
	}
	if _, err := registerTools(server, cfg, srv.Client()); err != nil {
		t.Fatal(err)
	}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callBudgetTool(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	if res.IsError {
		t.Fatalf("call %s returned an error result: %s", tool, toolResultText(res))
	}
	return toolResultText(res)
}

func TestResponseBudgetKeepsDashboardPagingComplete(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "2000")
	const total = 120
	dashboards := make([]map[string]any, total)
	for i := range dashboards {
		dashboards[i] = map[string]any{"id": fmt.Sprintf("dash-%03d", i), "name": fmt.Sprintf("Dashboard %03d", i), "updated_at": "2026-01-01T00:00:00Z", "created_by": "owner@example.com"}
	}
	session := connectBudgetSession(t, "list_dashboards", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != constants.EndpointDashboards {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(dashboards)
	})

	seen := followDashboardCursors(t, session, 2000, total)
	for i := range total {
		if id := fmt.Sprintf("dash-%03d", i); seen[id] != 1 {
			t.Errorf("%s seen %d times, want once", id, seen[id])
		}
	}
}

// A dashboard that alone exceeds the budget must not end paging: the page
// keeps it (name shortened) and its cursor, so later dashboards stay reachable.
func TestResponseBudgetPagesPastOversizedDashboard(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "2000")
	dashboards := []map[string]any{
		{"id": "dash-long", "name": strings.Repeat("n", 3000)},
		{"id": "dash-short", "name": "Short"},
	}
	session := connectBudgetSession(t, "list_dashboards", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(dashboards)
	})

	seen := followDashboardCursors(t, session, 2000, len(dashboards))
	for _, id := range []string{"dash-long", "dash-short"} {
		if seen[id] != 1 {
			t.Errorf("%s seen %d times, want once", id, seen[id])
		}
	}
}

// get_alert_config prints its cursor before the rules, so a page the budget
// cut would point past the rules it dropped. Every rule must be listed once.
func TestResponseBudgetKeepsAlertConfigPagingComplete(t *testing.T) {
	for name, tc := range map[string]struct {
		budget         string
		firstRuleLen   int
		firstRuleProps int
	}{
		"default budget":                      {budget: "", firstRuleLen: 0},
		"small budget":                        {budget: "2000", firstRuleLen: 0},
		"small budget, oversized rule":        {budget: "2000", firstRuleLen: 3000},
		"small budget, many short properties": {budget: "2000", firstRuleProps: 80},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(maxToolResponseBytesEnv, tc.budget)
			rules := make([]alerting.AlertRule, 30)
			for i := range rules {
				rules[i] = alerting.AlertRule{
					ID:         fmt.Sprintf("rule-%03d", i),
					RuleName:   fmt.Sprintf("Checkout latency %03d", i),
					Expression: "latency > 500",
					Properties: map[string]any{"description": strings.Repeat("d", 120)},
				}
			}
			rules[0].RuleName = strings.Repeat("n", max(tc.firstRuleLen, 1))
			for i := range tc.firstRuleProps {
				rules[0].Properties[fmt.Sprintf("custom_property_%02d", i)] = "short value"
			}
			session := connectBudgetSession(t, "get_alert_config", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case constants.EndpointAlertRules:
					_ = json.NewEncoder(w).Encode(rules)
				case constants.EndpointNotificationSettings:
					_, _ = w.Write([]byte("[]"))
				default:
					http.Error(w, "not found", http.StatusNotFound)
				}
			})

			seen := map[string]int{}
			args := map[string]any{}
			for page := 0; page <= len(rules); page++ {
				text := callBudgetTool(t, session, "get_alert_config", args)
				if strings.Contains(text, "[TRUNCATED:") {
					t.Errorf("page %d was cut by the budget; its rules must fit whole or shortened:\n%.300s", page, text)
				}
				for _, m := range alertRuleIDLine.FindAllStringSubmatch(text, -1) {
					seen[m[1]]++
				}
				m := alertCursor.FindStringSubmatch(text)
				if m == nil {
					break
				}
				args = map[string]any{"cursor": m[1]}
			}
			for _, rule := range rules {
				if seen[rule.ID] != 1 {
					t.Errorf("%s seen %d times, want once", rule.ID, seen[rule.ID])
				}
			}
		})
	}
}

var (
	alertRuleIDLine = regexp.MustCompile(`(?m)^  ID: (\S+)$`)
	alertCursor     = regexp.MustCompile(`cursor="([^"]+)"`)
)

// A budget too small for the _truncation envelope must not cut results into
// unmarked, invalid JSON: it is raised to the smallest budget that fits one.
func TestResponseBudgetTinyBudgetKeepsResultsValid(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "50")
	session := connectBudgetSession(t, "get_current_time", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upstream request %s", r.URL.Path)
	})

	text := callBudgetTool(t, session, "get_current_time", map[string]any{})
	if !json.Valid([]byte(text)) {
		t.Fatalf("get_current_time returned invalid JSON under a 50-byte budget: %q", text)
	}
}

// followDashboardCursors pages list_dashboards until next_cursor runs out,
// checking each page fits the budget, and counts every dashboard ID seen.
func followDashboardCursors(t *testing.T, session *mcp.ClientSession, budget, total int) map[string]int {
	t.Helper()
	seen := map[string]int{}
	args := map[string]any{}
	for page := 0; page <= total; page++ {
		text := callBudgetTool(t, session, "list_dashboards", args)
		if len(text) > budget {
			t.Fatalf("page %d is %d bytes, over the %d-byte budget", page, len(text), budget)
		}
		var body struct {
			Dashboards []struct {
				ID string `json:"id"`
			} `json:"dashboards"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(text), &body); err != nil {
			t.Fatalf("page %d is not JSON: %v\n%s", page, err, text)
		}
		for _, d := range body.Dashboards {
			seen[d.ID]++
		}
		if body.NextCursor == "" {
			break
		}
		args = map[string]any{"cursor": body.NextCursor}
	}
	return seen
}

func TestResponseBudgetKeepsNestedGrafanaDashboardValidJSON(t *testing.T) {
	for _, titleLen := range []int{100, 140_000} {
		t.Run(fmt.Sprintf("title_%d", titleLen), func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"dashboard": map[string]any{
					"uid":    "abc",
					"title":  "Checkout",
					"panels": []any{map[string]any{"id": 1, "title": strings.Repeat("p", titleLen)}},
				},
				"meta": map[string]any{"slug": "checkout"},
			})
			if err != nil {
				t.Fatal(err)
			}
			session := connectBudgetSession(t, "grafana_get_dashboard", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(body)
			})

			text := callBudgetTool(t, session, "grafana_get_dashboard", map[string]any{"uid": "abc", "full_json": true})

			if len(text) > defaultMaxToolResponseBytes {
				t.Fatalf("got %d bytes, over the default budget", len(text))
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("response is not valid JSON: %v", err)
			}
			_, truncated := got[truncationKey]
			if truncated != (titleLen > defaultMaxToolResponseBytes) {
				t.Fatalf("_truncation present = %v for a %d-byte title", truncated, titleLen)
			}
			if _, ok := got["dashboard"].(map[string]any); !ok {
				t.Fatalf("dashboard object missing from %s", text[:min(len(text), 200)])
			}
		})
	}
}
