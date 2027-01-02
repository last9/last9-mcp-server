package telemetry

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

// PipelineArgError is a domain-independent pipeline rule failure carrying the
// caller-relative JSON path. Callers wrap it in their own typed error.
type PipelineArgError struct{ Path, Message string }

func (e *PipelineArgError) Error() string { return e.Message }

type aggregateSpec struct {
	minArgs, maxArgs, fieldArg int
	example                    string
}

func oneArg(name string) aggregateSpec {
	return aggregateSpec{1, 1, 0, fmt.Sprintf(`{"%s":["attributes['latency_ms']"]}`, name)}
}

// aggregateFunctions mirrors the function set shared by the logs and traces
// query engines.
var aggregateFunctions = map[string]aggregateSpec{
	"$count":          {0, 1, 0, `{"$count":[]}`},
	"$rate":           {0, 1, 0, `{"$rate":[]}`},
	"$sum":            {1, 1, 0, `{"$sum":["attributes['bytes']"]}`},
	"$min":            oneArg("$min"),
	"$max":            oneArg("$max"),
	"$avg":            oneArg("$avg"),
	"$median":         oneArg("$median"),
	"$stddev":         oneArg("$stddev"),
	"$stddev_pop":     oneArg("$stddev_pop"),
	"$variance":       oneArg("$variance"),
	"$variance_pop":   oneArg("$variance_pop"),
	"$uniq":           {1, 1, 0, `{"$uniq":["TraceId"]}`},
	"$quantile":       {2, 2, 1, `{"$quantile":[0.99,"attributes['latency_ms']"]}`},
	"$quantile_exact": {2, 2, 1, `{"$quantile_exact":[0.99,"attributes['latency_ms']"]}`},
	"$apdex_score":    {2, 2, 1, `{"$apdex_score":[0.5,"attributes['latency_ms']"]}`},
}

var aggregateFunctionNames = func() string {
	names := make([]string, 0, len(aggregateFunctions))
	for k := range aggregateFunctions {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}()

var (
	aggregateAliasPattern = regexp.MustCompile(`^[A-Za-z0-9_]*[A-Za-z_][A-Za-z0-9_]*$`)
	mapFieldRefPattern    = regexp.MustCompile(`^(?:attributes|resources)\['[^'\\]+'\]$`)
	percentileName        = regexp.MustCompile(`^\$p[0-9]+$`)
	numericLiteral        = regexp.MustCompile(`^[-+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][-+]?[0-9]+)?$`)
	comparisonOperators   = map[string]struct{}{"$gt": {}, "$gte": {}, "$lt": {}, "$lte": {}}
)

func IsMapFieldRef(field string) bool { return mapFieldRefPattern.MatchString(field) }

func isQuantile(name string) bool { return name == "$quantile" || name == "$quantile_exact" }

func unknownFunctionHint(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "$percentile") || percentileName.MatchString(name):
		return `use {"$quantile":[0.99,"attributes['latency_ms']"]}`
	case strings.Contains(lower, "distinct") || lower == "$unique" || lower == "$cardinality":
		return `use {"$uniq":["TraceId"]}`
	case lower == "$mean" || lower == "$average":
		return `use {"$avg":["attributes['latency_ms']"]}`
	}
	return "valid functions: " + aggregateFunctionNames
}

func ValidateAggregateFunction(function map[string]interface{}, functionPath string) *PipelineArgError {
	if len(function) != 1 {
		return &PipelineArgError{functionPath, fmt.Sprintf(`aggregate function at %s must have exactly one key, e.g. {"$count":[]}; got %d`, functionPath, len(function))}
	}
	var name string
	var rawArgs interface{}
	for k, v := range function {
		name, rawArgs = k, v
	}
	spec, ok := aggregateFunctions[strings.TrimSuffix(name, "_over_time")]
	if !ok {
		return &PipelineArgError{functionPath + "." + name, fmt.Sprintf("unknown aggregate function %q at %s; %s", name, functionPath, unknownFunctionHint(name))}
	}
	base := functionPath + "." + name
	twoArg := spec.maxArgs == 2
	shapeErr := func(path string) *PipelineArgError {
		if twoArg {
			want := "[level, field], with a numeric level in [0,1] first and a string field second"
			if !isQuantile(strings.TrimSuffix(name, "_over_time")) {
				want = "[threshold, field], with a numeric threshold first and a string field second"
			}
			return &PipelineArgError{path, fmt.Sprintf("%[1]s at %[2]s.%[1]s must be exactly %[3]s, e.g. %[4]s", name, functionPath, want, spec.example)}
		}
		return &PipelineArgError{path, fmt.Sprintf("%[1]s at %[2]s.%[1]s has wrong arguments; use %[3]s", name, functionPath, spec.example)}
	}

	args, ok := rawArgs.([]interface{})
	if !ok || len(args) < spec.minArgs || len(args) > spec.maxArgs {
		return shapeErr(base)
	}
	if twoArg {
		level, ok := args[0].(float64)
		if !ok || math.IsNaN(level) || (isQuantile(strings.TrimSuffix(name, "_over_time")) && (level < 0 || level > 1)) {
			return shapeErr(base + "[0]")
		}
		if _, ok := args[1].(string); !ok {
			return shapeErr(base + "[1]")
		}
		return nil
	}
	if len(args) == 1 {
		if _, ok := args[0].(string); !ok {
			return shapeErr(base + "[0]")
		}
	}
	return nil
}

// AggregateFieldArg returns the field argument of a known aggregate function.
// ok is false when there is no field to check ($count with "*", wrong shapes).
func AggregateFieldArg(name string, args []interface{}) (field string, index int, ok bool) {
	base := strings.TrimSuffix(name, "_over_time")
	spec, known := aggregateFunctions[base]
	if !known || spec.fieldArg >= len(args) {
		return "", 0, false
	}
	field, isString := args[spec.fieldArg].(string)
	if !isString || (base == "$count" && field == "*") {
		return "", 0, false
	}
	return field, spec.fieldArg, true
}

// DefaultResultOperand mirrors the engine's implicit operand: when an earlier
// stage emits __result__, an aggregate whose required field is missing reads
// it. $count and $rate are left alone because their field is optional.
func DefaultResultOperand(name string, args []interface{}, hasResult bool) []interface{} {
	spec, ok := aggregateFunctions[strings.TrimSuffix(name, "_over_time")]
	if !hasResult || !ok || spec.minArgs <= spec.fieldArg || len(args) != spec.fieldArg {
		return args
	}
	return append(append([]interface{}(nil), args...), "__result__")
}

// Empty or missing aliases are left to callers, which decide whether "as" is required.
func ValidateAggregateAlias(as interface{}, path string) *PipelineArgError {
	if as == nil || as == "" {
		return nil
	}
	if s, ok := as.(string); ok && aggregateAliasPattern.MatchString(s) {
		return nil
	}
	return &PipelineArgError{path, fmt.Sprintf(`"as" at %s must be one plain name (letters, digits, underscore; at least one letter or underscore), e.g. "p99_latency"; got %q`, path, fmt.Sprint(as))}
}

type Comparison struct {
	Operator, Field string
	Value           interface{}
	Path            string
}

func CheckNumericComparison(c Comparison) *PipelineArgError {
	if _, ok := comparisonOperators[c.Operator]; !ok {
		return nil
	}
	switch v := c.Value.(type) {
	case int, int32, int64, float32, float64:
		return nil
	case string:
		if numericLiteral.MatchString(strings.TrimSpace(v)) {
			return nil
		}
	}
	msg := fmt.Sprintf(`%[1]s at %[2]s compares numbers, so the value must be a number, e.g. {"%[1]s":["attributes['http.status_code']",500]}; got %[3]q`, c.Operator, c.Path, fmt.Sprint(c.Value))
	if c.Field == "Timestamp" {
		msg += "; to limit time, use start_time_iso/end_time_iso instead of a Timestamp filter"
	}
	return &PipelineArgError{c.Path, msg}
}

// CollectStageAliases stops at the closest aggregate because each aggregating
// stage replaces the columns exposed by the engine.
func CollectStageAliases(stages []map[string]interface{}, upto int) map[string]struct{} {
	for i := upto - 1; i >= 0; i-- {
		stage := stages[i]
		if t, _ := stage["type"].(string); t != "aggregate" && t != "window_aggregate" {
			continue
		}
		names := map[string]struct{}{}
		add := func(v interface{}) {
			if s, ok := v.(string); ok && aggregateAliasPattern.MatchString(s) {
				names[s] = struct{}{}
			}
		}
		add(stage["as"])
		aggs, _ := stage["aggregates"].([]interface{})
		for _, a := range aggs {
			if m, ok := a.(map[string]interface{}); ok {
				add(m["as"])
			}
		}
		groupBy, _ := stage["groupby"].(map[string]interface{})
		for _, alias := range groupBy {
			add(alias)
		}
		return names
	}
	return nil
}

// CollectShadowedStageAliases returns output names from aggregate stages older
// than the closest aggregate. Those columns are no longer exposed by the engine.
func CollectShadowedStageAliases(stages []map[string]interface{}, upto int) map[string]struct{} {
	shadowed := map[string]struct{}{}
	foundClosest := false
	for i := upto - 1; i >= 0; i-- {
		stage := stages[i]
		t, _ := stage["type"].(string)
		if t != "aggregate" && t != "window_aggregate" {
			continue
		}
		if !foundClosest {
			foundClosest = true
			continue
		}
		for name := range CollectStageAliases(stages, i+1) {
			shadowed[name] = struct{}{}
		}
	}
	for name := range CollectStageAliases(stages, upto) {
		delete(shadowed, name)
	}
	return shadowed
}

// CollectAggregateOutputAliases returns function outputs from the closest aggregate stage.
func CollectAggregateOutputAliases(stages []map[string]interface{}, upto int) map[string]struct{} {
	for i := upto - 1; i >= 0; i-- {
		stage := stages[i]
		stageType, _ := stage["type"].(string)
		if stageType != "aggregate" && stageType != "window_aggregate" {
			continue
		}
		names := map[string]struct{}{}
		add := func(v interface{}) {
			if s, ok := v.(string); ok && aggregateAliasPattern.MatchString(s) {
				names[s] = struct{}{}
			}
		}
		if stageType == "window_aggregate" {
			add(stage["as"])
		}
		aggregates, _ := stage["aggregates"].([]interface{})
		for _, aggregate := range aggregates {
			if item, ok := aggregate.(map[string]interface{}); ok {
				add(item["as"])
			}
		}
		return names
	}
	return nil
}
