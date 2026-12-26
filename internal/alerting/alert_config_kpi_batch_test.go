package alerting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveAlertConfigKPIs_BatchesPerEntityAndDeduplicates(t *testing.T) {
	var listCalls, getCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		if len(parts) == 4 && parts[3] == "kpis" {
			listCalls.Add(1)
			entityID := parts[2]
			_ = json.NewEncoder(w).Encode([]kpiResponse{
				{ID: "k1", Name: "lat", Definition: kpiDefinition{Query: "q1-" + entityID, Unit: "ms"}},
				{ID: "k2", Name: "err", Definition: kpiDefinition{Query: "q2-" + entityID, Unit: "ratio"}},
			})
			return
		}
		getCalls.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rules := AlertConfigResponse{
		{EntityID: "e1", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}, "b": {ID: "k2"}}},
		{EntityID: "e1", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}}},
		{EntityID: "e2", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}, "b": {ID: "k2"}}},
	}

	resolveAlertConfigKPIs(context.Background(), srv.Client(), benchKPIHTTPConfig(srv.URL), rules)

	if listCalls.Load() != 2 || getCalls.Load() != 0 {
		t.Fatalf("calls: list=%d get=%d, want list=2 get=0", listCalls.Load(), getCalls.Load())
	}
	if got := rules[0].ExpressionArgs["a"].PromQL; got != "q1-e1" {
		t.Fatalf("rules[0].a.PromQL = %q, want q1-e1", got)
	}
	if got := rules[1].ExpressionArgs["a"].PromQL; got != "q1-e1" {
		t.Fatalf("rules[1].a.PromQL = %q, want q1-e1", got)
	}
	if got := rules[2].ExpressionArgs["b"].Unit; got != "ratio" {
		t.Fatalf("rules[2].b.Unit = %q, want ratio", got)
	}
}

func TestResolveAlertConfigKPIs_SingleKPIUsesSingleLookupConcurrently(t *testing.T) {
	var listCalls, getCalls atomic.Int64
	var active, maxActive atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)
		time.Sleep(15 * time.Millisecond)

		parts := strings.Split(r.URL.Path, "/")
		if len(parts) == 5 && parts[3] == "kpis" {
			getCalls.Add(1)
			_ = json.NewEncoder(w).Encode(kpiResponse{
				ID:         parts[4],
				Definition: kpiDefinition{Query: "q-" + parts[2], Unit: "s"},
			})
			return
		}
		listCalls.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rules := AlertConfigResponse{
		{EntityID: "e1", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}}},
		{EntityID: "e2", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}}},
		{EntityID: "e3", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}}},
		{EntityID: "e4", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}}},
	}

	resolveAlertConfigKPIs(context.Background(), srv.Client(), benchKPIHTTPConfig(srv.URL), rules)

	if getCalls.Load() != 4 || listCalls.Load() != 0 {
		t.Fatalf("calls: get=%d list=%d, want get=4 list=0", getCalls.Load(), listCalls.Load())
	}
	if maxActive.Load() < 2 {
		t.Fatalf("expected concurrent entity fetches, maxActive=%d", maxActive.Load())
	}
	for i, r := range rules {
		if r.ExpressionArgs["a"].PromQL == "" {
			t.Fatalf("rule %d was not resolved", i)
		}
	}
}

func TestResolveAlertConfigKPIs_FailingEntityAndMissingKPIWithoutFallbackStorm(t *testing.T) {
	var listCalls, getCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		if len(parts) == 4 && parts[3] == "kpis" {
			listCalls.Add(1)
			if parts[2] == "bad" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"boom"}`))
				return
			}
			_ = json.NewEncoder(w).Encode([]kpiResponse{
				{ID: "present", Definition: kpiDefinition{Query: "ok", Unit: "ms"}},
			})
			return
		}
		getCalls.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rules := AlertConfigResponse{
		{EntityID: "bad", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}, "b": {ID: "k2"}}},
		{EntityID: "partial", ExpressionArgs: map[string]AlertRuleExpressionArg{"ok": {ID: "present"}, "gone": {ID: "missing"}}},
	}

	resolveAlertConfigKPIs(context.Background(), srv.Client(), benchKPIHTTPConfig(srv.URL), rules)

	if listCalls.Load() != 2 || getCalls.Load() != 0 {
		t.Fatalf("calls: list=%d get=%d, want list=2 get=0 (no fallback storm)", listCalls.Load(), getCalls.Load())
	}
	if !strings.Contains(rules[0].ExpressionArgs["a"].LookupError, "500") ||
		!strings.Contains(rules[0].ExpressionArgs["b"].LookupError, "500") {
		t.Fatalf("expected 500 error on bad entity KPIs, got %+v", rules[0].ExpressionArgs)
	}
	if rules[1].ExpressionArgs["ok"].PromQL != "ok" {
		t.Fatalf("expected present KPI resolved, got %+v", rules[1].ExpressionArgs["ok"])
	}
	if rules[1].ExpressionArgs["gone"].LookupError != "kpi not found" {
		t.Fatalf("expected missing KPI error, got %+v", rules[1].ExpressionArgs["gone"])
	}
}

func TestResolveAlertConfigKPIs_PreCancelledContextMakesZeroRequests(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	rules := AlertConfigResponse{
		{EntityID: "e1", ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}, "b": {ID: "k2"}}},
	}
	resolveAlertConfigKPIs(ctx, srv.Client(), benchKPIHTTPConfig(srv.URL), rules)

	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls on pre-cancelled context, got %d", calls.Load())
	}
	for name, arg := range rules[0].ExpressionArgs {
		if arg.LookupError != "context cancelled" {
			t.Fatalf("%s LookupError = %q, want context cancelled", name, arg.LookupError)
		}
	}
}

func TestResolveAlertConfigKPIs_CancelledMidFlightStopsFurtherRequests(t *testing.T) {
	var calls atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		cancel()
		time.Sleep(20 * time.Millisecond)
		_ = json.NewEncoder(w).Encode([]kpiResponse{
			{ID: "k1", Definition: kpiDefinition{Query: "q1"}},
			{ID: "k2", Definition: kpiDefinition{Query: "q2"}},
		})
	}))
	defer srv.Close()

	rules := make(AlertConfigResponse, 20)
	for i := range rules {
		rules[i] = AlertRule{
			EntityID:       "e-" + string(rune('a'+i)),
			ExpressionArgs: map[string]AlertRuleExpressionArg{"a": {ID: "k1"}, "b": {ID: "k2"}},
		}
	}
	resolveAlertConfigKPIs(ctx, srv.Client(), benchKPIHTTPConfig(srv.URL), rules)

	if calls.Load() >= int64(len(rules)) {
		t.Fatalf("expected cancellation to stop queued requests, got %d/%d calls", calls.Load(), len(rules))
	}
	var cancelled int
	for _, rule := range rules {
		for _, arg := range rule.ExpressionArgs {
			if arg.LookupError == "context cancelled" {
				cancelled++
			}
		}
	}
	if cancelled == 0 {
		t.Fatal("expected cancelled lookup errors")
	}
}
