package dashboards

import (
	"fmt"
	"slices"
	"strings"
)

type dashboardVariableType struct {
	required map[string]string
	fixed    map[string]string
}

var dashboardVariableFields = map[string]any{
	"target":       map[string]any{"type": "string"},
	"display_name": map[string]any{"type": "string"},
	"type":         map[string]any{"type": "string", "enum": []string{"static", "label", "adhoc"}},
	"source":       map[string]any{"type": "string"},
	"multiple":     map[string]any{"type": "boolean"},
	"matches":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	"values":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	"telemetry":    map[string]any{"type": "string", "enum": []string{"metrics"}},
}

var dashboardVariableTypes = map[string]dashboardVariableType{
	"static": {required: map[string]string{"values": "values is required for type \"static\""}},
	"label":  {required: map[string]string{"source": "source is required for type \"label\"; set it to the metric label name and use matches to restrict metric discovery"}},
	"adhoc":  {required: map[string]string{"telemetry": "telemetry must be \"metrics\" for type \"adhoc\""}, fixed: map[string]string{"telemetry": "metrics"}},
}

func dashboardVariableSchema() map[string]any {
	types := make([]string, 0, len(dashboardVariableTypes))
	for variableType := range dashboardVariableTypes {
		types = append(types, variableType)
	}
	slices.Sort(types)
	oneOf := make([]any, 0, len(types))
	for _, variableType := range types {
		contract := dashboardVariableTypes[variableType]
		required := []string{"target", "type"}
		for field := range contract.required {
			required = append(required, field)
		}
		slices.Sort(required)
		properties := map[string]any{"type": map[string]any{"const": variableType}}
		for field, value := range contract.fixed {
			properties[field] = map[string]any{"const": value}
		}
		oneOf = append(oneOf, map[string]any{"required": required, "properties": properties})
	}
	return map[string]any{
		"type": "object", "properties": dashboardVariableFields, "oneOf": oneOf,
	}
}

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
	contract, supported := dashboardVariableTypes[variableType]
	if !supported {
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
	for field, diagnostic := range contract.required {
		value, ok := variable[field]
		if !ok || value == nil || strings.TrimSpace(fmt.Sprint(value)) == "" {
			return fmt.Errorf("%s.%s", path, diagnostic)
		}
	}
	for field, want := range contract.fixed {
		if got, _ := variable[field].(string); got != want {
			return fmt.Errorf("%s.%s must be %q for type %q", path, field, want, variableType)
		}
	}
	return nil
}
