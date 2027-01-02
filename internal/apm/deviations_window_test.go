package apm

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/utils"
)

func TestDeviationWindowResolverAvailableOnAllPlatforms(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	if _, err := resolveDeviationWindows(DeviationArgs{}, now, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestResolveDeviationWindowsPreviousPeriod(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	got, err := resolveDeviationWindows(DeviationArgs{}, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.TimeSource != "default" || got.BaselineMode != "previous_period" {
		t.Fatalf("unexpected provenance: %+v", got)
	}
	if got.RequestedCurrentEnd.Sub(got.RequestedCurrentStart) != time.Hour {
		t.Fatalf("default window duration = %s, want 1h", got.RequestedCurrentEnd.Sub(got.RequestedCurrentStart))
	}
	if got.EffectiveCurrentStart != time.Date(2026, 7, 11, 9, 8, 0, 0, time.UTC) ||
		got.EffectiveCurrentEnd != time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective current window: %+v", got)
	}
	if got.EffectiveBaselineStart != time.Date(2026, 7, 11, 8, 9, 0, 0, time.UTC) ||
		got.EffectiveBaselineEnd != time.Date(2026, 7, 11, 9, 8, 0, 0, time.UTC) {
		t.Fatalf("baseline offsets were not mapped: %+v", got)
	}
	if !got.EffectiveBaselineEnd.Equal(got.EffectiveCurrentStart) {
		t.Fatalf("previous_period baseline End must equal effective current Start (no gap): %+v", got)
	}
	if got.ExcludedCurrentPoints != 1 || got.ExcludedBaselinePoints != 1 {
		t.Fatalf("excluded counts = current:%d baseline:%d", got.ExcludedCurrentPoints, got.ExcludedBaselinePoints)
	}
	if got.EffectiveCurrentStart.Before(got.RequestedCurrentStart) {
		t.Fatalf("effective start moved earlier than requested: %+v", got)
	}
}

func TestResolveDeviationWindowsRelativeLookback(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	got, err := resolveDeviationWindows(DeviationArgs{LookbackMinutes: 15}, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.TimeSource != "relative_lookback" {
		t.Fatalf("time source = %q", got.TimeSource)
	}
	if got.RequestedCurrentStart != now.Add(-15*time.Minute) || got.RequestedCurrentEnd != now {
		t.Fatalf("unexpected requested current window: %+v", got)
	}
	if got.EffectiveCurrentStart != time.Date(2026, 7, 11, 9, 53, 0, 0, time.UTC) ||
		got.EffectiveCurrentEnd != time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective current: %+v", got)
	}
	if got.EffectiveBaselineStart != time.Date(2026, 7, 11, 9, 39, 0, 0, time.UTC) ||
		got.EffectiveBaselineEnd != time.Date(2026, 7, 11, 9, 53, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective baseline: %+v", got)
	}
}

// TestResolveDeviationWindowsLookbackFloorBoundary pins the now-dependent
// continuous success boundary the contract surfaces document. At this fixture
// now (:32s past the minute, queryStep 1m) one completed bucket requires
// lookback >= 92s/60s (~1.5333): values below collapse to zero completed
// buckets and return the documented domain error; fractional values above it
// succeed. This guards against a future "fix" raising the schema minimum to 2,
// which would over-reject valid fractional inputs like 1.6 that the
// type:number schema legitimately admits at some now offsets.
func TestResolveDeviationWindowsLookbackFloorBoundary(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	tests := []struct {
		lookback float64
		wantErr  bool
	}{
		{1.0, true},  // integer minimum the schema advertises: always collapses in production
		{1.5, true},  // below the ~1.5333 threshold: collapses
		{1.6, false}, // above threshold: one completed bucket
		{1.9, false},
		{2.0, false}, // worst-case integer floor: one completed bucket at any now
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("lookback=%v", tt.lookback), func(t *testing.T) {
			_, err := resolveDeviationWindows(DeviationArgs{LookbackMinutes: tt.lookback}, now, time.Minute)
			gotErr := err != nil
			if gotErr != tt.wantErr {
				t.Fatalf("lookback=%v: got err=%v want err=%t", tt.lookback, err, tt.wantErr)
			}
			if gotErr && err.Error() != "requested window contains no completed buckets" {
				t.Fatalf("lookback=%v: unexpected error %v", tt.lookback, err)
			}
		})
	}
}

func TestResolveDeviationWindowsLookbackUpperBound(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	max := float64(utils.MaxLookbackMinutes)
	maxDuration := time.Duration(utils.MaxLookbackMinutes) * time.Minute
	tests := []struct {
		lookback      float64
		wantRequested time.Duration
		wantEffective time.Duration
		wantErr       string
	}{
		{lookback: max - 1, wantRequested: maxDuration - time.Minute, wantEffective: maxDuration - 2*time.Minute},
		{lookback: max, wantRequested: maxDuration, wantEffective: maxDuration - time.Minute},
		// The fraction is kept, so the requested window reaches past the
		// minute boundary and its effective window rounds to all 366 days.
		{lookback: max + 0.9, wantRequested: maxDuration + 54*time.Second, wantEffective: maxDuration},
		{lookback: max + 1, wantErr: "lookback_minutes 527041 is out of range: use a value between 1 and 527040 (366 days), or start_time_iso and end_time_iso for an older window"},
		{lookback: 1e30, wantErr: "lookback_minutes 1e+30 is out of range"},
		{lookback: 1e308, wantErr: "lookback_minutes 1e+308 is out of range"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("lookback=%v", tt.lookback), func(t *testing.T) {
			got, err := resolveDeviationWindows(DeviationArgs{LookbackMinutes: tt.lookback}, now, time.Minute)
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("got err %v, want prefix %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("want accepted, got %v", err)
			}
			if requested := got.RequestedCurrentEnd.Sub(got.RequestedCurrentStart); requested != tt.wantRequested {
				t.Fatalf("requested duration = %v, want %v", requested, tt.wantRequested)
			}
			if effective := got.EffectiveCurrentEnd.Sub(got.EffectiveCurrentStart); effective != tt.wantEffective {
				t.Fatalf("effective duration = %v, want %v", effective, tt.wantEffective)
			}
		})
	}
}

func TestResolveDeviationWindowsExplicitCurrentRange(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	got, err := resolveDeviationWindows(DeviationArgs{
		StartTimeISO: "2026-07-11T07:00:00Z",
		EndTimeISO:   "2026-07-11T08:00:00Z",
	}, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.TimeSource != "explicit" || got.BaselineMode != "previous_period" {
		t.Fatalf("unexpected provenance: %+v", got)
	}
	if got.EffectiveCurrentStart != time.Date(2026, 7, 11, 7, 0, 0, 0, time.UTC) ||
		got.EffectiveCurrentEnd != time.Date(2026, 7, 11, 8, 0, 0, 0, time.UTC) {
		t.Fatalf("historical completed window changed: %+v", got)
	}
}

func TestResolveDeviationWindowsExplicitBaseline(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	got, err := resolveDeviationWindows(DeviationArgs{
		StartTimeISO:     "2026-07-11T07:00:00Z",
		EndTimeISO:       "2026-07-11T08:00:00Z",
		BaselineStartISO: "2026-07-10T07:00:00Z",
		BaselineEndISO:   "2026-07-10T08:00:00Z",
	}, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.BaselineMode != "explicit" {
		t.Fatalf("baseline mode = %q", got.BaselineMode)
	}
	if got.EffectiveBaselineStart != time.Date(2026, 7, 10, 7, 0, 0, 0, time.UTC) ||
		got.EffectiveBaselineEnd != time.Date(2026, 7, 10, 8, 0, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective baseline: %+v", got)
	}
}

func TestResolveDeviationWindowsExplicitBaselineWithDefaultCurrent(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	got, err := resolveDeviationWindows(DeviationArgs{
		BaselineStartISO: "2026-07-10T07:00:00Z",
		BaselineEndISO:   "2026-07-10T08:00:00Z",
	}, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.EffectiveCurrentStart != time.Date(2026, 7, 11, 9, 8, 0, 0, time.UTC) ||
		got.EffectiveCurrentEnd != time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective current: %+v", got)
	}
	if got.EffectiveBaselineStart != time.Date(2026, 7, 10, 7, 1, 0, 0, time.UTC) ||
		got.EffectiveBaselineEnd != time.Date(2026, 7, 10, 8, 0, 0, 0, time.UTC) {
		t.Fatalf("explicit baseline did not receive whole-bucket offset: %+v", got)
	}
	if bucketCapacity(TimeWindow{Start: got.EffectiveCurrentStart, End: got.EffectiveCurrentEnd}, time.Minute) !=
		bucketCapacity(TimeWindow{Start: got.EffectiveBaselineStart, End: got.EffectiveBaselineEnd}, time.Minute) {
		t.Fatalf("effective populations differ: %+v", got)
	}
}

func TestResolveDeviationWindowsCapsIncompleteExplicitCurrent(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	tests := []struct {
		name string
		args DeviationArgs
		want TimeWindow
	}{
		{
			name: "previous period baseline",
			args: DeviationArgs{StartTimeISO: "2026-07-11T10:00:00Z", EndTimeISO: "2026-07-11T10:10:00Z"},
			want: TimeWindow{Start: time.Date(2026, 7, 11, 9, 53, 0, 0, time.UTC), End: time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC)},
		},
		{
			name: "explicit baseline",
			args: DeviationArgs{
				StartTimeISO:     "2026-07-11T10:00:00Z",
				EndTimeISO:       "2026-07-11T10:10:00Z",
				BaselineStartISO: "2026-07-10T07:00:00Z",
				BaselineEndISO:   "2026-07-10T07:10:00Z",
			},
			want: TimeWindow{Start: time.Date(2026, 7, 10, 7, 0, 0, 0, time.UTC), End: time.Date(2026, 7, 10, 7, 7, 0, 0, time.UTC)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveDeviationWindows(tt.args, now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if got.EffectiveCurrentStart != time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC) ||
				got.EffectiveCurrentEnd != time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC) {
				t.Fatalf("explicit current was not capped in place: %+v", got)
			}
			if got.EffectiveBaselineStart != tt.want.Start || got.EffectiveBaselineEnd != tt.want.End {
				t.Fatalf("unexpected effective baseline: %+v", got)
			}
			if got.ExcludedCurrentPoints != 3 || got.ExcludedBaselinePoints != 3 {
				t.Fatalf("unexpected excluded counts: %+v", got)
			}
			if tt.args.BaselineStartISO == "" && !got.EffectiveBaselineEnd.Equal(got.EffectiveCurrentStart) {
				t.Fatalf("previous_period baseline End must equal effective current Start (no gap): baseline=%s current=%s", got.EffectiveBaselineEnd, got.EffectiveCurrentStart)
			}
		})
	}
}

func TestResolveDeviationWindowsRejectsExplicitCurrentWithoutCompletedBuckets(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	_, err := resolveDeviationWindows(DeviationArgs{
		StartTimeISO: "2026-07-11T10:08:00Z",
		EndTimeISO:   "2026-07-11T10:10:00Z",
	}, now, time.Minute)
	if err == nil {
		t.Fatal("expected explicit current with no completed buckets to fail")
	}
}

func TestResolveDeviationWindowsRejectsPartialPairs(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	for _, args := range []DeviationArgs{
		{StartTimeISO: "2026-07-11T07:00:00Z"},
		{EndTimeISO: "2026-07-11T08:00:00Z"},
		{BaselineStartISO: "2026-07-10T07:00:00Z"},
		{BaselineEndISO: "2026-07-10T08:00:00Z"},
	} {
		if _, err := resolveDeviationWindows(args, now, time.Minute); err == nil {
			t.Fatalf("expected partial pair error for %+v", args)
		}
	}
}

func TestResolveDeviationWindowsRejectsUnequalDurations(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	args := DeviationArgs{
		StartTimeISO:     "2026-07-11T07:00:00Z",
		EndTimeISO:       "2026-07-11T08:00:00Z",
		BaselineStartISO: "2026-07-10T07:00:00Z",
		BaselineEndISO:   "2026-07-10T09:00:00Z",
	}
	if _, err := resolveDeviationWindows(args, now, time.Minute); err == nil {
		t.Fatal("expected unequal-duration baseline error")
	}
}

func TestResolveDeviationWindowsRejectsUnalignedHistoricalBoundaries(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	for _, args := range []DeviationArgs{
		{StartTimeISO: "2026-07-11T07:00:30Z", EndTimeISO: "2026-07-11T08:00:30Z"},
		{
			StartTimeISO:     "2026-07-11T07:00:00Z",
			EndTimeISO:       "2026-07-11T08:00:00Z",
			BaselineStartISO: "2026-07-10T07:00:30Z",
			BaselineEndISO:   "2026-07-10T08:00:30Z",
		},
	} {
		if _, err := resolveDeviationWindows(args, now, time.Minute); err == nil {
			t.Fatalf("expected unaligned historical boundary error for %+v", args)
		}
	}
}

func TestResolveDeviationWindowsUnalignedErrorNamesStepAndNearestAlignedWindow(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	tests := []struct {
		name string
		args DeviationArgs
		step time.Duration
		want string
	}{
		{
			name: "current rounds down",
			args: DeviationArgs{StartTimeISO: "2026-07-11T07:00:20Z", EndTimeISO: "2026-07-11T08:00:20Z"},
			step: time.Minute,
			want: "explicit current window boundaries must align to the 60s query step; nearest aligned window: start_time_iso=2026-07-11T07:00:00Z end_time_iso=2026-07-11T08:00:00Z",
		},
		{
			name: "current rounds up from the half step",
			args: DeviationArgs{StartTimeISO: "2026-07-11T07:00:30Z", EndTimeISO: "2026-07-11T08:00:30Z"},
			step: time.Minute,
			want: "start_time_iso=2026-07-11T07:01:00Z end_time_iso=2026-07-11T08:01:00Z",
		},
		{
			name: "only the end is unaligned",
			args: DeviationArgs{StartTimeISO: "2026-07-11T07:00:00Z", EndTimeISO: "2026-07-11T08:00:45Z"},
			step: time.Minute,
			want: "start_time_iso=2026-07-11T07:00:00Z end_time_iso=2026-07-11T08:01:00Z",
		},
		{
			name: "window shorter than a step widens to one step",
			args: DeviationArgs{StartTimeISO: "2026-07-11T07:00:10Z", EndTimeISO: "2026-07-11T07:00:20Z"},
			step: time.Minute,
			want: "start_time_iso=2026-07-11T07:00:00Z end_time_iso=2026-07-11T07:01:00Z",
		},
		{
			name: "non-minute step",
			args: DeviationArgs{StartTimeISO: "2026-07-11T07:01:00Z", EndTimeISO: "2026-07-11T08:01:00Z"},
			step: 5 * time.Minute,
			want: "explicit current window boundaries must align to the 300s query step; nearest aligned window: start_time_iso=2026-07-11T07:00:00Z end_time_iso=2026-07-11T08:00:00Z",
		},
		{
			name: "baseline",
			args: DeviationArgs{
				StartTimeISO:     "2026-07-11T07:00:00Z",
				EndTimeISO:       "2026-07-11T08:00:00Z",
				BaselineStartISO: "2026-07-10T07:00:40Z",
				BaselineEndISO:   "2026-07-10T08:00:40Z",
			},
			step: time.Minute,
			want: "explicit baseline window boundaries must align to the 60s query step; nearest aligned window: baseline_start_time_iso=2026-07-10T07:01:00Z baseline_end_time_iso=2026-07-10T08:01:00Z",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolveDeviationWindows(tt.args, now, tt.step)
			if err == nil {
				t.Fatal("expected alignment error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestResolveDeviationWindowsAlignsBothWindowsToCompletedBuckets(t *testing.T) {
	now := time.Date(2026, 7, 11, 10, 7, 32, 0, time.UTC)
	got, err := resolveDeviationWindows(DeviationArgs{LookbackMinutes: 10}, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.EffectiveCurrentStart != time.Date(2026, 7, 11, 9, 58, 0, 0, time.UTC) ||
		got.EffectiveCurrentEnd != time.Date(2026, 7, 11, 10, 7, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective current window: %+v", got)
	}
	if got.EffectiveBaselineStart != time.Date(2026, 7, 11, 9, 49, 0, 0, time.UTC) ||
		got.EffectiveBaselineEnd != time.Date(2026, 7, 11, 9, 58, 0, 0, time.UTC) {
		t.Fatalf("unexpected effective baseline window: %+v", got)
	}
	if got.QueryStep != time.Minute {
		t.Fatalf("query step = %s", got.QueryStep)
	}
}
