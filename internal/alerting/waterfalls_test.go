package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type funcRoundTripper func(*http.Request) (*http.Response, error)

func (f funcRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonHTTPResponse(req *http.Request, status int, body string) *http.Response {
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     hdr,
		Body:       io.NopCloser(bytes.NewBufferString(body)),
		Request:    req,
	}
}

func newTwoCallBarrier(t *testing.T) func(*http.Request) error {
	t.Helper()
	var arrived atomic.Int32
	ready := make(chan struct{})
	return func(req *http.Request) error {
		if arrived.Add(1) == 2 {
			close(ready)
		}
		select {
		case <-ready:
			return nil
		case <-req.Context().Done():
			return req.Context().Err()
		case <-time.After(2 * time.Second):
			return errors.New("timed out waiting for sibling request to start concurrently")
		}
	}
}

func waitForContextCancel(req *http.Request, canceled *atomic.Bool) (*http.Response, error) {
	select {
	case <-req.Context().Done():
		canceled.Store(true)
		return nil, req.Context().Err()
	case <-time.After(2 * time.Second):
		return jsonHTTPResponse(req, http.StatusOK, `[]`), nil
	}
}

func drainBody(req *http.Request) {
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
	}
}

func TestGetAlertHygiene_ConcurrentAndErrorSemantics(t *testing.T) {
	t.Run("runs concurrently", func(t *testing.T) {
		barrier := newTwoCallBarrier(t)
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if err := barrier(req); err != nil {
				return nil, err
			}
			switch req.URL.Path {
			case "/alerts/hygiene":
				return jsonHTTPResponse(req, http.StatusOK, `{"rules":[],"coverage":{"lifecycle":{"status":"complete"},"delivery":{"status":"complete"}}}`), nil
			case constants.EndpointAlertRules:
				return jsonHTTPResponse(req, http.StatusOK, `[]`), nil
			default:
				return jsonHTTPResponse(req, http.StatusNotFound, ``), nil
			}
		})}
		res, _, err := NewGetAlertHygieneHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertHygieneArgs{Window: "7d"})
		if err != nil || res == nil || res.IsError {
			t.Fatalf("unexpected result=%+v err=%v", res, err)
		}
	})

	t.Run("config error cancels hygiene and reports config error", func(t *testing.T) {
		var hygieneCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == "/alerts/hygiene" {
				return waitForContextCancel(req, &hygieneCanceled)
			}
			return jsonHTTPResponse(req, http.StatusBadGateway, `{"error":"boom"}`), nil
		})}
		_, _, err := NewGetAlertHygieneHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertHygieneArgs{Window: "7d"})
		if err == nil || !strings.Contains(err.Error(), "failed to fetch alert rule configuration") || !strings.Contains(err.Error(), "502") {
			t.Fatalf("want config 502 error, got %v", err)
		}
		if !hygieneCanceled.Load() {
			t.Error("expected hygiene request to be canceled when config fetch failed")
		}
	})

	t.Run("hygiene 404 cancels config and reports nothing checked", func(t *testing.T) {
		var configCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == constants.EndpointAlertRules {
				return waitForContextCancel(req, &configCanceled)
			}
			return jsonHTTPResponse(req, http.StatusNotFound, ``), nil
		})}
		_, _, err := NewGetAlertHygieneHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertHygieneArgs{Window: "7d"})
		if err == nil || !strings.Contains(err.Error(), "no alert rules were checked") {
			t.Fatalf("want hygiene 404 guidance, got %v", err)
		}
		if !configCanceled.Load() {
			t.Error("expected config request to be canceled when hygiene returned 404")
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			return nil, req.Context().Err()
		})}
		_, _, err := NewGetAlertHygieneHandler(client, newBenchConfig())(ctx, &mcp.CallToolRequest{}, GetAlertHygieneArgs{Window: "7d"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	})
}

func TestGetAlertConfig_ConcurrentAndErrorSemantics(t *testing.T) {
	t.Run("runs concurrently", func(t *testing.T) {
		barrier := newTwoCallBarrier(t)
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if err := barrier(req); err != nil {
				return nil, err
			}
			return jsonHTTPResponse(req, http.StatusOK, `[]`), nil
		})}
		res, _, err := NewGetAlertConfigHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertConfigArgs{})
		if err != nil || res == nil || res.IsError {
			t.Fatalf("unexpected result=%+v err=%v", res, err)
		}
	})

	t.Run("optional channel error does not cancel rules fetch", func(t *testing.T) {
		var rulesCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == constants.EndpointNotificationSettings {
				return jsonHTTPResponse(req, http.StatusInternalServerError, `{"error":"channels down"}`), nil
			}
			select {
			case <-time.After(20 * time.Millisecond):
				return jsonHTTPResponse(req, http.StatusOK, `[]`), nil
			case <-req.Context().Done():
				rulesCanceled.Store(true)
				return nil, req.Context().Err()
			}
		})}
		res, _, err := NewGetAlertConfigHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertConfigArgs{})
		if err != nil || res == nil || res.IsError {
			t.Fatalf("expected partial success, got result=%+v err=%v", res, err)
		}
		if rulesCanceled.Load() {
			t.Error("optional notification channel failure must not cancel alert rules fetch")
		}
	})

	t.Run("required channel error cancels rules fetch", func(t *testing.T) {
		var rulesCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == constants.EndpointAlertRules {
				return waitForContextCancel(req, &rulesCanceled)
			}
			return jsonHTTPResponse(req, http.StatusInternalServerError, `{"error":"channels down"}`), nil
		})}
		_, _, err := NewGetAlertConfigHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertConfigArgs{OnlyWithoutNotificationChannel: true})
		if err == nil || !strings.Contains(err.Error(), "failed to fetch notification channels") {
			t.Fatalf("want channel error, got %v", err)
		}
		if !rulesCanceled.Load() {
			t.Error("expected alert rules fetch to be canceled when required channels fetch failed")
		}
	})

	t.Run("rules error cancels required channel fetch and reports rules error", func(t *testing.T) {
		var channelsCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == constants.EndpointNotificationSettings {
				return waitForContextCancel(req, &channelsCanceled)
			}
			return jsonHTTPResponse(req, http.StatusBadGateway, `{"error":"rules down"}`), nil
		})}
		_, _, err := NewGetAlertConfigHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertConfigArgs{OnlyWithoutNotificationChannel: true})
		if err == nil || !strings.Contains(err.Error(), "502") || strings.Contains(err.Error(), "notification channels") {
			t.Fatalf("want alert rules 502 error, got %v", err)
		}
		if !channelsCanceled.Load() {
			t.Error("expected channels fetch to be canceled when alert rules fetch failed")
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			return nil, req.Context().Err()
		})}
		_, _, err := NewGetAlertConfigHandler(client, newBenchConfig())(ctx, &mcp.CallToolRequest{}, GetAlertConfigArgs{OnlyWithoutNotificationChannel: true})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	})
}

func TestGetAlertGroups_ConcurrentAndErrorSemantics(t *testing.T) {
	t.Run("runs concurrently", func(t *testing.T) {
		barrier := newTwoCallBarrier(t)
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if err := barrier(req); err != nil {
				return nil, err
			}
			return jsonHTTPResponse(req, http.StatusOK, `[]`), nil
		})}
		res, _, err := NewGetAlertGroupsHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertGroupsArgs{})
		if err != nil || res == nil || res.IsError {
			t.Fatalf("unexpected result=%+v err=%v", res, err)
		}
	})

	t.Run("rules error cancels entities and reports rules error", func(t *testing.T) {
		var entitiesCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == constants.EndpointEntitiesList {
				return waitForContextCancel(req, &entitiesCanceled)
			}
			return jsonHTTPResponse(req, http.StatusBadGateway, `{"error":"rules down"}`), nil
		})}
		_, _, err := NewGetAlertGroupsHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertGroupsArgs{})
		if err == nil || !strings.Contains(err.Error(), "failed to fetch alert rules") || !strings.Contains(err.Error(), "502") {
			t.Fatalf("want alert rules 502 error, got %v", err)
		}
		if !entitiesCanceled.Load() {
			t.Error("expected entities request to be canceled when rules fetch failed")
		}
	})

	t.Run("entities error cancels rules and reports entities error", func(t *testing.T) {
		var rulesCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == constants.EndpointAlertRules {
				return waitForContextCancel(req, &rulesCanceled)
			}
			return jsonHTTPResponse(req, http.StatusBadGateway, `{"error":"entities down"}`), nil
		})}
		_, _, err := NewGetAlertGroupsHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, GetAlertGroupsArgs{})
		if err == nil || !strings.Contains(err.Error(), "failed to fetch alert groups") || !strings.Contains(err.Error(), "502") {
			t.Fatalf("want alert groups 502 error, got %v", err)
		}
		if !rulesCanceled.Load() {
			t.Error("expected rules request to be canceled when entities fetch failed")
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			return nil, req.Context().Err()
		})}
		_, _, err := NewGetAlertGroupsHandler(client, newBenchConfig())(ctx, &mcp.CallToolRequest{}, GetAlertGroupsArgs{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	})
}

func TestGetAlertOperationsSummary_ConcurrentAndPartialSemantics(t *testing.T) {
	args := weekArgs()
	args.IncludeRules = true

	t.Run("runs concurrently when include_rules is true", func(t *testing.T) {
		barrier := newTwoCallBarrier(t)
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if err := barrier(req); err != nil {
				return nil, err
			}
			if req.URL.Path == "/alerts/health_summary" {
				return jsonHTTPResponse(req, http.StatusOK, opsSummaryBody), nil
			}
			return jsonHTTPResponse(req, http.StatusOK, `{"rules":[]}`), nil
		})}
		res, _, err := NewGetAlertOperationsSummaryHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil || res == nil || res.IsError {
			t.Fatalf("unexpected result=%+v err=%v", res, err)
		}
	})

	t.Run("hygiene error does not cancel summary", func(t *testing.T) {
		var summaryCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == "/alerts/hygiene" {
				return jsonHTTPResponse(req, http.StatusInternalServerError, `{"error":"hygiene down"}`), nil
			}
			select {
			case <-time.After(20 * time.Millisecond):
				return jsonHTTPResponse(req, http.StatusOK, opsSummaryBody), nil
			case <-req.Context().Done():
				summaryCanceled.Store(true)
				return nil, req.Context().Err()
			}
		})}
		res, _, err := NewGetAlertOperationsSummaryHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out := decodeOps(t, res)
		if summaryCanceled.Load() {
			t.Error("optional hygiene error must not cancel health summary")
		}
		if out["rules"] != nil || len(out["errors"].([]any)) != 1 {
			t.Fatalf("expected partial result with rules error, got %+v", out)
		}
	})

	t.Run("summary error cancels hygiene", func(t *testing.T) {
		var hygieneCanceled atomic.Bool
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			if req.URL.Path == "/alerts/hygiene" {
				return waitForContextCancel(req, &hygieneCanceled)
			}
			return jsonHTTPResponse(req, http.StatusBadGateway, `{"error":"summary down"}`), nil
		})}
		res, _, err := NewGetAlertOperationsSummaryHandler(client, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil || res == nil || !res.IsError || !strings.Contains(opsText(t, res), "502") {
			t.Fatalf("want error result with 502, got res=%+v err=%v", res, err)
		}
		if !hygieneCanceled.Load() {
			t.Error("expected hygiene request to be canceled when summary failed")
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			return nil, req.Context().Err()
		})}
		_, _, err := NewGetAlertOperationsSummaryHandler(client, newBenchConfig())(ctx, &mcp.CallToolRequest{}, args)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	})
}

func TestAlertRuleState_HoistedFormattingMatchesProjectedTime(t *testing.T) {
	const (
		start = int64(1718000000)
		step  = int64(60)
		end   = start + 4*step
	)
	client := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
		drainBody(req)
		switch req.URL.Query().Get("timestamp") {
		case "1718000000":
			return jsonHTTPResponse(req, http.StatusOK, `{"alert_rules":[{"rule_id":"r1","state":"firing"},{"rule_id":"r2","state":"normal"}]}`), nil
		case "1718000120":
			return jsonHTTPResponse(req, http.StatusOK, `{"alert_rules":[{"rule_id":"r2","state":"firing"},{"rule_id":"r3","state":"pending"}]}`), nil
		default:
			return jsonHTTPResponse(req, http.StatusOK, `{"alert_rules":[]}`), nil
		}
	})}
	handler := NewAlertRuleStateHandler(client, newBenchConfig())

	for _, tz := range []string{"", "Asia/Kolkata"} {
		t.Run("tz="+tz, func(t *testing.T) {
			req := &mcp.CallToolRequest{}
			if tz != "" {
				req.Params = &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": tz}}
			}
			res, _, err := handler(context.Background(), req, AlertRuleStateRequest{
				StartTime: ts(start), EndTime: ts(end), Step: step,
			})
			if err != nil || res.IsError {
				t.Fatalf("unexpected res=%+v err=%v", res, err)
			}
			got := decodeAlertRuleStateResult(t, res)
			wantFiring := map[string][]int{
				"r1": {1, 0, 0, 0, 0},
				"r2": {0, 0, 1, 0, 0},
				"r3": {0, 0, 0, 0, 0},
			}
			if len(got) != len(wantFiring) {
				t.Fatalf("got rules %v, want %v", mapKeys(got), mapKeys(wantFiring))
			}
			for ruleID, wantStates := range wantFiring {
				series := got[ruleID]
				if len(series) != 5 {
					t.Fatalf("%s len = %d, want 5", ruleID, len(series))
				}
				for i, dp := range series {
					wantTS := start + int64(i)*step
					wantLocal := utils.ProjectedTime(req, time.Unix(wantTS, 0))
					if dp.Timestamp != wantTS || dp.TimestampLocal != wantLocal || dp.IsFiring != wantStates[i] {
						t.Errorf("%s[%d] = %+v, want ts=%d local=%q firing=%d", ruleID, i, dp, wantTS, wantLocal, wantStates[i])
					}
				}
			}
		})
	}

	t.Run("empty results", func(t *testing.T) {
		emptyClient := &http.Client{Transport: funcRoundTripper(func(req *http.Request) (*http.Response, error) {
			drainBody(req)
			return jsonHTTPResponse(req, http.StatusOK, `{"alert_rules":[]}`), nil
		})}
		res, _, err := NewAlertRuleStateHandler(emptyClient, newBenchConfig())(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
			StartTime: ts(start), EndTime: ts(end), Step: step,
		})
		if err != nil || res.IsError {
			t.Fatalf("unexpected res=%+v err=%v", res, err)
		}
		var decoded map[string][]alertRuleStateDatapoint
		if err := json.Unmarshal([]byte(utils.GetTextContent(t, res)), &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded) != 0 {
			t.Fatalf("expected empty map, got %+v", decoded)
		}
	})
}

func waitForChartWatchers(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		chartMetrics.mu.Lock()
		got := chartMetrics.watchers
		chartMetrics.mu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("chartMetrics.watchers = %d, want %d", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestChartQueryGuard_LockFreeReadAndBoundedWatchers(t *testing.T) {
	t.Run("concurrent record and refusal are race free", func(t *testing.T) {
		t.Cleanup(resetDescribedChartMetrics)
		resetDescribedChartMetrics()
		sessions := openServerSessions(t, 1)
		s := sessions[0]
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				recordDescribedChart(s, "discover-service/chart-a", []alerts.Signal{{EvalQuery: "m" + string(rune('a'+i%26))}})
			}
		}()
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 100; i++ {
					_ = hasDescribedChart(s)
					_ = chartQueryRefusal(s, "query", `sum(rate({__name__=~"other_.*"}[5m]))`)
				}
			}()
		}
		wg.Wait()
	})

	t.Run("evicting open sessions caps watcher goroutines", func(t *testing.T) {
		resetDescribedChartMetrics()
		waitForChartWatchers(t, 0)
		server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "0"}, nil)
		sessions := make([]*mcp.ServerSession, maxGuardedSessions+128)
		for i := range sessions {
			st, _ := mcp.NewInMemoryTransports()
			s, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			sessions[i] = s
		}
		defer func() {
			for _, s := range sessions {
				_ = s.Close()
			}
			waitForChartWatchers(t, 0)
			resetDescribedChartMetrics()
		}()
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		before := runtime.NumGoroutine()
		for _, s := range sessions {
			recordDescribedChart(s, "discover-service/chart-a", []alerts.Signal{{EvalQuery: "m1"}})
		}
		time.Sleep(20 * time.Millisecond)
		after := runtime.NumGoroutine()
		chartMetrics.mu.Lock()
		watchers := chartMetrics.watchers
		chartMetrics.mu.Unlock()
		if watchers != maxGuardedSessions {
			t.Fatalf("watchers = %d, want capped at %d", watchers, maxGuardedSessions)
		}
		if delta := after - before; delta > maxGuardedSessions+16 {
			t.Fatalf("goroutine delta = %d, want <= %d", delta, maxGuardedSessions+16)
		}
		if chartQueryRefusal(sessions[0], "query", "m1") != "" {
			t.Fatal("evicted session should no longer be guarded")
		}
		if chartQueryRefusal(sessions[len(sessions)-1], "query", "m1") == "" {
			t.Fatal("newest session should remain guarded")
		}
	})

	t.Run("re-registering evicted open session does not spawn duplicate watcher", func(t *testing.T) {
		resetDescribedChartMetrics()
		waitForChartWatchers(t, 0)
		server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "0"}, nil)
		sessions := make([]*mcp.ServerSession, maxGuardedSessions+1)
		for i := range sessions {
			st, _ := mcp.NewInMemoryTransports()
			s, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			sessions[i] = s
		}
		defer func() {
			for _, s := range sessions {
				_ = s.Close()
			}
			waitForChartWatchers(t, 0)
			resetDescribedChartMetrics()
		}()
		for _, s := range sessions {
			recordDescribedChart(s, "discover-service/chart-a", []alerts.Signal{{EvalQuery: "m1"}})
		}
		recordDescribedChart(sessions[0], "discover-service/chart-a", []alerts.Signal{{EvalQuery: "m1"}})
		chartMetrics.mu.Lock()
		watchers := chartMetrics.watchers
		chartMetrics.mu.Unlock()
		if watchers != maxGuardedSessions {
			t.Fatalf("watchers = %d, want %d", watchers, maxGuardedSessions)
		}
	})

	t.Run("closing watched session frees watcher for unwatched session", func(t *testing.T) {
		resetDescribedChartMetrics()
		waitForChartWatchers(t, 0)
		server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "0"}, nil)
		sessions := make([]*mcp.ServerSession, maxGuardedSessions+1)
		for i := range sessions {
			st, _ := mcp.NewInMemoryTransports()
			s, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			sessions[i] = s
		}
		defer func() {
			for _, s := range sessions {
				_ = s.Close()
			}
			waitForChartWatchers(t, 0)
			resetDescribedChartMetrics()
		}()
		for _, s := range sessions {
			recordDescribedChart(s, "discover-service/chart-a", []alerts.Signal{{EvalQuery: "m1"}})
		}
		_ = sessions[0].Close()
		// Wait briefly for sessions[0]'s watcher to adopt the unwatched tail session.
		newest := sessions[maxGuardedSessions]
		deadline := time.Now().Add(5 * time.Second)
		for {
			chartMetrics.mu.Lock()
			_, watched := chartMetrics.watched[newest]
			chartMetrics.mu.Unlock()
			if watched {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("freed watcher did not adopt unwatched session")
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = newest.Close()
		deadline = time.Now().Add(5 * time.Second)
		for {
			chartMetrics.mu.Lock()
			_, stillPresent := chartMetrics.sessions[newest]
			chartMetrics.mu.Unlock()
			if !stillPresent {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("adopted session was not removed after close")
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}
