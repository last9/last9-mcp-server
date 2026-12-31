package alerts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestGetMonitorHistory_ForwardsFiltersAndDecodesRules(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	var gotQuery url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"start_time": 1718000000,
			"end_time": 1718000600,
			"step": 300,
			"rules": {
				"rule-1": [{"timestamp": 1718000000, "is_firing": 1}, {"timestamp": 1718000300, "is_firing": 0}]
			}
		}`))
	}))
	defer srv.Close()

	client := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL:   srv.URL,
		OrgSlug:      "test-org",
		TokenManager: &auth.TokenManager{AccessToken: "mock-token", ExpiresAt: time.Now().Add(time.Hour)},
	})
	resp, err := GetMonitorHistory(context.Background(), client, GetMonitorHistoryInput{
		StartTime:      1718000000,
		EndTime:        1718000600,
		Step:           300,
		RuleID:         "rule-1",
		AlertGroupID:   "group-1",
		RuleName:       "latency",
		AlertGroupName: "api",
		LabelFilters:   "env:prod",
		State:          "firing",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/alerts/monitor/history") {
		t.Errorf("path = %q, want suffix /alerts/monitor/history", gotPath)
	}
	for k, want := range map[string]string{
		"start_time":       "1718000000",
		"end_time":         "1718000600",
		"step":             "300",
		"rule_id":          "rule-1",
		"alert_group_id":   "group-1",
		"rule_name":        "latency",
		"alert_group_name": "api",
		"label_filters":    "env:prod",
		"state":            "firing",
	} {
		if got := gotQuery.Get(k); got != want {
			t.Errorf("query %s = %q, want %q", k, got, want)
		}
	}
	if len(resp.Rules["rule-1"]) != 2 || resp.Rules["rule-1"][0].IsFiring != 1 || resp.Rules["rule-1"][1].IsFiring != 0 {
		t.Errorf("unexpected rules response: %+v", resp.Rules)
	}
}

func TestGetMonitorHistory_RejectsMissingRules(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"start_time": 1718000000, "end_time": 1718000600, "step": 300}`))
	}))
	defer srv.Close()

	client := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL:   srv.URL,
		OrgSlug:      "test-org",
		TokenManager: &auth.TokenManager{AccessToken: "mock-token", ExpiresAt: time.Now().Add(time.Hour)},
	})
	_, err := GetMonitorHistory(context.Background(), client, GetMonitorHistoryInput{
		StartTime: 1718000000, EndTime: 1718000600, Step: 300,
	})
	if err == nil || !strings.Contains(err.Error(), "response has no rules") {
		t.Fatalf("want missing-rules error, got %v", err)
	}
}
