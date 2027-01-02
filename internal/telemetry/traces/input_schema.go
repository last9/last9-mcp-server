package traces

func stringEnum(values ...string) map[string]interface{} {
	return map[string]interface{}{"type": "string", "enum": values}
}

func GetTraceWaterfallInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"trace_id"},
		"properties": map[string]interface{}{
			"trace_id": map[string]interface{}{
				"type":        "string",
				"description": "(Required) 32-hex trace ID",
			},
			"environment": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Optional exact deployment.environment value",
			},
			"start_time_iso": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Start time in RFC3339",
			},
			"end_time_iso": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "End time in RFC3339",
			},
			"lookback_minutes": map[string]interface{}{
				"type":        []string{"integer", "null"},
				"description": "Lookback ending now; default 4320 minutes, maximum 527040 (366 days)",
			},
			"selected_span_id": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "16-hex span ID for attributes, events and links",
			},
			"max_spans": map[string]interface{}{
				"type":        []string{"integer", "null"},
				"description": "Maximum spans; default 500, maximum 1000",
			},
			"region": map[string]interface{}{
				"type": []string{"string", "null"}, "description": "Region to query. Defaults to the configured region.",
			},
		},
	}
}

// GetTracesInputSchema returns a hand-crafted JSON Schema for the get_traces tool.
// This replaces the auto-generated schema from GetTracesArgs so that tracejson_query
// items have a detailed oneOf definition — constraining the LLM to use correct field
// names (aggregates, groupby, as) and function object syntax ({\"$count\": []}).
func GetTracesInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]interface{}{
			"tracejson_query": tracejsonQuerySchema(),
			"start_time_iso": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "RFC3339 start, pair with end_time_iso",
			},
			"end_time_iso": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "RFC3339 end, default now",
			},
			"lookback_minutes": map[string]interface{}{
				"type":        []string{"integer", "null"},
				"description": "Relative minutes (min 1, max 527040, default 60)",
			},
			"limit": map[string]interface{}{
				"type":        []string{"integer", "null"},
				"description": "Maximum number of traces to return (optional, default: 5000).",
			},
			"region": map[string]interface{}{
				"type":        []string{"string", "null"},
				"description": "Omit for configured datasource region",
			},
		},
		"required": []string{"tracejson_query"},
	}
}

func tracejsonQuerySchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "array",
		"description": "(Required) Ordered stage objects with type: filter → parse → transform → aggregate/window_aggregate.",
		"items": map[string]interface{}{
			"oneOf": []interface{}{
				filterStageSchema(),
				aggregateStageSchema(),
				windowAggregateStageSchema(),
				parseStageSchema(),
				transformStageSchema(),
				selectStageSchema(),
			},
		},
	}
}

func filterStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Combine conditions with $and/$or",
		"required":    []string{"type", "query"},
		"properties": map[string]interface{}{
			"type": stringEnum("filter", "where"),
			"query": map[string]interface{}{
				"type":        "object",
				"description": "$and/$or/$not take conditions. For [field,value] use $eq/$neq/$ieq/$ineq, $gt/$lt/$gte/$lte, $contains, $containsWords, $regex. Prefix strings with i or not, e.g. $inotcontains. Existence: {\"$neq\":[field,\"\"]} or {\"$notnull\":[\"events['key']\"]}.",
			},
		},
	}
}

func aggregateStageSchema() map[string]interface{} {
	aggregateFuncSchema := map[string]interface{}{
		"type":        "object",
		"description": "Use as and a function object such as {\"$count\":[]}.",
		"required":    []string{"function", "as"},
		"properties": map[string]interface{}{
			"function": map[string]interface{}{
				"type":        "object",
				"description": "Object only. {\"$count\":[]} or $rate. {\"$avg\":[\"Duration\"]} or $sum/$min/$max/$median/$stddev/$stddev_pop/$variance/$variance_pop. {\"$quantile\":[0.95,\"Duration\"]} or $quantile_exact/$apdex_score.",
			},
			"as": map[string]interface{}{
				"type":        "string",
				"description": "Output name, never alias",
			},
		},
		"additionalProperties": false,
	}

	return map[string]interface{}{
		"type":        "object",
		"description": "Use aggregates and groupby. Entries require as and a function object.",
		"required":    []string{"type", "aggregates"},
		"properties": map[string]interface{}{
			"type": stringEnum("aggregate"),
			"aggregates": map[string]interface{}{
				"type":  "array",
				"items": aggregateFuncSchema,
			},
			"groupby": map[string]interface{}{
				"type":        "object",
				"description": "Map fields to aliases, e.g. {\"ServiceName\":\"service\"}.",
			},
		},
	}
}

func windowAggregateStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Aggregate by time bucket",
		"required":    []string{"type", "function", "as", "window"},
		"properties": map[string]interface{}{
			"type": stringEnum("window_aggregate"),
			"function": map[string]interface{}{
				"type":        "object",
				"description": "Function object, e.g. {\"$count\":[]}",
			},
			"as": map[string]interface{}{
				"type": "string",
			},
			"window": map[string]interface{}{
				"type":        "array",
				"items":       map[string]interface{}{"type": "string"},
				"description": "Duration e.g. [\"5\",\"minutes\"]. Units: seconds, minutes, hours, days.",
			},
			"groupby": map[string]interface{}{
				"type":        "object",
				"description": "Field to alias mapping",
			},
		},
	}
}

func transformStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Compute derived fields",
		"required":    []string{"type", "transforms"},
		"properties": map[string]interface{}{
			"type": stringEnum("transform"),
			"transforms": map[string]interface{}{
				"type":        "array",
				"description": "Entries require function object and as (output name array). Use $split [field,delim,index], $split_into [field,delim], $concat [f1,f2], $join [sep,f1,f2], $replace_regex [field,pattern,replacement], $length [field] or $arrayElement [field,index].",
				"items": map[string]interface{}{
					"type": "object",
				},
			},
		},
	}
}

func parseStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Extract span fields",
		"required":    []string{"type", "parser"},
		"properties": map[string]interface{}{
			"type":   stringEnum("parse"),
			"parser": stringEnum("json", "regexp", "logfmt"),
			"field": map[string]interface{}{
				"type":        "string",
				"description": "Source field to parse.",
			},
			"pattern": map[string]interface{}{
				"type":        "string",
				"description": "Regexp pattern with named capture groups (for regexp parser). Example: (?P<user_id>\\d+)",
			},
			"labels": map[string]interface{}{
				"type":        "object",
				"description": "Field mappings for json parsing.",
			},
		},
	}
}

func selectStageSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":        "object",
		"description": "Select stage: projects specific fields in the output.",
		"required":    []string{"type"},
		"properties": map[string]interface{}{
			"type": stringEnum("select"),
			"order": map[string]interface{}{
				"type":        []string{"string", "array"},
				"description": "Field or fields to order by.",
				"items":       map[string]interface{}{"type": "string"},
			},
			"limit": map[string]interface{}{
				"type":        "integer",
				"description": "Maximum number of selected rows.",
			},
			"offset": map[string]interface{}{
				"type":        "integer",
				"description": "Number of selected rows to skip.",
			},
			"labels": map[string]interface{}{
				"type":        "object",
				"description": "Fields to include in output as {\"FieldName\": \"alias\"}.",
			},
			"direction": map[string]interface{}{
				"type":        "integer",
				"description": "Sort direction used by the trace pipeline producer.",
			},
			"starttime": map[string]interface{}{
				"type":        "string",
				"description": "Unix timestamp in seconds encoded as a decimal string, for example \"1793131500\". Optional; no default. Prefer top-level start_time_iso and end_time_iso for the overall trace-query window; use this only when reproducing a producer pipeline's selection window.",
			},
			"endtime": map[string]interface{}{
				"type":        "string",
				"description": "Unix timestamp in seconds encoded as a decimal string, for example \"1793131560\". Optional; no default. Prefer top-level start_time_iso and end_time_iso for the overall trace-query window; use this only when reproducing a producer pipeline's selection window.",
			},
		},
	}
}
