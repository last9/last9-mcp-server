package dashboards

import (
	"testing"
	"time"
)

func TestNewParsedWindow_RangeBuiltins(t *testing.T) {
	cases := []struct {
		name                string
		window              map[string]string
		wantRange, wantSecs string
		wantMs              string
	}{
		{
			name:      "whole hours",
			window:    map[string]string{"start": "2026-01-01T00:00:00Z", "end": "2026-01-01T06:00:00Z"},
			wantRange: "6h", wantSecs: "21600", wantMs: "21600000",
		},
		{
			name:      "ninety minutes",
			window:    map[string]string{"start": "2026-01-01T00:00:00Z", "end": "2026-01-01T01:30:00Z"},
			wantRange: "90m", wantSecs: "5400", wantMs: "5400000",
		},
		{
			name:      "end before start keeps defaults",
			window:    map[string]string{"start": "2026-01-01T06:00:00Z", "end": "2026-01-01T00:00:00Z"},
			wantRange: builtinDefaults["__range"], wantSecs: builtinDefaults["__range_s"], wantMs: builtinDefaults["__range_ms"],
		},
		{
			name:      "unparseable keeps defaults",
			window:    map[string]string{"start": "nope", "end": "2026-01-01T00:00:00Z"},
			wantRange: builtinDefaults["__range"], wantSecs: builtinDefaults["__range_s"], wantMs: builtinDefaults["__range_ms"],
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newParsedWindow(&validatedDashboardArgs{window: tc.window})
			got := w.builtins
			if got["__range"] != tc.wantRange || got["__range_s"] != tc.wantSecs || got["__range_ms"] != tc.wantMs {
				t.Fatalf("builtins = %q/%q/%q, want %q/%q/%q",
					got["__range"], got["__range_s"], got["__range_ms"], tc.wantRange, tc.wantSecs, tc.wantMs)
			}
		})
	}
}

func TestNewParsedWindow_PreParsedTimesWin(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := newParsedWindow(&validatedDashboardArgs{
		window:    map[string]string{"start": "garbage", "end": "garbage"},
		startTime: start,
		endTime:   start.Add(2 * time.Hour),
	})
	if w.builtins["__range"] != "2h" {
		t.Fatalf("__range = %q, want 2h", w.builtins["__range"])
	}
}

func TestNewParsedWindow_DoesNotMutateDefaults(t *testing.T) {
	before := builtinDefaults["__range"]
	newParsedWindow(&validatedDashboardArgs{window: map[string]string{
		"start": "2026-01-01T00:00:00Z", "end": "2026-01-01T03:00:00Z",
	}})
	if builtinDefaults["__range"] != before {
		t.Fatalf("builtinDefaults[__range] mutated to %q", builtinDefaults["__range"])
	}
}
