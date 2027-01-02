package apm

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIndexDeviationExclusionsMatchesExclusionsFor(t *testing.T) {
	errs := []deviationQueryError{
		{Window: "current", Kind: "query_failed", Field: string(deviationFieldRequestTotal), ServiceName: "api", Env: "prod"},
		{Window: "current", Kind: "non_finite_value", Field: string(deviationFieldLatencyMax), ServiceName: "", Env: "prod"},
		{Window: "current", Kind: "non_finite_value", Field: string(deviationFieldLatencyMax), ServiceName: "api", Env: "prod", SpanName: "GET /a"},
		{Window: "current", Kind: "malformed_value", Field: string(deviationFieldLatencyMax), ServiceName: "api", Env: "prod", SpanName: "GET /a"},
		{Window: "current", Kind: "non_finite_value", Field: string(deviationFieldErrorTotal), ServiceName: "api", Env: "prod", SpanName: "GET /a"},
		{Window: "baseline", Kind: "non_finite_value", Field: string(deviationFieldLatencyMax), ServiceName: "api", Env: "prod", SpanName: "GET /a"},
		{Window: "current", Kind: "non_finite_value", Field: string(deviationFieldApdexCount), ServiceName: "api", Env: "staging"},
	}

	idx := indexDeviationExclusions(errs)
	identities := []deviationAggregate{
		{ServiceName: "api", Env: "prod", SpanName: "GET /a"},
		{ServiceName: "api", Env: "prod", SpanName: ""},
		{ServiceName: "api", Env: "staging", SpanName: ""},
		{ServiceName: "missing", Env: "prod", SpanName: "GET /x"},
	}
	for _, window := range []string{"current", "baseline", "other"} {
		for _, id := range identities {
			want := exclusionsFor(errs, window, id)
			got := idx.forIdentity(window, id)
			if len(want) == 0 && len(got) == 0 {
				continue
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("window=%q id=%+v: got %v, want %v", window, id, got, want)
			}
		}
	}

	var emptyIdx deviationExclusionIndex = indexDeviationExclusions(nil)
	if got := emptyIdx.forIdentity("current", identities[0]); got != nil {
		t.Fatalf("empty index returned %v, want nil", got)
	}
}

func TestCorrelateOperations_EmptyRegressionsAndDuplicateServiceTotals(t *testing.T) {
	args := sixMinuteDeviationArgs()
	args.ServiceName = "api"
	args.Env = "prod"
	windows, err := resolveDeviationWindows(args, time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cur := aggregate("api", "prod", "GET /orders", 300, 6, 45, 6, 180, 300, 6, 300, 350, 400, 450, 6)
	base := aggregate("api", "prod", "GET /orders", 300, 6, 3, 6, 285, 300, 6, 70, 90, 110, 120, 6)
	exec := deviationQueryExecution{
		Current:  deviationQueryResult{Records: []deviationAggregate{cur}},
		Baseline: deviationQueryResult{Records: []deviationAggregate{base}},
	}

	noReg := apmDeviationResult{DeviationResponse: DeviationResponse{Leaderboards: emptyLeaderboards()}}
	if got := correlateOperations(noReg, exec, windows, 10); len(got) != 0 {
		t.Fatalf("no regressions returned %+v", got)
	}

	dup := apmDeviationResult{
		DeviationResponse: DeviationResponse{
			Leaderboards: emptyLeaderboards(),
			Services: []ServiceDeviation{
				{ServiceName: "api", Env: "prod", Signals: []SignalComparison{{Definition: SignalDefinition{Name: "request_rpm"}, Current: WindowSummary{RequestTotal: 600}}}},
				{ServiceName: "api", Env: "prod", Signals: []SignalComparison{{Definition: SignalDefinition{Name: "request_rpm"}, Current: WindowSummary{RequestTotal: 1000}}}},
			},
		},
	}
	dup.Leaderboards.Reliability.Regressions = []LeaderboardEntry{
		{ServiceName: "api", Env: "prod", Comparison: SignalComparison{Definition: SignalDefinition{Name: "error_percentage"}, Classification: "regression"}},
	}
	got := correlateOperations(dup, exec, windows, 10)
	if len(got) != 1 || got[0].RequestShare != 0.3 {
		t.Fatalf("expected last positive request_rpm total (1000 -> share 0.3), got %+v", got)
	}
}

func TestExecuteDeviationQueryGroup_CancelledWhileSemaphoreFull(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var started atomic.Int32
	full := make(chan struct{})
	release := make(chan struct{})
	var closeFull sync.Once

	totalQueries := maxConcurrentDeviationQueries + 8
	queries := make([]deviationQuery, totalQueries)
	for i := range totalQueries {
		queries[i] = deviationQuery{Name: "q", Field: deviationFieldRequestTotal, Text: "up"}
	}

	runner := deviationQueryRunnerFunc(func(qctx context.Context, _ string, _ time.Time) ([]deviationVector, error) {
		n := started.Add(1)
		if int(n) == maxConcurrentDeviationQueries {
			closeFull.Do(func() { close(full) })
		}
		<-release
		return nil, qctx.Err()
	})

	done := make(chan deviationQueryExecution, 1)
	go func() {
		done <- executeDeviationQueryQueriesOnly(ctx, runner, queries)
	}()

	<-full
	cancel()
	// Give queued goroutines time to observe ctx.Done(), then unblock the active ones.
	time.Sleep(25 * time.Millisecond)
	close(release)

	select {
	case got := <-done:
		if !errors.Is(got.Err, context.Canceled) {
			t.Fatalf("execution err = %v, want context.Canceled", got.Err)
		}
	case <-time.After(time.Second):
		t.Fatal("execution did not finish")
	}
	if got := int(started.Load()); got != maxConcurrentDeviationQueries {
		t.Fatalf("runner.Query called %d times, want exactly %d (queued queries must not start after cancel)", got, maxConcurrentDeviationQueries)
	}
}

func TestExecuteDeviationQueryGroup_PreCancelledNeverQueries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var calls atomic.Int32
	runner := deviationQueryRunnerFunc(func(context.Context, string, time.Time) ([]deviationVector, error) {
		calls.Add(1)
		return nil, nil
	})
	queries := make([]deviationQuery, maxConcurrentDeviationQueries+4)
	for i := range queries {
		queries[i] = deviationQuery{Name: "q", Field: deviationFieldRequestTotal, Text: "up"}
	}
	_, queryErrs, successful := executeDeviationQueryGroup(ctx, runner, "current", time.Unix(0, 0), queries)
	if calls.Load() != 0 {
		t.Fatalf("pre-cancelled ctx invoked runner.Query %d times, want 0", calls.Load())
	}
	if successful != 0 || len(queryErrs) != len(queries) {
		t.Fatalf("successful=%d errors=%d, want 0/%d", successful, len(queryErrs), len(queries))
	}
}

func executeDeviationQueryQueriesOnly(ctx context.Context, runner deviationQueryRunner, queries []deviationQuery) deviationQueryExecution {
	return executeDeviationQueries(ctx, runner, deviationQueryPlan{
		CurrentEnd: time.Unix(10, 0),
		Current:    queries,
	})
}
