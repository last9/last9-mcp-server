package traces

func GetServiceTracesInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"trace_id":         map[string]interface{}{"type": []string{"string", "null"}, "description": "32-hex trace ID, excludes service_name"},
			"service_name":     map[string]interface{}{"type": []string{"string", "null"}, "description": "Service name, excludes trace_id"},
			"lookback_minutes": map[string]interface{}{"type": []string{"number", "null"}, "description": "Minutes (min 1, max 527040). Default 4320 by ID, 60 by service."},
			"start_time_iso":   map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 start, default now minus lookback_minutes"},
			"end_time_iso":     map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 end, default now"},
			"limit":            map[string]interface{}{"type": []string{"number", "null"}, "description": "Maximum traces to return (default: 10)."},
			"env":              map[string]interface{}{"type": []string{"string", "null"}, "description": "Environment to filter by; omit when unknown."},
			"region":           map[string]interface{}{"type": []string{"string", "null"}, "description": "Region to query; defaults to the configured region."},
		},
	}
}
