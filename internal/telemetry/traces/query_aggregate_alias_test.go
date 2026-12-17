package traces

import (
	"reflect"
	"strings"
	"testing"
)

func TestSanitizeTraceJSONQueryRewritesDistinctCountAliasesToUniq(t *testing.T) {
	for _, alias := range []string{"$countDistinct", "$count_distinct"} {
		t.Run(alias, func(t *testing.T) {
			stages := []map[string]interface{}{
				{"type": "aggregate", "aggregates": []interface{}{
					map[string]interface{}{"function": map[string]interface{}{alias: []interface{}{"TraceId"}}, "as": "traces"},
				}},
				{"type": "window_aggregate", "function": map[string]interface{}{alias: []interface{}{"SpanName"}}, "as": "spans", "window": []interface{}{"5", "minutes"}},
			}
			if err := SanitizeTraceJSONQuery(stages); err != nil {
				t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
			}
			aggregate := stages[0]["aggregates"].([]interface{})[0].(map[string]interface{})["function"]
			if want := map[string]interface{}{"$uniq": []interface{}{"TraceId"}}; !reflect.DeepEqual(aggregate, want) {
				t.Errorf("aggregate function = %v, want %v", aggregate, want)
			}
			if want := map[string]interface{}{"$uniq": []interface{}{"SpanName"}}; !reflect.DeepEqual(stages[1]["function"], want) {
				t.Errorf("window_aggregate function = %v, want %v", stages[1]["function"], want)
			}
		})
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
	if err := SanitizeTraceJSONQuery(stages); err != nil {
		t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
	}
	if _, ok := function["$count_distinct"]; !ok {
		t.Errorf("function = %v, want multi-argument alias left alone", function)
	}
}
