package dashboards

import (
	"encoding/json"
	"fmt"
	"strings"
)

// bucketTimeCharts turns the total on a line, timeseries or bar panel, which the API
// always rejects, into a count per 5 minutes. The note names every changed panel.
func bucketTimeCharts(dashboard json.RawMessage) (json.RawMessage, string) {
	var doc map[string]any
	if decodeJSON(dashboard, &doc) != nil {
		return dashboard, ""
	}
	note := bucketDashboardTimeCharts(doc, everyPanel)
	if note == "" {
		return dashboard, ""
	}
	return encodeJSON(doc), note
}

// bucketDashboardTimeCharts converts, in place, the panels include selects by index.
func bucketDashboardTimeCharts(doc map[string]any, include func(int) bool) string {
	panels, _ := doc["panels"].([]any)
	var changed []string
	for i, raw := range panels {
		panel, _ := raw.(map[string]any)
		visualization, _ := panel["visualization"].(map[string]any)
		if viz, _ := visualization["type"].(string); !include(i) || viz != "line" && viz != "timeseries" && viz != "bar" {
			continue
		}
		if bucketPanelQueries(panel) {
			name, _ := panel["name"].(string)
			changed = append(changed, fmt.Sprintf("panels[%d] %q", i, name))
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return "Changed before saving: " + strings.Join(changed, ", ") +
		" had a single total, which a time chart cannot show, so each now shows a value per 5 minutes. Tell the user, and offer another interval or a table for the total."
}

func bucketPanelQueries(panel map[string]any) bool {
	queries, _ := panel["queries"].([]any)
	changed := false
	for _, raw := range queries {
		query, _ := raw.(map[string]any)
		if queryType := query["query_type"]; queryType != "log_json" && queryType != "trace_json" {
			continue
		}
		expr, _ := query["expr"].(string)
		if bucketed, ok := bucketTotal(expr); ok {
			query["expr"] = bucketed
			changed = true
		}
	}
	return changed
}

// bucketTotal converts only a pipeline ending in its one aggregate stage with one
// function; anything else has no single obvious equivalent and is left to be rejected.
func bucketTotal(expr string) (string, bool) {
	var pipeline []any
	if decodeJSON([]byte(expr), &pipeline) != nil {
		return "", false
	}
	aggregates := aggregateStages(pipeline)
	if len(aggregates) != 1 || stageHasTimeslice(aggregates[0]) {
		return "", false
	}
	last, _ := pipeline[len(pipeline)-1].(map[string]any)
	functions, _ := last["aggregates"].([]any)
	if last["type"] != "aggregate" || len(functions) != 1 {
		return "", false
	}
	for key := range last {
		if key != "type" && key != "aggregates" && key != "groupby" {
			return "", false
		}
	}
	function, _ := functions[0].(map[string]any)
	if function["function"] == nil || function["as"] == nil {
		return "", false
	}
	stage := map[string]any{"type": "window_aggregate", "function": function["function"], "as": function["as"], "window": []any{"5", "minutes"}}
	if groupby, _ := last["groupby"].(map[string]any); len(groupby) > 0 {
		stage["groupby"] = groupby
	} else if isTruthy(last["groupby"]) {
		return "", false
	}
	pipeline[len(pipeline)-1] = stage
	return string(encodeJSON(pipeline)), true
}

// withChangeNote puts the note inside the JSON body because clients parse the text as JSON.
func withChangeNote(body []byte, note string) []byte {
	var resp map[string]json.RawMessage
	if note == "" || json.Unmarshal(body, &resp) != nil || resp == nil {
		return body
	}
	resp["change_note"] = encodeJSON(note)
	return encodeJSON(resp)
}
