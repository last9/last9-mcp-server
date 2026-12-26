package apm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type delayedPromRoundTripper struct {
	delay       time.Duration
	totalCalls  atomic.Int32
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
}

func (rt *delayedPromRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.totalCalls.Add(1)
	cur := rt.inFlight.Add(1)
	for {
		prev := rt.maxInFlight.Load()
		if cur <= prev || rt.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer rt.inFlight.Add(-1)

	select {
	case <-time.After(rt.delay):
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte("[]"))),
		Request:    req,
	}, nil
}

func newDelayedTestClient(delay time.Duration) (*http.Client, *delayedPromRoundTripper, models.Config) {
	rt := &delayedPromRoundTripper{delay: delay}
	client := &http.Client{Transport: rt}
	cfg := apmTestConfig("http://prom.test.invalid")
	return client, rt, cfg
}

func TestAPMParallelPromQLLatency(t *testing.T) {
	const delay = 50 * time.Millisecond
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	start1h := now.Add(-1 * time.Hour).Format(time.RFC3339)
	endISO := now.Format(time.RFC3339)
	start70d := now.Add(-70 * 24 * time.Hour).Format(time.RFC3339)

	cases := []struct {
		name           string
		wantCalls      int32
		minConcurrency int32
		maxConcurrency int32
		run            func(ctx context.Context, client *http.Client, cfg models.Config) error
	}{
		{
			name:           "get_service_summary",
			wantCalls:      4,
			minConcurrency: 2,
			maxConcurrency: promInstantQueryLimit,
			run: func(ctx context.Context, client *http.Client, cfg models.Config) error {
				_, _, err := NewServiceSummaryHandler(client, cfg)(ctx, &mcp.CallToolRequest{}, ServiceSummaryArgs{
					StartTimeISO: start1h,
					EndTimeISO:   endISO,
				})
				return err
			},
		},
		{
			name:           "get_service_operations_summary",
			wantCalls:      12,
			minConcurrency: 2,
			maxConcurrency: promInstantQueryLimit,
			run: func(ctx context.Context, client *http.Client, cfg models.Config) error {
				_, _, err := NewServiceOperationsSummaryHandler(client, cfg)(ctx, &mcp.CallToolRequest{}, ServiceOperationsSummaryArgs{
					ServiceName:  "checkout",
					StartTimeISO: start1h,
					EndTimeISO:   endISO,
				})
				return err
			},
		},
		{
			name:           "get_service_dependency_graph",
			wantCalls:      9,
			minConcurrency: 2,
			maxConcurrency: promInstantQueryLimit,
			run: func(ctx context.Context, client *http.Client, cfg models.Config) error {
				_, _, err := NewServiceDependencyGraphHandler(client, cfg)(ctx, &mcp.CallToolRequest{}, ServiceDependencyGraphArgs{
					ServiceName:  "checkout",
					StartTimeISO: start1h,
					EndTimeISO:   endISO,
				})
				return err
			},
		},
		{
			name:           "get_service_performance_details_1chunk",
			wantCalls:      9,
			minConcurrency: 2,
			maxConcurrency: perfDetailsMaxConcurrency,
			run: func(ctx context.Context, client *http.Client, cfg models.Config) error {
				_, _, err := NewServicePerformanceDetailsHandler(client, cfg)(ctx, &mcp.CallToolRequest{}, ServicePerformanceDetailsArgs{
					ServiceName:  "checkout",
					StartTimeISO: start1h,
					EndTimeISO:   endISO,
				})
				return err
			},
		},
		{
			name:           "get_service_performance_details_2chunks",
			wantCalls:      18,
			minConcurrency: 2,
			maxConcurrency: perfDetailsMaxConcurrency,
			run: func(ctx context.Context, client *http.Client, cfg models.Config) error {
				_, _, err := NewServicePerformanceDetailsHandler(client, cfg)(ctx, &mcp.CallToolRequest{}, ServicePerformanceDetailsArgs{
					ServiceName:  "checkout",
					StartTimeISO: start70d,
					EndTimeISO:   endISO,
				})
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, rt, cfg := newDelayedTestClient(delay)
			start := time.Now()
			if err := tc.run(context.Background(), client, cfg); err != nil {
				t.Fatalf("handler error: %v", err)
			}
			elapsed := time.Since(start)
			gotCalls := rt.totalCalls.Load()
			gotMax := rt.maxInFlight.Load()
			t.Logf("%s: elapsed=%v calls=%d maxInFlight=%d", tc.name, elapsed.Round(time.Millisecond), gotCalls, gotMax)
			if gotCalls != tc.wantCalls {
				t.Errorf("got %d calls, want %d", gotCalls, tc.wantCalls)
			}
			if gotMax < tc.minConcurrency {
				t.Errorf("maxInFlight=%d below expected minimum concurrency %d", gotMax, tc.minConcurrency)
			}
			if gotMax > tc.maxConcurrency {
				t.Errorf("maxInFlight=%d exceeded cap %d", gotMax, tc.maxConcurrency)
			}
		})
	}
}

// analyze_change_impact runs two QueryGoldenSignals windows concurrently, so
// its class queries stay sequential to keep that caller's combined burst at two.
func TestQueryGoldenSignalsKeepsCountQueriesSequential(t *testing.T) {
	client, rt, cfg := newDelayedTestClient(20 * time.Millisecond)
	end := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err := QueryGoldenSignals(context.Background(), client, cfg, GoldenSignalsQuery{
		Services: []string{"checkout"},
		Window:   TimeWindow{Start: end.Add(-time.Hour), End: end},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.maxInFlight.Load(); got != 1 {
		t.Fatalf("golden-signals max in flight = %d, want 1", got)
	}
}

type failingDelayRoundTripper struct {
	counter atomic.Int32
}

func (rt *failingDelayRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	n := rt.counter.Add(1)
	// Reverse delay so later-started requests finish earlier, testing deterministic merge order.
	delay := time.Duration(max(0, 10-int(n))) * 5 * time.Millisecond
	select {
	case <-time.After(delay):
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	return &http.Response{
		StatusCode: http.StatusInternalServerError,
		Header:     http.Header{"Content-Type": []string{"text/plain"}},
		Body:       io.NopCloser(strings.NewReader("upstream error")),
		Request:    req,
	}, nil
}

func TestServicePerformanceDetails_PartialErrorsDeterministicOrder(t *testing.T) {
	client := &http.Client{Transport: &failingDelayRoundTripper{}}
	cfg := apmTestConfig("http://prom.test.invalid")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	res, _, err := NewServicePerformanceDetailsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, ServicePerformanceDetailsArgs{
		ServiceName:   "checkout",
		StartTimeISO:  now.Add(-1 * time.Hour).Format(time.RFC3339),
		EndTimeISO:    now.Format(time.RFC3339),
		IncludeSeries: true,
	})
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	var got ServicePerformanceDetails
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	wantLabels := []string{
		"service performance details apdex",
		"service performance details response_times",
		"service performance details availability",
		"service performance details throughput",
		"service performance details error_rate",
		"service performance details error_percent",
		"service performance details top_operations_by_response_time",
		"service performance details top_operations_by_error_rate",
		"service performance details top_errors",
	}
	if len(got.PartialErrors) != len(wantLabels) {
		t.Fatalf("got %d partial errors, want %d: %v", len(got.PartialErrors), len(wantLabels), got.PartialErrors)
	}
	for i, want := range wantLabels {
		if !strings.Contains(got.PartialErrors[i], want) {
			t.Errorf("partial_errors[%d] = %q, want substring %q", i, got.PartialErrors[i], want)
		}
	}
}

type truncatedDelayRoundTripper struct {
	counter atomic.Int32
}

func (rt *truncatedDelayRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	n := rt.counter.Add(1)
	// Reverse delay so later-started requests fail first in time.
	delay := time.Duration(max(0, 10-int(n))) * 10 * time.Millisecond
	select {
	case <-time.After(delay):
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":`)),
		Request:    req,
	}, nil
}

func TestServiceSummary_DeterministicErrorOrder(t *testing.T) {
	client := &http.Client{Transport: &truncatedDelayRoundTripper{}}
	cfg := apmTestConfig("http://prom.test.invalid")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	_, _, err := NewServiceSummaryHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, ServiceSummaryArgs{
		StartTimeISO: now.Add(-1 * time.Hour).Format(time.RFC3339),
		EndTimeISO:   now.Format(time.RFC3339),
	})
	if err == nil {
		t.Fatal("expected error when all class responses are truncated")
	}
	if !strings.Contains(err.Error(), "service summary request_count") {
		t.Fatalf("error = %q, want first class in order %q", err.Error(), "service summary request_count")
	}
}

func TestServicePerformanceDetails_FatalErrorDeterministicOrder(t *testing.T) {
	client := &http.Client{Transport: &truncatedDelayRoundTripper{}}
	cfg := apmTestConfig("http://prom.test.invalid")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	_, _, err := NewServicePerformanceDetailsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, ServicePerformanceDetailsArgs{
		ServiceName:   "checkout",
		StartTimeISO:  now.Add(-1 * time.Hour).Format(time.RFC3339),
		EndTimeISO:    now.Format(time.RFC3339),
		IncludeSeries: true,
	})
	if err == nil {
		t.Fatal("expected error when all single-chunk responses are truncated")
	}
	if !strings.Contains(err.Error(), "apdex") {
		t.Fatalf("error = %q, want first metric in order %q", err.Error(), "apdex")
	}
}
