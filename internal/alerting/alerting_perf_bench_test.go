package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type kpiBenchServer struct {
	server       *httptest.Server
	httpRequests atomic.Int64
	listRequests atomic.Int64
	getRequests  atomic.Int64
}

func newKPIBenchServer(
	latency time.Duration,
	kpisByEntity map[string][]kpiResponse,
	failEntity string,
) *kpiBenchServer {
	s := &kpiBenchServer{}
	byEntityAndID := make(map[string]map[string]kpiResponse, len(kpisByEntity))
	for entityID, kpis := range kpisByEntity {
		m := make(map[string]kpiResponse, len(kpis))
		for _, k := range kpis {
			m[k.ID] = k
		}
		byEntityAndID[entityID] = m
	}

	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.httpRequests.Add(1)
		if latency > 0 {
			timer := time.NewTimer(latency)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}

		// /entities/{entityID}/kpis or /entities/{entityID}/kpis/{kpiID}
		if strings.HasPrefix(r.URL.Path, "/entities/") {
			parts := strings.Split(r.URL.Path, "/")
			if len(parts) == 4 && parts[3] == "kpis" {
				s.listRequests.Add(1)
				entityID := parts[2]
				if failEntity != "" && entityID == failEntity {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":"upstream error"}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(kpisByEntity[entityID])
				return
			}
			if len(parts) == 5 && parts[3] == "kpis" {
				s.getRequests.Add(1)
				entityID, kpiID := parts[2], parts[4]
				if failEntity != "" && entityID == failEntity {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":"upstream error"}`))
					return
				}
				if kpi, ok := byEntityAndID[entityID][kpiID]; ok {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(kpi)
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
				return
			}
		}
		http.NotFound(w, r)
	}))
	return s
}

func makeKPIBenchFixture(numEntities, kpisPerEntity, missingFromFirst int) (AlertConfigResponse, map[string][]kpiResponse) {
	rules := make(AlertConfigResponse, 0, numEntities*kpisPerEntity)
	kpisByEntity := make(map[string][]kpiResponse, numEntities)
	for e := range numEntities {
		entityID := fmt.Sprintf("entity-%d", e)
		kpis := make([]kpiResponse, 0, kpisPerEntity)
		for m := range kpisPerEntity {
			kpiID := fmt.Sprintf("kpi-%d-%d", e, m)
			rules = append(rules, AlertRule{
				ID:       fmt.Sprintf("rule-%d-%d", e, m),
				EntityID: entityID,
				RuleName: fmt.Sprintf("Rule %d %d", e, m),
				ExpressionArgs: map[string]AlertRuleExpressionArg{
					"metric": {ID: kpiID},
				},
			})
			if e == 0 && m < missingFromFirst {
				continue
			}
			kpis = append(kpis, kpiResponse{
				ID:   kpiID,
				Name: fmt.Sprintf("kpi_name_%d_%d", e, m),
				Definition: kpiDefinition{
					Query: fmt.Sprintf(`sum(rate(http_requests_total{entity="%s",kpi="%d"}[5m]))`, entityID, m),
					Unit:  "req/s",
				},
			})
		}
		kpisByEntity[entityID] = kpis
	}
	return rules, kpisByEntity
}

func cloneRulesForBench(src AlertConfigResponse) AlertConfigResponse {
	dst := make(AlertConfigResponse, len(src))
	for i, r := range src {
		dst[i] = r
		if r.ExpressionArgs != nil {
			args := make(map[string]AlertRuleExpressionArg, len(r.ExpressionArgs))
			for k, v := range r.ExpressionArgs {
				args[k] = v
			}
			dst[i].ExpressionArgs = args
		}
	}
	return dst
}

func benchKPIHTTPConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		TokenManager: &auth.TokenManager{
			AccessToken: "bench-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

func BenchmarkResolveAlertConfigKPIs_10Entities10KPIs_25ms(b *testing.B) {
	baseRules, kpis := makeKPIBenchFixture(10, 10, 0)
	srv := newKPIBenchServer(25*time.Millisecond, kpis, "")
	defer srv.server.Close()
	cfg := benchKPIHTTPConfig(srv.server.URL)

	b.ResetTimer()
	var resolved int64
	for b.Loop() {
		rules := cloneRulesForBench(baseRules)
		resolveAlertConfigKPIs(context.Background(), srv.server.Client(), cfg, rules)
		for _, r := range rules {
			if r.ExpressionArgs["metric"].PromQL != "" {
				resolved++
			}
		}
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(srv.httpRequests.Load())/n, "http_reqs/op")
	b.ReportMetric(float64(srv.listRequests.Load())/n, "list_reqs/op")
	b.ReportMetric(float64(srv.getRequests.Load())/n, "get_reqs/op")
	b.ReportMetric(float64(resolved)/n, "resolved/op")
}

func BenchmarkResolveAlertConfigKPIs_10Entities1KPI_25ms(b *testing.B) {
	baseRules, kpis := makeKPIBenchFixture(10, 1, 0)
	srv := newKPIBenchServer(25*time.Millisecond, kpis, "")
	defer srv.server.Close()
	cfg := benchKPIHTTPConfig(srv.server.URL)

	b.ResetTimer()
	var resolved int64
	for b.Loop() {
		rules := cloneRulesForBench(baseRules)
		resolveAlertConfigKPIs(context.Background(), srv.server.Client(), cfg, rules)
		for _, r := range rules {
			if r.ExpressionArgs["metric"].PromQL != "" {
				resolved++
			}
		}
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(srv.httpRequests.Load())/n, "http_reqs/op")
	b.ReportMetric(float64(resolved)/n, "resolved/op")
}

func BenchmarkResolveAlertConfigKPIs_1Entity20KPIs_25ms(b *testing.B) {
	baseRules, kpis := makeKPIBenchFixture(1, 20, 0)
	srv := newKPIBenchServer(25*time.Millisecond, kpis, "")
	defer srv.server.Close()
	cfg := benchKPIHTTPConfig(srv.server.URL)

	b.ResetTimer()
	var resolved int64
	for b.Loop() {
		rules := cloneRulesForBench(baseRules)
		resolveAlertConfigKPIs(context.Background(), srv.server.Client(), cfg, rules)
		for _, r := range rules {
			if r.ExpressionArgs["metric"].PromQL != "" {
				resolved++
			}
		}
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(srv.httpRequests.Load())/n, "http_reqs/op")
	b.ReportMetric(float64(srv.listRequests.Load())/n, "list_reqs/op")
	b.ReportMetric(float64(srv.getRequests.Load())/n, "get_reqs/op")
	b.ReportMetric(float64(resolved)/n, "resolved/op")
}

func BenchmarkResolveAlertConfigKPIs_BadEntity500_25ms(b *testing.B) {
	baseRules, kpis := makeKPIBenchFixture(10, 10, 0)
	srv := newKPIBenchServer(25*time.Millisecond, kpis, "entity-0")
	defer srv.server.Close()
	cfg := benchKPIHTTPConfig(srv.server.URL)

	b.ResetTimer()
	var resolved, failed int64
	for b.Loop() {
		rules := cloneRulesForBench(baseRules)
		resolveAlertConfigKPIs(context.Background(), srv.server.Client(), cfg, rules)
		for _, r := range rules {
			arg := r.ExpressionArgs["metric"]
			if arg.PromQL != "" {
				resolved++
			}
			if arg.LookupError != "" {
				failed++
			}
		}
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(srv.httpRequests.Load())/n, "http_reqs/op")
	b.ReportMetric(float64(resolved)/n, "resolved/op")
	b.ReportMetric(float64(failed)/n, "failed/op")
}

func BenchmarkResolveAlertConfigKPIs_PartialMissingKPIs_25ms(b *testing.B) {
	baseRules, kpis := makeKPIBenchFixture(10, 10, 3)
	srv := newKPIBenchServer(25*time.Millisecond, kpis, "")
	defer srv.server.Close()
	cfg := benchKPIHTTPConfig(srv.server.URL)

	b.ResetTimer()
	var resolved, failed int64
	for b.Loop() {
		rules := cloneRulesForBench(baseRules)
		resolveAlertConfigKPIs(context.Background(), srv.server.Client(), cfg, rules)
		for _, r := range rules {
			arg := r.ExpressionArgs["metric"]
			if arg.PromQL != "" {
				resolved++
			}
			if arg.LookupError != "" {
				failed++
			}
		}
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(srv.httpRequests.Load())/n, "http_reqs/op")
	b.ReportMetric(float64(resolved)/n, "resolved/op")
	b.ReportMetric(float64(failed)/n, "failed/op")
}

func BenchmarkResolveAlertConfigKPIs_CancelledCtxMidResolution_25ms(b *testing.B) {
	baseRules, kpis := makeKPIBenchFixture(10, 10, 0)
	srv := newKPIBenchServer(25*time.Millisecond, kpis, "")
	defer srv.server.Close()
	cfg := benchKPIHTTPConfig(srv.server.URL)

	b.ResetTimer()
	var resolved, cancelled int64
	for b.Loop() {
		rules := cloneRulesForBench(baseRules)
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
		resolveAlertConfigKPIs(ctx, srv.server.Client(), cfg, rules)
		cancel()
		for _, r := range rules {
			arg := r.ExpressionArgs["metric"]
			if arg.PromQL != "" {
				resolved++
			}
			if arg.LookupError != "" {
				cancelled++
			}
		}
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(srv.httpRequests.Load())/n, "http_reqs/op")
	b.ReportMetric(float64(resolved)/n, "resolved/op")
	b.ReportMetric(float64(cancelled)/n, "err/op")
}

func makeFormatRulesFixture(count int) (AlertConfigResponse, map[string]alertGroupEntity, map[string][]NotificationChannel) {
	rules := make(AlertConfigResponse, count)
	entities := make(map[string]alertGroupEntity, count/5+1)
	channels := make(map[string][]NotificationChannel, count/5+1)
	onNoData := "alert"
	snooze := int64(1792260000)
	for i := range count {
		entityID := fmt.Sprintf("entity-%d", i/5)
		rules[i] = AlertRule{
			ID:               fmt.Sprintf("rule-%d", i),
			EntityID:         entityID,
			RuleName:         fmt.Sprintf("High Latency Service %d", i),
			PrimaryIndicator: "p99_latency",
			Expression:       "p99_latency / baseline",
			Condition:        "expr > 2.5",
			AlertCondition:   "for 5m",
			EvalWindow:       10,
			State:            "active",
			Severity:         "breach",
			Algorithm:        "static_threshold",
			CreatedAt:        1700000000,
			UpdatedAt:        1700000600,
			OnNoData:         &onNoData,
			ExpressionArgs: map[string]AlertRuleExpressionArg{
				"p99_latency": {
					ID:        fmt.Sprintf("kpi-a-%d", i),
					PromQL:    `histogram_quantile(0.99, sum(rate(http_request_duration_seconds_bucket[5m])) by (le, service))`,
					Unit:      "seconds",
					Variables: map[string]string{"env": "prod", "region": "us-east-1"},
				},
				"baseline": {
					ID:     fmt.Sprintf("kpi-b-%d", i),
					PromQL: `avg_over_time(http_request_duration_seconds_p99[1h])`,
					Unit:   "seconds",
				},
			},
			Properties: map[string]any{
				"description": "Triggers when p99 latency exceeds 2.5x baseline for 5 minutes",
				"runbook":     map[string]any{"link": "https://runbook.example/latency"},
				"annotations": map[string]any{"team": "platform", "service": "checkout"},
			},
		}
		if _, ok := entities[entityID]; !ok {
			entities[entityID] = alertGroupEntity{
				ID:             entityID,
				Name:           fmt.Sprintf("Alert Group %s", entityID),
				Type:           "alert-group",
				DataSourceName: "Prometheus Prod",
				Tier:           "p1",
				Metadata: alertGroupEntityMetadata{
					Tags:   []string{"prod", "checkout", "latency"},
					Team:   "platform",
					Labels: map[string]string{"env": "prod", "domain": "checkout", "region": "us-east-1"},
				},
			}
			channels[entityID] = []NotificationChannel{
				{ID: i + 1, Name: "Platform Slack", Type: "slack", Severity: "breach", ServiceFQID: entityID, InUse: true, SnoozeUntil: &snooze},
				{ID: i + 2, Name: "Platform PagerDuty", Type: "pagerduty", Severity: "threat", ServiceFQID: entityID, InUse: true},
			}
		}
	}
	return rules, entities, channels
}

func BenchmarkFormatAlertConfigRule(b *testing.B) {
	for _, n := range []int{500, 2000} {
		b.Run(fmt.Sprintf("R=%d", n), func(b *testing.B) {
			rules, entities, channels := makeFormatRulesFixture(n)
			details := alertConfigRuleDetails{entitiesByID: entities, channelsByID: channels}
			b.ReportAllocs()
			b.ResetTimer()
			var total int
			for b.Loop() {
				for i, rule := range rules {
					total += len(formatAlertConfigRule(i+1, rule, details, 0))
				}
			}
			if total == 0 {
				b.Fatal("empty output")
			}
		})
	}
}

func BenchmarkFormatEntityAlertRulesResponse(b *testing.B) {
	for _, n := range []int{500, 2000} {
		b.Run(fmt.Sprintf("R=%d", n), func(b *testing.B) {
			rules, _, _ := makeFormatRulesFixture(n)
			b.ReportAllocs()
			b.ResetTimer()
			var total int
			for b.Loop() {
				total += len(formatEntityAlertRulesResponse(rules))
			}
			if total == 0 {
				b.Fatal("empty output")
			}
		})
	}
}

type staticJSONRoundTripper struct {
	body []byte
}

func (rt staticJSONRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(rt.body)),
		Request:    req,
	}, nil
}

func makeGetAlertsJSONFixture(numRules, instancesPerRule, numLabelsAndAnn int) []byte {
	rules := make([]AlertRuleData, numRules)
	for i := range numRules {
		instances := make([]AlertInstance, instancesPerRule)
		for j := range instancesPerRule {
			labels := make(map[string]any, numLabelsAndAnn)
			ann := make(map[string]any, numLabelsAndAnn)
			for k := range numLabelsAndAnn {
				ks := strconv.Itoa(k)
				labels["label_key_"+ks] = "label_value_" + ks + "_service_name"
				ann["ann_key_"+ks] = "annotation_value_" + ks + "_description_text"
			}
			instances[j] = AlertInstance{
				State:             "firing",
				LabelHash:         fmt.Sprintf("hash-%d-%d", i, j),
				CurrentValue:      42.1234,
				MetricDegradation: 12.5678,
				GroupLabels:       labels,
				Annotations:       ann,
			}
		}
		rules[i] = AlertRuleData{
			RuleID:         fmt.Sprintf("rule-%d", i),
			RuleName:       fmt.Sprintf("Firing Rule %d", i),
			AlertGroupName: fmt.Sprintf("Group %d", i),
			AlertGroupID:   fmt.Sprintf("group-%d", i),
			State:          "firing",
			Severity:       "breach",
			RuleType:       "static",
			LastFiredAt:    1700000000,
			Since:          1699999000,
			Claim: &AlertClaim{
				OwnerUserID:     "user-1",
				OwnerName:       "Alice",
				OwnerEmail:      "alice@example.com",
				ClaimedByUserID: "user-2",
				ClaimedAt:       1700000050,
				MutedUntil:      1700003600,
			},
			RuleProperties: map[string]any{"description": "firing alert description", "team": "sre"},
			Alerts:         instances,
		}
	}
	payload, err := json.Marshal(AlertsResponse{
		Timestamp:  1700000000,
		Window:     900,
		AlertRules: rules,
	})
	if err != nil {
		panic(err)
	}
	return payload
}

func BenchmarkGetAlertsHandler_1000Instances20LabelsAnnotations(b *testing.B) {
	body := makeGetAlertsJSONFixture(50, 20, 20)
	client := &http.Client{Transport: staticJSONRoundTripper{body: body}}
	cfg := benchKPIHTTPConfig("http://bench.local")
	handler := NewGetAlertsHandler(client, cfg)
	args := GetAlertsArgs{Timestamp: 1700000000, Window: 900}
	req := &mcp.CallToolRequest{}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res, _, err := handler(context.Background(), req, args)
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Content[0].(*mcp.TextContent).Text) == 0 {
			b.Fatal("empty output")
		}
	}
}

func BenchmarkFilterAlertConfigByEntityFieldsAndSearch_2000Rules(b *testing.B) {
	rules, entities, _ := makeFormatRulesFixture(2000)
	args := GetAlertConfigArgs{
		Tags: []string{" prod ", " checkout ", " latency ", ""},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got := filterAlertConfigByEntityFieldsAndSearch(rules, entities, args)
		if len(got) != len(rules) {
			b.Fatalf("got %d rules, want %d", len(got), len(rules))
		}
	}
}
