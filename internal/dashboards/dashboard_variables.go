package dashboards

import (
	"fmt"
	"strings"
)

func validateDashboardVariables(doc map[string]any) error {
	raw, ok := doc["variables"]
	if !ok {
		return nil
	}
	variables, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("variables: got %T, want an array", raw)
	}
	for i, rawVariable := range variables {
		variable, ok := rawVariable.(map[string]any)
		if !ok {
			return fmt.Errorf("variables[%d]: got %T, want an object", i, rawVariable)
		}
		if err := validateDashboardVariable(variable, fmt.Sprintf("variables[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

func validateDashboardVariable(variable map[string]any, path string) error {
	target, _ := variable["target"].(string)
	variableType, _ := variable["type"].(string)
	if variableType == "" {
		return fmt.Errorf("%s.type is required; supported types are static, label and adhoc; for a metric label use type \"label\", source %q, and optional matches [\"metric_name\"]", path, target)
	}
	if variableType != "static" && variableType != "label" && variableType != "adhoc" {
		if variableType == "query" {
			hintTarget := target
			if hintTarget == "" {
				hintTarget, _ = variable["name"].(string)
			}
			return fmt.Errorf("%s.type: got %q, want one of static, label, adhoc; query expressions are not supported; use type \"label\", target %q, set source to the metric label name, and use matches [\"<metric selector>\"] to restrict metric discovery", path, variableType, hintTarget)
		}
		return fmt.Errorf("%s.type: got %q, want one of static, label, adhoc", path, variableType)
	}
	if strings.TrimSpace(target) == "" {
		return fmt.Errorf("%s.target is required", path)
	}
	if _, ok := variable["query"]; ok {
		return fmt.Errorf("%s.query is unsupported; label variables use source for the label name and optional matches to restrict metric discovery", path)
	}
	if _, ok := variable["query_type"]; ok {
		return fmt.Errorf("%s.query_type is unsupported; variables do not store query expressions", path)
	}
	if variableType == "label" {
		source, _ := variable["source"].(string)
		if strings.TrimSpace(source) == "" {
			return fmt.Errorf("%s.source is required for type \"label\"; set it to the metric label name and use matches to restrict metric discovery", path)
		}
	}
	return nil
}
