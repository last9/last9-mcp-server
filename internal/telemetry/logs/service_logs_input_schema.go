package logs

func GetServiceLogsInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"required": []string{"service_name"},
		"properties": map[string]interface{}{
			"service_name":      map[string]interface{}{"type": "string", "description": "(Required) Name of the service to retrieve logs for."},
			"start_time_iso":    map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 start or use lookback_minutes"},
			"end_time_iso":      map[string]interface{}{"type": []string{"string", "null"}, "description": "RFC3339 end, default now"},
			"lookback_minutes":  map[string]interface{}{"type": []string{"integer", "null"}, "description": "Minutes without start_time_iso (min 1, max 527040, default 60)"},
			"limit":             map[string]interface{}{"type": []string{"integer", "null"}, "description": "Maximum log entries to return (default: 100; 20 in raw mode)."},
			"severity_filters":  map[string]interface{}{"type": []string{"array", "null"}, "items": map[string]interface{}{"type": "string"}, "description": "Severity patterns to match with OR logic."},
			"body_filters":      map[string]interface{}{"type": []string{"array", "null"}, "items": map[string]interface{}{"type": "string"}, "description": "Message content patterns to match with OR logic."},
			"http_status_class": map[string]interface{}{"type": []string{"string", "null"}, "description": "2xx, 3xx, 4xx or 5xx. Auto-discover unless http_status_field set."},
			"http_status_code":  map[string]interface{}{"type": []string{"string", "null"}, "description": "Exact HTTP status code. Takes precedence over http_status_class."},
			"http_status_field": map[string]interface{}{"type": []string{"string", "null"}, "description": "Explicit status field for missing or ambiguous discovery"},
			"attribute_filters": map[string]interface{}{"type": []string{"array", "null"}, "description": "Equality filters on named log attributes.", "items": map[string]interface{}{
				"type": "object", "additionalProperties": false, "required": []string{"field", "value"},
				"properties": map[string]interface{}{
					"field": map[string]interface{}{"type": "string", "description": "(Required) logjson field, e.g. attributes['user_id']."},
					"value": map[string]interface{}{"type": "string", "description": "(Required) exact value matched with $eq."},
				},
			}},
			"env":    map[string]interface{}{"type": []string{"string", "null"}, "description": "Environment to filter by; omit when unknown."},
			"index":  map[string]interface{}{"type": []string{"string", "null"}, "description": "physical_index:<name>, rehydration_index:<block>, physical:<id>, or rehydration:<id> (UUID=ID). Omit default/unknown."},
			"region": map[string]interface{}{"type": []string{"string", "null"}, "description": "Region override; defaults to configured region."},
			// No schema enum: a nullable enum fails as an opaque anyOf, so
			// validateLogResponseMode rejects unknown values, quoting them.
			"response_mode":      map[string]interface{}{"type": []string{"string", "null"}, "description": `"summary" (default; >20 lines, ≤4000 chars). For last/first N lines, use response_mode: "raw" with limit: N; for exact text requests, use raw; for other requests, omit response_mode. Raw is capped at 32000 bytes (truncates/errors).`},
			"message_field":      map[string]interface{}{"type": []string{"string", "null"}, "description": "Message attribute with Body fallback"},
			"include_attributes": map[string]interface{}{"type": []string{"array", "null"}, "items": map[string]interface{}{"type": "string"}, "maxItems": maxIncludedLogAttributes, "description": "Attributes included in raw rows; summaries omit them. Accepts bare simple names, attributes['x'], or resources['x']. Maximum: 10 names, 1024 name bytes, and 4096 projected bytes per row; use raw mode for guaranteed rows."},
		},
	}
}
