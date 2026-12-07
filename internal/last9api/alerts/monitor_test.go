package alerts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestGetMonitorRequestAndResponse(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		got = r
		_, _ = io.WriteString(w, `{"alert_rules":[{"rule_id":"r1","state":"firing","alerts":[{"state":"firing"},{"state":"resolved"}]}]}`)
	}))
	t.Cleanup(srv.Close)
	cfg := models.Config{
		APIBaseURL:   srv.URL,
		Region:       "ap-south-1",
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	}

	resp, err := GetMonitor(context.Background(), last9api.NewClient(srv.Client(), cfg), GetMonitorInput{Timestamp: 1700000000, Window: 900})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.AlertRules) != 1 || resp.AlertRules[0].RuleID != "r1" || len(resp.AlertRules[0].Alerts) != 2 || resp.AlertRules[0].Alerts[1].State != "resolved" {
		t.Errorf("alert rules = %+v", resp.AlertRules)
	}
	q := got.URL.Query()
	if got.Method != http.MethodGet || got.URL.Path != "/alerts/monitor" || q.Get("timestamp") != "1700000000" || q.Get("window") != "900" {
		t.Errorf("request = %s %s", got.Method, got.URL)
	}
	if len(q) != 2 {
		t.Errorf("query = %v, want only timestamp and window when no filter is set", q)
	}
}

func TestGetMonitorForwardsFilters(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = io.WriteString(w, `{"alert_rules":[]}`)
	}))
	t.Cleanup(srv.Close)
	cfg := models.Config{
		APIBaseURL:   srv.URL,
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	}

	_, err := GetMonitor(context.Background(), last9api.NewClient(srv.Client(), cfg), GetMonitorInput{
		Timestamp: 1700000000, Window: 60,
		AlertGroupID: "g1", RuleName: "cpu.*", AlertGroupName: "infra", LabelFilters: "env=prod,team=core", State: "firing",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := url.Values{
		"timestamp": {"1700000000"}, "window": {"60"},
		"alert_group_id": {"g1"}, "rule_name": {"cpu.*"}, "alert_group_name": {"infra"},
		"label_filters": {"env=prod,team=core"}, "state": {"firing"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("query = %v, want %v", got, want)
	}
}

func TestGetMonitorDetailsReplacesNullMapsWithEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"alert_rules":[
			{"rule_id":"null_maps","rule_properties":null,"alerts":[{"annotations":null,"group_labels":null}]},
			{"rule_id":"absent_maps","alerts":[{}]},
			{"rule_id":"set_maps","rule_properties":{"k":"v"},"alerts":[{"annotations":{"a":"1"},"group_labels":{"g":"2"}}]}]}`)
	}))
	t.Cleanup(srv.Close)
	cfg := models.Config{
		APIBaseURL:   srv.URL,
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	}

	resp, err := GetMonitorDetails(context.Background(), last9api.NewClient(srv.Client(), cfg), GetMonitorInput{Timestamp: 1700000000, Window: 60})
	if err != nil {
		t.Fatal(err)
	}
	empty := map[string]interface{}{}
	want := map[string][3]map[string]interface{}{
		"null_maps":   {empty, empty, empty},
		"absent_maps": {empty, empty, empty},
		"set_maps":    {{"k": "v"}, {"a": "1"}, {"g": "2"}},
	}
	for _, rule := range resp.AlertRules {
		got := [3]map[string]interface{}{rule.RuleProperties, rule.Alerts[0].Annotations, rule.Alerts[0].GroupLabels}
		// DeepEqual tells a nil map from an empty one, which is the point here.
		if !reflect.DeepEqual(got, want[rule.RuleID]) {
			t.Errorf("%s: rule_properties, annotations, group_labels = %#v, want %#v", rule.RuleID, got, want[rule.RuleID])
		}
	}
	if len(resp.AlertRules) != len(want) {
		t.Errorf("got %d rules, want %d", len(resp.AlertRules), len(want))
	}
}

func TestGetMonitorRejectsMissingRules(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantErr    string
	}{
		{"empty_list", `{"alert_rules":[]}`, http.StatusOK, ""},
		{"empty_200", "", http.StatusOK, "empty response body"},
		{"empty_204", "", http.StatusNoContent, "empty response body"},
		{"empty_object", `{}`, http.StatusOK, "no alert_rules"},
		{"null_rules", `{"alert_rules":null}`, http.StatusOK, "no alert_rules"},
		{"trailing_garbage", `{"alert_rules":[]}broken`, http.StatusOK, "decode response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			cfg := models.Config{
				APIBaseURL:   srv.URL,
				TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
			}
			resp, err := GetMonitor(context.Background(), last9api.NewClient(srv.Client(), cfg), GetMonitorInput{Timestamp: 1700000000, Window: 60})
			if tc.wantErr == "" {
				if err != nil || resp.AlertRules == nil {
					t.Fatalf("want empty non-nil rules, got %+v, %v", resp, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
