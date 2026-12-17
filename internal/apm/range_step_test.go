package apm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRangeStepAcceptsSecondsAndDurations(t *testing.T) {
	cases := map[string]int64{
		`60`:      60,
		`"60"`:    60,
		`"60s"`:   60,
		`"15m"`:   900,
		`"1h"`:    3600,
		`"1h30m"`: 5400,
		`"1d"`:    86400,
		`"1w"`:    604800,
		`" 5m "`:  300,
		`0`:       0,
	}
	for input, want := range cases {
		var args PromqlRangeQueryArgs
		if err := json.Unmarshal([]byte(`{"query":"up","step":`+input+`}`), &args); err != nil {
			t.Errorf("step %s: %v", input, err)
			continue
		}
		if int64(args.Step) != want {
			t.Errorf("step %s = %d, want %d", input, args.Step, want)
		}
	}
}

func TestRangeStepRejectsUnusableDurations(t *testing.T) {
	for _, input := range []string{`"500ms"`, `"1.5s"`, `"fast"`, `""`, `1.5`} {
		var args PromqlRangeQueryArgs
		err := json.Unmarshal([]byte(`{"query":"up","step":`+input+`}`), &args)
		if err == nil || !strings.Contains(err.Error(), "step") {
			t.Errorf("step %s: error = %v, want a step error", input, err)
		}
	}
}

func TestPromqlRangeQueryInputSchemaAcceptsDurationStep(t *testing.T) {
	step := PromqlRangeQueryInputSchema()["properties"].(map[string]interface{})["step"].(map[string]interface{})
	types, _ := step["type"].([]string)
	if strings.Join(types, ",") != "integer,string,null" {
		t.Errorf("step type = %v, want integer, string or null", step["type"])
	}
}
