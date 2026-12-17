package telemetry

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

// RewriteAggregateAliases renames alias operators in an aggregate function in place.
func RewriteAggregateAliases(function map[string]interface{}) {
	for operator, rawArgs := range function {
		args, _ := rawArgs.([]interface{})
		if canonical := CanonicalAggregateOperator(operator, args); canonical != operator {
			delete(function, operator)
			function[canonical] = rawArgs
		}
	}
}
