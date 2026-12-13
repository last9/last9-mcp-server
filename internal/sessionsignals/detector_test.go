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
