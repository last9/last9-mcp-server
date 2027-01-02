package apm

// GetAPMServiceDeviationsInputSchema returns the MCP-facing JSON Schema for
// get_apm_service_deviations. Window duration equality is validated by the
// handler because JSON Schema cannot express timestamp arithmetic. The handler
// also enforces lookback/current-window exclusivity because common model tool
// APIs reject the allOf/not shape needed to encode that constraint.
func GetAPMServiceDeviationsInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]interface{}{
			"service_name": map[string]interface{}{
				"type":        "string",
				"description": "Exact service name to compare. Omit for a fleet-wide comparison.",
			},
			"env": map[string]interface{}{
				"type":        "string",
				"description": "Exact environment. Omit for all, never merged.",
			},
			"datasource": map[string]interface{}{
				"type":        "string",
				"description": "One datasource. Omit for default. A typo uses the closest match named in a content block. Ambiguity returns candidates.",
			},
			"start_time_iso": map[string]interface{}{
				"type":        "string",
				"format":      "date-time",
				"description": "Whole-minute RFC3339 start. Requires end_time_iso and excludes lookback_minutes.",
			},
			"end_time_iso": map[string]interface{}{
				"type":        "string",
				"format":      "date-time",
				"description": "Whole-minute RFC3339 end. Requires start_time_iso and excludes lookback_minutes.",
			},
			"lookback_minutes": map[string]interface{}{
				"type":        "number",
				"minimum":     float64(1),
				"description": "Minutes (default 60, minimum 1, maximum 527040). Mutually exclusive with ISO bounds. Under 2 risks no completed buckets. Prefer at least 5 to classify.",
			},
			"baseline_start_time_iso": map[string]interface{}{
				"type":        "string",
				"format":      "date-time",
				"description": "Whole-minute RFC3339 baseline start. Pair with baseline_end_time_iso for equal duration.",
			},
			"baseline_end_time_iso": map[string]interface{}{
				"type":        "string",
				"format":      "date-time",
				"description": "Whole-minute RFC3339 baseline end. Pair with baseline_start_time_iso for equal duration.",
			},
			"max_services": map[string]interface{}{
				"type":        "integer",
				"minimum":     float64(1),
				"maximum":     float64(10),
				"default":     float64(10),
				"description": "Fleet rows (1–10). Defaults to 10. Caps output only. Regressions precede improvements, then shifts and stable rows. Within kind, rank by category then magnitude.",
			},
			"max_operations": map[string]interface{}{
				"type":        "integer",
				"minimum":     float64(1),
				"maximum":     float64(10),
				"default":     float64(10),
				"description": "Operations for one service (1–10). Defaults to 10.",
			},
		},
		"dependentRequired": map[string]interface{}{
			"start_time_iso":          []string{"end_time_iso"},
			"end_time_iso":            []string{"start_time_iso"},
			"baseline_start_time_iso": []string{"baseline_end_time_iso"},
			"baseline_end_time_iso":   []string{"baseline_start_time_iso"},
		},
	}
}
