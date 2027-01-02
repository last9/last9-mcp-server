package traces

import (
	"reflect"
	"strings"
	"testing"
)

func TestSanitizeTraceJSONQueryRewritesDistinctCountAliasesToUniq(t *testing.T) {
	for _, alias := range []string{"$countDistinct", "$count_distinct"} {
		for _, stageType := range []string{"aggregate", "window_aggregate"} {
			t.Run(alias+"/"+stageType, func(t *testing.T) {
				stage := map[string]interface{}{
					"type": stageType, "function": map[string]interface{}{alias: []interface{}{"service.name"}},
					"as": "services", "window": []interface{}{"5", "minutes"},
				}
				if stageType == "aggregate" {
					stage = map[string]interface{}{"type": stageType, "aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{alias: []interface{}{"service.name"}}, "as": "services"},
					}}
				}
				if err := SanitizeTraceJSONQuery([]map[string]interface{}{stage}); err != nil {
					t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
				}
				function := stage["function"]
				if stageType == "aggregate" {
					function = stage["aggregates"].([]interface{})[0].(map[string]interface{})["function"]
				}
				if want := map[string]interface{}{"$uniq": []interface{}{"ServiceName"}}; !reflect.DeepEqual(function, want) {
					t.Errorf("function = %v, want %v", function, want)
				}
			})
		}
	}
}

func TestSanitizeTraceJSONQueryRejectsDistinctCountAliasCollisions(t *testing.T) {
	for _, test := range []struct {
		name     string
		function map[string]interface{}
	}{
		{name: "canonical operator", function: map[string]interface{}{"$countDistinct": []interface{}{"TraceId"}, "$uniq": []interface{}{"SpanName"}}},
		{name: "second alias", function: map[string]interface{}{"$countDistinct": []interface{}{"TraceId"}, "$count_distinct": []interface{}{"SpanName"}}},
	} {
		for _, stage := range []string{"aggregate", "window_aggregate"} {
			t.Run(test.name+"/"+stage, func(t *testing.T) {
				stages := []map[string]interface{}{{"type": stage, "function": test.function, "as": "count", "window": []interface{}{"5", "minutes"}}}
				if stage == "aggregate" {
					stages[0] = map[string]interface{}{"type": stage, "aggregates": []interface{}{map[string]interface{}{"function": test.function, "as": "count"}}}
				}
				err := SanitizeTraceJSONQuery(stages)
				if err == nil || !strings.Contains(err.Error(), "conflicting distinct-count operators") {
					t.Fatalf("error = %v, want distinct-count collision rejection", err)
				}
			})
		}
	}
}

func TestSanitizeTraceJSONQueryKeepsMultiArgDistinctCountAlias(t *testing.T) {
	function := map[string]interface{}{"$count_distinct": []interface{}{"TraceId", "SpanId"}}
	stages := []map[string]interface{}{{"type": "aggregate", "aggregates": []interface{}{
		map[string]interface{}{"function": function, "as": "pairs"},
	}}}
	err := SanitizeTraceJSONQuery(stages)
	if err == nil || !strings.Contains(err.Error(), `unknown aggregate function "$count_distinct"`) {
		t.Fatalf("SanitizeTraceJSONQuery error = %v, want unknown aggregate function rejection", err)
	}
	if _, ok := function["$count_distinct"]; !ok {
		t.Errorf("function = %v, want multi-argument alias left alone", function)
	}
}
