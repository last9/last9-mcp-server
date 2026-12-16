package logs

func logStringEnum(values ...string) map[string]interface{} {
	return map[string]interface{}{"type": "string", "enum": values}
}

// GetLogsInputSchema returns a hand-crafted JSON Schema for the get_logs tool.
// This replaces the auto-generated schema from GetLogsArgs so that logjson_query
// items have a detailed anyOf definition guiding stage shapes. Schema stays
// deliberately loose on stage required/additionalProperties so wrong-key
// mistakes (window_minutes, format, …) reach validateLogJSONQuery tip errors
// instead of an opaque anyOf failure from the SDK.
func GetLogsInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"logjson_query": logjsonQuerySchema(),
			"start_time_iso": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Window start (RFC3339). Use with end_time_iso.",
			},
			"end_time_iso": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Window end (RFC3339; default: now).",
			},
			"lookback_minutes": map[string]interface{}{
				"type":        []string{"integer", "null"},
				"description": "Relative minutes (min 1, default 5)",
			},
			"limit": map[string]interface{}{
				"type":        []string{"integer", "null"},
				"description": "Row cap (chunked raw default 5000)",
			},
			"index": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Optional log index: physical_index:<name>, rehydration_index:<block>, physical:<id>, or rehydration:<id>. UUID-shaped names are IDs. Discover indexes with get_service_profile; omit for default or unknown.",
			},
			// No schema enum: a nullable enum fails as an opaque anyOf, so
			// validateLogResponseMode rejects unknown values, quoting them.
			"response_mode": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": `"summary" (default; over 20 lines, ≤4000 chars); "raw" only for exact text, max 32000 bytes (truncates/errors). Aggregates unchanged.`,
			},
			"region": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Region override; defaults to configured region.",
			},
			"message_field": map[string]interface{}{"type": []string{"string", "null"}, "description": "Summary text attribute, e.g. attributes['message'], falling back to Body"},
		},
		"required":             []string{"logjson_query"},
		"additionalProperties": false,
	}
}

// logjsonQuerySchema returns the JSON Schema for the logjson_query array.
// The anyOf branches are descriptive guidance — they do NOT own rejection.
// The permissive catch-all at the end ensures that wrong types, unknown enums,
// and partial stages (e.g. SQL strings as query, type "sort", parser "grok",
// function as string) pass schema validation and reach validateLogJSONQuery,
// which returns actionable tip errors instead of opaque anyOf failures.
func logjsonQuerySchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "array",
		"description": "(Required) LogJSON stage objects, never SQL or a string. Discover fields with get_log_attributes_for_pipeline scoped to ServiceName first. Filter → parse → aggregate/window_aggregate.",
		"items": map[string]interface{}{
			"anyOf": []interface{}{
				logFilterStageSchema(),
				logParseStageSchema(),
				logAggregateStageSchema(),
				logWindowAggregateStageSchema(),
				map[string]interface{}{"type": "object"}, // catch-all: wrong types/enums reach validate tips
			},
		},
	}
}

func logFilterStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Wrap conditions in $and",
		// Only "type" is schema-required; validateLogJSONQuery owns "query" tips so
		// {"type":"filter","conditions":{...}} mistakes reach the conditions tip.
		"required": []string{"type"},
		"properties": map[string]interface{}{
			"type": logStringEnum("filter"),
			"query": map[string]interface{}{
				"type":        "object",
				"description": "$and/$or/$not take conditions. For [field,value] use $eq/$neq/$ieq, $gt/$lt/$gte/$lte, $contains/$containsWords/$notcontains/$icontains or $regex.",
			},
		},
	}
}

func logParseStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Parse Body via parser (json, logfmt, regexp), never format.",
		// Only "type" is schema-required; validateLogJSONQuery owns "parser" so a
		// {"type":"parse","format":"json"} mistake reaches the format tip.
		"required": []string{"type"},
		"properties": map[string]interface{}{
			"type":    logStringEnum("parse"),
			"parser":  logStringEnum("json", "logfmt", "regexp"),
			"field":   map[string]interface{}{"type": "string", "description": "Source field, default Body"},
			"pattern": map[string]interface{}{"type": "string", "description": "Named regexp captures"},
			"labels":  map[string]interface{}{"type": "object", "description": "Field mappings for json/logfmt parsing."},
		},
	}
}

func logAggregateStageSchema() map[string]interface{} {
	// No required on aggregateFuncSchema; validateLogJSONQuery owns function/as/alias
	// tips so {"function":{...},"alias":"count"} mistakes reach the alias tip.
	aggregateFuncSchema := map[string]interface{}{
		"type":        "object",
		"description": "Use as and a function object, e.g. {\"$count\":[]}.",
		"properties": map[string]interface{}{
			"function": map[string]interface{}{
				"type":        "object",
				"description": "Aggregation function object. Examples: {\"$count\": []}, {\"$quantile\": [0.99, \"field\"]}.",
			},
			"as": map[string]interface{}{
				"type":        "string",
				"description": "Output field name. Use 'as', NOT 'alias'.",
			},
		},
	}

	return map[string]interface{}{
		"type":        "object",
		"description": "Aggregate stage. Use 'aggregates' (NOT 'aggregations') and 'groupby' (NOT 'group_by').",
		// Only "type" is schema-required; validateLogJSONQuery owns "aggregates" tips
		// so {"type":"aggregate","aggs":[...]} mistakes reach the aggs tip.
		"required": []string{"type"},
		"properties": map[string]interface{}{
			"type": logStringEnum("aggregate"),
			"aggregates": map[string]interface{}{
				"type":  "array",
				"items": aggregateFuncSchema,
			},
			"groupby": map[string]interface{}{
				"type":        "object",
				"description": "Group-by fields as {\"FieldName\": \"alias\"}.",
			},
		},
	}
}

func logWindowAggregateStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Bucketed percentiles and trends require function, as and window, never aggregates or window_minutes. Use $quantile with [fraction,field] and optional groupby.",
		// Only "type" is schema-required; validateLogJSONQuery owns function/as/window
		// so {"type":"window_aggregate","window_minutes":1,...} reaches the tip.
		"required": []string{"type"},
		"properties": map[string]interface{}{
			"type": logStringEnum("window_aggregate"),
			"function": map[string]interface{}{
				"type":        "object",
				"description": "Aggregation function object. Examples: {\"$count\": []}, {\"$quantile\": [0.99, \"field\"]}",
			},
			"as": map[string]interface{}{
				"type":        "string",
				"description": "Output field name for the window result.",
			},
			"window": map[string]interface{}{
				"type":        "array",
				"description": "Duration e.g. [\"1\",\"minutes\"]. Units: seconds, minutes, hours, days.",
			},
			"groupby": map[string]interface{}{
				"type":        "object",
				"description": "Optional group-by fields as {\"FieldName\": \"alias\"}.",
			},
		},
	}
}
