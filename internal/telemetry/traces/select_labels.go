package traces

import (
	"fmt"
	"regexp"
	"sort"
)

var bareTraceColumn = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// After a stage that outputs new names, later select labels may reference
// them, so they can no longer be checked against raw columns.
func stageProducesAliases(stageType string) bool {
	switch stageType {
	case "aggregate", "window_aggregate", "transform", "parse", "select":
		return true
	}
	return false
}

// normalizeSelectLabels rewrites dot-notation select keys to bracket syntax and
// rejects bare names that are not trace columns, which upstream only reports
// as an opaque pipeline parse error.
func normalizeSelectLabels(stage map[string]interface{}, path string) error {
	labels, ok := stage["labels"].(map[string]interface{})
	if !ok {
		return nil
	}
	fields := make([]string, 0, len(labels))
	for field := range labels {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	normalized := make(map[string]interface{}, len(labels))
	for _, field := range fields {
		alias := labels[field]
		fieldPath := path + ".labels"
		if err := validateFieldSyntax(field, fieldPath); err != nil {
			return err
		}
		next := normalizeTraceFilterField(field)
		if _, topLevel := traceTopLevelFields[next]; !topLevel && bareTraceColumn.MatchString(next) {
			return &tracePipelineError{
				category: traceCategoryInvalidField,
				path:     fieldPath + "." + field,
				msg: fmt.Sprintf(
					"unknown trace column %q at %s: select labels take TraceId, SpanId, ParentSpanId, ServiceName, SpanName, SpanKind, StatusCode, StatusMessage, Duration, Timestamp, TraceState, or attributes['key'] / resources['key'] / events['key']; call get_trace_attributes for exact keys",
					field, fieldPath,
				),
			}
		}
		if _, dup := normalized[next]; dup {
			return &tracePipelineError{
				category: traceCategoryInvalidField,
				path:     fieldPath,
				msg:      fmt.Sprintf("select labels at %s name %q more than once", fieldPath, next),
			}
		}
		normalized[next] = alias
	}
	stage["labels"] = normalized
	return nil
}
