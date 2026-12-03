package traces

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

func keySet(keys ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		m[k] = struct{}{}
	}
	return m
}

var traceAllowedStageKeys = map[string]map[string]struct{}{
	"filter":           keySet("type", "query"),
	"where":            keySet("type", "query"),
	"parse":            keySet("type", "parser", "field", "pattern", "labels"),
	"transform":        keySet("type", "transforms"),
	"select":           keySet("type", "order", "limit", "offset", "labels", "direction", "starttime", "endtime"),
	"aggregate":        keySet("type", "aggregates", "groupby"),
	"window_aggregate": windowAggregateAllowedKeys,
}

// traceStageKeyTip takes the whole pipeline because corrections must keep
// every other stage: a retry built from one stage would drop its filters.
func traceStageKeyTip(key, stageType string, stages []map[string]interface{}, index int) string {
	switch {
	case key == "sql":
		return "pipelines are JSON stages, not SQL"
	case key == "order_by" && stageType == "aggregate":
		return "to rank groups, use a final select stage"
	case key == "groupby" && stageType != "aggregate" && stageType != "window_aggregate":
		return traceGroupbyRetry(stages, index)
	case key == "table", key == "delim":
		return "not supported in get_traces pipelines"
	}
	return ""
}

// traceGroupbyRetry splits the stage carrying a misplaced groupby into that
// stage plus a count aggregate, keeping all other stages in place.
func traceGroupbyRetry(stages []map[string]interface{}, index int) string {
	stage := stages[index]
	filter := make(map[string]interface{}, len(stage)-1)
	for key, value := range stage {
		if key != "groupby" {
			filter[key] = value
		}
	}
	pipeline := make([]map[string]interface{}, 0, len(stages)+1)
	pipeline = append(pipeline, stages[:index]...)
	pipeline = append(pipeline,
		filter,
		map[string]interface{}{
			"type": "aggregate",
			"aggregates": []interface{}{map[string]interface{}{
				"function": map[string]interface{}{"$count": []interface{}{}},
				"as":       "count",
			}},
			"groupby": stage["groupby"],
		},
	)
	pipeline = append(pipeline, stages[index+1:]...)
	retry, err := json.Marshal(pipeline)
	if err != nil {
		return "count or grouped results require an aggregate stage with aggregates and groupby"
	}
	return "count or grouped results require an aggregate stage with aggregates and groupby; retry with tracejson_query: " + string(retry)
}

func validateTraceStageKeyAllowlist(stages []map[string]interface{}, index int, stageType, path string) error {
	stage := stages[index]
	allowed, ok := traceAllowedStageKeys[stageType]
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(stage))
	for k := range stage {
		keys = append(keys, k)
	}
	sort.Strings(keys) // deterministic error for multiple bad keys
	for _, k := range keys {
		if _, ok := allowed[k]; ok {
			continue
		}
		list := make([]string, 0, len(allowed))
		for a := range allowed {
			list = append(list, a)
		}
		sort.Strings(list)
		msg := fmt.Sprintf("unknown key %q at %s for stage type %q; allowed keys: %s",
			k, path, stageType, strings.Join(list, ", "))
		if tip := traceStageKeyTip(k, stageType, stages, index); tip != "" {
			msg += " (" + tip + ")"
		}
		return &tracePipelineError{category: traceCategoryUnknownStageKey, path: path, msg: msg}
	}
	return nil
}
