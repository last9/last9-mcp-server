package traces

import (
	"reflect"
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
