package apm

func PromqlInstantQueryInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"required": []string{"query"},
		"properties": map[string]interface{}{
			"query":            map[string]interface{}{"type": "string", "description": "(Required) PromQL query to execute."},
			"time":             map[string]interface{}{"type": []string{"string", "number"}, "description": "RFC3339 or positive Unix seconds alias. Prefer time_iso."},
			"time_iso":         map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 instant, default now minus lookback"},
			"lookback_minutes": map[string]interface{}{"type": []string{"number", "null"}, "description": "Minutes ago without time_iso (min 1, default now)"},
			"datasource":       map[string]interface{}{"type": []string{"string", "null"}, "description": "Omit for default. Near misses use the closest match, reported separately."},
		},
	}
}
