package dashboards

import "sync"

var (
	sharedDashboardSchema = sync.OnceValue(func() map[string]interface{} {
		return dashboardObjectSchema("")
	})
	sharedPanelSchema     = sync.OnceValue(panelObjectSchema)
	sharedQueryModeSchema = sync.OnceValue(queryModeSchema)
)

func dashboardObjectSchema(description string) map[string]interface{} {
	schema := map[string]interface{}{
		"type":     "object",
		"required": []string{"name", "panels"},
		"properties": map[string]interface{}{
			"name": map[string]interface{}{"type": "string"},
			"variables": map[string]interface{}{
				"type":  "array",
				"items": dashboardVariableSchema(),
			},
			"panels": map[string]interface{}{
				"type":  "array",
				"items": panelObjectSchema(),
			},
		},
	}
	if description != "" {
		schema["description"] = description
	}
	return schema
}

func panelObjectSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":     "object",
		"required": []string{"name", "visualization"},
		"properties": map[string]interface{}{
			"name":    map[string]interface{}{"type": "string"},
			"version": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 1},
			"layout": map[string]interface{}{
				"type":     "object",
				"required": []string{"x", "y", "w", "h"},
				"properties": map[string]interface{}{
					"x": map[string]interface{}{"type": "number"}, "y": map[string]interface{}{"type": "number"},
					"w": map[string]interface{}{"type": "number"}, "h": map[string]interface{}{"type": "number"},
				},
			},
			"visualization": map[string]interface{}{
				"type": "object", "required": []string{"type"},
				"properties": map[string]interface{}{
					"type": map[string]interface{}{"type": "string"},
					"logs_config": map[string]interface{}{
						"type": "object", "required": []string{"columns"}, "description": "Only for logs visualization.",
						"properties": map[string]interface{}{
							"columns":           map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string", "enum": []string{"timestamp", "reason", "severity", "kind", "service", "body"}}},
							"row_limit":         map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 1000},
							"sort_order":        map[string]interface{}{"type": "string", "enum": []string{"asc", "desc"}},
							"severity_coloring": map[string]interface{}{"type": "boolean"},
						},
					},
					"markdown_config": map[string]interface{}{
						"type": "object", "required": []string{"content"},
						"properties": map[string]interface{}{
							"content": map[string]interface{}{"type": "string"},
						},
					},
					"full_width": map[string]interface{}{"type": "boolean"},
				},
			},
			"queries": queriesArraySchema(),
		},
		"anyOf": []interface{}{
			panelVisualizationTypeSchema("section"),
			panelVisualizationTypeSchema("markdown"),
			map[string]interface{}{
				"required": []string{"csv"},
				"properties": map[string]interface{}{
					"csv": map[string]interface{}{"type": "object"},
				},
			},
			map[string]interface{}{"required": []string{"queries"}},
		},
		"allOf": []interface{}{
			map[string]interface{}{
				"if":   map[string]interface{}{"properties": map[string]interface{}{"visualization": map[string]interface{}{"required": []string{"type"}, "properties": map[string]interface{}{"type": map[string]interface{}{"not": map[string]interface{}{"enum": []string{"section", "markdown"}}}}}}},
				"then": map[string]interface{}{"required": []string{"layout"}},
			},
			map[string]interface{}{
				"if":   map[string]interface{}{"required": []string{"visualization"}, "properties": map[string]interface{}{"visualization": map[string]interface{}{"required": []string{"type"}, "properties": map[string]interface{}{"type": map[string]interface{}{"const": "logs"}}}}},
				"then": map[string]interface{}{"properties": map[string]interface{}{"visualization": map[string]interface{}{"required": []string{"logs_config"}}}},
			},
		},
	}
}

func panelVisualizationTypeSchema(kind string) map[string]interface{} {
	return map[string]interface{}{
		"properties": map[string]interface{}{
			"visualization": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"type": map[string]interface{}{"enum": []string{kind}},
				},
			},
		},
	}
}

func queryModeSchema() map[string]any {
	return map[string]any{
		"type": "string", "enum": []string{"range", "instant"}, "description": "range or instant.",
	}
}

func queriesArraySchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "array",
		"items": map[string]interface{}{
			"type":     "object",
			"required": []string{"name", "type", "query_type", "telemetry", "expr", "legend"},
			"properties": map[string]interface{}{
				"name": map[string]interface{}{"type": "string"}, "type": queryModeSchema(),
				"query_type": map[string]interface{}{
					"type": "string", "enum": []string{"promql", "log_json", "log_ql", "log_raw", "trace_json", "trace_ql"},
					"description": "Query language; match telemetry.",
				},
				"telemetry":  map[string]interface{}{"type": "string"},
				"index_type": map[string]any{"type": []string{"string", "null"}, "description": "Only with index_name: physical/rehydration."},
				"index_name": map[string]any{"type": []string{"string", "null"}, "description": "Omit both index fields for the default."},
				"expr":       map[string]interface{}{"type": "string", "description": "Query expression."},
				"legend": map[string]interface{}{
					"type": "object", "required": []string{"type", "value"},
					"properties": map[string]interface{}{
						"type":  map[string]interface{}{"type": "string", "enum": []string{"auto", "custom"}},
						"value": map[string]interface{}{"type": "string"},
					},
				},
			},
		},
	}
}

// writeDashboardSchema offers stages beside expr: agents misplace brackets when they
// write a pipeline inside a string. A query with neither is refused as missing expr.
func writeDashboardSchema() map[string]interface{} {
	schema := dashboardObjectSchema("(Required) Dashboard.")
	panels := schema["properties"].(map[string]interface{})["panels"].(map[string]interface{})
	panel := panels["items"].(map[string]interface{})["properties"].(map[string]interface{})
	query := panel["queries"].(map[string]interface{})["items"].(map[string]interface{})
	query["required"] = []string{"name", "type", "query_type", "telemetry", "legend"}
	query["properties"].(map[string]interface{})["stages"] = map[string]any{
		"type": "array", "items": map[string]any{"type": "object"}, "description": "JSON pipeline, instead of expr.",
	}
	return schema
}

func metadataObjectSchema() map[string]interface{} {
	return map[string]interface{}{"type": "object", "description": "Metadata."}
}

// GetCreateDashboardInputSchema returns the MCP-facing schema for create_dashboard.
// The handler uses json.RawMessage internally, but clients must see dashboard and
// metadata as JSON objects rather than byte arrays.
func GetCreateDashboardInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]interface{}{
			"dashboard": writeDashboardSchema(),
			"metadata":  metadataObjectSchema(),
		},
		"required": []string{"dashboard"},
	}
}

// GetUpdateDashboardInputSchema returns the MCP-facing schema for update_dashboard.
func GetUpdateDashboardInputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]interface{}{
			"id": map[string]interface{}{
				"type":        "string",
				"description": "(Required) Dashboard id.",
			},
			"dashboard": writeDashboardSchema(),
			"metadata":  metadataObjectSchema(),
		},
		"required": []string{"id", "dashboard"},
	}
}
