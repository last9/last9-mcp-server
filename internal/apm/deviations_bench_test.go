package apm

import (
	"fmt"
	"testing"
	"time"

	"last9-mcp/internal/models"
)

func makeDeviationBenchFixture(nOps, nErrors int) (DeviationArgs, DeviationWindows, deviationQueryExecution) {
	args := sixMinuteDeviationArgs()
	args.ServiceName = "api"
	args.Env = "prod"
	windows, _ := resolveDeviationWindows(args, time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC), time.Minute)

	current := make([]deviationAggregate, nOps)
	baseline := make([]deviationAggregate, nOps)
	for i := range nOps {
		svc := fmt.Sprintf("svc-%04d", i)
		cur := aggregate(svc, "prod", "", 600, 6, 60, 6, 420, 600, 6, 250, 300, 350, 400, 6)
		base := aggregate(svc, "prod", "", 600, 6, 6, 6, 570, 600, 6, 80, 100, 120, 130, 6)
		current[i] = cur
		baseline[i] = base
	}

	errs := make([]deviationQueryError, nErrors)
	for i := range nErrors {
		window := "current"
		if i%2 == 1 {
			window = "baseline"
		}
		errs[i] = deviationQueryError{
			Window:      window,
			Signal:      "latency_max",
			Kind:        "non_finite_value",
			Field:       string(deviationFieldLatencyMax),
			ServiceName: fmt.Sprintf("svc-%04d", i%nOps),
			Env:         "prod",
		}
	}

	return args, windows, deviationQueryExecution{
		Current:  deviationQueryResult{Records: current},
		Baseline: deviationQueryResult{Records: baseline},
		Errors:   errs,
	}
}

func makeOperationBenchFixture(nOps, nServices, nErrors int) (apmDeviationResult, DeviationWindows, deviationQueryExecution) {
	args := sixMinuteDeviationArgs()
	args.ServiceName = "svc-0000"
	args.Env = "prod"
	windows, _ := resolveDeviationWindows(args, time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC), time.Minute)

	services := make([]ServiceDeviation, nServices)
	for i := range nServices {
		svc := fmt.Sprintf("svc-%04d", i)
		services[i] = ServiceDeviation{
			ServiceName: svc,
			Env:         "prod",
			Signals: []SignalComparison{
				{Definition: SignalDefinition{Name: "request_rpm"}, Current: WindowSummary{RequestTotal: 600}},
				{
					Definition: SignalDefinition{Name: "apdex"},
					Current: WindowSummary{
						Value: 0.7, ApdexRequestTotal: 600,
						Evidence: WindowEvidence{Selected: MetricEvidence{ObservedPoints: 6}},
					},
					Baseline: WindowSummary{
						Value: 0.95, ApdexRequestTotal: 600,
						Evidence: WindowEvidence{Selected: MetricEvidence{ObservedPoints: 6}},
					},
				},
			},
		}
	}

	serviceResult := apmDeviationResult{
		DeviationResponse: DeviationResponse{
			Services:     services,
			Leaderboards: emptyLeaderboards(),
		},
	}
	for i := range nServices {
		svc := fmt.Sprintf("svc-%04d", i)
		serviceResult.Leaderboards.Reliability.Regressions = append(serviceResult.Leaderboards.Reliability.Regressions, LeaderboardEntry{
			ServiceName: svc, Env: "prod",
			Comparison: SignalComparison{Definition: SignalDefinition{Name: "error_percentage"}, Classification: "regression"},
		})
	}

	current := make([]deviationAggregate, nOps)
	baseline := make([]deviationAggregate, nOps)
	for i := range nOps {
		svc := fmt.Sprintf("svc-%04d", i%nServices)
		span := fmt.Sprintf("GET /op-%04d", i)
		current[i] = aggregate(svc, "prod", span, 300, 6, 45, 6, 180, 300, 6, 300, 350, 400, 450, 6)
		baseline[i] = aggregate(svc, "prod", span, 300, 6, 3, 6, 285, 300, 6, 70, 90, 110, 120, 6)
	}

	errs := make([]deviationQueryError, nErrors)
	for i := range nErrors {
		window := "current"
		if i%2 == 1 {
			window = "baseline"
		}
		errs[i] = deviationQueryError{
			Window:      window,
			Signal:      "latency_max",
			Kind:        "non_finite_value",
			Field:       string(deviationFieldLatencyMax),
			ServiceName: fmt.Sprintf("svc-%04d", (i%nOps)%nServices),
			Env:         "prod",
			SpanName:    fmt.Sprintf("GET /op-%04d", i%nOps),
		}
	}

	return serviceResult, windows, deviationQueryExecution{
		Current:  deviationQueryResult{Records: current},
		Baseline: deviationQueryResult{Records: baseline},
		Errors:   errs,
	}
}

func BenchmarkBuildDeviationResult_Huge(b *testing.B) {
	cfg := models.Config{DatasourceName: "primary"}
	for _, nOps := range []int{500, 2000, 5000} {
		for _, nErrors := range []int{500, 2000} {
			name := fmt.Sprintf("ops=%d/errors=%d", nOps, nErrors)
			args, windows, execution := makeDeviationBenchFixture(nOps, nErrors)
			b.Run(name, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					res := buildDeviationResult(args, cfg, windows, execution)
					if len(res.Services) != nOps {
						b.Fatalf("services = %d, want %d", len(res.Services), nOps)
					}
				}
			})
		}
	}
}

func BenchmarkCorrelateOperations_Huge(b *testing.B) {
	for _, nOps := range []int{500, 2000, 5000} {
		for _, nErrors := range []int{500, 2000} {
			name := fmt.Sprintf("ops=%d/errors=%d", nOps, nErrors)
			serviceResult, windows, execution := makeOperationBenchFixture(nOps, 200, nErrors)
			b.Run(name, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					got := correlateOperations(serviceResult, execution, windows, DeviationResultCap)
					if len(got) != DeviationResultCap {
						b.Fatalf("correlations = %d, want %d", len(got), DeviationResultCap)
					}
				}
			})
		}
	}
}

func BenchmarkReconcileOperationApdex_Huge(b *testing.B) {
	for _, nOps := range []int{500, 2000, 5000} {
		for _, nErrors := range []int{500, 2000} {
			name := fmt.Sprintf("ops=%d/errors=%d", nOps, nErrors)
			serviceResult, windows, execution := makeOperationBenchFixture(nOps, 200, nErrors)
			b.Run(name, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					got := reconcileOperationApdex(serviceResult, execution, windows, DeviationResultCap)
					if len(got) == 0 {
						b.Fatal("expected reconciliations")
					}
				}
			})
		}
	}
}
