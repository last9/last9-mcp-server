package apm

import (
	"encoding/json"
	"math"
	"math/rand"
	"reflect"
	"sort"
	"testing"
)

func pointsFrom(values ...float64) []TimeSeriesPoint {
	pts := make([]TimeSeriesPoint, len(values))
	for i, v := range values {
		pts[i] = TimeSeriesPoint{Timestamp: uint64(1000 + 60*i), Value: v}
	}
	return pts
}

func TestSummarizeSeries_NearestRankPercentiles(t *testing.T) {
	values := make([]float64, 100)
	for i := range values {
		values[i] = float64(100 - i) // descending, so the summary must sort
	}
	s := summarizeSeries(TimeSeries{Metric: map[string]string{"quantile": "p95"}, Values: pointsFrom(values...)}, nil)

	if s.Points != 100 || s.Min != 1 || s.P50 != 50 || s.P90 != 90 || s.P99 != 99 || s.Max != 100 {
		t.Fatalf("points/min/p50/p90/p99/max = %d/%v/%v/%v/%v/%v, want 100/1/50/90/99/100", s.Points, s.Min, s.P50, s.P90, s.P99, s.Max)
	}
	if s.Mean != 50.5 || s.Last != 1 {
		t.Fatalf("mean/last = %v/%v, want 50.5/1", s.Mean, s.Last)
	}
	if s.BaselineMean == nil || *s.BaselineMean != 75.5 || s.DeltaPct == nil || *s.DeltaPct != -66.23 {
		t.Fatalf("baseline/delta = %v/%v, want 75.5/-66.23", s.BaselineMean, s.DeltaPct)
	}
}

func TestSummarizeSeries_SinglePoint(t *testing.T) {
	s := summarizeSeries(TimeSeries{Values: pointsFrom(7)}, nil)
	if s.Points != 1 || s.P50 != 7 || s.P99 != 7 || s.Last != 7 {
		t.Fatalf("unexpected single-point summary: %+v", s)
	}
	if s.DeltaPct != nil || s.ChangePoints != nil {
		t.Fatalf("single point must carry no delta or change points: %+v", s)
	}
}

func TestSummarizeSeries_SkipsNonFiniteAndEmpty(t *testing.T) {
	s := summarizeSeries(TimeSeries{Values: pointsFrom(math.NaN(), math.Inf(1), 4, math.Inf(-1))}, nil)
	if s.Points != 1 || s.Max != 4 {
		t.Fatalf("non-finite points must be skipped: %+v", s)
	}
	if empty := summarizeSeries(TimeSeries{}, nil); empty.Points != 0 || empty.PerfSeriesStats != nil {
		t.Fatalf("empty series: %+v", empty)
	}
}

// The baseline is the first half of the valid points, not of the window: six
// points clustered at the end of an hour still split three and three.
func TestSummarizeSeries_BaselineSplitsValidPointsNotWindow(t *testing.T) {
	var pts []TimeSeriesPoint
	for i, v := range []float64{10, 10, 10, 20, 20, 20} {
		pts = append(pts, TimeSeriesPoint{Timestamp: uint64(3000 + 60*i), Value: v})
	}
	s := summarizeSeries(TimeSeries{Values: pts}, nil)
	if s.BaselineMean == nil || *s.BaselineMean != 10 || s.DeltaPct == nil || *s.DeltaPct != 100 {
		t.Fatalf("baseline/delta = %v/%v, want 10/100", s.BaselineMean, s.DeltaPct)
	}
}

// A series with no valid points must not report zeros an agent reads as
// "throughput 0"; one point has no first half, so no baseline either.
func TestSummarizeSeries_UndefinedStatsAreOmitted(t *testing.T) {
	cases := []struct {
		name   string
		series TimeSeries
		want   string
	}{
		{"empty", TimeSeries{}, `{"points":0}`},
		{"only no-data", TimeSeries{Values: pointsFrom(-999, -999)}, `{"points":0,"missing_points":2}`},
		{"single point", TimeSeries{Values: pointsFrom(7)}, `{"points":1,"min":7,"p50":7,"p90":7,"p99":7,"max":7,"mean":7,"last":7}`},
		{"zero value kept", TimeSeries{Values: pointsFrom(0, 0, 0, 0, 0, 0)}, `{"points":6,"min":0,"p50":0,"p90":0,"p99":0,"max":0,"mean":0,"last":0,"baseline_mean":0}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := json.Marshal(summarizeSeries(c.series, func(v float64) bool { return v == perfAvailabilityNoData }))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

// A delta of one point against one point reads like a trend but is noise:
// each half needs perfSummaryMinSegment points, the same floor as a change point.
func TestSummarizeSeries_BaselineNeedsMinSegmentPerHalf(t *testing.T) {
	below := summarizeSeries(TimeSeries{Values: pointsFrom(10, 10, 20, 20, 20)}, nil)
	if below.BaselineMean != nil || below.DeltaPct != nil {
		t.Fatalf("5 points: baseline/delta = %v/%v, want omitted", below.BaselineMean, below.DeltaPct)
	}
	at := summarizeSeries(TimeSeries{Values: pointsFrom(10, 10, 10, 20, 20, 20)}, nil)
	if at.BaselineMean == nil || at.DeltaPct == nil {
		t.Fatalf("6 points must carry baseline and delta: %+v", at.PerfSeriesStats)
	}
}

// A baseline so close to zero that the ratio overflows must drop delta_pct,
// not fail the whole response with json: unsupported value: +Inf.
func TestSummarizeSeries_OverflowingDeltaIsOmitted(t *testing.T) {
	s := summarizeSeries(TimeSeries{Values: pointsFrom(1e-310, 1e-310, 1e-310, 1, 1, 1)}, nil)
	if s.DeltaPct != nil {
		t.Fatalf("delta_pct = %v, want omitted", *s.DeltaPct)
	}
	if _, err := json.Marshal(s); err != nil {
		t.Fatalf("summary must marshal: %v", err)
	}
}

func TestSummarizeSeries_ZeroBaselineHasNoDelta(t *testing.T) {
	s := summarizeSeries(TimeSeries{Values: pointsFrom(0, 0, 0, 5, 5, 5)}, nil)
	if s.DeltaPct != nil {
		t.Fatalf("delta_pct against a zero baseline must be omitted, got %v", *s.DeltaPct)
	}
}

func TestDetectChangePoints(t *testing.T) {
	step := func(levels ...float64) []float64 {
		var out []float64
		for _, l := range levels {
			for i := 0; i < 20; i++ {
				out = append(out, l+float64(i%3)*0.1)
			}
		}
		return out
	}
	cases := []struct {
		name   string
		values []float64
		want   []int
	}{
		{"flat", step(10), []int{}},
		{"one shift", step(10, 50), []int{20}},
		{"two shifts", step(10, 50, 10), []int{20, 40}},
		{"capped at the strongest three", step(10, 100, 10, 100, 10), nil},
		{"negligible relative shift", append(step(1000), step(1001)...), []int{}},
		{"lone outlier", append(append(step(10), 500), step(10)...), []int{}},
		{"shorter than two segments", []float64{1, 2, 3, 100, 100}, []int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := detectChangePoints(c.values)
			if c.want == nil {
				if len(got) != perfSummaryMaxChangePoints {
					t.Fatalf("got %v, want %d change points", got, perfSummaryMaxChangePoints)
				}
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

// ar1Noise is a level with autocorrelated noise, like per-minute rates
// smoothed over a multi-minute rate window: no level shift anywhere.
func ar1Noise(seed int64, n int, level, sd, rho float64) []float64 {
	r := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	e := 0.0
	for i := range out {
		e = rho*e + math.Sqrt(1-rho*rho)*r.NormFloat64()*sd
		out[i] = level + e
	}
	return out
}

// An hour of strongly correlated noise (effective sample ~7) sometimes wanders
// like a real shift; the detector must stay quiet on at least 90% of them.
func TestDetectChangePoints_IgnoresAutocorrelatedNoise(t *testing.T) {
	const runs, maxFalseAlarms = 50, 5
	var alarms []int64
	for seed := int64(1); seed <= runs; seed++ {
		if got := detectChangePoints(ar1Noise(seed, 61, 36, 3, 0.8)); len(got) != 0 {
			alarms = append(alarms, seed)
		}
	}
	if len(alarms) > maxFalseAlarms {
		t.Errorf("%d of %d no-change series reported change points (seeds %v), want <= %d", len(alarms), runs, alarms, maxFalseAlarms)
	}
	shifted := append(ar1Noise(1, 30, 36, 3, 0.8), ar1Noise(2, 31, 72, 3, 0.8)...)
	if got := detectChangePoints(shifted); len(got) != 1 || got[0] < 27 || got[0] > 33 {
		t.Errorf("a doubling under the same noise must still be one change point near 30, got %v", got)
	}
}

// The relative-shift gate must hold for the means a change point reports,
// which span to its neighbouring change points, not only for the split tested.
func TestSummarizeSeries_ReportedChangePointsPassTheShiftGate(t *testing.T) {
	for seed := int64(1); seed <= 50; seed++ {
		values := ar1Noise(seed, 200, 36, 4, 0.3)
		for i := 100; i < len(values); i++ {
			values[i] *= 1.15
		}
		s := summarizeSeries(TimeSeries{Values: pointsFrom(values...)}, nil)
		if s.PerfSeriesStats == nil {
			t.Fatal("expected stats")
		}
		for _, cp := range s.ChangePoints {
			if math.Abs(cp.AfterMean-cp.BeforeMean) < perfSummaryMinRelativeShift*math.Max(math.Abs(cp.BeforeMean), math.Abs(cp.AfterMean)) {
				t.Errorf("seed %d: change point %+v shifts less than %v", seed, cp, perfSummaryMinRelativeShift)
			}
		}
	}
}

func TestSummarizeSeries_ChangePointMeans(t *testing.T) {
	values := []float64{10, 10, 10, 10, 50, 50, 50, 50, 50, 50}
	s := summarizeSeries(TimeSeries{Values: pointsFrom(values...)}, nil)
	want := []PerfChangePoint{{Timestamp: 1000 + 60*4, BeforeMean: 10, AfterMean: 50}}
	if !reflect.DeepEqual(s.ChangePoints, want) {
		t.Fatalf("change points = %+v, want %+v", s.ChangePoints, want)
	}
}

func TestSummarizeSeriesList_KeepsLargestAndCountsOmitted(t *testing.T) {
	var series []TimeSeries
	for i := 1; i <= perfSummaryMaxSeries+2; i++ {
		series = append(series, TimeSeries{Metric: map[string]string{"code": string(rune('a' + i))}, Values: pointsFrom(float64(i))})
	}
	got, omitted := summarizeSeriesList(series, nil, perfSummaryMaxSeries)
	if omitted != 2 || len(got) != perfSummaryMaxSeries {
		t.Fatalf("kept %d, omitted %d; want %d, 2", len(got), omitted, perfSummaryMaxSeries)
	}
	if got[0].Mean != float64(perfSummaryMaxSeries+2) || got[len(got)-1].Mean != 3 {
		t.Fatalf("expected the highest-mean series first and the two smallest dropped: %+v", got)
	}

	got, omitted = summarizeSeriesList(series[:perfSummaryMaxSeries], nil, perfSummaryMaxSeries)
	if omitted != 0 || len(got) != perfSummaryMaxSeries {
		t.Fatalf("at the cap: kept %d, omitted %d", len(got), omitted)
	}

	withEmpty := append([]TimeSeries{{Metric: map[string]string{"code": "empty"}}}, series[:2]...)
	got, _ = summarizeSeriesList(withEmpty, nil, perfSummaryMaxSeries)
	if got[len(got)-1].Metric["code"] != "empty" || got[0].Mean != 2 {
		t.Fatalf("a series without data must rank after every series with data: %+v", got)
	}
}

// Response times are one series per quantile, a fixed set: capping them by
// mean always dropped p50, the lowest and most-asked latency.
func TestSummarizePerformanceDetails_KeepsEveryResponseTimeQuantile(t *testing.T) {
	var d ServicePerformanceDetails
	for i, q := range []string{"max", "p99", "p95", "p90", "avg", "p50"} {
		d.ResponseTimes = append(d.ResponseTimes, TimeSeries{Metric: map[string]string{"quantile": q}, Values: pointsFrom(float64(100 - 10*i))})
	}
	s := summarizePerformanceDetails(d)
	if len(s.ResponseTimes) != len(d.ResponseTimes) || s.SeriesOmitted["response_times"] != 0 {
		t.Fatalf("kept %d of %d quantiles, series_omitted = %v", len(s.ResponseTimes), len(d.ResponseTimes), s.SeriesOmitted)
	}
	if last := s.ResponseTimes[len(s.ResponseTimes)-1].Metric["quantile"]; last != "p50" {
		t.Fatalf("lowest-mean quantile = %q, want p50", last)
	}
}

func naiveVariance(values []float64, m float64) float64 {
	var sum float64
	for _, v := range values {
		sum += (v - m) * (v - m)
	}
	return sum / float64(len(values))
}

func naiveBestSplit(values []float64, inflation float64, minSegment int) (int, float64) {
	bestIdx, bestScore := -1, 0.0
	for k := minSegment; k <= len(values)-minSegment; k++ {
		left, right := values[:k], values[k:]
		ml, mr := mean(left), mean(right)
		if relativeShift(ml, mr) < perfSummaryMinRelativeShift {
			continue
		}
		se := math.Sqrt(inflation * (naiveVariance(left, ml)/float64(len(left)) + naiveVariance(right, mr)/float64(len(right))))
		score := math.Inf(1)
		if se > 0 {
			score = math.Abs(mr-ml) / se
		}
		if score > bestScore {
			bestIdx, bestScore = k, score
		}
	}
	return bestIdx, bestScore
}

func naiveSegmentSplits(values []float64, inflation float64) []perfSplit {
	minSegment := max(perfSummaryMinSegment, len(values)/perfSummaryMinSegmentDivisor)
	var found []perfSplit
	var segment func(lo, hi int)
	segment = func(lo, hi int) {
		idx, score := naiveBestSplit(values[lo:hi], inflation, minSegment)
		if idx < 0 || score < perfSummaryMinShiftScore {
			return
		}
		found = append(found, perfSplit{lo + idx, score})
		segment(lo, lo+idx)
		segment(lo+idx, hi)
	}
	segment(0, len(values))
	return found
}

func naiveDetectChangePoints(values []float64) []int {
	inflation := varianceInflation(values, splitIndexes(naiveSegmentSplits(values, 1)))
	return dropNegligibleShifts(values, splitIndexes(strongestSplits(naiveSegmentSplits(values, inflation))))
}

func naiveSummarizeSeriesList(series []TimeSeries, noData func(float64) bool, maxSeries int) ([]PerfSeriesSummary, int) {
	out := make([]PerfSeriesSummary, 0, len(series))
	for _, ts := range series {
		out = append(out, summarizeSeries(ts, noData))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].rankMean() > out[j].rankMean() })
	if len(out) <= maxSeries {
		return out, 0
	}
	return out[:maxSeries], len(out) - maxSeries
}

func TestSplitFinder_MatchesNaiveAndHandlesNumericalEdges(t *testing.T) {
	repeat := func(v float64, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = v
		}
		return out
	}

	cases := []struct {
		name   string
		values []float64
	}{
		{"empty", nil},
		{"below_min_segment", []float64{1, 2, 3, 4, 5}},
		{"exact_min_two_segments", []float64{1, 1, 1, 5, 5, 5}},
		{"flat_zeros", repeat(0, 60)},
		{"flat_ones", repeat(1, 60)},
		{"flat_point_one", repeat(0.1, 60)},
		{"flat_high_offset", repeat(1e9, 60)},
		{"flat_negative_high_offset", repeat(-1e9, 60)},
		{"step_tie_all_inf", append(append(repeat(10, 10), repeat(50, 10)...), repeat(50, 10)...)},
		{"step_high_offset_to_small_exact_inf", append(repeat(1e9, 30), repeat(10, 30)...)},
		{"step_negative_to_positive", append(repeat(-100, 30), repeat(100, 30)...)},
		{"step_negative_high_offset", append(repeat(-1e9, 30), repeat(-1e8, 30)...)},
		{"high_offset_tiny_noise_no_shift", func() []float64 {
			out := make([]float64, 120)
			for i := range out {
				out[i] = 1e9 + 0.01*float64(i%7)
			}
			return out
		}()},
		{"high_offset_tiny_noise_with_shift", func() []float64 {
			out := make([]float64, 120)
			for i := range out {
				base := 1e9
				if i >= 60 {
					base = 1.2e9
				}
				out[i] = base + 0.01*float64(i%7)
			}
			return out
		}()},
		{"high_offset_small_jump_with_tiny_noise", func() []float64 {
			out := make([]float64, 120)
			for i := range out {
				base := 1e9
				if i >= 60 {
					base = 1.1e9
				}
				out[i] = base + 1e-4*float64(i%5)
			}
			return out
		}()},
		{"outlier_at_zero_with_high_offset_shift", func() []float64 {
			out := make([]float64, 120)
			for i := range out {
				base := 1e9
				if i >= 60 {
					base = 1.2e9
				}
				out[i] = base + 0.01*float64(i%7)
			}
			out[0] = 0
			return out
		}()},
		{"monotonic_steps_200", func() []float64 {
			out := make([]float64, 200)
			for i := range out {
				out[i] = math.Pow(4, float64(i/20)) * (1 + 0.02*float64(i%5))
			}
			return out
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			minSeg := max(perfSummaryMinSegment, len(tc.values)/perfSummaryMinSegmentDivisor)
			slots := len(tc.values) - 2*minSeg + 1
			var gotIdx int
			var gotScore float64
			if slots > 0 {
				finder := splitFinder{
					inflation:  1,
					minSegment: minSeg,
					leftMean:   make([]float64, slots),
					leftM2:     make([]float64, slots),
				}
				gotIdx, gotScore = finder.best(tc.values)
			} else {
				gotIdx, gotScore = -1, 0
			}
			wantIdx, wantScore := naiveBestSplit(tc.values, 1, minSeg)
			if gotIdx != wantIdx {
				t.Fatalf("best split idx = %d (score %v), want %d (score %v)", gotIdx, gotScore, wantIdx, wantScore)
			}
			if math.IsInf(wantScore, 1) || math.IsInf(gotScore, 1) {
				if !math.IsInf(wantScore, 1) || !math.IsInf(gotScore, 1) {
					t.Fatalf("score = %v, want %v", gotScore, wantScore)
				}
			} else if diff := math.Abs(gotScore - wantScore); diff > 1e-9*math.Max(1, math.Abs(wantScore)) {
				t.Fatalf("score = %v, want %v (diff %v)", gotScore, wantScore, diff)
			}

			gotCPs := detectChangePoints(tc.values)
			wantCPs := naiveDetectChangePoints(tc.values)
			if !reflect.DeepEqual(gotCPs, wantCPs) {
				t.Fatalf("detectChangePoints = %v, want %v", gotCPs, wantCPs)
			}
		})
	}
}

func TestDetectChangePoints_MatchesNaiveAcrossRandomSeries(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	lengths := []int{6, 7, 10, 29, 30, 31, 60, 120, 200}
	for trial := 0; trial < 200; trial++ {
		n := lengths[trial%len(lengths)]
		values := make([]float64, n)
		level := (rng.Float64() - 0.5) * 200
		scale := 1 + rng.Float64()*20
		if trial%5 == 0 {
			level = 1e9 + rng.Float64()*100
		}
		for i := range values {
			if i > 0 && rng.Float64() < 0.04 {
				level *= 0.2 + rng.Float64()*5
			}
			values[i] = level + rng.NormFloat64()*scale
		}
		got := detectChangePoints(values)
		want := naiveDetectChangePoints(values)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("trial %d (n=%d): got %v, want %v", trial, n, got, want)
		}
	}
}

// Long windows (2000+ points per series) are where the linear split search
// pays off, and live data rarely reaches them; pin them offline instead.
func TestDetectChangePoints_LongSeriesWithKnownSteps(t *testing.T) {
	const n = 2200
	cases := []struct {
		name  string
		steps []int
		vals  []float64
	}{
		{"flat", nil, ar1Noise(7, n, 36, 3, 0.8)},
		{"one step", []int{1300}, append(ar1Noise(8, 1300, 36, 3, 0.8), ar1Noise(9, n-1300, 72, 3, 0.8)...)},
		{"two steps", []int{700, 1500}, append(append(ar1Noise(10, 700, 36, 3, 0.8), ar1Noise(11, 800, 90, 3, 0.8)...), ar1Noise(12, n-1500, 36, 3, 0.8)...)},
		{"high offset step", []int{1100}, append(ar1Noise(13, 1100, 1e9, 3, 0.8), ar1Noise(14, n-1100, 1.2e9, 3, 0.8)...)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := detectChangePoints(c.vals)
			if want := naiveDetectChangePoints(c.vals); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, naive reference %v", got, want)
			}
			if len(got) != len(c.steps) {
				t.Fatalf("got change points %v, want ones near %v", got, c.steps)
			}
			for i, step := range c.steps {
				if got[i] < step-5 || got[i] > step+5 {
					t.Errorf("change point %d at %d, want within 5 of %d", i, got[i], step)
				}
			}
		})
	}
}

func TestSummarizeSeriesList_MatchesNaivePreselectionAndTieBreaks(t *testing.T) {
	noData := func(v float64) bool { return v == perfAvailabilityNoData }
	series := []TimeSeries{
		{Metric: map[string]string{"id": "empty"}},
		{Metric: map[string]string{"id": "only_missing"}, Values: pointsFrom(-999, math.NaN(), math.Inf(1), math.Inf(-1))},
		// Distinct raw means that share roundSig(mean) == 1 must keep input order.
		{Metric: map[string]string{"id": "tie_a"}, Values: pointsFrom(1.0001, 1.0001, 1.0001, 1.0001, 1.0001, 1.0001)},
		{Metric: map[string]string{"id": "tie_b"}, Values: pointsFrom(1.0002, 1.0002, 1.0002, 1.0002, 1.0002, 1.0002)},
		{Metric: map[string]string{"id": "tie_c"}, Values: pointsFrom(1.0000, 1.0000, 1.0000, 1.0000, 1.0000, 1.0000)},
		{Metric: map[string]string{"id": "neg"}, Values: pointsFrom(-50, -50, -50, -10, -10, -10)},
		{Metric: map[string]string{"id": "high_offset"}, Values: pointsFrom(1e9, 1e9+0.01, 1e9, 1e9+0.01, 1e9, 1e9+0.01)},
		{Metric: map[string]string{"id": "mixed_nan"}, Values: pointsFrom(math.NaN(), 2, -999, 20, math.Inf(1), 20, 20, 20, 20)},
		{Metric: map[string]string{"id": "zero"}, Values: pointsFrom(0, 0, 0, 0, 0, 0)},
	}

	for _, maxSeries := range []int{0, 1, 3, 4, len(series), len(series) + 2} {
		got, gotOmitted := summarizeSeriesList(series, noData, maxSeries)
		want, wantOmitted := naiveSummarizeSeriesList(series, noData, maxSeries)
		if gotOmitted != wantOmitted || !reflect.DeepEqual(got, want) {
			t.Fatalf("maxSeries=%d: got (%d omitted) %+v, want (%d omitted) %+v", maxSeries, gotOmitted, got, wantOmitted, want)
		}
	}
}

func TestSplitFinder_UltraTinyNoiseOnHighOffset(t *testing.T) {
	values := make([]float64, 120)
	for i := range values {
		base := 1e9
		if i >= 60 {
			base = 1.2e9
		}
		values[i] = base + 1e-5*float64(i%7)
	}
	minSeg := max(perfSummaryMinSegment, len(values)/perfSummaryMinSegmentDivisor)
	finder := splitFinder{
		inflation:  1,
		minSegment: minSeg,
		leftMean:   make([]float64, len(values)-2*minSeg+1),
		leftM2:     make([]float64, len(values)-2*minSeg+1),
	}
	idx, score := finder.best(values)
	// Exact IEEE-754 decimal score is 5.451310282008368e+13; naive loses ~1e-6 precision.
	const wantScore = 5.451310282008368e+13
	if idx != 60 {
		t.Fatalf("idx = %d, want 60", idx)
	}
	if diff := math.Abs(score - wantScore); diff > 1e-12*wantScore {
		t.Fatalf("score = %.15e, want %.15e (relerr %.2e)", score, wantScore, diff/wantScore)
	}
}
