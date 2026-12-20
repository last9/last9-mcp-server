package telemetry

import (
	"fmt"
	"sort"
)

// The query backend spells distinct counts $uniq; models reach for SQL-style names.
var uniqAliases = map[string]struct{}{
	"$countDistinct":  {},
	"$count_distinct": {},
}

// CanonicalAggregateOperator maps a single-argument distinct-count alias to $uniq.
func CanonicalAggregateOperator(operator string, args []interface{}) string {
	if _, ok := uniqAliases[operator]; ok && len(args) == 1 {
		return "$uniq"
	}
	return operator
}

// ValidateAggregateAliases rejects operators that become ambiguous after canonicalization.
func ValidateAggregateAliases(function map[string]interface{}) error {
	operators := make([]string, 0, len(function))
	for operator := range function {
		operators = append(operators, operator)
	}
	sort.Strings(operators)

	canonicalOwners := make(map[string]string, len(function))
	for _, operator := range operators {
		args, _ := function[operator].([]interface{})
		canonical := CanonicalAggregateOperator(operator, args)
		if owner, exists := canonicalOwners[canonical]; exists {
			return fmt.Errorf("conflicting distinct-count operators %q and %q both resolve to %q", owner, operator, canonical)
		}
		canonicalOwners[canonical] = operator
	}

	return nil
}

// RewriteAggregateAliases renames alias operators in an aggregate function in place.
func RewriteAggregateAliases(function map[string]interface{}) error {
	if err := ValidateAggregateAliases(function); err != nil {
		return err
	}
	for operator, rawArgs := range function {
		args, _ := rawArgs.([]interface{})
		if canonical := CanonicalAggregateOperator(operator, args); canonical != operator {
			delete(function, operator)
			function[canonical] = rawArgs
		}
	}
	return nil
}
