package apm

func PromqlRangeQueryInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"required": []string{"query"},
		"properties": map[string]interface{}{
			"query":            map[string]interface{}{"type": "string", "description": "(Required) PromQL query to execute."},
			"start_time_iso":   map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 start or use lookback_minutes"},
			"end_time_iso":     map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 end, default now"},
			"lookback_minutes": map[string]interface{}{"type": []string{"number", "null"}, "description": "Relative minutes (min 1, default 60)"},
			"step":             map[string]interface{}{"type": []string{"integer", "string", "null"}, "description": "Step in seconds or a duration like \"15m\" (0 or omitted = automatic). Max one window and 11000 points."},
			"datasource":       map[string]interface{}{"type": []string{"string", "null"}, "description": "Omit for default. Near misses use the closest match, reported separately."},
		},
	}
}
