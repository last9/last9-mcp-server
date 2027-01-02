package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type delayedRoundTripper struct {
	delay     time.Duration
	responses map[string][]byte
	status    map[string]int
}

func (d *delayedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
	}
	if d.delay > 0 {
		timer := time.NewTimer(d.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	body, ok := d.responses[req.URL.Path]
	if !ok {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    req,
		}, nil
	}
	status := d.status[req.URL.Path]
	if status == 0 {
		status = http.StatusOK
	}
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     hdr,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

func newBenchConfig() models.Config {
	return models.Config{
		APIBaseURL: "http://bench.invalid",
		OrgSlug:    "last9",
		ClusterID:  "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "bench-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

func BenchmarkGetAlertHygiene(b *testing.B) {
	now := time.Now().UTC().Truncate(time.Minute)
	routed := true
	fires := int64(5)
	hygieneBody, _ := json.Marshal(alerts.GetAlertHygieneResponse{
		Period: alerts.HygienePeriod{From: now.Add(-7 * 24 * time.Hour), To: now, Timezone: "UTC"},
		Coverage: alerts.HygieneCoverage{
			Lifecycle: alerts.HygieneCoverageSource{Status: alerts.HygieneStatusComplete},
			Delivery:  alerts.HygieneCoverageSource{Status: alerts.HygieneStatusComplete},
		},
		Rules: []alerts.HygieneRule{{
			RuleID:    "r1",
			RuleName:  "rule-1",
			FireCount: &alerts.HealthMetric{Status: alerts.HygieneStatusAvailable, Count: &fires},
			Routed:    &routed,
		}},
	})
	rulesBody, _ := json.Marshal(AlertConfigResponse{{
		ID:       "r1",
		EntityID: "g1",
		RuleName: "rule-1",
	}})
	client := &http.Client{Transport: &delayedRoundTripper{
		delay: 50 * time.Millisecond,
		responses: map[string][]byte{
			"/alerts/hygiene":            hygieneBody,
			constants.EndpointAlertRules: rulesBody,
		},
	}}
	handler := NewGetAlertHygieneHandler(client, newBenchConfig())
	req := &mcp.CallToolRequest{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := handler(context.Background(), req, GetAlertHygieneArgs{Window: "7d"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetAlertConfig(b *testing.B) {
	channelsBody, _ := json.Marshal([]NotificationChannel{{ID: 1, Name: "slack-1", Type: "slack", ServiceFQID: "entity-1"}})
	rulesBody, _ := json.Marshal(sampleAlertConfigRules())
	client := &http.Client{Transport: &delayedRoundTripper{
		delay: 50 * time.Millisecond,
		responses: map[string][]byte{
			constants.EndpointNotificationSettings: channelsBody,
			constants.EndpointAlertRules:           rulesBody,
		},
	}}
	handler := NewGetAlertConfigHandler(client, newBenchConfig())
	req := &mcp.CallToolRequest{}
	args := GetAlertConfigArgs{RuleID: "no-match"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := handler(context.Background(), req, args); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetAlertGroups(b *testing.B) {
	entitiesBody, _ := json.Marshal(sampleAlertGroupsWithZeroRuleEntity())
	rulesBody, _ := json.Marshal(sampleAlertConfigRules())
	client := &http.Client{Transport: &delayedRoundTripper{
		delay: 50 * time.Millisecond,
		responses: map[string][]byte{
			constants.EndpointEntitiesList: entitiesBody,
			constants.EndpointAlertRules:   rulesBody,
		},
	}}
	handler := NewGetAlertGroupsHandler(client, newBenchConfig())
	req := &mcp.CallToolRequest{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := handler(context.Background(), req, GetAlertGroupsArgs{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetAlertOperationsSummary_IncludeRules(b *testing.B) {
	client := &http.Client{Transport: &delayedRoundTripper{
		delay: 50 * time.Millisecond,
		responses: map[string][]byte{
			"/alerts/health_summary": []byte(opsSummaryBody),
			"/alerts/hygiene":        []byte(`{"rules":[]}`),
		},
	}}
	handler := NewGetAlertOperationsSummaryHandler(client, newBenchConfig())
	req := &mcp.CallToolRequest{}
	args := GetAlertOperationsSummaryArgs{
		StartTimeISO: "2026-10-16T00:00:00Z",
		EndTimeISO:   "2026-10-23T00:00:00Z",
		IncludeRules: true,
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, _, err := handler(context.Background(), req, args)
		if err != nil || res.IsError {
			b.Fatalf("res=%+v err=%v", res, err)
		}
	}
}

func BenchmarkAlertRuleState_Format500x100(b *testing.B) {
	const (
		numRules  = 500
		startTime = int64(1718000000)
		step      = int64(60)
		endTime   = startTime + 99*step
	)
	var sb strings.Builder
	sb.WriteString(`{"timestamp":1718000000,"window":60,"alert_rules":[`)
	for i := 0; i < numRules; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		state := "normal"
		if i%5 == 0 {
			state = "firing"
		}
		fmt.Fprintf(&sb, `{"rule_id":"rule-%03d","state":"%s"}`, i, state)
	}
	sb.WriteString(`]}`)
	monitorBody := []byte(sb.String())

	client := &http.Client{Transport: &delayedRoundTripper{
		delay: 0,
		responses: map[string][]byte{
			constants.EndpointAlertsMonitor: monitorBody,
		},
	}}
	handler := NewAlertRuleStateHandler(client, newBenchConfig())
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	args := AlertRuleStateRequest{
		StartTime: ts(startTime),
		EndTime:   ts(endTime),
		Step:      step,
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, _, err := handler(context.Background(), req, args)
		if err != nil || res.IsError {
			b.Fatalf("res=%+v err=%v", res, err)
		}
	}
}

func BenchmarkChartQueryRefusal_Parallel(b *testing.B) {
	resetDescribedChartMetrics()
	b.Cleanup(resetDescribedChartMetrics)
	signals := make([]alerts.Signal, 16)
	for i := range signals {
		signals[i] = alerts.Signal{EvalQuery: fmt.Sprintf("sum(rate(service_metric_%02d_total[5m]))", i)}
	}
	recordDescribedChart(nil, "discover-service/latency", signals)
	const query = `sum by (service_name) (rate({__name__=~"http_requests_.*|grpc_server_.*|db_query_.*",env="prod"}[5m]))`
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if refusal := chartQueryRefusal(nil, "query", query); refusal != "" {
				b.Fatalf("unexpected refusal: %s", refusal)
			}
		}
	})
}

func BenchmarkChartQueryGuard_OpenSessionEviction(b *testing.B) {
	const totalSessions = maxGuardedSessions * 2
	for i := 0; i < b.N; i++ {
		resetDescribedChartMetrics()
		server := mcp.NewServer(&mcp.Implementation{Name: "bench-server", Version: "0"}, nil)
		sessions := make([]*mcp.ServerSession, totalSessions)
		for j := range sessions {
			st, _ := mcp.NewInMemoryTransports()
			session, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				b.Fatal(err)
			}
			sessions[j] = session
		}
		// Let server.Connect goroutines settle before measuring guard watcher goroutines.
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		before := runtime.NumGoroutine()
		signal := []alerts.Signal{{EvalQuery: "m1"}}
		for _, s := range sessions {
			recordDescribedChart(s, "discover-service/chart-a", signal)
		}
		time.Sleep(20 * time.Millisecond)
		after := runtime.NumGoroutine()
		b.ReportMetric(float64(after-before), "goroutines_delta")
		for _, s := range sessions {
			_ = s.Close()
		}
		resetDescribedChartMetrics()
	}
}
