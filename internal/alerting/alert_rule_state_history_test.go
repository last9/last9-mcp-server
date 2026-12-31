package alerting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAlertRuleStateHandler_UsesSingleHistoryEndpoint(t *testing.T) {
	var calls atomic.Int64
	var mu sync.Mutex
	var gotPath string
	var gotQuery url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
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
				"rule-1": [
					{"timestamp": 1718000000, "is_firing": 1},
					{"timestamp": 1718000300, "is_firing": 0}
				]
			}
		}`))
	}))
	defer srv.Close()

	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	res, _, err := handler(context.Background(), req, AlertRuleStateRequest{
		RuleID:         "rule-1",
		AlertGroupID:   "group-1",
		RuleName:       "latency",
		AlertGroupName: "api",
		LabelFilters:   "env=prod",
		State:          "firing",
		StartTime:      ts(1718000000),
		EndTime:        ts(1718000600),
		Step:           300,
	})
	if err != nil || res.IsError {
		t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
	if !strings.HasSuffix(gotPath, "/alerts/monitor/history") {
		t.Fatalf("path = %q, want suffix /alerts/monitor/history", gotPath)
	}
	if got := gotQuery.Get("label_filters"); got != "env:prod" {
		t.Errorf("label_filters = %q, want env:prod", got)
	}
	decoded := decodeAlertRuleStateResult(t, res)
	if len(decoded["rule-1"]) != 2 || decoded["rule-1"][0].TimestampLocal != "2024-06-10T11:43:20+05:30" {
		t.Errorf("unexpected decoded result: %+v", decoded)
	}
}

func TestAlertRuleStateHandler_EmptyHistoryReturnsNonErrorWithNote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"start_time":1718000000,"end_time":1718000600,"step":300,"rules":{}}`))
	}))
	defer srv.Close()

	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		RuleID: "missing", StartTime: ts(1718000000), EndTime: ts(1718000600), Step: 300,
	})
	if err != nil || res.IsError {
		t.Fatalf("want non-error empty result, got err=%v res=%+v", err, res)
	}
	if got := decodeAlertRuleStateResult(t, res); len(got) != 0 {
		t.Fatalf("want empty map, got %+v", got)
	}
	if len(res.Content) != 2 || !strings.Contains(res.Content[1].(*mcp.TextContent).Text, "No alert rules matched") {
		t.Fatalf("want guidance note, got %+v", res.Content)
	}
}

func TestAlertRuleStateHandler_FallsBackToMonitorOn404(t *testing.T) {
	var historyCalls, monitorCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			historyCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		monitorCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"alert_rules":[{"rule_id":"r1","state":"firing"}]}`))
	}))
	defer srv.Close()

	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
	})
	if err != nil || res.IsError {
		t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
	}
	if historyCalls.Load() != 1 || monitorCalls.Load() != 2 {
		t.Fatalf("historyCalls=%d monitorCalls=%d, want 1 and 2", historyCalls.Load(), monitorCalls.Load())
	}
	if len(decodeAlertRuleStateResult(t, res)["r1"]) != 2 {
		t.Fatalf("expected 2 datapoints from fallback")
	}
}

func TestAlertRuleStateHandler_DoesNotFallbackOnUpstream500(t *testing.T) {
	var historyCalls, monitorCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			historyCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		monitorCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("want HTTP 500 error, got %v", err)
	}
	if historyCalls.Load() != 1 || monitorCalls.Load() != 0 {
		t.Fatalf("historyCalls=%d monitorCalls=%d, want 1 and 0", historyCalls.Load(), monitorCalls.Load())
	}
}

func TestAlertRuleStateHandler_HistoryStatusDecidesFallback(t *testing.T) {
	for _, tc := range []struct {
		status       int
		wantFallback bool
	}{
		{http.StatusNotFound, true},
		{http.StatusMethodNotAllowed, true},
		{http.StatusNotImplemented, true},
		{http.StatusBadRequest, false},
		{http.StatusForbidden, false},
		{http.StatusUnprocessableEntity, false},
		{http.StatusBadGateway, false},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var historyCalls, monitorCalls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
					historyCalls.Add(1)
					w.WriteHeader(tc.status)
					return
				}
				monitorCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"alert_rules":[{"rule_id":"r1","state":"firing"}]}`))
			}))
			defer srv.Close()

			handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
				StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
			})
			if historyCalls.Load() != 1 {
				t.Fatalf("historyCalls = %d, want 1", historyCalls.Load())
			}
			if !tc.wantFallback {
				if err == nil || monitorCalls.Load() != 0 {
					t.Fatalf("want history error and no monitor calls, got err=%v monitorCalls=%d", err, monitorCalls.Load())
				}
				return
			}
			if err != nil || res.IsError || monitorCalls.Load() != 2 {
				t.Fatalf("want fallback over 2 monitor calls, got err=%v res=%+v monitorCalls=%d", err, res, monitorCalls.Load())
			}
		})
	}
}

func TestAlertRuleStateHandler_SkipsHistoryBeyondItsMaxSpan(t *testing.T) {
	for _, tc := range []struct {
		name        string
		span        int64
		wantHistory int64
	}{
		{"at max span", alertRuleStateHistoryMaxSpanSeconds, 1},
		{"one second over", alertRuleStateHistoryMaxSpanSeconds + 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var historyCalls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
					historyCalls.Add(1)
					_, _ = w.Write([]byte(`{"rules":{}}`))
					return
				}
				_, _ = w.Write([]byte(`{"alert_rules":[]}`))
			}))
			defer srv.Close()

			start := int64(1718000000)
			handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
				StartTime: ts(start), EndTime: ts(start + tc.span),
			})
			if err != nil || res.IsError {
				t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
			}
			if historyCalls.Load() != tc.wantHistory {
				t.Fatalf("historyCalls = %d, want %d", historyCalls.Load(), tc.wantHistory)
			}
		})
	}
}

func TestAlertRuleStateHandler_14DaySpanUsesMonitorSampling(t *testing.T) {
	var historyCalls, monitorCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			historyCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		monitorCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"alert_rules":[{"rule_id":"r1","state":"firing"}]}`))
	}))
	defer srv.Close()

	start := int64(1718000000)
	end := start + 14*24*3600
	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(start), EndTime: ts(end), Step: 86400,
	})
	if err != nil || res.IsError {
		t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
	}
	if historyCalls.Load() != 0 {
		t.Fatalf("historyCalls = %d, want 0 for 14-day span", historyCalls.Load())
	}
	if monitorCalls.Load() != 15 {
		t.Fatalf("monitorCalls = %d, want 15", monitorCalls.Load())
	}
	series := decodeAlertRuleStateResult(t, res)["r1"]
	if len(series) != 15 {
		t.Fatalf("got %d datapoints, want 15: %+v", len(series), series)
	}
}
