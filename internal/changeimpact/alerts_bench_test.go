package changeimpact

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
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

func BenchmarkFetchStartedAlerts_TwoSlices(b *testing.B) {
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

			t := time.NewTimer(50 * time.Millisecond)
			defer t.Stop()
			select {
			case <-t.C:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			body := `{"alert_rules":[{"rule_id":"r1","alert_group_name":"checkout","alerts":[{"state":"firing","since":1700000100,"group_labels":{"service_name":"checkout","env":"prod"}}]}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}),
	}
	cfg := benchConfig()
	scope := alertScope{
		window:   apm.TimeWindow{Start: time.Unix(1700000000, 0).UTC(), End: time.Unix(1700000000+7200, 0).UTC()},
		services: []string{"checkout"},
		env:      "prod",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		started, err := fetchStartedAlerts(context.Background(), client, cfg, scope)
		if err != nil {
			b.Fatal(err)
		}
		if len(started) != 1 {
			b.Fatalf("got %d started alerts, want 1", len(started))
		}
	}
	b.ReportMetric(float64(peak.Load()), "peak_concurrency")
}

func BenchmarkInstanceKeyAndMatchService_1000x10(b *testing.B) {
	const numRules = 1000
	const numInstances = 10
	scope := alertScope{
		window:   apm.TimeWindow{Start: time.Unix(1700000000, 0).UTC(), End: time.Unix(1700003600, 0).UTC()},
		services: []string{"auth", "billing", "catalog", "checkout", "edge", "inventory", "notify", "orders", "payments", "search"},
		env:      "prod",
	}
	rules := make([]alerting.AlertRuleData, numRules)
	for r := 0; r < numRules; r++ {
		insts := make([]alerting.AlertInstance, numInstances)
		for j := 0; j < numInstances; j++ {
			insts[j] = alerting.AlertInstance{
				State: "firing",
				Since: 1700000100 + int64(j),
				GroupLabels: map[string]interface{}{
					"service_name": scope.services[(r+j)%len(scope.services)],
					"env":          "prod",
					"cluster":      "us-east-1a",
					"namespace":    "payments-prod",
					"pod":          fmt.Sprintf("pod-%d-%d", r, j),
					"region":       "us-east-1",
				},
			}
		}
		rules[r] = alerting.AlertRuleData{
			RuleID:         fmt.Sprintf("rule-%d", r),
			RuleName:       fmt.Sprintf("latency-high-%d", r),
			AlertGroupName: fmt.Sprintf("group-%d", r%20),
			Severity:       "critical",
			State:          "firing",
			Alerts:         insts,
		}
	}

	b.ResetTimer()
	var total int
	for i := 0; i < b.N; i++ {
		total = 0
		for _, rule := range rules {
			total += len(startedInScope(rule, scope))
		}
	}
	if total != numRules*numInstances {
		b.Fatalf("matched %d alerts, want %d", total, numRules*numInstances)
	}
}
