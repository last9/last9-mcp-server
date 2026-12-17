package telemetry

import "strings"

// UnwrapQuotedFieldRef trims whitespace and strips one layer of matching outer
// quotes (", ', or `) from a field reference.
func UnwrapQuotedFieldRef(field string) string {
	trimmed := strings.TrimSpace(field)
	if len(trimmed) < 2 {
		return trimmed
	}
	first, last := trimmed[0], trimmed[len(trimmed)-1]
	if (first == '"' && last == '"') || (first == '\'' && last == '\'') || (first == '`' && last == '`') {
		if inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1]); inner != "" {
			return inner
		}
	}
	return trimmed
}
