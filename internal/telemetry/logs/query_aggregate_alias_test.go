package logs

import (
	"reflect"
	"strings"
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

func TestPrepareLogJSONQueryRejectsDistinctCountAliasCollisions(t *testing.T) {
	for _, test := range []struct {
		name     string
		function map[string]interface{}
	}{
		{name: "canonical operator", function: map[string]interface{}{"$countDistinct": []interface{}{"ServiceName"}, "$uniq": []interface{}{"Body"}}},
		{name: "second alias", function: map[string]interface{}{"$countDistinct": []interface{}{"ServiceName"}, "$count_distinct": []interface{}{"Body"}}},
	} {
		for _, stage := range []string{"aggregate", "window_aggregate"} {
			t.Run(test.name+"/"+stage, func(t *testing.T) {
				query := []map[string]interface{}{{"type": stage, "function": test.function, "as": "count", "window": []interface{}{"5", "minutes"}}}
				if stage == "aggregate" {
					query[0] = map[string]interface{}{"type": stage, "aggregates": []interface{}{map[string]interface{}{"function": test.function, "as": "count"}}}
				}
				_, err := prepareLogJSONQuery(query, "logjson_query")
				if err == nil || !strings.Contains(err.Error(), "conflicting distinct-count operators") {
					t.Fatalf("error = %v, want distinct-count collision rejection", err)
				}
			})
		}
	}
}
