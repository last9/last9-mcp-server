package loops

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFitStepsAtResultLimit(t *testing.T) {
	newResponse := func() *PreviewLoopResponse {
		steps := make([]RunStep, 3)
		for i := range steps {
			steps[i] = RunStep{NodeID: "n", Label: strings.Repeat(`<"\`, 50)}
		}
		return &PreviewLoopResponse{RunLoopResponse: RunLoopResponse{RunID: "run_1", DryRun: true, Steps: steps}}
	}
	full, _ := json.Marshal(newResponse())
	cases := map[string]struct {
		limit       int
		wantOmitted int
	}{
		"limit+1": {limit: len(full) + 1},
		"limit":   {limit: len(full)},
		"limit-1": {limit: len(full) - 1, wantOmitted: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out := newResponse()
			fitSteps(out, tc.limit)
			b, _ := json.Marshal(out)
			if len(b) > tc.limit {
				t.Fatalf("result is %d bytes, over the %d-byte limit", len(b), tc.limit)
			}
			if out.StepsOmitted != tc.wantOmitted || len(out.Steps)+out.StepsOmitted != 3 {
				t.Fatalf("kept %d steps, omitted %d; want %d omitted of 3", len(out.Steps), out.StepsOmitted, tc.wantOmitted)
			}
		})
	}
}
