package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/constants"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func refSeriesLabelKey(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte(';')
	}
	return b.String()
}

func TestSeriesLabelKey_MatchesReference(t *testing.T) {
	cases := []map[string]string{
		nil,
		{},
		{"a": "1"},
		{"": ""},
		{"z": "last", "a": "first"},
		{"a": "first", "z": "last"},
		{"same": "x=y;z"},
		{"k3": "v3", "k1": "v1", "k2": "v2"},
		{"l8": "8", "l7": "7", "l6": "6", "l5": "5", "l4": "4", "l3": "3", "l2": "2", "l1": "1"},
		{"l9": "9", "l8": "8", "l7": "7", "l6": "6", "l5": "5", "l4": "4", "l3": "3", "l2": "2", "l1": "1"},
		{
			"l12": "12", "l11": "11", "l10": "10", "l09": "09", "l08": "08", "l07": "07",
			"l06": "06", "l05": "05", "l04": "04", "l03": "03", "l02": "02", "l01": "01",
		},
	}
	for i, tc := range cases {
		got, want := seriesLabelKey(tc), refSeriesLabelKey(tc)
		if got != want {
			t.Errorf("case %d (%v): got %q, want %q", i, tc, got, want)
		}
	}
}

type poolCheckRoundTripper struct {
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	mu          sync.Mutex
	sawDeadline bool
	sawNoDL     bool
	fn          func(req *http.Request, query string, ts int64) (*http.Response, error)
}

func (rt *poolCheckRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	cur := rt.inFlight.Add(1)
	for {
		prev := rt.maxInFlight.Load()
		if cur <= prev || rt.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer rt.inFlight.Add(-1)

	_, hasDL := req.Context().Deadline()
	rt.mu.Lock()
	if hasDL {
		rt.sawDeadline = true
	} else {
		rt.sawNoDL = true
	}
	rt.mu.Unlock()

	body, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()
	var payload struct {
		Query     string `json:"query"`
		Timestamp int64  `json:"timestamp"`
	}
	_ = json.Unmarshal(body, &payload)
	return rt.fn(req, payload.Query, payload.Timestamp)
}

func TestServicePerformanceDetails_SharedPoolBoundsAndDeadlines(t *testing.T) {
	end := time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		days         int
		wantDeadline bool
	}{
		{name: "single_chunk_concurrent_no_deadline", days: 10, wantDeadline: false},
		{name: "multi_chunk_concurrent_with_deadline", days: 366, wantDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &poolCheckRoundTripper{
				fn: func(req *http.Request, _ string, ts int64) (*http.Response, error) {
					time.Sleep(15 * time.Millisecond)
					body := "[]"
					if req.URL.Path == constants.EndpointPromQuery {
						body = fmt.Sprintf(`[{"metric":{"http_status_code":"200"},"values":[[%d,"1"]]}]`, ts)
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
						Request:    req,
					}, nil
				},
			}
			handler := NewServicePerformanceDetailsHandler(&http.Client{Transport: rt}, apmTestConfig("http://perf.invalid"))
			args := ServicePerformanceDetailsArgs{
				ServiceName:   "svc",
				Env:           "prod",
				StartTimeISO:  end.Add(-time.Duration(tc.days) * 24 * time.Hour).Format(time.RFC3339),
				EndTimeISO:    end.Format(time.RFC3339),
				IncludeSeries: true,
			}
			if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if max := rt.maxInFlight.Load(); max < 2 || max > perfDetailsMaxConcurrency {
				t.Fatalf("max in-flight = %d, want in [2, %d]", max, perfDetailsMaxConcurrency)
			}
			if tc.wantDeadline && (!rt.sawDeadline || rt.sawNoDL) {
				t.Fatalf("multi-chunk deadline flags = (sawDL=%v, sawNoDL=%v), want (true, false)", rt.sawDeadline, rt.sawNoDL)
			}
			if !tc.wantDeadline && (rt.sawDeadline || !rt.sawNoDL) {
				t.Fatalf("single-chunk deadline flags = (sawDL=%v, sawNoDL=%v), want (false, true)", rt.sawDeadline, rt.sawNoDL)
			}
		})
	}
}

func TestServicePerformanceDetails_SingleChunkHardAndSoftErrors(t *testing.T) {
	end := time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC)
	baseArgs := ServicePerformanceDetailsArgs{
		ServiceName:   "svc",
		Env:           "prod",
		StartTimeISO:  end.Add(-10 * 24 * time.Hour).Format(time.RFC3339),
		EndTimeISO:    end.Format(time.RFC3339),
		IncludeSeries: true,
	}

	t.Run("hard_parse_error_on_later_metric_not_masked_by_sibling_cancel", func(t *testing.T) {
		rt := &poolCheckRoundTripper{
			fn: func(req *http.Request, query string, ts int64) (*http.Response, error) {
				if strings.Contains(query, "sum by (http_status_code)(rate(") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("not-json")),
						Request:    req,
					}, nil
				}
				timer := time.NewTimer(80 * time.Millisecond)
				select {
				case <-req.Context().Done():
					timer.Stop()
					return nil, context.Cause(req.Context())
				case <-timer.C:
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("[]")),
					Request:    req,
				}, nil
			},
		}
		handler := NewServicePerformanceDetailsHandler(&http.Client{Transport: rt}, apmTestConfig("http://perf.invalid"))
		_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, baseArgs)
		if err == nil || !strings.Contains(err.Error(), "failed to parse throughput response") {
			t.Fatalf("err = %v, want throughput parse error", err)
		}
	})

	t.Run("earliest_metric_hard_error_wins_when_a_later_metric_fails_first", func(t *testing.T) {
		rt := &poolCheckRoundTripper{
			fn: func(req *http.Request, query string, ts int64) (*http.Response, error) {
				if strings.Contains(query, "trace_service_apdex_score") {
					timer := time.NewTimer(40 * time.Millisecond)
					select {
					case <-req.Context().Done():
						timer.Stop()
						return nil, context.Cause(req.Context())
					case <-timer.C:
					}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("not-json")),
					Request:    req,
				}, nil
			},
		}
		handler := NewServicePerformanceDetailsHandler(&http.Client{Transport: rt}, apmTestConfig("http://perf.invalid"))
		_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, baseArgs)
		if err == nil || !strings.Contains(err.Error(), "failed to parse apdex score") {
			t.Fatalf("err = %v, want apdex parse error (first metric in order)", err)
		}
	})

	t.Run("soft_status_error_recorded_without_chunk_prefix", func(t *testing.T) {
		rt := &poolCheckRoundTripper{
			fn: func(req *http.Request, query string, ts int64) (*http.Response, error) {
				if strings.Contains(query, "trace_service_apdex_score") {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Body:       io.NopCloser(strings.NewReader(`{"error":"boom"}`)),
						Request:    req,
					}, nil
				}
				body := "[]"
				if req.URL.Path == constants.EndpointPromQuery {
					body = fmt.Sprintf(`[{"metric":{"http_status_code":"200"},"values":[[%d,"2"]]}]`, ts)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			},
		}
		handler := NewServicePerformanceDetailsHandler(&http.Client{Transport: rt}, apmTestConfig("http://perf.invalid"))
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, baseArgs)
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		var details ServicePerformanceDetails
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &details); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(details.PartialErrors) != 1 || strings.HasPrefix(details.PartialErrors[0], "chunk ") {
			t.Fatalf("partial_errors = %+v, want single unprefixed error", details.PartialErrors)
		}
		if len(details.Throughput) != 1 {
			t.Fatalf("throughput = %+v, want 1 surviving series", details.Throughput)
		}
	})

	t.Run("multi_chunk_partial_error_ordered_by_metric_not_completion", func(t *testing.T) {
		start := end.Add(-90 * 24 * time.Hour)
		rt := &poolCheckRoundTripper{
			fn: func(req *http.Request, query string, ts int64) (*http.Response, error) {
				if strings.Contains(query, "trace_service_apdex_score") {
					time.Sleep(30 * time.Millisecond)
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Body:       io.NopCloser(strings.NewReader(`{"error":"apdex-boom"}`)),
						Request:    req,
					}, nil
				}
				if strings.Contains(query, "sum by (exception_type)(sum by (exception_type, span_kind)") {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Body:       io.NopCloser(strings.NewReader(`{"error":"top-errors-boom"}`)),
						Request:    req,
					}, nil
				}
				body := "[]"
				if req.URL.Path == constants.EndpointPromQuery {
					body = fmt.Sprintf(`[{"metric":{"http_status_code":"200"},"values":[[%d,"3"]]}]`, ts)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			},
		}
		args := baseArgs
		args.StartTimeISO = start.Format(time.RFC3339)
		handler := NewServicePerformanceDetailsHandler(&http.Client{Transport: rt}, apmTestConfig("http://perf.invalid"))
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		var details ServicePerformanceDetails
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &details); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(details.PartialErrors) != 6 {
			t.Fatalf("partial_errors = %d (%+v), want 6 (3 apdex + 3 top_errors)", len(details.PartialErrors), details.PartialErrors)
		}
		for i := 0; i < 3; i++ {
			if !strings.Contains(details.PartialErrors[i], "apdex") {
				t.Errorf("partial_errors[%d] = %q, want apdex first", i, details.PartialErrors[i])
			}
		}
		for i := 3; i < 6; i++ {
			if !strings.Contains(details.PartialErrors[i], "top_errors") {
				t.Errorf("partial_errors[%d] = %q, want top_errors second", i, details.PartialErrors[i])
			}
		}
	})
}
