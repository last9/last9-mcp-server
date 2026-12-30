package utils

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRequestLocation(t *testing.T) {
	if zone, loc := RequestLocation(nil); zone != "" || loc != nil {
		t.Fatalf("nil req = (%q, %v), want empty", zone, loc)
	}
	if zone, loc := RequestLocation(&mcp.CallToolRequest{}); zone != "" || loc != nil {
		t.Fatalf("nil params = (%q, %v), want empty", zone, loc)
	}
	if zone, loc := RequestLocation(&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}); zone != "" || loc != nil {
		t.Fatalf("missing meta = (%q, %v), want empty", zone, loc)
	}
	if zone, loc := RequestLocation(&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{clientTimezoneMetaKey: 123}}}); zone != "" || loc != nil {
		t.Fatalf("non-string meta = (%q, %v), want empty", zone, loc)
	}
	for _, invalid := range []string{"", "Local", "not/a-zone", strings.Repeat("A", maxTimezoneNameLen+1)} {
		if zone, loc := RequestLocation(benchmarkTZRequest(invalid)); zone != "" || loc != nil {
			t.Fatalf("RequestLocation(%q) = (%q, %v), want empty", invalid, zone, loc)
		}
	}

	zone, utcLoc := RequestLocation(benchmarkTZRequest("UTC"))
	if zone != "UTC" || utcLoc != time.UTC {
		t.Fatalf("RequestLocation(UTC) = (%q, %v), want (UTC, time.UTC)", zone, utcLoc)
	}

	for _, name := range []string{"Asia/Kolkata", "America/New_York"} {
		z1, l1 := RequestLocation(benchmarkTZRequest(name))
		z2, l2 := RequestLocation(benchmarkTZRequest(name))
		if z1 != name || z2 != name || l1 == nil || l1 != l2 {
			t.Fatalf("RequestLocation(%q) = (%q,%p) / (%q,%p), want same cached non-nil location", name, z1, l1, z2, l2)
		}
	}
}

func TestRequestLocationBoundedCache(t *testing.T) {
	// Reset package cache so the cap assertion reflects exact entry growth.
	locationCache = sync.Map{}
	validLocationCount.Store(0)
	invalidLocationCount.Store(0)

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 1250 {
				name := fmt.Sprintf("bogus/zone-%d-%d", worker, i)
				if zone, loc := RequestLocation(benchmarkTZRequest(name)); zone != "" || loc != nil {
					t.Errorf("expected empty result for %q, got (%q, %v)", name, zone, loc)
				}
			}
		}(g)
	}
	wg.Wait()

	if got := invalidLocationCount.Load(); got > maxCachedInvalidLocations {
		t.Fatalf("invalidLocationCount = %d, want <= %d", got, maxCachedInvalidLocations)
	}
	if got := validLocationCount.Load(); got != 0 {
		t.Fatalf("validLocationCount = %d, want 0", got)
	}

	entries := 0
	locationCache.Range(func(_, _ any) bool {
		entries++
		return true
	})
	if entries > maxCachedInvalidLocations {
		t.Fatalf("locationCache entries = %d, want <= %d", entries, maxCachedInvalidLocations)
	}

	// Oversized invalid names bypass the cache without consuming invalid slots.
	before := entries
	if zone, loc := RequestLocation(benchmarkTZRequest(strings.Repeat("X", maxTimezoneNameLen+10))); zone != "" || loc != nil {
		t.Fatalf("oversized zone = (%q, %v), want empty", zone, loc)
	}
	after := 0
	locationCache.Range(func(_, _ any) bool {
		after++
		return true
	})
	if after != before {
		t.Fatalf("oversized zone grew cache from %d to %d", before, after)
	}

	if zone, loc := RequestLocation(benchmarkTZRequest("Asia/Kolkata")); zone != "Asia/Kolkata" || loc == nil {
		t.Fatalf("valid zone failed after bogus flood: (%q, %v)", zone, loc)
	}
	if got := validLocationCount.Load(); got != 1 {
		t.Fatalf("validLocationCount = %d, want 1", got)
	}
}

func TestProjectedTimeAndMetadata(t *testing.T) {
	instant := time.Date(2026, 6, 15, 12, 30, 45, 0, time.UTC)

	tests := []struct {
		zone       string
		wantTime   string
		wantOffset string
	}{
		{"Asia/Kolkata", "2026-06-15T18:00:45+05:30", "+05:30"},
		{"America/New_York", "2026-06-15T08:30:45-04:00", "-04:00"},
		{"UTC", "2026-06-15T12:30:45Z", "+00:00"},
		{"", "", ""},
		{"Local", "", ""},
		{"not/a-zone", "", ""},
	}
	for _, tt := range tests {
		req := benchmarkTZRequest(tt.zone)
		if got := ProjectedTime(req, instant); got != tt.wantTime {
			t.Fatalf("ProjectedTime(%q) = %q, want %q", tt.zone, got, tt.wantTime)
		}
		meta := TimeProjectionMetadata(req, instant)
		if tt.wantOffset == "" {
			if meta != nil {
				t.Fatalf("TimeProjectionMetadata(%q) = %v, want nil", tt.zone, meta)
			}
			continue
		}
		if meta["zone"] != tt.zone || meta["utc_offset"] != tt.wantOffset || meta["use"] != "*_local" {
			t.Fatalf("TimeProjectionMetadata(%q) = %v, want zone=%q offset=%q use=*_local", tt.zone, meta, tt.zone, tt.wantOffset)
		}
	}
}

func benchmarkTZRequest(zone string) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{
			Meta: mcp.Meta{clientTimezoneMetaKey: zone},
		},
	}
}

func BenchmarkRequestLocation(b *testing.B) {
	zones := []struct {
		name string
		zone string
	}{
		{"Asia_Kolkata", "Asia/Kolkata"},
		{"America_New_York", "America/New_York"},
		{"Invalid", "not/a-zone"},
		{"UTC", "UTC"},
	}
	for _, tc := range zones {
		req := benchmarkTZRequest(tc.zone)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = RequestLocation(req)
			}
		})
	}
}

func BenchmarkProjectedTime(b *testing.B) {
	instant := time.Date(2026, 6, 15, 12, 30, 45, 0, time.UTC)
	zones := []struct {
		name string
		zone string
	}{
		{"Asia_Kolkata", "Asia/Kolkata"},
		{"America_New_York", "America/New_York"},
		{"Invalid", "not/a-zone"},
		{"UTC", "UTC"},
	}
	for _, tc := range zones {
		req := benchmarkTZRequest(tc.zone)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = ProjectedTime(req, instant)
			}
		})
	}
}
