package sessionsignals

import "testing"

func TestDetectorPatternsAreDeduplicatedAndCapped(t *testing.T) {
	d := newDetector(20, 4)
	cases := []struct {
		call Call
		want string
	}{
		{Call{ToolName: "errors", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool}, ""},
		{Call{ToolName: "errors", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool}, ""},
		{Call{ToolName: "errors", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool}, SignalRepeatedToolError},
		{Call{ToolName: "errors", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool}, ""},
		{Call{ToolName: "validation", Outcome: OutcomeValidation, ErrorClass: ErrorClassValidation, ArgumentHash: "a"}, ""},
		{Call{ToolName: "validation", Outcome: OutcomeOK, ErrorClass: ErrorClassNone, ArgumentHash: "b"}, SignalRetryAfterValidation},
		{Call{ToolName: "deadline", Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline}, SignalDeadlineExceeded},
		{Call{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "a"}, ""},
		{Call{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "b"}, ""},
		{Call{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "c"}, SignalRepeatedEmptyResult},
	}
	for i, tc := range cases {
		got := d.add(tc.call)
		if tc.want == "" {
			if len(got) != 0 {
				t.Fatalf("case %d: signals = %+v", i, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Signal != tc.want {
			t.Fatalf("case %d: signals = %+v, want %s", i, got, tc.want)
		}
	}
	if got := d.add(Call{ToolName: "fifth", Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline}); len(got) != 0 {
		t.Fatalf("signals beyond cap = %+v", got)
	}
}

func TestDetectorBoundsCallWindow(t *testing.T) {
	d := newDetector(3, 20)
	for i := 0; i < 10; i++ {
		d.add(Call{ToolName: "ok", Outcome: OutcomeOK})
	}
	if len(d.calls) != 3 {
		t.Fatalf("window length = %d, want 3", len(d.calls))
	}
}

func TestDetectorIgnoresIdenticalRetryAfterValidation(t *testing.T) {
	for _, outcome := range []string{OutcomeOK, OutcomeEmpty} {
		d := newDetector(20, 20)
		d.add(Call{ToolName: "validation", Outcome: OutcomeValidation, ErrorClass: ErrorClassValidation, ArgumentHash: "a"})
		if got := d.add(Call{ToolName: "validation", Outcome: outcome, ArgumentHash: "a"}); len(got) != 0 {
			t.Fatalf("identical %s retry signals = %+v", outcome, got)
		}
	}
}

func TestDetectorNonEmptyResultResetsEmptyStreak(t *testing.T) {
	d := newDetector(20, 20)
	for _, call := range []Call{
		{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "a"},
		{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "b"},
		{ToolName: "empty", Outcome: OutcomeOK, ArgumentHash: "c"},
		{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "d"},
		{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "e"},
	} {
		if got := d.add(call); len(got) != 0 {
			t.Fatalf("empty streak survived a non-empty result: %+v", got)
		}
	}
	if got := d.add(Call{ToolName: "empty", Outcome: OutcomeEmpty, ArgumentHash: "f"}); len(got) != 1 || got[0].Count != 3 {
		t.Fatalf("signals after third empty since reset = %+v, want count 3", got)
	}
}

func TestDetectorRingBufferWrapsPreservingWindowAndOrder(t *testing.T) {
	d := newDetector(3, 20)
	d.add(Call{ToolName: "t", Outcome: OutcomeOK, TraceID: "1"})
	d.add(Call{ToolName: "t", Outcome: OutcomeOK, TraceID: "2"})
	d.add(Call{ToolName: "t", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool, TraceID: "3"})
	d.add(Call{ToolName: "t", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool, TraceID: "4"})
	got := d.add(Call{ToolName: "t", Outcome: OutcomeToolError, ErrorClass: ErrorClassTool, TraceID: "5"})
	if len(got) != 1 || got[0].Signal != SignalRepeatedToolError || got[0].Count != 3 {
		t.Fatalf("wrapped error streak = %+v, want repeated_tool_error count 3", got)
	}
	if len(d.calls) != 3 {
		t.Fatalf("window length = %d, want 3", len(d.calls))
	}
	wantTraceIDs := []string{"5", "4", "3"}
	for i, want := range wantTraceIDs {
		if gotID := d.latest(i).TraceID; gotID != want {
			t.Fatalf("latest(%d).TraceID = %q, want %q", i, gotID, want)
		}
	}
}
