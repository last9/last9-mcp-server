package logs

import (
	"encoding/json"
	"sort"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxLogExplorerRows bounds the rows handed to the ui://last9/log-table app so
// the iframe stays responsive; the model's text content is never capped here.
const maxLogExplorerRows = 500

// logExplorerMetadataKeys are copied verbatim from the rendered result into
// the envelope when present.
var logExplorerMetadataKeys = []string{"service", "start_time", "end_time", "count", "total_matching_lines", "logs_truncated", "l9_time"}

// LogExplorerContent derives the ui://last9/log-table envelope from the final
// text of a get_logs or get_service_logs result, so the app shows what the model
// saw. It returns nil for errors and for results with no rows, summary or data.
func LogExplorerContent(result *mcp.CallToolResult) map[string]any {
	if result == nil || result.IsError || len(result.Content) == 0 {
		return nil
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return nil
	}
	var rendered map[string]any
	if json.Unmarshal([]byte(text.Text), &rendered) != nil || rendered == nil {
		return nil
	}

	envelope := map[string]any{}
	if summary, ok := rendered["summary"].(map[string]any); ok {
		envelope["mode"] = "summary"
		envelope["summary"] = summary
	} else if rows, ok := rendered["rows"].([]any); ok {
		envelope["mode"] = "rows"
		if len(rows) > maxLogExplorerRows {
			rows = rows[:maxLogExplorerRows]
			envelope["rows_truncated"] = true
		}
		envelope["rows"] = rows
	} else if data, ok := rendered["data"].(map[string]any); ok {
		resultType, _ := data["resultType"].(string)
		items, _ := data["result"].([]any)
		envelope["mode"] = "aggregate"
		envelope["result_type"] = resultType
		envelope["columns"], envelope["rows"] = logExplorerDataframe(resultType, items)
	} else {
		return nil
	}

	for _, key := range logExplorerMetadataKeys {
		if value, ok := rendered[key]; ok {
			envelope[key] = value
		}
	}
	if referenceURL, ok := result.Meta["reference_url"].(string); ok {
		envelope["reference_url"] = referenceURL
	}
	return envelope
}

// logExplorerDataframe flattens dataframe items ({"metric": {...}}) into rows
// under the sorted union of their keys. Other result types (matrix) return no
// columns, and the app shows a fallback message for them.
func logExplorerDataframe(resultType string, items []any) ([]any, []any) {
	columns, rows := []any{}, []any{}
	if resultType != "dataframe" {
		return columns, rows
	}
	seen := map[string]bool{}
	for _, item := range items {
		entry, _ := item.(map[string]any)
		metric, ok := entry["metric"].(map[string]any)
		if !ok {
			continue
		}
		for key := range metric {
			seen[key] = true
		}
		rows = append(rows, metric)
	}
	names := make([]string, 0, len(seen))
	for key := range seen {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, name := range names {
		columns = append(columns, name)
	}
	return columns, rows
}
