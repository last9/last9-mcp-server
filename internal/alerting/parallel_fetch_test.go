package alerting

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
	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonHTTPResponse(status int, body any) *http.Response {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func newInProcessTestConfig() models.Config {
	return models.Config{
		APIBaseURL: "http://in-process.test",
		OrgSlug:    "last9",
		ClusterID:  "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func recordConcurrency(inFlight, maxInFlight *atomic.Int32) func() {
	cur := inFlight.Add(1)
	for {
		prev := maxInFlight.Load()
		if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	return func() { inFlight.Add(-1) }
}

func TestResolveAlertConfigKPIs_ParallelAndDedup(t *testing.T) {
	const (
		uniqueKPIs = 20
		rtt        = 50 * time.Millisecond
	)

	var (
		totalCalls  atomic.Int32
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			done := recordConcurrency(&inFlight, &maxInFlight)
			defer done()
			totalCalls.Add(1)

			if err := sleepWithContext(r.Context(), rtt); err != nil {
				return nil, err
			}

			parts := strings.Split(r.URL.Path, "/")
			if len(parts) != 5 {
				return jsonHTTPResponse(http.StatusNotFound, nil), nil
			}
			kpiID := parts[4]
			if kpiID == "kpi-19" {
				return jsonHTTPResponse(http.StatusNotFound, map[string]string{"error": "missing"}), nil
			}
			return jsonHTTPResponse(http.StatusOK, kpiResponse{
				ID:   kpiID,
				Name: kpiID,
				Definition: kpiDefinition{
					Query: "rate(" + kpiID + "[5m])",
					Unit:  "req/s",
				},
			}), nil
		}),
	}

	rules := make(AlertConfigResponse, 0, uniqueKPIs+5)
	for i := range uniqueKPIs {
		kpiID := fmt.Sprintf("kpi-%02d", i)
		rules = append(rules, AlertRule{
			ID:       fmt.Sprintf("rule-%02d", i),
			EntityID: "entity-1",
			ExpressionArgs: map[string]AlertRuleExpressionArg{
				"ind": {ID: kpiID},
			},
		})
	}
	// Add 5 rules sharing KPIs already present above to verify deduplication.
	for i := range 5 {
		kpiID := fmt.Sprintf("kpi-%02d", i)
		rules = append(rules, AlertRule{
			ID:       fmt.Sprintf("rule-dup-%02d", i),
			EntityID: "entity-1",
			ExpressionArgs: map[string]AlertRuleExpressionArg{
				"ind": {ID: kpiID},
			},
		})
	}

	start := time.Now()
	resolveAlertConfigKPIs(context.Background(), client, newInProcessTestConfig(), rules)
	elapsed := time.Since(start)

	if got := totalCalls.Load(); got != uniqueKPIs {
		t.Fatalf("KPI HTTP calls = %d, want %d (deduplicated)", got, uniqueKPIs)
	}
	if peak := maxInFlight.Load(); peak < 2 || peak > kpiLookupConcurrency {
		t.Fatalf("max in-flight KPI calls = %d, want in [2, %d]", peak, kpiLookupConcurrency)
	}
	// Sequential 20 * 50ms = 1000ms; bounded parallel (limit 6) takes ~200ms.
	if elapsed >= 600*time.Millisecond {
		t.Fatalf("resolveAlertConfigKPIs took %v for %d KPIs, expected parallel speedup over 1000ms sequential", elapsed, uniqueKPIs)
	}

	for i := range uniqueKPIs {
		kpiID := fmt.Sprintf("kpi-%02d", i)
		arg := rules[i].ExpressionArgs["ind"]
		if kpiID == "kpi-19" {
			if arg.LookupError == "" {
				t.Fatalf("rule %d expected LookupError for 404 KPI", i)
			}
			continue
		}
		wantQuery := "rate(" + kpiID + "[5m])"
		if arg.PromQL != wantQuery || arg.Unit != "req/s" || arg.LookupError != "" {
			t.Fatalf("rule %d arg = %+v, want query %q", i, arg, wantQuery)
		}
	}
	for i := range 5 {
		arg := rules[uniqueKPIs+i].ExpressionArgs["ind"]
		wantQuery := fmt.Sprintf("rate(kpi-%02d[5m])", i)
		if arg.PromQL != wantQuery || arg.Unit != "req/s" {
			t.Fatalf("duplicate rule %d arg = %+v, want query %q", i, arg, wantQuery)
		}
	}
}

func TestGetAlertConfig_ParallelMetadata(t *testing.T) {
	const rtt = 50 * time.Millisecond
	var inFlight, maxInFlight atomic.Int32

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			done := recordConcurrency(&inFlight, &maxInFlight)
			defer done()
			if err := sleepWithContext(r.Context(), rtt); err != nil {
				return nil, err
			}
			switch r.URL.Path {
			case constants.EndpointNotificationSettings:
				return jsonHTTPResponse(http.StatusOK, []NotificationChannel{}), nil
			case constants.EndpointAlertRules:
				return jsonHTTPResponse(http.StatusOK, AlertConfigResponse{}), nil
			default:
				return jsonHTTPResponse(http.StatusNotFound, nil), nil
			}
		}),
	}

	start := time.Now()
	_, _, err := NewGetAlertConfigHandler(client, newInProcessTestConfig())(
		context.Background(), &mcp.CallToolRequest{}, GetAlertConfigArgs{},
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if peak := maxInFlight.Load(); peak < 2 {
		t.Fatalf("max in-flight = %d, want >= 2 (channels + rules in parallel)", peak)
	}
	if elapsed >= 95*time.Millisecond {
		t.Fatalf("elapsed = %v, want < 95ms (2 x 50ms in parallel)", elapsed)
	}
}

func TestGetAlertGroups_ParallelFetch(t *testing.T) {
	const rtt = 50 * time.Millisecond
	var inFlight, maxInFlight atomic.Int32

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			done := recordConcurrency(&inFlight, &maxInFlight)
			defer done()
			if err := sleepWithContext(r.Context(), rtt); err != nil {
				return nil, err
			}
			switch r.URL.Path {
			case constants.EndpointEntitiesList:
				return jsonHTTPResponse(http.StatusOK, sampleAlertGroupEntities()), nil
			case constants.EndpointAlertRules:
				return jsonHTTPResponse(http.StatusOK, sampleAlertConfigRules()), nil
			default:
				return jsonHTTPResponse(http.StatusNotFound, nil), nil
			}
		}),
	}

	start := time.Now()
	_, _, err := NewGetAlertGroupsHandler(client, newInProcessTestConfig())(
		context.Background(), &mcp.CallToolRequest{}, GetAlertGroupsArgs{},
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if peak := maxInFlight.Load(); peak < 2 {
		t.Fatalf("max in-flight = %d, want >= 2 (entities + rules in parallel)", peak)
	}
	if elapsed >= 95*time.Millisecond {
		t.Fatalf("elapsed = %v, want < 95ms (2 x 50ms in parallel)", elapsed)
	}
}

func TestGetAlertHygiene_ParallelFetchAndErrorPrecedence(t *testing.T) {
	t.Run("runs hygiene and alert rules in parallel", func(t *testing.T) {
		const rtt = 50 * time.Millisecond
		var inFlight, maxInFlight, channelCalls atomic.Int32

		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				done := recordConcurrency(&inFlight, &maxInFlight)
				defer done()
				if err := sleepWithContext(r.Context(), rtt); err != nil {
					return nil, err
				}
				switch r.URL.Path {
				case "/alerts/hygiene":
					return jsonHTTPResponse(http.StatusOK, alerts.GetAlertHygieneResponse{
						Period: alerts.HygienePeriod{From: testWindowFr, To: testWindowTo, Timezone: "UTC"},
						Coverage: alerts.HygieneCoverage{
							Lifecycle: alerts.HygieneCoverageSource{Status: alerts.HygieneStatusComplete},
							Delivery:  alerts.HygieneCoverageSource{Status: alerts.HygieneStatusComplete},
						},
						Rules: []alerts.HygieneRule{healthyRule("ok").HygieneRule},
					}), nil
				case constants.EndpointAlertRules:
					return jsonHTTPResponse(http.StatusOK, AlertConfigResponse{*healthyRule("ok").Config}), nil
				case constants.EndpointNotificationSettings:
					channelCalls.Add(1)
					return jsonHTTPResponse(http.StatusOK, []NotificationChannel{}), nil
				default:
					return jsonHTTPResponse(http.StatusNotFound, nil), nil
				}
			}),
		}

		start := time.Now()
		_, _, err := NewGetAlertHygieneHandler(client, newInProcessTestConfig())(
			context.Background(), &mcp.CallToolRequest{}, GetAlertHygieneArgs{},
		)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("handler: %v", err)
		}
		if peak := maxInFlight.Load(); peak < 2 {
			t.Fatalf("max in-flight = %d, want >= 2", peak)
		}
		if elapsed >= 95*time.Millisecond {
			t.Fatalf("elapsed = %v, want < 95ms", elapsed)
		}
		if channelCalls.Load() != 0 {
			t.Fatalf("notification channels called %d times, want 0 when no rule needs attachment check", channelCalls.Load())
		}
	})

	t.Run("preserves 404 message when alert-rules is cancelled", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/alerts/hygiene":
					return jsonHTTPResponse(http.StatusNotFound, nil), nil
				case constants.EndpointAlertRules:
					<-r.Context().Done()
					return nil, r.Context().Err()
				default:
					return jsonHTTPResponse(http.StatusNotFound, nil), nil
				}
			}),
		}

		_, _, err := NewGetAlertHygieneHandler(client, newInProcessTestConfig())(
			context.Background(), &mcp.CallToolRequest{}, GetAlertHygieneArgs{},
		)
		if err == nil || !strings.Contains(err.Error(), "This Last9 deployment may not serve alert hygiene yet; no alert rules were checked.") {
			t.Fatalf("err = %v, want preserved 404 deployment message", err)
		}
	})

	t.Run("preserves alert-rules error when hygiene is cancelled", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case constants.EndpointAlertRules:
					return jsonHTTPResponse(http.StatusBadGateway, nil), nil
				case "/alerts/hygiene":
					<-r.Context().Done()
					return nil, r.Context().Err()
				default:
					return jsonHTTPResponse(http.StatusNotFound, nil), nil
				}
			}),
		}

		_, _, err := NewGetAlertHygieneHandler(client, newInProcessTestConfig())(
			context.Background(), &mcp.CallToolRequest{}, GetAlertHygieneArgs{},
		)
		if err == nil || !strings.Contains(err.Error(), "failed to fetch alert rule configuration") {
			t.Fatalf("err = %v, want alert rule configuration error", err)
		}
	})
}

func BenchmarkResolveAlertConfigKPIs_20UniqueKPIs(b *testing.B) {
	const (
		uniqueKPIs = 20
		rtt        = 50 * time.Millisecond
	)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if err := sleepWithContext(r.Context(), rtt); err != nil {
				return nil, err
			}
			parts := strings.Split(r.URL.Path, "/")
			kpiID := parts[len(parts)-1]
			return jsonHTTPResponse(http.StatusOK, kpiResponse{
				ID:         kpiID,
				Name:       kpiID,
				Definition: kpiDefinition{Query: "rate(" + kpiID + "[5m])", Unit: "req/s"},
			}), nil
		}),
	}
	cfg := newInProcessTestConfig()

	b.ResetTimer()
	for range b.N {
		rules := make(AlertConfigResponse, uniqueKPIs)
		for i := range uniqueKPIs {
			rules[i] = AlertRule{
				ID:       fmt.Sprintf("rule-%02d", i),
				EntityID: "entity-1",
				ExpressionArgs: map[string]AlertRuleExpressionArg{
					"ind": {ID: fmt.Sprintf("kpi-%02d", i)},
				},
			}
		}
		resolveAlertConfigKPIs(context.Background(), client, cfg, rules)
	}
}
