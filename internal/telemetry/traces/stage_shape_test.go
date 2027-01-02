package traces

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateTraceStageShapesCoversEveryStageType(t *testing.T) {
	shapes, err := stageShapes()
	if err != nil {
		t.Fatal(err)
	}
	for stageType := range traceAllowedStageTypes {
		if _, ok := shapes[stageType]; !ok {
			t.Errorf("no schema branch for stage type %q", stageType)
		}
	}
}

func TestValidateTraceStageShapesAcceptsWellFormedPipeline(t *testing.T) {
	var stages []map[string]interface{}
	if err := json.Unmarshal([]byte(`[
		{"type":"filter","query":{"$and":[{"$eq":["ServiceName","checkout"]}]}},
		{"type":"where","query":{"$and":[{"$gt":["Duration",1000000]}]}},
		{"type":"parse","parser":"json","field":"attributes['payload']"},
		{"type":"transform","transforms":[{"function":{"$split":["SpanName","/",1]},"as":["endpoint"]}]},
		{"type":"window_aggregate","function":{"$count":[]},"as":"n","window":["5","minutes"],"groupby":{"ServiceName":"service"}},
		{"type":"aggregate","aggregates":[{"function":{"$quantile":[0.95,"Duration"]},"as":"p95"}],"groupby":{"ServiceName":"service"}},
		{"type":"select","order":["p95"],"limit":10}
	]`), &stages); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTraceStageShapes(stages); err != nil {
		t.Fatalf("well-formed pipeline rejected: %v", err)
	}
}

func TestValidateTraceStageShapesNamesStageAndKey(t *testing.T) {
	err := ValidateTraceStageShapes([]map[string]interface{}{
		{"type": "filter", "query": map[string]interface{}{}},
		{"type": "transform"},
	})
	if err == nil {
		t.Fatal("transform without transforms accepted")
	}
	for _, want := range []string{`tracejson_query[1] (type "transform")`, `missing properties: ["transforms"]`, `requires "type", "transforms"`, "last9://reference/tracejson"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "validating root") {
		t.Errorf("error %q keeps the validator's root prefix", err)
	}
}
