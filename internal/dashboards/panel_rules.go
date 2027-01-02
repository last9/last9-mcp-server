package dashboards

import (
	"errors"
	"fmt"
	"strings"
)

const (
	needsWindowAggregate = ` needs a window_aggregate stage, e.g. {"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["5","minutes"]}`
	needsTableAggregate  = `table needs an aggregate stage, e.g. {"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}]}`
	needsRawLogsQuery    = `logs needs one log_raw or log_ql query, not log_json; use log_raw, or a table panel to aggregate`
)

func everyPanel(int) bool { return true }

// checkDashboardPanelRules refuses only panels the dashboard API itself rejects; the
// other lint findings are advice and must not block a write.
func checkDashboardPanelRules(dashboard map[string]any) error {
	return checkPanelRules(dashboard, everyPanel)
}

// checkPanelRules checks the panels include selects by index.
func checkPanelRules(dashboard map[string]any, include func(int) bool) error {
	panels, _ := dashboard["panels"].([]any)
	var problems []string
	for i, raw := range panels {
		panel, _ := raw.(map[string]any)
		if !include(i) {
			continue
		}
		if problem := panelRuleProblem(panel); problem != "" {
			name, _ := panel["name"].(string)
			problems = append(problems, fmt.Sprintf("panels[%d] %q: %s", i, name, problem))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New("the dashboard API would reject these panels; nothing was written:\n- " + strings.Join(problems, "\n- "))
}

func panelRuleProblem(panel map[string]any) string {
	visualization, _ := panel["visualization"].(map[string]any)
	viz, _ := visualization["type"].(string)
	queries, _ := panel["queries"].([]any)
	for _, raw := range queries {
		query, _ := raw.(map[string]any)
		queryType, _ := query["query_type"].(string)
		if queryType != "log_json" && queryType != "trace_json" {
			continue
		}
		if problem := pipelineShapeProblem(query["expr"]); problem != "" {
			return problem
		}
		if viz == "logs" && queryType == "log_json" {
			return needsRawLogsQuery
		}
		for _, finding := range lintPipeline(query["expr"], queryType, viz) {
			switch finding["rule"] {
			case queryType + "_timeseries_requires_aggregation", queryType + "_timeseries_requires_timeslice":
				if viz == "line" || viz == "timeseries" || viz == "bar" {
					return viz + needsWindowAggregate
				}
			case "log_json_table_requires_aggregation":
				return needsTableAggregate
			}
		}
	}
	return ""
}

// pipelineShapeProblem runs before the visualization rules, whose advice about a
// missing stage would hide that the pipeline itself is malformed.
func pipelineShapeProblem(expr any) string {
	pipeline := parsePipeline(expr)
	if pipeline != nil && len(pipeline) == 0 {
		return "expr has no stages"
	}
	for i, raw := range pipeline {
		stage, _ := raw.(map[string]any)
		if stageType, _ := stage["type"].(string); stageType == "" {
			return fmt.Sprintf(`stage %d is not an object with a "type", e.g. {"type":"filter","query":{...}}`, i)
		}
	}
	return ""
}
