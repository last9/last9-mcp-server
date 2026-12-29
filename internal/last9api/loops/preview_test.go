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
			if err := fitSteps(out, tc.limit); err != nil {
				t.Fatal(err)
			}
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

// The cap holds on the final object: when the envelope alone is over the limit, dropping
// steps cannot fit it, so fitSteps reports that instead of returning an oversized result.
func TestFitStepsEnvelopeOverLimit(t *testing.T) {
	out := &PreviewLoopResponse{RunLoopResponse: RunLoopResponse{RunID: strings.Repeat("r", 100), DryRun: true, Steps: []RunStep{{NodeID: "n"}}}}
	if err := fitSteps(out, 64); err == nil {
		b, _ := json.Marshal(out)
		t.Fatalf("expected an error, got a %d-byte result", len(b))
	}
}

// Each JSON string layer is decoded up to maxRedactDepth; one more is replaced, never
// passed through undecoded, since its escapes could still hide a secret.
func TestRedactOutputJSONStringDepthBound(t *testing.T) {
	nest := func(n int) json.RawMessage {
		s := `"ghp_abcdefghijklmnop1234"`
		for range n {
			b, _ := json.Marshal(s)
			s = string(b)
		}
		return json.RawMessage(s)
	}
	// The top layer reads as text, so the token under maxRedactDepth wrappings is the deepest decoded.
	for _, tc := range []struct {
		layers int
		want   string
	}{
		{maxRedactDepth - 1, "[redacted-credential]"},
		{maxRedactDepth, "[redacted-credential]"},
		{maxRedactDepth + 1, redactedNestedJSON},
	} {
		got := redactOutput(nest(tc.layers))
		if !strings.Contains(got, tc.want) || strings.Contains(got, "ghp_") {
			t.Errorf("%d layers: want %s and no token, got %s", tc.layers, tc.want, got)
		}
	}
}
