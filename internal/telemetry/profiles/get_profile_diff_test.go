package profiles

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetProfileDiffHandler(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		start := r.URL.Query().Get("start")
		// Baseline window (10:00Z): leafA=80, leafB=20 (total 100 -> 80% / 20%)
		if strings.Contains(start, "10:00:00") {
			_, _ = w.Write(dataframeBody(
				map[string]any{"StackHash": "1", "Frames": "leafA" + FrameDelimiter + "main", "samples": float64(80)},
				map[string]any{"StackHash": "2", "Frames": "leafB" + FrameDelimiter + "main", "samples": float64(20)},
			))
			return
		}
		// Comparison window (11:00Z): leafA=60, leafB=140 (total 200 -> 30% / 70%)
		_, _ = w.Write(dataframeBody(
			map[string]any{"StackHash": "1", "Frames": "leafA" + FrameDelimiter + "main", "samples": float64(60)},
			map[string]any{"StackHash": "2", "Frames": "leafB" + FrameDelimiter + "main", "samples": float64(140)},
		))
	}))
	defer server.Close()

	handler := NewGetProfileDiffHandler(server.Client(), testCfg(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetProfileDiffArgs{
		Service:                "checkout",
		ProfileType:            "heap",
		BaselineStartTimeISO:   "2026-06-30T10:00:00Z",
		BaselineEndTimeISO:     "2026-06-30T10:30:00Z",
		ComparisonStartTimeISO: "2026-06-30T11:00:00Z",
		ComparisonEndTimeISO:   "2026-06-30T11:30:00Z",
		TopN:                   5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.IsError {
		t.Fatalf("unexpected error result: %+v", res)
	}

	var parsed struct {
		Service         string         `json:"service"`
		ProfileType     string         `json:"profile_type"`
		BaselineTotal   float64        `json:"baseline_total"`
		ComparisonTotal float64        `json:"comparison_total"`
		Summary         string         `json:"summary"`
		Functions       []DiffFunction `json:"functions"`
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if parsed.Service != "checkout" || parsed.ProfileType != "heap" {
		t.Fatalf("got service=%s profile_type=%s", parsed.Service, parsed.ProfileType)
	}
	if parsed.BaselineTotal != 100 || parsed.ComparisonTotal != 200 {
		t.Fatalf("totals=%v -> %v", parsed.BaselineTotal, parsed.ComparisonTotal)
	}
	if len(parsed.Functions) != 3 {
		t.Fatalf("expected 3 diff functions (leafA, leafB, main), got %d", len(parsed.Functions))
	}
	// Both shifted by 50pp; tie-breaker is |delta_self| (leafB=+120 vs leafA=-20).
	if parsed.Functions[0].Name != "leafB" || math.Abs(parsed.Functions[0].DeltaPct-50.0) > 0.01 {
		t.Fatalf("unexpected top diff: %+v", parsed.Functions[0])
	}
	if parsed.Functions[1].Name != "leafA" || math.Abs(parsed.Functions[1].DeltaPct+50.0) > 0.01 {
		t.Fatalf("unexpected second diff: %+v", parsed.Functions[1])
	}
	if !strings.Contains(parsed.Summary, "leafB") || !strings.Contains(parsed.Summary, "increased") {
		t.Fatalf("unexpected summary: %s", parsed.Summary)
	}
}

// The window that fails first must be reported even when its failure cancels
// the other, still-pending window.
func TestGetProfileDiffHandler_ReportsOriginalFailure(t *testing.T) {
	for _, failing := range []string{"baseline", "comparison"} {
		t.Run(failing, func(t *testing.T) {
			pendingStarted := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				window := "comparison"
				if strings.Contains(r.URL.Query().Get("start"), "10:00:00") {
					window = "baseline"
				}
				if window != failing {
					// The server notices the client hanging up only once the body is read.
					_, _ = io.Copy(io.Discard, r.Body)
					close(pendingStarted)
					<-r.Context().Done()
					return
				}
				<-pendingStarted
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad range"}`))
			}))
			defer server.Close()

			res, _, err := NewGetProfileDiffHandler(server.Client(), testCfg(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetProfileDiffArgs{
				Service:                "api",
				BaselineStartTimeISO:   "2026-06-30T10:00:00Z",
				BaselineEndTimeISO:     "2026-06-30T10:30:00Z",
				ComparisonStartTimeISO: "2026-06-30T11:00:00Z",
				ComparisonEndTimeISO:   "2026-06-30T11:30:00Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			if res == nil || !res.IsError {
				t.Fatalf("expected tool error result, got %+v", res)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			want := "failed to fetch " + failing + " profile: profiles API invalid range/query (400)"
			if !strings.Contains(text, want) {
				t.Fatalf("error = %q, want it to contain %q", text, want)
			}
		})
	}
}

// A window without samples has no function shares, so comparing against it
// must report the missing window instead of a 0% <-> 100% shift.
func TestGetProfileDiffHandler_EmptyWindow(t *testing.T) {
	work := map[string]any{"StackHash": "1", "Frames": "work" + FrameDelimiter + "main", "samples": float64(100)}
	cases := []struct {
		name         string
		baseline     []map[string]any
		comparison   []map[string]any
		wantNoData   []string
		wantSummary  string
		wantFunction bool
	}{
		{name: "empty baseline", comparison: []map[string]any{work}, wantNoData: []string{"baseline"}, wantSummary: "baseline window"},
		{name: "empty comparison", baseline: []map[string]any{work}, wantNoData: []string{"comparison"}, wantSummary: "comparison window"},
		{name: "both empty", wantNoData: []string{"baseline", "comparison"}, wantSummary: "baseline and comparison windows"},
		{name: "identical populated", baseline: []map[string]any{work}, comparison: []map[string]any{work}, wantFunction: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				rows := tc.comparison
				if strings.Contains(r.URL.Query().Get("start"), "10:00:00") {
					rows = tc.baseline
				}
				_, _ = w.Write(dataframeBody(rows...))
			}))
			defer server.Close()

			res, _, err := NewGetProfileDiffHandler(server.Client(), testCfg(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetProfileDiffArgs{
				Service:                "api",
				BaselineStartTimeISO:   "2026-06-30T10:00:00Z",
				BaselineEndTimeISO:     "2026-06-30T10:30:00Z",
				ComparisonStartTimeISO: "2026-06-30T11:00:00Z",
				ComparisonEndTimeISO:   "2026-06-30T11:30:00Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			if res == nil || res.IsError {
				t.Fatalf("unexpected error result: %+v", res)
			}
			var parsed struct {
				NoDataWindows []string       `json:"no_data_windows"`
				Summary       string         `json:"summary"`
				Functions     []DiffFunction `json:"functions"`
			}
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &parsed); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if strings.Join(parsed.NoDataWindows, ",") != strings.Join(tc.wantNoData, ",") {
				t.Fatalf("no_data_windows = %v, want %v", parsed.NoDataWindows, tc.wantNoData)
			}
			if !tc.wantFunction {
				if len(parsed.Functions) != 0 {
					t.Fatalf("expected no shifts against an empty window, got %+v", parsed.Functions)
				}
				if !strings.Contains(parsed.Summary, tc.wantSummary) {
					t.Fatalf("summary = %q, want it to name the %s", parsed.Summary, tc.wantSummary)
				}
				return
			}
			for _, fn := range parsed.Functions {
				if fn.DeltaPct != 0 || fn.DeltaSelf != 0 {
					t.Fatalf("identical windows must not shift: %+v", fn)
				}
			}
			if len(parsed.Functions) == 0 {
				t.Fatal("expected functions for populated windows")
			}
		})
	}
}

// A window that hits the row limit omits stacks, so its shares and the
// ranking may be wrong; the summary must say which window is partial.
func TestGetProfileDiffHandler_TruncatedWindow(t *testing.T) {
	distinctStacks := func(n int) []map[string]any {
		rows := make([]map[string]any, n)
		for i := range rows {
			rows[i] = map[string]any{"StackHash": fmt.Sprint(i), "Frames": fmt.Sprintf("fn%d", i) + FrameDelimiter + "main", "samples": float64(1)}
		}
		return rows
	}
	full, underLimit := distinctStacks(DefaultFlamegraphRowLimit), distinctStacks(DefaultFlamegraphRowLimit-1)
	cases := []struct {
		name          string
		baseline      []map[string]any
		comparison    []map[string]any
		wantTruncated []string
		wantSummary   string
	}{
		{name: "both at limit", baseline: full, comparison: full, wantTruncated: []string{"baseline", "comparison"}, wantSummary: "baseline and comparison windows"},
		{name: "baseline at limit", baseline: full, comparison: underLimit, wantTruncated: []string{"baseline"}, wantSummary: "baseline window"},
		{name: "comparison at limit", baseline: underLimit, comparison: full, wantTruncated: []string{"comparison"}, wantSummary: "comparison window"},
		{name: "under limit", baseline: underLimit, comparison: underLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				rows := tc.comparison
				if strings.Contains(r.URL.Query().Get("start"), "10:00:00") {
					rows = tc.baseline
				}
				_, _ = w.Write(dataframeBody(rows...))
			}))
			defer server.Close()

			res, _, err := NewGetProfileDiffHandler(server.Client(), testCfg(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetProfileDiffArgs{
				Service:                "api",
				BaselineStartTimeISO:   "2026-06-30T10:00:00Z",
				BaselineEndTimeISO:     "2026-06-30T10:30:00Z",
				ComparisonStartTimeISO: "2026-06-30T11:00:00Z",
				ComparisonEndTimeISO:   "2026-06-30T11:30:00Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			if res == nil || res.IsError {
				t.Fatalf("unexpected error result: %+v", res)
			}
			var parsed struct {
				Truncated        bool     `json:"truncated"`
				TruncatedWindows []string `json:"truncated_windows"`
				Summary          string   `json:"summary"`
			}
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &parsed); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if strings.Join(parsed.TruncatedWindows, ",") != strings.Join(tc.wantTruncated, ",") {
				t.Fatalf("truncated_windows = %v, want %v", parsed.TruncatedWindows, tc.wantTruncated)
			}
			if parsed.Truncated != (len(tc.wantTruncated) > 0) {
				t.Fatalf("truncated = %v, want %v", parsed.Truncated, len(tc.wantTruncated) > 0)
			}
			if len(tc.wantTruncated) == 0 {
				if strings.Contains(parsed.Summary, "Partial data") {
					t.Fatalf("untruncated summary warns of partial data: %q", parsed.Summary)
				}
				return
			}
			for _, want := range []string{"Partial data", tc.wantSummary, "returned stacks", "Narrow"} {
				if !strings.Contains(parsed.Summary, want) {
					t.Fatalf("summary = %q, want it to contain %q", parsed.Summary, want)
				}
			}
		})
	}
}

func TestGetProfileDiffHandler_Validation(t *testing.T) {
	handler := NewGetProfileDiffHandler(http.DefaultClient, testCfg("http://127.0.0.1"))
	if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetProfileDiffArgs{}); err == nil {
		t.Fatal("expected error for missing service")
	}
	if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetProfileDiffArgs{Service: "api"}); err == nil {
		t.Fatal("expected error for missing baseline window")
	}
}

func TestProfilePipeline_LockHeapAndTraceSpanFilters(t *testing.T) {
	for _, pt := range []string{"lock", "heap"} {
		parsed, err := parseProfileType(pt)
		if err != nil {
			t.Fatalf("parseProfileType(%q): %v", pt, err)
		}
		if string(parsed) != pt {
			t.Fatalf("got %q want %q", parsed, pt)
		}
	}

	stage := buildFilterStage(ProfileFilters{
		Service:     "api",
		ProfileType: ProfileTypeLock,
		TraceID:     "00112233445566778899aabbccddeeff",
		SpanID:      "0123456789abcdef",
	}, buildFilterOptions{includeProfileType: true})
	raw, err := json.Marshal(stage)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"lock"`, `"TraceId"`, `"00112233445566778899aabbccddeeff"`, `"SpanId"`, `"0123456789abcdef"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("filter %s missing %s", s, want)
		}
	}
}
