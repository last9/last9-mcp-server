package apm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func benchConfig() models.Config {
	return models.Config{
		APIBaseURL: "https://bench.invalid/api/v4/organizations/acme",
		Region:     "us-east-1",
		OrgSlug:    "acme",
		ClusterID:  "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "bench-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func jsonResponse(req *http.Request, body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newDelayedPromClient(delay time.Duration, fn func(path string, body []byte) string) (*http.Client, *atomic.Int64, *atomic.Int64) {
	var inFlight, peak atomic.Int64
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cur := inFlight.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			var body []byte
			if req.Body != nil {
				body, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
			}
			if err := sleepWithContext(req.Context(), delay); err != nil {
				return nil, err
			}
			return jsonResponse(req, fn(req.URL.Path, body)), nil
		}),
	}
	return client, &inFlight, &peak
}

func BenchmarkSummarizeServiceCounts(b *testing.B) {
	client, _, peak := newDelayedPromClient(50*time.Millisecond, func(_ string, _ []byte) string {
		return `[{"metric":{"service_name":"checkout","env":"prod"},"value":[1700000000,"100"]}]`
	})
	cfg := benchConfig()
	scope := serviceCountScope{matcher: `env=~".*"`, windowMin: 60, end: 1700000000}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := summarizeServiceCounts(context.Background(), client, cfg, scope)
		if err != nil {
			b.Fatal(err)
		}
		if len(rows) != 1 {
			b.Fatalf("got %d rows, want 1", len(rows))
		}
	}
	b.ReportMetric(float64(peak.Load()), "peak_concurrency")
}

func BenchmarkQueryGoldenSignals(b *testing.B) {
	client, _, peak := newDelayedPromClient(50*time.Millisecond, func(_ string, body []byte) string {
		if bytes.Contains(body, []byte("trace_service_response_time")) {
			return `[{"metric":{"service_name":"checkout","env":"prod","quantile":"p95"},"value":[1700000000,"120"]}]`
		}
		return `[{"metric":{"service_name":"checkout","env":"prod"},"value":[1700000000,"100"]}]`
	})
	cfg := benchConfig()
	start := time.Unix(1700000000-3600, 0).UTC()
	end := time.Unix(1700000000, 0).UTC()
	q := GoldenSignalsQuery{
		Services: []string{"checkout"},
		Env:      "prod",
		Window:   TimeWindow{Start: start, End: end},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		signals, err := QueryGoldenSignals(context.Background(), client, cfg, q)
		if err != nil {
			b.Fatal(err)
		}
		if len(signals) != 1 {
			b.Fatalf("got %d signals, want 1", len(signals))
		}
	}
	b.ReportMetric(float64(peak.Load()), "peak_concurrency")
}

func BenchmarkGetDatabaseServerMetrics_AllExporters(b *testing.B) {
	var probeBytes, probeCalls, queryCalls atomic.Int64
	client, _, peak := newDelayedPromClient(50*time.Millisecond, func(path string, body []byte) string {
		if strings.Contains(path, "prom_label_values") {
			probeCalls.Add(1)
			var req struct {
				Matches []string `json:"matches"`
				Limit   uint64   `json:"limit"`
			}
			_ = json.Unmarshal(body, &req)
			prefix := "metric_"
			for name, exp := range dbExporterConfigs {
				if len(req.Matches) > 0 && strings.Contains(req.Matches[0], exp.MetricPrefixes[0]) {
					prefix = exp.MetricPrefixes[0]
					_ = name
					break
				}
			}
			count := 200
			if req.Limit > 0 && int(req.Limit) < count {
				count = int(req.Limit)
			}
			names := make([]string, count)
			for i := range names {
				names[i] = fmt.Sprintf("%smetric_%03d_total", prefix, i)
			}
			respBytes, _ := json.Marshal(names)
			probeBytes.Add(int64(len(respBytes)))
			return string(respBytes)
		}
		queryCalls.Add(1)
		return `[{"metric":{"oracledb_instance_name":"ORCL1"},"value":[1700000000,"42"]}]`
	})
	cfg := benchConfig()
	handler := NewGetDatabaseServerMetricsHandler(client, cfg)
	args := GetDatabaseServerMetricsArgs{
		StartTimeISO: time.Unix(1700000000-3600, 0).UTC().Format(time.RFC3339),
		EndTimeISO:   time.Unix(1700000000, 0).UTC().Format(time.RFC3339),
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil {
			b.Fatal(err)
		}
		if res == nil || len(res.Content) == 0 {
			b.Fatal("empty response")
		}
	}
	b.ReportMetric(float64(peak.Load()), "peak_concurrency")
	b.ReportMetric(float64(probeBytes.Load())/float64(b.N), "probe_bytes/op")
	b.ReportMetric(float64(probeCalls.Load())/float64(b.N), "probe_calls/op")
	b.ReportMetric(float64(queryCalls.Load())/float64(b.N), "query_calls/op")
}

func BenchmarkComputeGetMetricStatus(b *testing.B) {
	client, _, peak := newDelayedPromClient(50*time.Millisecond, func(_ string, body []byte) string {
		switch {
		case bytes.Contains(body, []byte("count(last_over_time(")):
			return `[{"metric":{},"value":[1700000000,"3"]}]`
		case bytes.Contains(body, []byte("time() - timestamp(")):
			return `[{"metric":{},"value":[1700000000,"86400"]}]`
		default:
			return `[{"metric":{},"value":[1700000000,"86400"]}]`
		}
	})
	cfg := benchConfig()
	req := metricStatusRequest{
		Args:    GetMetricStatusArgs{Metric: "up", WindowMinutes: 60},
		EndTime: 1700000000,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		status, err := computeGetMetricStatus(context.Background(), client, cfg, req)
		if err != nil {
			b.Fatal(err)
		}
		if !status.Live || status.SeriesCount != 3 {
			b.Fatalf("unexpected status: %+v", status)
		}
	}
	b.ReportMetric(float64(peak.Load()), "peak_concurrency")
}
