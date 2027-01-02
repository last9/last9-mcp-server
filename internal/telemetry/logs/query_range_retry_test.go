package logs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"go.opentelemetry.io/otel/attribute"
)

func withLogQueryRetryDelay(t *testing.T, d time.Duration) {
	t.Helper()
	prev := logQueryRetryDelay
	logQueryRetryDelay = d
	t.Cleanup(func() { logQueryRetryDelay = prev })
}

func sequencedQueryRangeServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32, <-chan struct{}) {
	t.Helper()
	var calls atomic.Int32
	answered := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := int(calls.Add(1)) - 1
		defer func() { answered <- struct{}{} }()
		status := statuses[min(n, len(statuses)-1)]
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(chunkBody))
			return
		}
		_, _ = w.Write([]byte(`{"error":"upstream error"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, answered
}

func TestQueryRange_RetriesTransientStatusOnce(t *testing.T) {
	withLogQueryRetryDelay(t, 0)
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run("get_logs/"+http.StatusText(status), func(t *testing.T) {
			srv, calls, _ := sequencedQueryRangeServer(t, status, http.StatusOK)
			ctx, ended := utils.RecordedSpanContext(t)
			cfg := testLogsConfig(srv.URL)
			cfg.UseLogSearchAPI = false

			if _, _, err := fetchLogJSONQuery(ctx, srv.Client(), cfg,
				[]map[string]interface{}{{"type": "filter"}},
				1_700_000_000_000, 1_700_000_600_000, GetLogsArgs{}); err != nil {
				t.Fatalf("fetchLogJSONQuery after one %d: %v", status, err)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("requests = %d, want 2", got)
			}
			assertSpanAttr(t, ended(), attrUpstreamStatus, attribute.IntValue(http.StatusOK))
		})

		t.Run("get_logs_aggregate/"+http.StatusText(status), func(t *testing.T) {
			srv, calls, _ := sequencedQueryRangeServer(t, status, http.StatusOK)
			ctx, ended := utils.RecordedSpanContext(t)
			cfg := testLogsConfig(srv.URL)
			cfg.UseLogSearchAPI = false
			pipeline := []map[string]interface{}{{"type": "aggregate", "aggregates": []interface{}{
				map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"},
			}}}

			if _, _, err := fetchLogJSONQuery(ctx, srv.Client(), cfg, pipeline,
				1_700_000_000_000, 1_700_000_600_000, GetLogsArgs{}); err != nil {
				t.Fatalf("fetchLogJSONQuery aggregate after one %d: %v", status, err)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("requests = %d, want 2", got)
			}
			assertSpanAttr(t, ended(), attrUpstreamStatus, attribute.IntValue(http.StatusOK))
		})

		t.Run("get_service_logs/"+http.StatusText(status), func(t *testing.T) {
			srv, calls, _ := sequencedQueryRangeServer(t, status, http.StatusOK)
			ctx, ended := utils.RecordedSpanContext(t)
			cfg := testLogsConfig(srv.URL)
			cfg.UseLogSearchAPI = false
			start, end := serviceLogsWindow()

			if _, err := fetchServiceLogs(ctx, srv.Client(), cfg, "checkout",
				start, end, 20, serviceLogsPipeline(), ""); err != nil {
				t.Fatalf("fetchServiceLogs after one %d: %v", status, err)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("requests = %d, want 2", got)
			}
			assertSpanAttr(t, ended(), attrUpstreamStatus, attribute.IntValue(http.StatusOK))
		})
	}
}

func TestQueryRange_RetriesAtMostOnceOnPersistent502(t *testing.T) {
	withLogQueryRetryDelay(t, 0)
	srv, calls, _ := sequencedQueryRangeServer(t, http.StatusBadGateway)
	cfg := testLogsConfig(srv.URL)
	cfg.UseLogSearchAPI = false

	_, _, err := fetchLogJSONQuery(context.Background(), srv.Client(), cfg,
		[]map[string]interface{}{{"type": "filter"}},
		1_700_000_000_000, 1_700_000_600_000, GetLogsArgs{})
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusBadGateway {
		t.Fatalf("err = %v, want HTTP 502", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestQueryRange_DoesNotRetryNonTransientStatuses(t *testing.T) {
	withLogQueryRetryDelay(t, 0)
	for _, status := range []int{
		http.StatusBadRequest, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusGatewayTimeout,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv, calls, _ := sequencedQueryRangeServer(t, status, http.StatusOK)
			cfg := testLogsConfig(srv.URL)
			cfg.UseLogSearchAPI = false

			_, _, err := fetchLogJSONQuery(context.Background(), srv.Client(), cfg,
				[]map[string]interface{}{{"type": "filter"}},
				1_700_000_000_000, 1_700_000_600_000, GetLogsArgs{})
			if err == nil {
				t.Fatalf("HTTP %d must fail the call", status)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("requests = %d, want 1", got)
			}
		})
	}
}

func TestQueryRange_CancelDuringRetryDelayStopsWithoutRetrying(t *testing.T) {
	withLogQueryRetryDelay(t, time.Hour)
	srv, calls, answered := sequencedQueryRangeServer(t, http.StatusServiceUnavailable, http.StatusOK)
	cfg := testLogsConfig(srv.URL)
	cfg.UseLogSearchAPI = false
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-answered
		cancel()
	}()

	_, _, err := fetchLogJSONQuery(ctx, srv.Client(), cfg,
		[]map[string]interface{}{{"type": "filter"}},
		1_700_000_000_000, 1_700_000_600_000, GetLogsArgs{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}
