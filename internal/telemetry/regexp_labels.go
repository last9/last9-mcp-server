package telemetry

import (
	"fmt"
	"regexp"
	"sort"
)

var (
	namedCapturePattern   = regexp.MustCompile(`\(\?P<([^>]+)>`)
	positionalRegexpLabel = regexp.MustCompile(`^\$[1-9][0-9]*$`)
)

// IsRedundantRegexpLabels reports whether labels only repeat named captures
// from pattern without renaming them.
func IsRedundantRegexpLabels(labels map[string]interface{}, pattern string) bool {
	if len(labels) == 0 {
		return false
	}
	captures := map[string]struct{}{}
	for _, m := range namedCapturePattern.FindAllStringSubmatch(pattern, -1) {
		captures[m[1]] = struct{}{}
	}
	for key, alias := range labels {
		if _, ok := captures[key]; !ok || alias != key {
			return false
		}
	}
	return true
}

// FindInvalidRegexpParseLabel returns the first label key (in sorted order)
// that is not a 1-based capture group identifier ($1, $2, ...). found is false
// when every key is valid; the key itself may be empty.
func FindInvalidRegexpParseLabel(labels map[string]interface{}, pattern string) (key string, found bool) {
	if IsRedundantRegexpLabels(labels, pattern) {
		return "", false
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !positionalRegexpLabel.MatchString(key) {
			return key, true
		}
	}
	return "", false
}

// RegexpParseLabelErrorMessage returns the actionable error message for an
// invalid regexp parse label key.
func RegexpParseLabelErrorMessage(key, path string) string {
	return fmt.Sprintf(
		"regexp parse labels key %q at %s must be a capture group number starting at $1 (e.g. \"$1\") — or omit labels: each (?P<name>…) capture is already available as attributes['name']; rename the capture group instead of aliasing it",
		key, path,
	)
}
