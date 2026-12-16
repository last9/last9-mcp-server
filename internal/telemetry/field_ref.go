package telemetry

import "strings"

// UnwrapQuotedFieldRef trims whitespace and strips one layer of matching outer
// double quotes, single quotes, or backticks from a field reference.
//
// Tool callers occasionally double-quote JSON map keys containing single-quoted
// bracket notation (e.g. `"\"attributes['http.status_code']\""`), which causes
// downstream SQL generation to miss the `attributes[`/`resources[` prefix and
// mangle the key into `_attributes__http_status_code___`.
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
