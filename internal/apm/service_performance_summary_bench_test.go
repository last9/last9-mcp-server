package apm

import (
	"fmt"
	"math"
	"testing"
)

func makePerfBenchSeries(numSeries, numPoints int, builder func(seriesIdx, pointIdx int) float64) []TimeSeries {
	series := make([]TimeSeries, numSeries)
	for s := 0; s < numSeries; s++ {
		pts := make([]TimeSeriesPoint, numPoints)
		for i := 0; i < numPoints; i++ {
			pts[i] = TimeSeriesPoint{
				Timestamp: uint64(1700000000 + i*60),
				Value:     builder(s, i),
			}
		}
		series[s] = TimeSeries{
			Metric: map[string]string{"http_status_code": fmt.Sprintf("%d", 200+s)},
			Values: pts,
		}
	}
	return series
}

func makeMonotonicStepValues(n int) []float64 {
	values := make([]float64, n)
	stepSize := max(perfSummaryMinSegment, n/perfSummaryMinSegmentDivisor)
	for i := range values {
		bucket := i / stepSize
		// Exponential steps keep relativeShift well above perfSummaryMinRelativeShift at every split.
		values[i] = math.Pow(4, float64(bucket)) * (1.0 + 0.02*float64(i%5))
	}
	return values
}

var (
	benchSummarySink []PerfSeriesSummary
	benchSplitSink   []int
	benchFloatSink   float64
)

func BenchmarkSummarizeSeriesList(b *testing.B) {
	normal := makePerfBenchSeries(10, 200, func(s, i int) float64 {
		base := float64(s + 1)
		if i >= 100 && s%2 == 0 {
			base *= 3
		}
		return base + 0.05*float64((i+s)%7)
	})

	huge := makePerfBenchSeries(50, 2200, func(s, i int) float64 {
		base := float64(s + 1)
		if i >= 700 && i < 1400 {
			base *= 2.5
		} else if i >= 1400 && s%3 == 0 {
			base *= 5
		}
		return base * (1.0 + 0.01*float64((i*3+s)%11))
	})

	hugeSeriesCount := makePerfBenchSeries(200, 2200, func(s, i int) float64 {
		base := float64(s + 1)
		if i >= 1100 {
			base *= 3.0
		}
		return base * (1.0 + 0.01*float64((i+s)%9))
	})

	extremeOffset := makePerfBenchSeries(10, 2200, func(s, i int) float64 {
		switch s % 4 {
		case 0:
			// Huge offset with small noise around it.
			return 1e9 + 0.01*float64((i*7+s)%13)
		case 1:
			return 1e9
		case 2:
			return 0
		default:
			v := -1e9 - 0.01*float64((i*5+s)%11)
			if i >= 1100 {
				v = -1e8
			}
			return v
		}
	})

	cases := []struct {
		name      string
		series    []TimeSeries
		maxSeries int
	}{
		{"Normal_10x200", normal, perfSummaryMaxSeries},
		{"Huge_50x2200", huge, perfSummaryMaxSeries},
		{"HugeSeriesCount_200x2200", hugeSeriesCount, perfSummaryMaxSeries},
		{"ExtremeOffset_10x2200", extremeOffset, perfSummaryMaxSeries},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var got []PerfSeriesSummary
			for i := 0; i < b.N; i++ {
				got, _ = summarizeSeriesList(tc.series, nil, tc.maxSeries)
			}
			benchSummarySink = got
		})
	}
}

func BenchmarkDetectChangePoints(b *testing.B) {
	adversarial := makeMonotonicStepValues(2200)

	extremeStep := make([]float64, 2200)
	for i := range extremeStep {
		if i < 1100 {
			extremeStep[i] = 1e9 + 0.01*float64(i%5)
		} else {
			extremeStep[i] = 1e9 + 1e8 + 0.01*float64(i%7)
		}
	}

	cases := []struct {
		name   string
		values []float64
	}{
		{"AdversarialMonotonic_2200", adversarial},
		{"ExtremeOffsetStep_2200", extremeStep},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var got []int
			for i := 0; i < b.N; i++ {
				got = detectChangePoints(tc.values)
			}
			benchSplitSink = got
		})
	}
}

func BenchmarkRoundSig(b *testing.B) {
	inputs := []float64{0, 12345.6789, 0.000123456, -98765.4321, 1e9 + 0.5, 42.195}
	b.ReportAllocs()
	var sum float64
	for i := 0; i < b.N; i++ {
		sum += roundSig(inputs[i%len(inputs)])
	}
	benchFloatSink = sum
}
