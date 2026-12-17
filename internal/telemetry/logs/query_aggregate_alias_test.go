package logs

import (
	"reflect"
	"testing"
)

func TestPrepareLogJSONQueryRewritesDistinctCountAliasesToUniq(t *testing.T) {
	for _, alias := range []string{"$countDistinct", "$count_distinct"} {
		t.Run(alias, func(t *testing.T) {
			got, err := prepareLogJSONQuery([]map[string]interface{}{
				{"type": "aggregate", "aggregates": []interface{}{
					map[string]interface{}{"function": map[string]interface{}{alias: []interface{}{"service.name"}}, "as": "services"},
				}},
				{"type": "window_aggregate", "function": map[string]interface{}{alias: []interface{}{"attributes['user']"}}, "as": "users", "window": []interface{}{"5", "minutes"}},
			}, "logjson_query")
			if err != nil {
				t.Fatalf("prepareLogJSONQuery error = %v", err)
			}
			aggregate := got[0]["aggregates"].([]interface{})[0].(map[string]interface{})["function"]
			if want := map[string]interface{}{"$uniq": []interface{}{"ServiceName"}}; !reflect.DeepEqual(aggregate, want) {
				t.Errorf("aggregate function = %v, want %v", aggregate, want)
			}
			window := got[1]["function"]
			if want := map[string]interface{}{"$uniq": []interface{}{"attributes['user']"}}; !reflect.DeepEqual(window, want) {
				t.Errorf("window_aggregate function = %v, want %v", window, want)
			}
		})
	}
}
