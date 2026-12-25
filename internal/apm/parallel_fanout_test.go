package apm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func trackPeak(inFlight, peak *atomic.Int64) (int64, func()) {
	cur := inFlight.Add(1)
	for {
		p := peak.Load()
		if cur <= p || peak.CompareAndSwap(p, cur) {
			break
		}
	}
	return cur, func() { inFlight.Add(-1) }
}

func TestSummarizeServiceCounts_ParallelEquivalenceAndCancel(t *testing.T) {
	t.Run("merges all 4 classes concurrently", func(t *testing.T) {
		var inFlight, peak atomic.Int64
		allStarted := make(chan struct{})
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cur, done := trackPeak(&inFlight, &peak)
				defer done()
				body, _ := io.ReadAll(req.Body)
				if cur == 4 {
					close(allStarted)
				}
				select {
				case <-allStarted:
				case <-time.After(time.Second):
					t.Errorf("expected 4 concurrent requests, saw peak %d", peak.Load())
				}
				switch {
				case bytes.Contains(body, []byte(`http_status_code=~\"4.*\"`)):
					return jsonResponse(req, `[{"metric":{"service_name":"api","env":"prod"},"value":[1700000000,"5"]}]`), nil
				case bytes.Contains(body, []byte(`http_status_code=~\"5.*\"`)):
					return jsonResponse(req, `[{"metric":{"service_name":"api","env":"prod"},"value":[1700000000,"2"]}]`), nil
				case bytes.Contains(body, []byte(`grpc_status_code`)):
					return jsonResponse(req, `[{"metric":{"service_name":"api","env":"prod"},"value":[1700000000,"1"]}]`), nil
				default:
					return jsonResponse(req, `[{"metric":{"service_name":"api","env":"prod"},"value":[1700000000,"100"]}]`), nil
				}
			}),
		}

		rows, err := summarizeServiceCounts(context.Background(), client, benchConfig(), serviceCountScope{
			matcher: `env=~".*"`, windowMin: 60, end: 1700000000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if peak.Load() != 4 {
			t.Fatalf("peak concurrency = %d, want 4", peak.Load())
		}
		row := rows["api\x00prod"]
		if row == nil || row.RequestCount != 100 || row.HTTP4xxCount != 5 || row.HTTP5xxCount != 2 || row.GRPCErrorCount != 1 {
			t.Fatalf("unexpected row: %+v", row)
		}
	})

	t.Run("failure cancels siblings and returns original error", func(t *testing.T) {
		var canceled atomic.Int64
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(req.Body)
				if bytes.Contains(body, []byte(`http_status_code=~\"5.*\"`)) {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
						Request:    req,
					}, nil
				}
				<-req.Context().Done()
				canceled.Add(1)
				return nil, req.Context().Err()
			}),
		}

		_, err := summarizeServiceCounts(context.Background(), client, benchConfig(), serviceCountScope{
			matcher: `env=~".*"`, windowMin: 60, end: 1700000000,
		})
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "http_5xx_count") || !strings.Contains(err.Error(), "500") {
			t.Fatalf("err = %v, want http_5xx_count 500 error", err)
		}
		if canceled.Load() != 3 {
			t.Fatalf("canceled siblings = %d, want 3", canceled.Load())
		}
	})
}

func TestQueryGoldenSignals_ParallelWaveAndCancel(t *testing.T) {
	t.Run("runs all 5 queries in one wave", func(t *testing.T) {
		var inFlight, peak atomic.Int64
		allStarted := make(chan struct{})
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cur, done := trackPeak(&inFlight, &peak)
				defer done()
				body, _ := io.ReadAll(req.Body)
				if cur == 5 {
					close(allStarted)
				}
				select {
				case <-allStarted:
				case <-time.After(time.Second):
					t.Errorf("expected 5 concurrent requests, saw peak %d", peak.Load())
				}
				switch {
				case bytes.Contains(body, []byte("trace_service_response_time")):
					return jsonResponse(req, `[{"metric":{"service_name":"checkout","env":"prod","quantile":"p95"},"value":[1700000000,"120"]}]`), nil
				case bytes.Contains(body, []byte(`http_status_code=~\"5.*\"`)):
					return jsonResponse(req, `[{"metric":{"service_name":"checkout","env":"prod"},"value":[1700000000,"6"]}]`), nil
				case bytes.Contains(body, []byte(`grpc_status_code`)):
					return jsonResponse(req, `[{"metric":{"service_name":"checkout","env":"prod"},"value":[1700000000,"6"]}]`), nil
				case bytes.Contains(body, []byte(`http_status_code=~\"4.*\"`)):
					return jsonResponse(req, `[]`), nil
				default:
					return jsonResponse(req, `[{"metric":{"service_name":"checkout","env":"prod"},"value":[1700000000,"600"]}]`), nil
				}
			}),
		}
		start := time.Unix(1700000000-1800, 0).UTC()
		end := time.Unix(1700000000, 0).UTC()
		got, err := QueryGoldenSignals(context.Background(), client, benchConfig(), GoldenSignalsQuery{
			Services: []string{"checkout"}, Env: "prod", Window: TimeWindow{Start: start, End: end},
		})
		if err != nil {
			t.Fatal(err)
		}
		if peak.Load() != 5 {
			t.Fatalf("peak concurrency = %d, want 5", peak.Load())
		}
		s := got["checkout"]
		if s.RequestCount != 600 || s.ErrorCount != 12 || s.ThroughputRPM != 20 || s.ErrorRatePct == nil || *s.ErrorRatePct != 2 {
			t.Fatalf("unexpected signals: %+v", s)
		}
		if s.LatencyByEnv["prod"].P95Ms == nil || *s.LatencyByEnv["prod"].P95Ms != 120 {
			t.Fatalf("unexpected latency: %+v", s.LatencyByEnv)
		}
	})

	t.Run("latency error cancels count queries", func(t *testing.T) {
		var canceled atomic.Int64
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(req.Body)
				if bytes.Contains(body, []byte("trace_service_response_time")) {
					return &http.Response{
						StatusCode: http.StatusBadGateway,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":"bad gateway"}`)),
						Request:    req,
					}, nil
				}
				<-req.Context().Done()
				canceled.Add(1)
				return nil, req.Context().Err()
			}),
		}
		start := time.Unix(1700000000-1800, 0).UTC()
		end := time.Unix(1700000000, 0).UTC()
		_, err := QueryGoldenSignals(context.Background(), client, benchConfig(), GoldenSignalsQuery{
			Services: []string{"checkout"}, Env: "prod", Window: TimeWindow{Start: start, End: end},
		})
		if err == nil || !strings.Contains(err.Error(), "golden signals latency") || !strings.Contains(err.Error(), "502") {
			t.Fatalf("err = %v, want golden signals latency 502 error", err)
		}
		if canceled.Load() != 4 {
			t.Fatalf("canceled siblings = %d, want 4", canceled.Load())
		}
	})
}

func TestGetDatabaseServerMetrics_ProbeLimitAndBoundedConcurrency(t *testing.T) {
	var (
		inFlight, peak atomic.Int64
		probeMu        sync.Mutex
		probeLimits    []uint64
		queryCalls     atomic.Int64
	)
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_, done := trackPeak(&inFlight, &peak)
			defer done()
			body, _ := io.ReadAll(req.Body)
			if strings.Contains(req.URL.Path, "prom_label_values") {
				var in struct {
					Limit uint64 `json:"limit"`
				}
				_ = json.Unmarshal(body, &in)
				probeMu.Lock()
				probeLimits = append(probeLimits, in.Limit)
				probeMu.Unlock()
				return jsonResponse(req, `["metric_one"]`), nil
			}
			queryCalls.Add(1)
			if err := sleepWithContext(req.Context(), 5*time.Millisecond); err != nil {
				return nil, err
			}
			return jsonResponse(req, `[{"metric":{"oracledb_instance_name":"ORCL1"},"value":[1700000000,"7"]}]`), nil
		}),
	}

	handler := NewGetDatabaseServerMetricsHandler(client, benchConfig())
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		StartTimeISO: time.Unix(1700000000-3600, 0).UTC().Format(time.RFC3339),
		EndTimeISO:   time.Unix(1700000000, 0).UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(probeLimits) != len(dbExporterConfigs) {
		t.Fatalf("probe count = %d, want %d", len(probeLimits), len(dbExporterConfigs))
	}
	for i, limit := range probeLimits {
		if limit != 1 {
			t.Fatalf("probe[%d] limit = %d, want 1", i, limit)
		}
	}
	if peak.Load() > maxDBMetricConcurrency {
		t.Fatalf("peak concurrency = %d, exceeds cap %d", peak.Load(), maxDBMetricConcurrency)
	}
	if peak.Load() < 2 {
		t.Fatalf("peak concurrency = %d, expected parallel execution", peak.Load())
	}
	if queryCalls.Load() != 71 {
		t.Fatalf("query calls = %d, want 71", queryCalls.Load())
	}
	var payload struct {
		Count     int `json:"count"`
		Databases []struct {
			Available bool `json:"available"`
		} `json:"databases"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != len(dbExporterConfigs) || len(payload.Databases) != len(dbExporterConfigs) {
		t.Fatalf("got %d databases, want %d", payload.Count, len(dbExporterConfigs))
	}
}

func TestComputeGetMetricStatus_ParallelAgeAndIntervalAndCancel(t *testing.T) {
	t.Run("count runs first; age and scrape_interval run concurrently", func(t *testing.T) {
		var (
			inFlight, peak atomic.Int64
			bothStarted    = make(chan struct{})
		)
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cur, done := trackPeak(&inFlight, &peak)
				defer done()
				body, _ := io.ReadAll(req.Body)
				if bytes.Contains(body, []byte("count(last_over_time(")) {
					if cur != 1 {
						t.Errorf("count query ran concurrently with %d requests", cur-1)
					}
					return jsonResponse(req, `[{"metric":{},"value":[1700000000,"3"]}]`), nil
				}
				if cur == 2 {
					close(bothStarted)
				}
				select {
				case <-bothStarted:
				case <-time.After(time.Second):
					t.Errorf("expected age and scrape_interval to run concurrently")
				}
				return jsonResponse(req, `[{"metric":{},"value":[1700000000,"60"]}]`), nil
			}),
		}
		status, err := computeGetMetricStatus(context.Background(), client, benchConfig(), metricStatusRequest{
			Args: GetMetricStatusArgs{Metric: "up", WindowMinutes: 60}, EndTime: 1700000000,
		})
		if err != nil {
			t.Fatal(err)
		}
		if peak.Load() != 2 {
			t.Fatalf("peak concurrency = %d, want 2", peak.Load())
		}
		if !status.Live || status.SeriesCount != 3 || status.LastSampleAgeSeconds != 60 || status.InferredIntervalSeconds == nil || *status.InferredIntervalSeconds != 60 {
			t.Fatalf("unexpected status: %+v", status)
		}
	})

	t.Run("interval failure cancels age query", func(t *testing.T) {
		var canceled atomic.Int64
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(req.Body)
				if bytes.Contains(body, []byte("count(last_over_time(")) {
					return jsonResponse(req, `[{"metric":{},"value":[1700000000,"2"]}]`), nil
				}
				if bytes.Contains(body, []byte("scrape_interval(")) {
					return &http.Response{
						StatusCode: http.StatusBadGateway,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":"boom"}`)),
						Request:    req,
					}, nil
				}
				<-req.Context().Done()
				canceled.Add(1)
				return nil, req.Context().Err()
			}),
		}
		_, err := computeGetMetricStatus(context.Background(), client, benchConfig(), metricStatusRequest{
			Args: GetMetricStatusArgs{Metric: "up", WindowMinutes: 60}, EndTime: 1700000000,
		})
		if err == nil || !strings.Contains(err.Error(), "502") {
			t.Fatalf("err = %v, want 502 error", err)
		}
		if canceled.Load() != 1 {
			t.Fatalf("canceled age queries = %d, want 1", canceled.Load())
		}
	})
}
