package apm

import (
	"fmt"
	"math"
	"time"

	"last9-mcp/internal/utils"
)

const defaultDeviationLookback = 60 * time.Minute

func resolveDeviationWindows(args DeviationArgs, now time.Time, queryStep time.Duration) (DeviationWindows, error) {
	if queryStep <= 0 {
		return DeviationWindows{}, fmt.Errorf("query step must be positive")
	}
	if args.LookbackMinutes < 0 {
		return DeviationWindows{}, fmt.Errorf("lookback_minutes must be positive")
	}
	// Checked before the Duration conversion, which overflows past ~292 years.
	// Fractions below max+1 are kept, not truncated as in GetTimeRange; the
	// effective window then rounds to completed query-step buckets.
	if args.LookbackMinutes >= float64(utils.MaxLookbackMinutes+1) {
		return DeviationWindows{}, utils.LookbackOutOfRangeError(args.LookbackMinutes)
	}

	hasCurrentStart := args.StartTimeISO != ""
	hasCurrentEnd := args.EndTimeISO != ""
	if hasCurrentStart != hasCurrentEnd {
		return DeviationWindows{}, fmt.Errorf("start_time_iso and end_time_iso must be provided together")
	}
	hasBaselineStart := args.BaselineStartISO != ""
	hasBaselineEnd := args.BaselineEndISO != ""
	if hasBaselineStart != hasBaselineEnd {
		return DeviationWindows{}, fmt.Errorf("baseline_start_time_iso and baseline_end_time_iso must be provided together")
	}
	if hasCurrentStart && args.LookbackMinutes != 0 {
		return DeviationWindows{}, fmt.Errorf("explicit current timestamps cannot be combined with lookback_minutes")
	}

	requestedCurrent, timeSource, err := requestedCurrentWindow(args, now)
	if err != nil {
		return DeviationWindows{}, err
	}
	duration := requestedCurrent.End.Sub(requestedCurrent.Start)
	if duration <= 0 {
		return DeviationWindows{}, fmt.Errorf("current window end must be after start")
	}

	requestedBaseline := TimeWindow{Start: requestedCurrent.Start.Add(-duration), End: requestedCurrent.Start}
	baselineMode := "previous_period"
	if hasBaselineStart {
		requestedBaseline, err = parseWindow(args.BaselineStartISO, args.BaselineEndISO, "baseline")
		if err != nil {
			return DeviationWindows{}, err
		}
		if requestedBaseline.End.Sub(requestedBaseline.Start) != duration {
			return DeviationWindows{}, fmt.Errorf("baseline window duration must equal current window duration")
		}
		baselineMode = "explicit"
	}

	if timeSource == "explicit" && !isWindowAligned(requestedCurrent, queryStep) {
		return DeviationWindows{}, unalignedWindowError(requestedCurrent, queryStep, "current")
	}
	if baselineMode == "explicit" && !isWindowAligned(requestedBaseline, queryStep) {
		return DeviationWindows{}, unalignedWindowError(requestedBaseline, queryStep, "baseline")
	}

	effectiveCurrent := requestedCurrent
	if timeSource != "explicit" {
		effectiveCurrent.Start = ceilTime(requestedCurrent.Start, queryStep)
		effectiveCurrent.End = requestedCurrent.End.UTC().Truncate(queryStep)
	}
	completedEnd := now.UTC().Truncate(queryStep)
	if effectiveCurrent.End.After(completedEnd) {
		effectiveCurrent.End = completedEnd
	}
	if !effectiveCurrent.End.After(effectiveCurrent.Start) {
		return DeviationWindows{}, fmt.Errorf("requested window contains no completed buckets")
	}

	requestedCurrentCapacity := bucketCapacity(requestedCurrent, queryStep)
	requestedBaselineCapacity := bucketCapacity(requestedBaseline, queryStep)
	effectiveCurrentCapacity := bucketCapacity(effectiveCurrent, queryStep)

	var effectiveBaseline TimeWindow
	if baselineMode == "explicit" {
		trailingExcludedBuckets := int(requestedCurrent.End.UTC().Truncate(queryStep).Sub(effectiveCurrent.End) / queryStep)
		leadingExcludedBuckets := requestedCurrentCapacity - effectiveCurrentCapacity - trailingExcludedBuckets
		if leadingExcludedBuckets < 0 {
			leadingExcludedBuckets = 0
		}
		effectiveBaseline = TimeWindow{
			Start: requestedBaseline.Start.Add(time.Duration(leadingExcludedBuckets) * queryStep),
			End:   requestedBaseline.End.Add(-time.Duration(trailingExcludedBuckets) * queryStep),
		}
	} else {
		effectiveDuration := effectiveCurrent.End.Sub(effectiveCurrent.Start)
		effectiveBaseline = TimeWindow{
			Start: effectiveCurrent.Start.Add(-effectiveDuration),
			End:   effectiveCurrent.Start,
		}
	}
	effectiveBaselineCapacity := bucketCapacity(effectiveBaseline, queryStep)
	if effectiveBaselineCapacity == 0 || effectiveBaselineCapacity != effectiveCurrentCapacity {
		return DeviationWindows{}, fmt.Errorf("current and baseline effective windows must contain equal completed buckets")
	}

	return DeviationWindows{
		TimeSource:             timeSource,
		BaselineMode:           baselineMode,
		QueryStepSeconds:       int64(queryStep / time.Second),
		RequestedCurrentStart:  requestedCurrent.Start,
		RequestedCurrentEnd:    requestedCurrent.End,
		RequestedBaselineStart: requestedBaseline.Start,
		RequestedBaselineEnd:   requestedBaseline.End,
		EffectiveCurrentStart:  effectiveCurrent.Start,
		EffectiveCurrentEnd:    effectiveCurrent.End,
		EffectiveBaselineStart: effectiveBaseline.Start,
		EffectiveBaselineEnd:   effectiveBaseline.End,
		ExcludedCurrentPoints:  requestedCurrentCapacity - effectiveCurrentCapacity,
		ExcludedBaselinePoints: requestedBaselineCapacity - effectiveBaselineCapacity,
		QueryStep:              queryStep,
	}, nil
}

func requestedCurrentWindow(args DeviationArgs, now time.Time) (TimeWindow, string, error) {
	if args.StartTimeISO != "" {
		window, err := parseWindow(args.StartTimeISO, args.EndTimeISO, "current")
		return window, "explicit", err
	}

	duration := defaultDeviationLookback
	timeSource := "default"
	if args.LookbackMinutes != 0 {
		duration = time.Duration(args.LookbackMinutes * float64(time.Minute))
		timeSource = "relative_lookback"
	}
	if duration <= 0 {
		return TimeWindow{}, "", fmt.Errorf("lookback_minutes must be positive")
	}
	now = now.UTC()
	return TimeWindow{Start: now.Add(-duration), End: now}, timeSource, nil
}

func parseWindow(startISO, endISO, name string) (TimeWindow, error) {
	start, err := time.Parse(time.RFC3339, startISO)
	if err != nil {
		return TimeWindow{}, fmt.Errorf("invalid %s start time: %w", name, err)
	}
	end, err := time.Parse(time.RFC3339, endISO)
	if err != nil {
		return TimeWindow{}, fmt.Errorf("invalid %s end time: %w", name, err)
	}
	if !end.After(start) {
		return TimeWindow{}, fmt.Errorf("%s window end must be after start", name)
	}
	return TimeWindow{Start: start.UTC(), End: end.UTC()}, nil
}

func ceilTime(value time.Time, step time.Duration) time.Time {
	floor := value.UTC().Truncate(step)
	if floor.Equal(value) {
		return floor
	}
	return floor.Add(step)
}

func isAligned(value time.Time, step time.Duration) bool {
	return value.Equal(value.UTC().Truncate(step))
}

func isWindowAligned(window TimeWindow, step time.Duration) bool {
	return isAligned(window.Start, step) && isAligned(window.End, step)
}

// Rounding both ends to the nearest step keeps a step-multiple duration intact,
// so a snapped baseline still matches the current window it was paired with.
func unalignedWindowError(window TimeWindow, step time.Duration, name string) error {
	paramPrefix := ""
	if name == "baseline" {
		paramPrefix = "baseline_"
	}
	start := window.Start.Round(step)
	end := window.End.Round(step)
	if !end.After(start) {
		end = start.Add(step)
	}
	return fmt.Errorf("explicit %s window boundaries must align to the %ds query step; nearest aligned window: %sstart_time_iso=%s %send_time_iso=%s",
		name, int64(step/time.Second), paramPrefix, start.Format(time.RFC3339), paramPrefix, end.Format(time.RFC3339))
}

func bucketCapacity(window TimeWindow, step time.Duration) int {
	if !window.End.After(window.Start) {
		return 0
	}
	return int(math.Ceil(float64(window.End.Sub(window.Start)) / float64(step)))
}
