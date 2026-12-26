package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// monitorUpstream answers like the alerts monitor API: label_filters is a
// comma-separated list of key:value pairs, and any other pair is a 400.
func monitorUpstream(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filters := r.URL.Query().Get("label_filters")
		mu.Lock()
		seen = append(seen, filters)
		mu.Unlock()
		if filters != "" {
			for _, pair := range strings.Split(filters, ",") {
				if !strings.Contains(pair, ":") {
					http.Error(w, "invalid format for query parameter: "+pair, http.StatusBadRequest)
					return
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"alert_rules":[{"rule_id":"rule-1","state":"normal"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// One case per call shape recorded in production (#831).
func TestAlertRuleStateCallShapes(t *testing.T) {
	const window = `"start_time":1718000000,"end_time":1718000600`
	cases := []struct {
		name        string
		args        string
		wantError   []string
		wantFilters string
	}{
		{
			name:      "no window, state filter",
			args:      `{"step":3600,"state":"firing"}`,
			wantError: []string{"start_time", "end_time", "get_current_time"},
		},
		{
			name:      "no window, rule name",
			args:      `{"step":300,"rule_name":"rule"}`,
			wantError: []string{"start_time", "end_time", "get_current_time"},
		},
		{
			name: "window and rule name",
			args: `{"step":300,` + window + `,"rule_name":"rule"}`,
		},
		{
			name:      "regex label filter",
			args:      `{"step":300,` + window + `,"rule_name":"rule","alert_group_id":"g","label_filters":"cluster=~\"a|b|c\""}`,
			wantError: []string{"label_filters", "=~", "key=value", "one call per value"},
		},
		{
			name:        "equality label filter",
			args:        `{"step":300,` + window + `,"rule_name":"rule","alert_group_id":"g","label_filters":"cluster=a"}`,
			wantFilters: "cluster:a",
		},
		{
			name: "window and alert group",
			args: `{"step":300,` + window + `,"alert_group_id":"g"}`,
		},
		{
			name: "omitted step uses default",
			args: `{` + window + `,"alert_group_id":"g"}`,
		},
	}
	relays := map[string]func(t *testing.T, upstream *httptest.Server, args string) *mcp.CallToolResult{
		"mcp": func(t *testing.T, upstream *httptest.Server, args string) *mcp.CallToolResult {
			cfg := testToolRegistrationConfig()
			cfg.APIBaseURL = upstream.URL
			cfg.ToolFilter.Tools = toolsets.Set{"get_alert_rule_state": {}}
			session := connectTestSession(t, cfg, upstream.Client())
			return callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_alert_rule_state", Arguments: json.RawMessage(args)})
		},
		"code mode": func(t *testing.T, upstream *httptest.Server, args string) *mcp.CallToolResult {
			cfg := testToolRegistrationConfig()
			cfg.APIBaseURL = upstream.URL
			tool := &mcp.Tool{Name: "get_alert_rule_state", InputSchema: alerting.AlertRuleStateInputSchema()}
			entry, err := buildCodeModeEntry(tool, alerting.NewAlertRuleStateHandler(upstream.Client(), cfg), func(string) bool { return true })
			if err != nil {
				t.Fatalf("buildCodeModeEntry: %v", err)
			}
			var in map[string]any
			if err := json.Unmarshal([]byte(args), &in); err != nil {
				t.Fatal(err)
			}
			result, err := entry.Call(context.Background(), in)
			if err != nil {
				t.Fatalf("Call: %v", err)
			}
			return result
		},
	}
	for _, tc := range cases {
		for relay, call := range relays {
			t.Run(relay+"/"+tc.name, func(t *testing.T) {
				upstream, seen := monitorUpstream(t)
				result := call(t, upstream, tc.args)
				if tc.wantError != nil {
					if !result.IsError {
						t.Fatalf("want tool error, got %s", toolResultText(result))
					}
					for _, fragment := range tc.wantError {
						if text := toolResultText(result); !strings.Contains(text, fragment) {
							t.Errorf("missing %q in tool error %q", fragment, text)
						}
					}
					if calls := seen(); len(calls) != 0 {
						t.Errorf("upstream called %d times, want 0", len(calls))
					}
					return
				}
				if result.IsError {
					t.Fatalf("unexpected tool error: %s", toolResultText(result))
				}
				for _, got := range seen() {
					if got != tc.wantFilters {
						t.Errorf("upstream label_filters = %q, want %q", got, tc.wantFilters)
					}
				}
			})
		}
	}
}

func TestAlertRuleStateDurationStringStep(t *testing.T) {
	upstream, _ := monitorUpstream(t)
	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = upstream.URL
	cfg.ToolFilter.Tools = toolsets.Set{"get_alert_rule_state": {}}
	session := connectTestSession(t, cfg, upstream.Client())
	result := callRegisteredTool(t, session, &mcp.CallToolParams{
		Name:      "get_alert_rule_state",
		Arguments: json.RawMessage(`{"start_time":1718000000,"end_time":1718000600,"step":"5m"}`),
	})
	if result.IsError {
		t.Fatalf("unexpected tool error for duration step: %s", toolResultText(result))
	}
}
