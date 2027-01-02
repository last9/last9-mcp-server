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

type dashboardVariableField struct {
	schema   map[string]any
	validate func(any) error
}

var dashboardVariableFields = map[string]dashboardVariableField{
	"id":             {schema: map[string]any{"type": "string", "description": "Stored variable ID."}, validate: dashboardVariableString},
	"target":         {schema: map[string]any{"type": "string", "description": "Required query $target."}, validate: dashboardVariableString},
	"display_name":   {schema: map[string]any{"type": "string", "description": "Display label; defaults to target."}, validate: dashboardVariableString},
	"source":         {schema: map[string]any{"type": "string", "description": "Metric label name."}, validate: dashboardVariableString},
	"multiple":       {schema: map[string]any{"type": "boolean", "description": "Multi-select; false by default."}, validate: dashboardVariableBoolean},
	"matches":        {schema: dashboardVariableStringArraySchema("Metric selectors; all by default."), validate: dashboardVariableStringArray},
	"values":         {schema: dashboardVariableStringArraySchema("Static choices."), validate: dashboardVariableStringArray},
	"current_values": {schema: dashboardVariableStringArraySchema("Selected default values."), validate: dashboardVariableStringArray},
	"telemetry":      {schema: map[string]any{"type": "string", "enum": []string{"metrics"}, "description": "Adhoc source: metrics."}, validate: dashboardVariableString},
}

var dashboardVariableTypes = map[string]dashboardVariableType{
	"static": {required: map[string]string{"values": "values is required for type \"static\""}},
	"label":  {required: map[string]string{"source": "source is required for type \"label\"; set it to the metric label name and use matches to restrict metric discovery"}},
	"adhoc":  {required: map[string]string{"telemetry": "telemetry must be \"metrics\" for type \"adhoc\""}, fixed: map[string]string{"telemetry": "metrics"}},
}

func dashboardVariableSchema() map[string]any {
	variableTypes := make([]string, 0, len(dashboardVariableTypes))
	for variableType := range dashboardVariableTypes {
		variableTypes = append(variableTypes, variableType)
	}
	slices.Sort(variableTypes)
	variants := make([]any, 0, len(variableTypes))
	for _, variableType := range variableTypes {
		required := make([]string, 0, len(dashboardVariableTypes[variableType].required))
		for field := range dashboardVariableTypes[variableType].required {
			required = append(required, field)
		}
		slices.Sort(required)
		variants = append(variants, map[string]any{
			"properties": map[string]any{"type": map[string]any{"const": variableType}},
			"required":   required,
		})
	}
	properties := make(map[string]any, len(dashboardVariableFields)+1)
	for field, contract := range dashboardVariableFields {
		properties[field] = contract.schema
	}
	properties["type"] = map[string]any{"type": "string", "description": "static, label, or adhoc."}
	return map[string]any{
		"type": "object", "required": []string{"target", "type"}, "properties": properties, "oneOf": variants, "additionalProperties": false,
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
	for field, contract := range dashboardVariableFields {
		value, ok := variable[field]
		if !ok {
			continue
		}
		if err := contract.validate(value); err != nil {
			if strings.HasPrefix(err.Error(), "[") {
				return fmt.Errorf("%s.%s%w", path, field, err)
			}
			return fmt.Errorf("%s.%s: %w", path, field, err)
		}
	}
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
	fields := make([]string, 0, len(variable))
	for field := range variable {
		if field == "type" {
			continue
		}
		if _, supported := dashboardVariableFields[field]; supported {
			continue
		}
		fields = append(fields, field)
	}
	slices.Sort(fields)
	if len(fields) > 0 {
		supportedFields := make([]string, 0, len(dashboardVariableFields)+1)
		for field := range dashboardVariableFields {
			supportedFields = append(supportedFields, field)
		}
		supportedFields = append(supportedFields, "type")
		slices.Sort(supportedFields)
		return fmt.Errorf("%s.%s is unsupported; supported fields are %s", path, fields[0], strings.Join(supportedFields, ", "))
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

func dashboardVariableString(value any) error {
	if _, ok := value.(string); !ok {
		return fmt.Errorf("got %T, want a string", value)
	}
	return nil
}

func dashboardVariableBoolean(value any) error {
	if _, ok := value.(bool); !ok {
		return fmt.Errorf("got %T, want a boolean", value)
	}
	return nil
}

func dashboardVariableStringArray(value any) error {
	values, ok := value.([]any)
	if !ok {
		return fmt.Errorf("got %T, want an array of strings", value)
	}
	for i, item := range values {
		if _, ok := item.(string); !ok {
			return fmt.Errorf("[%d]: got %T, want a string", i, item)
		}
	}
	return nil
}

func dashboardVariableStringArraySchema(description string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": description}
}
