package telemetry

import (
	"fmt"
	"sort"
	"strings"
)

var canonicalFilterOperators = map[string]string{
	"$and":               "$and",
	"$contains":          "$contains",
	"$containswords":     "$containsWords",
	"$eq":                "$eq",
	"$gt":                "$gt",
	"$gte":               "$gte",
	"$icontains":         "$icontains",
	"$icontainswords":    "$icontainsWords",
	"$ieq":               "$ieq",
	"$in":                "$in",
	"$ineq":              "$ineq",
	"$inotcontains":      "$inotcontains",
	"$inotcontainswords": "$inotcontainsWords",
	"$inotregex":         "$inotregex",
	"$iregex":            "$iregex",
	"$lt":                "$lt",
	"$lte":               "$lte",
	"$neq":               "$neq",
	"$nin":               "$nin",
	"$not":               "$not",
	"$notcontains":       "$notcontains",
	"$notcontainswords":  "$notcontainsWords",
	"$notnull":           "$notnull",
	"$notregex":          "$notregex",
	"$or":                "$or",
	"$regex":             "$regex",
}

// CanonicalFilterOperator returns the canonical spelling for a known filter
// operator regardless of casing.
func CanonicalFilterOperator(op string) (string, bool) {
	canonical, ok := canonicalFilterOperators[strings.ToLower(op)]
	return canonical, ok
}

// ValidateAndNormalizeFilterMap returns a copy of m with known filter operator
// keys canonicalized, failing on case-variant collisions in deterministic order.
func ValidateAndNormalizeFilterMap(m map[string]interface{}, allowExists bool) (map[string]interface{}, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	normalized := make(map[string]interface{}, len(m))
	owners := make(map[string]string, len(m))
	for _, key := range keys {
		canonical := key
		if c, ok := CanonicalFilterOperator(key); ok {
			canonical = c
		} else if allowExists && strings.ToLower(key) == "$exists" {
			canonical = "$exists"
		}
		if owner, exists := owners[canonical]; exists {
			return nil, fmt.Errorf("conflicting filter operators %q and %q both resolve to %q", owner, key, canonical)
		}
		owners[canonical] = key
		normalized[canonical] = m[key]
	}
	return normalized, nil
}
