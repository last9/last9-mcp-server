package apm

// GetServiceSummaryInputSchema returns the MCP-facing JSON Schema for
// get_service_summary. sort_by is an enum so models cannot round-trip rejected
// keys. limit bounds are enforced in the handler (0 → default, >100 clamps)
// rather than schema minimum/maximum, so LLM callers that send oversized
// limits still get a usable clamped result.
func GetServiceSummaryInputSchema() map[string]interface{} {
	sortKeys := make([]interface{}, 0, len(serviceSummarySortSpecs))
	for _, spec := range serviceSummarySortSpecs {
		sortKeys = append(sortKeys, spec.key)
	}
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]interface{}{
			"service_name": map[string]interface{}{
				"type":        "string",
				"description": "Exact service. Omit for all.",
			},
			"start_time_iso": map[string]interface{}{
				"type":        "string",
				"description": "RFC3339 start. Both bounds override lookback.",
			},
			"end_time_iso": map[string]interface{}{
				"type":        "string",
				"description": "RFC3339 end. A single bound uses lookback for the other.",
			},
			"lookback_minutes": map[string]interface{}{
				"type":        "number",
				"minimum":     float64(1),
				"description": "Relative minutes (min 1, max 527040, default 60)",
			},
			"env": map[string]interface{}{
				"type":        "string",
				"description": "Environment regex (default .*). Anchor exact matches like ^prod$.",
			},
			"sort_by": map[string]interface{}{
				"type":        "string",
				"enum":        sortKeys,
				"description": "Default request_count. throughput_rpm ranks identically with a different unit. Use only listed keys.",
			},
			"limit": map[string]interface{}{
				"type":        "integer",
				"description": "Max rows (default 10 for omitted or 0, negative invalid, clamps to 100)",
			},
		},
	}
}
