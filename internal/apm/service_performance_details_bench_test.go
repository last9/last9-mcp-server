package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/constants"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type slowPerfRoundTripper struct {
	slowEndByChunk map[int64]bool
	failMetric     string
}

func (rt *slowPerfRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()

	var payload struct {
		Query     string `json:"query"`
		Timestamp int64  `json:"timestamp"`
	}
	_ = json.Unmarshal(body, &payload)

	delay := 40 * time.Millisecond
	if rt.slowEndByChunk[payload.Timestamp] {
		delay = 100 * time.Millisecond
	}
	timer := time.NewTimer(delay)
	select {
	case <-req.Context().Done():
		timer.Stop()
		return nil, req.Context().Err()
	case <-timer.C:
	}

	if rt.failMetric != "" && strings.Contains(payload.Query, rt.failMetric) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":"boom"}`)),
			Request:    req,
		}, nil
	}

	respBody := "[]"
	if req.URL.Path == constants.EndpointPromQuery {
		respBody = fmt.Sprintf(`[{"metric":{"http_status_code":"200"},"values":[[%d,"1"]]}]`, payload.Timestamp)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(respBody)),
		Request:    req,
	}, nil
}

func BenchmarkServicePerformanceDetails_SlowChunks(b *testing.B) {
	end := time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		windowDays int
	}{
		{name: "1chunk_10d", windowDays: 10},
		{name: "11chunks_366d", windowDays: 366},
	}

	for _, tc := range cases {
		start := end.Add(-time.Duration(tc.windowDays) * 24 * time.Hour)
		chunks := splitIntoPerfDetailsChunks(start.Unix(), end.Unix())
		slowEnds := map[int64]bool{chunks[len(chunks)-1].end: true}
		client := &http.Client{Transport: &slowPerfRoundTripper{slowEndByChunk: slowEnds}}
		handler := NewServicePerformanceDetailsHandler(client, apmTestConfig("http://perf.invalid"))
		args := ServicePerformanceDetailsArgs{
			ServiceName:   "svc",
			Env:           "prod",
			StartTimeISO:  start.Format(time.RFC3339),
			EndTimeISO:    end.Format(time.RFC3339),
			IncludeSeries: true,
		}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
					b.Fatalf("handler error: %v", err)
				}
			}
		})
	}
}

func BenchmarkSeriesLabelKey(b *testing.B) {
	cases := []struct {
		name   string
		labels map[string]string
	}{
		{name: "0labels", labels: map[string]string{}},
		{name: "1label", labels: map[string]string{"http_status_code": "200"}},
		{name: "2labels", labels: map[string]string{"service_name": "checkout-api", "http_status_code": "500"}},
		{
			name: "6labels",
			labels: map[string]string{
				"service_name": "checkout-api", "env": "prod", "http_status_code": "200",
				"span_kind": "SPAN_KIND_SERVER", "quantile": "p95", "region": "ap-south-1",
			},
		},
		{
			name: "12labels",
			labels: map[string]string{
				"l01": "v01", "l02": "v02", "l03": "v03", "l04": "v04",
				"l05": "v05", "l06": "v06", "l07": "v07", "l08": "v08",
				"l09": "v09", "l10": "v10", "l11": "v11", "l12": "v12",
			},
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink string
			for i := 0; i < b.N; i++ {
				sink = seriesLabelKey(tc.labels)
			}
			_ = sink
		})
	}
}
