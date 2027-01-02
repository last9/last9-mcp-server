package alerting

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"last9-mcp/internal/prompts"
)

// hangingUpstream never answers until the test ends, then releases its handlers
// before closing so a regression fails the test instead of hanging the suite.
// arrived receives one value per request it starts holding.
func hangingUpstream(t *testing.T) (srv *httptest.Server, arrived <-chan struct{}) {
	stop := make(chan struct{})
	held := make(chan struct{}, alertRuleStateMaxPoints)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		held <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	return srv, held
}

type samplingTransport struct {
	http.RoundTripper
	calls atomic.Int64
}

func (s *samplingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls.Add(1)
	return s.RoundTripper.RoundTrip(req)
}

func TestAlertRuleStateHandler_ReturnsGuidanceWhenSamplingTimesOut(t *testing.T) {
	restore := alertRuleStateTimeout
	alertRuleStateTimeout = 100 * time.Millisecond
	t.Cleanup(func() { alertRuleStateTimeout = restore })

	upstream, _ := hangingUpstream(t)

	transport := &samplingTransport{RoundTripper: upstream.Client().Transport}
	handler := NewAlertRuleStateHandler(&http.Client{Transport: transport}, newAlertRuleStateTestConfig(upstream.URL))
	done := make(chan struct{})
	var result *mcp.CallToolResult
	var err error
	go func() {
		defer close(done)
		result, _, err = handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718003540), Step: 60})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler ignored its sampling deadline")
	}

	if n := transport.calls.Load(); n > alertRuleStateConcurrency+1 {
		t.Errorf("started %d HTTP requests with all sampling slots stalled, want at most %d", n, alertRuleStateConcurrency+1)
	}
	if err != nil {
		t.Fatalf("expected a tool result, got error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected IsError, got %+v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"timed out after 100ms", "0 of 60 samples", "increase step", "narrow start_time/end_time", "alert_group_id", "rule_name"} {
		if !strings.Contains(text, want) {
			t.Errorf("message %q lacks %q", text, want)
		}
	}
}

func TestAlertRuleStateHandler_StopsQueuedSamplesOnUpstreamFailure(t *testing.T) {
	var monitorCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		monitorCalls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()
	transport := &samplingTransport{RoundTripper: upstream.Client().Transport}
	handler := NewAlertRuleStateHandler(&http.Client{Transport: transport}, newAlertRuleStateTestConfig(upstream.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718003540), Step: 60})
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected the upstream HTTP 400, got %v", err)
	}
	if got := monitorCalls.Load(); got < 1 || got > alertRuleStateConcurrency {
		t.Errorf("started %d monitor HTTP requests for a failing batch, want between 1 and %d", got, alertRuleStateConcurrency)
	}
}

func TestAlertRuleStateHandler_CallerCancellationIsNotATimeout(t *testing.T) {
	upstream, _ := hangingUpstream(t)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	handler := NewAlertRuleStateHandler(upstream.Client(), newAlertRuleStateTestConfig(upstream.URL))
	_, _, err := handler(ctx, &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60})
	if err == nil {
		t.Fatal("expected the caller's cancellation as an error")
	}
}

func TestAlertRuleStateHandler_SamplesConcurrentlyUpToLimit(t *testing.T) {
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	full := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		inFlight++
		maxInFlight = max(maxInFlight, inFlight)
		if inFlight == alertRuleStateConcurrency {
			close(full)
		}
		mu.Unlock()
		// Hold every request until the limit is reached, so a sequential loop
		// shows up as max in-flight 1 rather than passing by timing luck.
		select {
		case <-full:
		case <-time.After(2 * time.Second):
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"alert_rules":[{"rule_id":"r","state":"firing"}]}`))
	}))
	defer upstream.Close()

	handler := NewAlertRuleStateHandler(upstream.Client(), newAlertRuleStateTestConfig(upstream.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000000 + 19*60), Step: 60})
	if err != nil || result.IsError {
		t.Fatalf("unexpected failure: err=%v result=%+v", err, result)
	}
	if maxInFlight != alertRuleStateConcurrency {
		t.Errorf("max concurrent upstream calls = %d, want %d", maxInFlight, alertRuleStateConcurrency)
	}
	series := decodeAlertRuleStateResult(t, result)["r"]
	if len(series) != 20 {
		t.Fatalf("got %d datapoints, want 20", len(series))
	}
	for i, dp := range series {
		if want := int64(1718000000 + i*60); dp.Timestamp != want || dp.IsFiring != 1 {
			t.Errorf("datapoint %d = %+v, want firing at %d", i, dp, want)
		}
	}
}

func TestAlertRuleStateHandler_CapsWindowAtMonitorMaximum(t *testing.T) {
	cases := []struct {
		step int64
		want string
	}{
		{MaxAlertsMonitorWindowSeconds - 1, "3599"},
		{MaxAlertsMonitorWindowSeconds, "3600"},
		{MaxAlertsMonitorWindowSeconds + 1, "3600"},
		{86400, "3600"},
	}
	for _, tc := range cases {
		var mu sync.Mutex
		windows := map[string]bool{}
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			mu.Lock()
			windows[r.URL.Query().Get("window")] = true
			mu.Unlock()
			w.Write([]byte(`{"alert_rules":[]}`))
		}))
		handler := NewAlertRuleStateHandler(upstream.Client(), newAlertRuleStateTestConfig(upstream.URL))
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000000 + 2*tc.step), Step: tc.step})
		upstream.Close()
		if err != nil || result.IsError {
			t.Fatalf("step %d: unexpected failure: err=%v result=%+v", tc.step, err, result)
		}
		if len(windows) != 1 || !windows[tc.want] {
			t.Errorf("step %d: windows sent = %v, want only %s", tc.step, windows, tc.want)
		}
	}
}

// Completed samples must keep only rule id and state: annotations and labels never
// reach the output, and 100 samples of them would otherwise stay on the heap.
func TestAlertRuleStateHandler_DropsUnusedMetadataFromCompletedSamples(t *testing.T) {
	payload := `{"alert_rules":[{"rule_id":"r","state":"firing","alerts":[{"annotations":{"details":"` + strings.Repeat("x", 1<<20) + `"}}]}]}`
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var hits atomic.Int64
	var retained atomic.Uint64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if hits.Add(1) == alertRuleStateMaxPoints {
			runtime.GC()
			var current runtime.MemStats
			runtime.ReadMemStats(&current)
			if current.HeapAlloc > before.HeapAlloc {
				retained.Store(current.HeapAlloc - before.HeapAlloc)
			}
		}
		w.Write([]byte(payload))
	}))
	defer upstream.Close()

	handler := NewAlertRuleStateHandler(upstream.Client(), newAlertRuleStateTestConfig(upstream.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000099), Step: 1})
	if err != nil || result.IsError {
		t.Fatalf("err=%v result=%+v", err, result)
	}
	if got := retained.Load(); got > 20<<20 {
		t.Errorf("heap grew %.1f MiB by the last sample; completed samples retain unused metadata", float64(got)/(1<<20))
	}
}

func TestAlertRuleStateHandler_RecommendsSmallestAcceptedStep(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"alert_rules":[]}`))
	}))
	defer srv.Close()
	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	call := func(span, step int64) (*mcp.CallToolResult, int64) {
		t.Helper()
		hits.Store(0)
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000000 + span), Step: step})
		if err != nil {
			t.Fatalf("span %d step %d: %v", span, step, err)
		}
		return result, hits.Load()
	}
	cases := []struct{ span, fineStep, want int64 }{
		{12000, 120, 122},
		{6000, 60, 61},
		{100, 1, 2},
		{9999, 1, 101},
		{123457, 1, 1248},
	}
	for _, tc := range cases {
		result, n := call(tc.span, tc.fineStep)
		if result.IsError {
			t.Errorf("span %d step %d: unexpected error %+v", tc.span, tc.fineStep, result.Content)
		}
		if n > alertRuleStateMaxPoints {
			t.Errorf("span %d step %d: made %d upstream calls, want <= %d", tc.span, tc.fineStep, n, alertRuleStateMaxPoints)
		}
		if len(result.Content) != 2 {
			t.Errorf("span %d step %d: want adjustment note in Content[1], got %d blocks", tc.span, tc.fineStep, len(result.Content))
			continue
		}
		if text := result.Content[1].(*mcp.TextContent).Text; !strings.Contains(text, fmt.Sprintf("step was increased from %d to %d seconds", tc.fineStep, tc.want)) {
			t.Errorf("span %d step %d: got %q, want adjustment to %d", tc.span, tc.fineStep, text, tc.want)
		}
		okRes, _ := call(tc.span, tc.want)
		if okRes.IsError || len(okRes.Content) != 1 {
			t.Errorf("span %d: step %d should succeed without adjustment note, got %+v", tc.span, tc.want, okRes.Content)
		}
	}
}

func TestAlertRuleStateHandler_DocumentedStepIsNeverCoarsened(t *testing.T) {
	m := regexp.MustCompile(`step = ceil\(\(end_time - start_time\) / (\d+)\)`).FindStringSubmatch(prompts.GetAlertRuleStateDescription)
	if m == nil {
		t.Fatal("description no longer documents the step formula")
	}
	divisor, _ := strconv.ParseInt(m[1], 10, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"rules":{}}`))
	}))
	defer srv.Close()
	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	for _, span := range []int64{99, 100, 198, 9900, 9950, 9999, 12000, 123457} {
		step := ceilDiv(span, divisor)
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
			StartTime: ts(1718000000), EndTime: ts(1718000000 + span), Step: step,
		})
		if err != nil || res.IsError {
			t.Fatalf("span %d step %d: err=%v res=%+v", span, step, err, res)
		}
		if len(res.Content) != 1 {
			t.Errorf("span %d: documented step %d was adjusted: %+v", span, step, res.Content[1])
		}
		if span == 99 && step != 1 {
			t.Errorf("span 99: got step %d, want 1", step)
		}
		if step > 1 {
			finerRes, _, finerErr := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
				StartTime: ts(1718000000), EndTime: ts(1718000000 + span), Step: step - 1,
			})
			if finerErr != nil || finerRes.IsError {
				t.Fatalf("span %d finer step %d: err=%v res=%+v", span, step-1, finerErr, finerRes)
			}
			if len(finerRes.Content) != 2 || !strings.Contains(finerRes.Content[1].(*mcp.TextContent).Text, "step was increased") {
				t.Errorf("span %d: step %d should have been coarsened, proving %d is minimal; got %+v", span, step-1, step, finerRes.Content)
			}
		}
	}
}

func TestAlertRuleStateHandler_ReturnsPartialResultsOnTimeout(t *testing.T) {
	restore := alertRuleStateTimeout
	alertRuleStateTimeout = 150 * time.Millisecond
	t.Cleanup(func() { alertRuleStateTimeout = restore })

	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.Query().Get("timestamp") {
		case "1718000000", "1718000060":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"alert_rules":[{"rule_id":"r1","state":"firing"}]}`))
		default:
			select {
			case <-r.Context().Done():
			case <-stop:
			}
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })

	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000540), Step: 60,
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if result.IsError {
		t.Fatalf("expected partial non-error result, got IsError: %+v", result.Content)
	}
	decoded := decodeAlertRuleStateResult(t, result)
	series := decoded["r1"]
	if len(series) != 2 {
		t.Fatalf("expected 2 fetched datapoints, got %d: %+v", len(series), series)
	}
	if len(result.Content) != 2 {
		t.Fatalf("expected partial note in Content[1], got %d blocks", len(result.Content))
	}
	note := result.Content[1].(*mcp.TextContent).Text
	for _, want := range []string{"partial result", "2 of 10 samples fetched"} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q lacks %q", note, want)
		}
	}
}
