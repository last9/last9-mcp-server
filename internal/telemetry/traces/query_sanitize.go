package traces

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"last9-mcp/internal/otelids"
	"last9-mcp/internal/telemetry"
	"last9-mcp/internal/utils"
)

var traceFilterFieldOperators = map[string]struct{}{
	"$contains":          {},
	"$containsWords":     {},
	"$eq":                {},
	"$gt":                {},
	"$gte":               {},
	"$icontains":         {},
	"$icontainsWords":    {},
	"$ieq":               {},
	"$ineq":              {},
	"$inotcontains":      {},
	"$inotcontainsWords": {},
	"$inotregex":         {},
	"$iregex":            {},
	"$lt":                {},
	"$lte":               {},
	"$neq":               {},
	"$notcontains":       {},
	"$notcontainsWords":  {},
	"$notregex":          {},
	"$regex":             {},
}

var brokenExistenceOperators = []string{"$exists", "$notnull"}

var traceFilterLogicalOperators = map[string]struct{}{
	"$and": {},
	"$or":  {},
	"$not": {},
}

// SanitizeTraceJSONQuery validates a tracejson_query pipeline before forwarding
// to the API. It catches common LLM mistakes and returns descriptive errors so
// the model can self-correct without waiting for a 400 from the upstream API.
// Normalizations are applied in place — callers forward the slice they passed in.
func SanitizeTraceJSONQuery(stages []map[string]interface{}) error {
	aliasesInScope := false
	for i, stage := range stages {
		stageType, _ := stage["type"].(string)
		path := fmt.Sprintf("tracejson_query[%d]", i)

		if stageType == "aggregate" || stageType == "window_aggregate" {
			if err := rewriteStageAggregateAliases(stage, path); err != nil {
				return err
			}
		}
		if err := validateStageKeys(stage, stageType, path); err != nil {
			return err
		}

		if stageType == "filter" || stageType == "where" {
			if query, ok := stage["query"]; ok {
				if err := validateNotNullOperands(query, path+".query"); err != nil {
					return err
				}
				// The backend has no $exists operator (unknown ops compile to
				// `1=1`) and $notnull compiles to `!= null` (matches nothing in
				// ClickHouse). Rewrite both to the working idiom before
				// validation ever sees them. Recurses through $and/$or/$not.
				rewriteBrokenExistenceOperators(query)
				if err := expandTraceInOperators(query, path+".query", true); err != nil {
					return err
				}
				rewriteLegacyDotNotationFields(query)
				if err := validateTraceFilterCondition(query, path+".query"); err != nil {
					return err
				}
				if err := validateFilterFields(query, path+".query"); err != nil {
					return err
				}
				// tracejson requires the top-level filter query to be wrapped in a
				// logical operator. Models (especially weaker ones) frequently emit a
				// bare single condition like {"$eq": [...]}, which the spec rejects.
				// Normalize it to {"$and": [{"$eq": [...]}]} so the forwarded query is
				// always valid regardless of how the model phrased it.
				stage["query"] = wrapTopLevelFilterQuery(query)
			}
		}

		if stageType == "aggregate" {
			if err := validateAggregateStage(stage, path); err != nil {
				return err
			}
		}

		if stageType == "transform" {
			if err := normalizeTransformStage(stage, path); err != nil {
				return err
			}
		}

		if stageType == "select" && !aliasesInScope {
			if err := normalizeSelectLabels(stage, path); err != nil {
				return err
			}
		}
		aliasesInScope = aliasesInScope || stageProducesAliases(stageType)

		if stageType == "select" && i == len(stages)-1 {
			if err := validateFinalSelectBounds(stage, path); err != nil {
				return err
			}
		}

		if parser, _ := stage["parser"].(string); stageType == "parse" && parser == "regexp" {
			if pattern, ok := stage["pattern"].(string); ok {
				if err := utils.CheckPipelineRegex(pattern, path+".pattern"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func rewriteStageAggregateAliases(stage map[string]interface{}, path string) error {
	if function, ok := stage["function"].(map[string]interface{}); ok {
		if err := telemetry.RewriteAggregateAliases(function); err != nil {
			return fmt.Errorf("%s.function: %w", path, err)
		}
	}
	aggregates, _ := stage["aggregates"].([]interface{})
	for i, rawEntry := range aggregates {
		if entry, ok := rawEntry.(map[string]interface{}); ok {
			if function, ok := entry["function"].(map[string]interface{}); ok {
				if err := telemetry.RewriteAggregateAliases(function); err != nil {
					return fmt.Errorf("%s.aggregates[%d].function: %w", path, i, err)
				}
			}
		}
	}
	return nil
}

// SanitizeTraceFilterConditions is SanitizeTraceJSONQuery without the top-level
// $and wrap: each element is already one condition inside a filters array, so
// wrapping would misplace it. It returns a possibly-larger slice: when the
// shared rewriteBrokenExistenceOperators helper folds $notnull/$exists alongside
// a sibling operator into a single {"$and":[...]} element, that $and is split
// back into sibling bare-condition elements, because a filters array is
// AND-implicit and a logical operator at the element level is non-canonical.
func SanitizeTraceFilterConditions(conditions []map[string]interface{}, pathPrefix string) ([]map[string]interface{}, error) {
	sanitized := make([]map[string]interface{}, 0, len(conditions))
	for i, condition := range conditions {
		path := fmt.Sprintf("%s[%d]", pathPrefix, i)
		if err := validateNotNullOperands(condition, path); err != nil {
			return nil, err
		}
		rewriteBrokenExistenceOperators(condition)
		if err := expandTraceInOperators(condition, path, false); err != nil {
			return nil, err
		}
		flat, err := splitFiltersElement(condition, path)
		if err != nil {
			return nil, err
		}
		for _, cond := range flat {
			rewriteLegacyDotNotationFields(cond)
			if err := validateTraceFilterCondition(cond, path); err != nil {
				return nil, err
			}
			if err := validateFilterFields(cond, path); err != nil {
				return nil, err
			}
			sanitized = append(sanitized, cond)
		}
	}
	return sanitized, nil
}

func validateNotNullOperands(value interface{}, path string) error {
	switch typed := value.(type) {
	case []interface{}:
		for i, item := range typed {
			if err := validateNotNullOperands(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		for key, item := range typed {
			if key == "$exists" || key == "$notnull" {
				if args, ok := item.([]interface{}); ok && len(args) > 0 {
					if field, ok := args[0].(string); ok && strings.TrimSpace(field) == "" {
						return fmt.Errorf("invalid filter condition at %s.%s: %s requires a non-empty string field", path, key, key)
					}
				}
			}
			if key == "$notnull" {
				args, ok := item.([]interface{})
				if !ok || len(args) != 1 {
					return fmt.Errorf("invalid filter condition at %s.$notnull: $notnull requires exactly one string field", path)
				}
				if _, ok := args[0].(string); !ok {
					return fmt.Errorf("invalid filter condition at %s.$notnull: $notnull requires exactly one string field", path)
				}
			}
			if err := validateNotNullOperands(item, path+"."+key); err != nil {
				return err
			}
		}
	}
	return nil
}

// splitFiltersElement expands a single filters-array element into one or more
// bare field-operator conditions.
//
// rewriteBrokenExistenceOperators reuses the pipeline-path helper
// rewriteBrokenExistenceOperatorsInMap, which folds $notnull/$exists alongside
// a sibling operator into a single {"$and":[...]} map. That fold is correct
// for the pipeline path (the top-level query is re-wrapped by
// wrapTopLevelFilterQuery), but a deviations filters array is AND-implicit with
// one field operator per element, so a $and at the element level violates the
// sanitizer's own design contract. $and is therefore split into its children —
// semantically identical, since AND is the implicit join between filters
// elements. $or/$not cannot be split without changing semantics and are
// rejected with guidance to emit each condition as a separate filters element.
// Nested $and wrappers are flattened. Children are sorted so the output is
// deterministic (canonical) regardless of map-iteration order.
func splitFiltersElement(condition map[string]interface{}, path string) ([]map[string]interface{}, error) {
	if len(condition) != 1 {
		return []map[string]interface{}{condition}, nil
	}
	for key, item := range condition {
		switch key {
		case "$and":
			children, ok := item.([]interface{})
			if !ok {
				return []map[string]interface{}{condition}, nil
			}
			flat := make([]map[string]interface{}, 0, len(children))
			for j, child := range children {
				childMap, ok := child.(map[string]interface{})
				if !ok {
					return nil, fmt.Errorf(
						"invalid filter condition at %s.$and[%d]: each $and child must be a single field-operator condition object such as {\"$eq\":[field,value]}",
						path, j,
					)
				}
				expanded, err := splitFiltersElement(childMap, fmt.Sprintf("%s.$and[%d]", path, j))
				if err != nil {
					return nil, err
				}
				flat = append(flat, expanded...)
			}
			sort.SliceStable(flat, func(a, b int) bool {
				encA, _ := json.Marshal(flat[a])
				encB, _ := json.Marshal(flat[b])
				return string(encA) < string(encB)
			})
			return flat, nil
		case "$or", "$not":
			return nil, fmt.Errorf(
				"invalid filter condition at %s: the %q logical operator cannot appear inside a filters array — each filters element must be a single bare field-operator condition such as {\"$eq\":[field,value]}; emit each condition as a separate filters element",
				path, key,
			)
		}
		return []map[string]interface{}{condition}, nil
	}
	return []map[string]interface{}{condition}, nil
}

// wrapTopLevelFilterQuery ensures the top-level filter query is wrapped in a
// logical operator, as the tracejson spec requires. A query that is already a
// single logical operator ($and/$or/$not) is returned unchanged; anything else
// — one or more bare field operators — is wrapped in $and, with each condition
// becoming its own element. Keys are sorted so the output is deterministic.
func wrapTopLevelFilterQuery(query interface{}) interface{} {
	queryMap, ok := query.(map[string]interface{})
	if !ok || len(queryMap) == 0 {
		return query
	}

	if len(queryMap) == 1 {
		for key := range queryMap {
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				return queryMap
			}
		}
	}

	keys := make([]string, 0, len(queryMap))
	for key := range queryMap {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	conditions := make([]interface{}, 0, len(keys))
	for _, key := range keys {
		conditions = append(conditions, map[string]interface{}{key: queryMap[key]})
	}
	return map[string]interface{}{"$and": conditions}
}

// rewriteBrokenExistenceOperators walks a filter condition tree and rewrites
// $exists and scalar $notnull leaves in place to {"$neq": [field, ""]}.
// Event $notnull is preserved because event fields are collections.
func rewriteBrokenExistenceOperators(value interface{}) {
	switch typed := value.(type) {
	case []interface{}:
		for _, item := range typed {
			rewriteBrokenExistenceOperators(item)
		}
	case map[string]interface{}:
		rewriteBrokenExistenceOperatorsInMap(typed)
		for key, item := range typed {
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				rewriteBrokenExistenceOperators(item)
			}
		}
	}
}

const maxTraceInFilterValues = 50

// expandTraceInOperators rewrites $in/$nin into $eq/$neq conditions in place.
// allowOr is false for a flat filters array, which cannot hold the $or that a
// multi-value $in expands to.
func expandTraceInOperators(value interface{}, path string, allowOr bool) error {
	switch typed := value.(type) {
	case []interface{}:
		for i, item := range typed {
			if err := expandTraceInOperators(item, fmt.Sprintf("%s[%d]", path, i), allowOr); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		_, hasIn := typed["$in"]
		_, hasNin := typed["$nin"]
		if !hasIn && !hasNin {
			for key, item := range typed {
				if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
					if err := expandTraceInOperators(item, path+"."+key, allowOr); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if len(typed) == 1 {
			// Mutate outside any range over typed: Go may visit a key inserted
			// mid-iteration and re-expand the generated $eq/$and as an $in.
			op := "$in"
			if hasNin {
				op = "$nin"
			}
			expKey, expVal, err := buildTraceInCondition(op, typed[op], path+"."+op, allowOr)
			if err != nil {
				return err
			}
			delete(typed, op)
			typed[expKey] = expVal
			return nil
		}
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		entries := make([]interface{}, 0, len(keys))
		for _, key := range keys {
			if key == "$in" || key == "$nin" {
				expKey, expVal, err := buildTraceInCondition(key, typed[key], path+"."+key, allowOr)
				if err != nil {
					return err
				}
				entries = append(entries, map[string]interface{}{expKey: expVal})
				continue
			}
			child := map[string]interface{}{key: typed[key]}
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				if err := expandTraceInOperators(child[key], path+"."+key, allowOr); err != nil {
					return err
				}
			}
			entries = append(entries, child)
		}
		for k := range typed {
			delete(typed, k)
		}
		typed["$and"] = entries
	}
	return nil
}

func buildTraceInCondition(operator string, raw interface{}, path string, allowOr bool) (string, interface{}, error) {
	inShapeErr := func(detailPath string) error {
		return fmt.Errorf("invalid %s filter at %s: expected [field, [value1, value2, ...]] with 1 to %d scalar values, or write explicit $or/$and with $eq/$neq", operator, detailPath, maxTraceInFilterValues)
	}
	args, ok := raw.([]interface{})
	if !ok || len(args) != 2 {
		return "", nil, inShapeErr(path)
	}
	field, ok := args[0].(string)
	if !ok || strings.TrimSpace(field) == "" {
		return "", nil, inShapeErr(path)
	}
	values, ok := args[1].([]interface{})
	if !ok || len(values) == 0 || len(values) > maxTraceInFilterValues {
		return "", nil, inShapeErr(path)
	}
	if operator == "$in" && len(values) > 1 && !allowOr {
		return "", nil, fmt.Errorf("invalid $in filter at %s: a filters array ANDs its elements, so $in here takes exactly one value; call once per value or use get_traces with tracejson_query for OR matching", path)
	}

	eqOp, combiner := "$eq", "$or"
	if operator == "$nin" {
		eqOp, combiner = "$neq", "$and"
	}
	branches := make([]interface{}, 0, len(values))
	for i, v := range values {
		elemPath := fmt.Sprintf("%s[1][%d]", path, i)
		s, ok := coerceTraceScalarToString(v)
		if !ok {
			return "", nil, inShapeErr(elemPath)
		}
		pair := []interface{}{field, s}
		if len(values) == 1 {
			return eqOp, pair, nil
		}
		branches = append(branches, map[string]interface{}{eqOp: pair})
	}
	return combiner, branches, nil
}

func coerceTraceScalarToString(value interface{}) (string, bool) {
	switch typed := value.(type) {
	case string:
		return typed, true
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10), true
		}
		return strconv.FormatFloat(typed, 'g', -1, 64), true
	case float32:
		f := float64(typed)
		if f == float64(int64(f)) {
			return strconv.FormatInt(int64(f), 10), true
		}
		return strconv.FormatFloat(f, 'g', -1, 32), true
	case int:
		return strconv.Itoa(typed), true
	case int64:
		return strconv.FormatInt(typed, 10), true
	case int32:
		return strconv.FormatInt(int64(typed), 10), true
	case json.Number:
		return typed.String(), true
	case bool:
		return strconv.FormatBool(typed), true
	default:
		return "", false
	}
}

func rewriteBrokenExistenceOperatorsInMap(m map[string]interface{}) {
	for _, op := range brokenExistenceOperators {
		item, ok := m[op]
		if !ok {
			continue
		}
		args, ok := item.([]interface{})
		if !ok || len(args) == 0 {
			continue
		}
		if op == "$notnull" && targetsEventField(item) {
			continue
		}
		delete(m, op)
		existence := map[string]interface{}{"$neq": []interface{}{args[0], ""}}
		if len(m) == 0 {
			m["$neq"] = existence["$neq"]
			continue
		}
		conditions := make([]interface{}, 0, len(m)+1)
		for k, v := range m {
			conditions = append(conditions, map[string]interface{}{k: v})
		}
		conditions = append(conditions, existence)
		for k := range m {
			delete(m, k)
		}
		m["$and"] = conditions
	}
}

func isEventPresence(value interface{}) bool {
	args, ok := value.([]interface{})
	if !ok || len(args) != 1 {
		return false
	}
	return targetsEventField(value)
}

func targetsEventField(value interface{}) bool {
	args, ok := value.([]interface{})
	if !ok || len(args) == 0 {
		return false
	}
	field, ok := args[0].(string)
	return ok && hasWrapping(normalizeTraceFilterField(field), "events['", "']")
}

func validateTraceFilterCondition(value interface{}, path string) error {
	switch typed := value.(type) {
	case []interface{}:
		for i, item := range typed {
			if err := validateTraceFilterCondition(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		for key, item := range typed {
			if key == "$notnull" && targetsEventField(item) {
				if !isEventPresence(item) {
					return fmt.Errorf("invalid filter condition at %s.$notnull: $notnull requires exactly one event field", path)
				}
				continue
			}
			if _, isField := traceFilterFieldOperators[key]; isField {
				continue
			}
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				if err := validateTraceFilterCondition(item, path+"."+key); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf(
				"invalid filter condition key %q at %s: keys must be operators ($eq, $neq, $notnull, $gt, $gte, $lt, $lte, $contains, $notcontains, $icontains, $inotcontains, $icontainsWords, $inotcontainsWords, $regex, $notregex, $iregex, $inotregex, $ieq, $ineq, $containsWords, $notcontainsWords) or logical operators ($and, $or, $not); use the form {%q: [field, value]} — for example {\"$eq\": [\"ServiceName\", \"checkout\"]}. For scalar existence checks use {\"$neq\": [field, \"\"]}; for event fields use {\"$notnull\": [field]}.",
				key,
				path,
				"$eq",
			)
		}
	}
	return nil
}

// validateFilterFields walks the query tree and checks every string field operand
// for common LLM mistakes: flat resource_ prefix, double-quoted attribute syntax,
// and dot-notation field names.
func validateFilterFields(value interface{}, path string) error {
	switch typed := value.(type) {
	case []interface{}:
		for i, item := range typed {
			if err := validateFilterFields(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		for key, item := range typed {
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				if err := validateFilterFields(item, path+"."+key); err != nil {
					return err
				}
				continue
			}
			// Field operators: args are [field, value] — check first element
			if args, ok := item.([]interface{}); ok && len(args) > 0 {
				if pattern, ok := regexPatternArg(key, args); ok {
					if err := utils.CheckPipelineRegex(pattern, fmt.Sprintf("%s.%s[1]", path, key)); err != nil {
						return err
					}
				}
				if fieldStr, ok := args[0].(string); ok {
					if err := validateFieldSyntax(fieldStr, fmt.Sprintf("%s.%s[0]", path, key)); err != nil {
						return err
					}
					if _, isEquality := traceIDEqualityOperators[key]; isEquality && len(args) == 2 {
						if err := normalizeOTelIDArg(fieldStr, args, path+"."+key); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func regexPatternArg(operator string, args []interface{}) (string, bool) {
	if len(args) != 2 || !utils.IsRegexFilterOperator(operator) {
		return "", false
	}
	pattern, ok := args[1].(string)
	return pattern, ok
}

// Exact-match operators only: substring/regex operators legitimately match
// partial IDs, so validating their operands would reject valid queries.
var traceIDEqualityOperators = map[string]struct{}{
	"$eq":   {},
	"$ieq":  {},
	"$ineq": {},
	"$neq":  {},
}

func normalizeOTelIDArg(field string, args []interface{}, path string) error {
	id, ok := args[1].(string)
	if !ok {
		return nil
	}
	// An empty operand is the existence idiom, not an ID: rewriteBrokenExistenceOperators
	// turns $notnull into {"$neq": [field, ""]} before validation runs.
	if id == "" {
		return nil
	}
	switch field {
	case "TraceId":
		normalized, err := otelids.NormalizeTraceID(id)
		if err != nil {
			return fmt.Errorf("%s[1]: %w", path, rejectOTelID("get_traces", err))
		}
		args[1] = normalized
	case "SpanId", "ParentSpanId":
		normalized, err := otelids.NormalizeSpanID(id)
		if err != nil {
			return fmt.Errorf("%s[1]: %w", path, rejectOTelID("get_traces", err))
		}
		args[1] = normalized
	}
	return nil
}

// validateFieldSyntax rejects field references that use incorrect syntax forms.
func validateFieldSyntax(field, path string) error {
	// Double-quoted bracket syntax: attributes["..."], resources["..."], or events["..."]
	if strings.HasPrefix(field, `attributes["`) ||
		strings.HasPrefix(field, `resources["`) ||
		strings.HasPrefix(field, `events["`) {
		corrected := strings.ReplaceAll(field, `"`, "'")
		return fmt.Errorf(
			"invalid field reference %q at %s: tracejson requires single quotes — use %q instead",
			field, path, corrected,
		)
	}

	// Dot-notation: ResourceAttributes.field → resources['field']
	if strings.HasPrefix(field, "ResourceAttributes.") {
		stripped := field[len("ResourceAttributes."):]
		return fmt.Errorf(
			"invalid field reference %q at %s: use resources['%s'] instead of dot notation",
			field, path, stripped,
		)
	}

	// Dot-notation: SpanAttributes.field → attributes['field']
	if strings.HasPrefix(field, "SpanAttributes.") {
		stripped := field[len("SpanAttributes."):]
		return fmt.Errorf(
			"invalid field reference %q at %s: use attributes['%s'] instead of dot notation",
			field, path, stripped,
		)
	}

	// Flat resource_ prefix: resource_department → resources['department']
	if strings.HasPrefix(field, "resource_") {
		if _, isTopLevel := traceTopLevelFields[field]; !isTopLevel {
			stripped := field[len("resource_"):]
			if stripped == "service.name" {
				return fmt.Errorf(
					"invalid field reference %q at %s: use \"ServiceName\" instead",
					field, path,
				)
			}
			return fmt.Errorf(
				"invalid field reference %q at %s: use resources['%s'] instead of the flat resource_ prefix",
				field, path, stripped,
			)
		}
	}

	// Flat event_ prefix: event_exception.type → events['exception.type']
	if strings.HasPrefix(field, "event_") {
		stripped := field[len("event_"):]
		return fmt.Errorf(
			"invalid field reference %q at %s: use events['%s'] instead of the flat event_ prefix",
			field, path, stripped,
		)
	}

	return nil
}

// rewriteLegacyDotNotationFields walks a filter condition tree and rewrites
// legacy dot-notation map attribute references to bracket syntax in place.
func rewriteLegacyDotNotationFields(value interface{}) {
	switch typed := value.(type) {
	case []interface{}:
		for _, item := range typed {
			rewriteLegacyDotNotationFields(item)
		}
	case map[string]interface{}:
		for key, item := range typed {
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				rewriteLegacyDotNotationFields(item)
				continue
			}
			if args, ok := item.([]interface{}); ok && len(args) > 0 {
				if fieldStr, ok := args[0].(string); ok {
					args[0] = normalizeTraceFilterField(fieldStr)
				}
			}
		}
	}
}

// normalizeTraceFilterField converts outer-quoted, ClickHouse-column-prefixed,
// and legacy dot-notation field references to canonical ClickHouse Map bracket
// syntax. Already-correct bracket forms pass through.
func normalizeTraceFilterField(field string) string {
	field = telemetry.UnwrapQuotedFieldRef(field)
	if field == "service.name" {
		return "ServiceName"
	}
	if hasWrapping(field, "SpanAttributes['", "']") {
		return "attributes['" + field[len("SpanAttributes['"):len(field)-2] + "']"
	}
	if hasWrapping(field, "ResourceAttributes['", "']") {
		return "resources['" + field[len("ResourceAttributes['"):len(field)-2] + "']"
	}
	if strings.HasPrefix(field, `attributes['`) ||
		strings.HasPrefix(field, `resources['`) ||
		strings.HasPrefix(field, `events['`) {
		return field
	}
	// Longest prefix first: resource.attributes. before resource.
	for _, p := range []struct {
		prefix string
		to     func(string) string
	}{
		{"resource.attributes.", ResourceAttributeField},
		{"resources.", ResourceAttributeField},
		{"resource.", ResourceAttributeField},
		{"attributes.", SpanAttributeField},
		{"events.", EventAttributeField},
		{"event.", EventAttributeField},
	} {
		if !strings.HasPrefix(field, p.prefix) {
			continue
		}
		// A prefix with nothing after it names no key; rewriting would pick a
		// column from the empty remainder and land on the wrong one.
		key := field[len(p.prefix):]
		if key == "" {
			return field
		}
		return p.to(key)
	}
	return field
}

const (
	traceCategoryUnknownStageType     = "unknown_stage_type"
	traceCategoryUnknownStageKey      = "unknown_stage_key"
	traceCategoryWindowAggregateShape = "window_aggregate_shape"
	traceCategoryInvalidField         = "invalid_field"
)

type tracePipelineError struct {
	category string
	path     string
	msg      string
}

func (e *tracePipelineError) Error() string {
	return fmt.Sprintf("%s (category=%s path=%s)", e.msg, e.category, e.path)
}

func (e *tracePipelineError) Category() string { return e.category }
func (e *tracePipelineError) Path() string     { return e.path }

// traceAllowedStageTypes is the last9/api tracejson stage set, including
// traces-only transform and select. Unknown types fail closed locally.
var traceAllowedStageTypes = map[string]struct{}{
	"filter":           {},
	"where":            {},
	"parse":            {},
	"transform":        {},
	"select":           {},
	"aggregate":        {},
	"window_aggregate": {},
}

var windowAggregateAllowedKeys = map[string]struct{}{
	"type":     {},
	"function": {},
	"as":       {},
	"window":   {},
	"groupby":  {},
}

func validateStageKeys(stage map[string]interface{}, stageType, path string) error {
	if _, bad := stage["aggregations"]; bad {
		return fmt.Errorf(
			"%s (type=%q): invalid key \"aggregations\" — use \"aggregates\" instead. "+
				"Example: {\"type\": \"aggregate\", \"aggregates\": [{\"function\": {\"$count\": []}, \"as\": \"count\"}], \"groupby\": {\"ServiceName\": \"service\"}}",
			path, stageType,
		)
	}
	if _, bad := stage["group_by"]; bad {
		return fmt.Errorf(
			"%s (type=%q): invalid key \"group_by\" — use \"groupby\" instead. "+
				"Example: \"groupby\": {\"ServiceName\": \"service\", \"SpanName\": \"span\"}",
			path, stageType,
		)
	}

	if _, ok := traceAllowedStageTypes[stageType]; !ok {
		return &tracePipelineError{
			category: traceCategoryUnknownStageType,
			path:     path,
			msg:      fmt.Sprintf("unknown trace pipeline stage type %q; allowed: filter, where, parse, transform, select, aggregate, window_aggregate", stageType),
		}
	}

	if stageType == "window_aggregate" {
		if err := validateWindowAggregateStage(stage, path); err != nil {
			return err
		}
	}
	return validateTraceStageKeyAllowlist(stage, stageType, path)
}

func validateWindowAggregateStage(stage map[string]interface{}, path string) error {
	for key := range stage {
		if _, ok := windowAggregateAllowedKeys[key]; ok {
			continue
		}
		if key == "aggregates" || key == "window_minutes" {
			return &tracePipelineError{
				category: traceCategoryWindowAggregateShape,
				path:     path,
				msg:      `window_aggregate accepts only {"type":"window_aggregate","function":{...},"as":"...","window":["N","minutes"]}`,
			}
		}
		return &tracePipelineError{
			category: traceCategoryUnknownStageKey,
			path:     path,
			msg:      fmt.Sprintf("unknown key %q on window_aggregate stage", key),
		}
	}
	if _, ok := stage["function"]; !ok {
		return &tracePipelineError{
			category: traceCategoryWindowAggregateShape,
			path:     path,
			msg:      `window_aggregate requires "function", "as", and "window"`,
		}
	}
	if _, ok := stage["as"]; !ok {
		return &tracePipelineError{
			category: traceCategoryWindowAggregateShape,
			path:     path,
			msg:      `window_aggregate requires "function", "as", and "window"`,
		}
	}
	if _, ok := stage["window"]; !ok {
		return &tracePipelineError{
			category: traceCategoryWindowAggregateShape,
			path:     path,
			msg:      `window_aggregate requires "function", "as", and "window"`,
		}
	}
	if err := sanitizeTraceGroupBy(stage, path); err != nil {
		return err
	}
	if function, ok := stage["function"].(map[string]interface{}); ok {
		if err := validateTraceQuantileFunction(function, path+".function"); err != nil {
			return err
		}
		if err := sanitizeTraceAggregateFunctionFields(function, path+".function"); err != nil {
			return err
		}
	}
	return nil
}

func validateAggregateStage(stage map[string]interface{}, path string) error {
	if err := sanitizeTraceGroupBy(stage, path); err != nil {
		return err
	}

	rawAggregates, ok := stage["aggregates"]
	if !ok {
		return nil
	}

	aggregates, ok := rawAggregates.([]interface{})
	if !ok {
		return nil
	}

	for j, rawEntry := range aggregates {
		entry, ok := rawEntry.(map[string]interface{})
		if !ok {
			continue
		}

		if _, bad := entry["alias"]; bad {
			return fmt.Errorf(
				"%s.aggregates[%d]: invalid key \"alias\" — use \"as\" instead. "+
					"Example: {\"function\": {\"$count\": []}, \"as\": \"count\"}",
				path, j,
			)
		}

		if fn, exists := entry["function"]; exists {
			if _, isString := fn.(string); isString {
				return fmt.Errorf(
					"%s.aggregates[%d]: \"function\" must be an object, not a string. "+
						"Wrong: \"function\": \"count\". "+
						"Correct: \"function\": {\"$count\": []}. "+
						"Other examples: {\"$avg\": [\"Duration\"]}, {\"$sum\": [\"Duration\"]}, {\"$quantile\": [0.95, \"Duration\"]}",
					path, j,
				)
			}
			if function, ok := fn.(map[string]interface{}); ok {
				fnPath := fmt.Sprintf("%s.aggregates[%d].function", path, j)
				if err := validateTraceQuantileFunction(function, fnPath); err != nil {
					return err
				}
				if err := sanitizeTraceAggregateFunctionFields(function, fnPath); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var traceAggregateFieldArgIndexes = map[string][]int{
	"$apdex_score":    {1},
	"$avg":            {0},
	"$max":            {0},
	"$median":         {0},
	"$min":            {0},
	"$quantile":       {1},
	"$quantile_exact": {1},
	"$stddev":         {0},
	"$stddev_pop":     {0},
	"$sum":            {0},
	"$uniq":           {0},
	"$variance":       {0},
	"$variance_pop":   {0},
}

func sanitizeTraceGroupBy(stage map[string]interface{}, path string) error {
	raw, exists := stage["groupby"]
	if !exists || raw == nil {
		return nil
	}
	groupby, ok := raw.(map[string]interface{})
	if !ok {
		return &tracePipelineError{
			category: traceCategoryInvalidField,
			path:     path + ".groupby",
			msg:      fmt.Sprintf("groupby at %s.groupby must be an object like {\"ServiceName\":\"service\"}, not %T", path, raw),
		}
	}

	keys := make([]string, 0, len(groupby))
	for fieldRef := range groupby {
		keys = append(keys, fieldRef)
	}
	sort.Strings(keys)

	sanitized := make(map[string]interface{}, len(groupby))
	originalByNormalized := make(map[string]string, len(groupby))
	for _, fieldRef := range keys {
		normalized := normalizeTraceFilterField(fieldRef)
		if targetsEventField([]interface{}{normalized}) {
			return fmt.Errorf("%s.groupby: event fields cannot be aggregate groupby keys; use get_exceptions for exception counts grouped by type, service, span name, span kind, and environment", path)
		}
		if err := validateFieldSyntax(normalized, path+".groupby."+fieldRef); err != nil {
			return err
		}
		if prev, exists := originalByNormalized[normalized]; exists {
			return &tracePipelineError{
				category: traceCategoryInvalidField,
				path:     path + ".groupby",
				msg:      fmt.Sprintf("groupby collision at %s.groupby: %q and %q both normalize to %q", path, prev, fieldRef, normalized),
			}
		}
		originalByNormalized[normalized] = fieldRef
		sanitized[normalized] = groupby[fieldRef]
	}

	stage["groupby"] = sanitized
	return nil
}

func sanitizeTraceAggregateFunctionFields(function map[string]interface{}, path string) error {
	ops := make([]string, 0, len(function))
	for op := range function {
		ops = append(ops, op)
	}
	sort.Strings(ops)

	for _, op := range ops {
		indexes, ok := traceAggregateFieldArgIndexes[op]
		if !ok {
			continue
		}
		args, ok := function[op].([]interface{})
		if !ok {
			continue
		}
		for _, idx := range indexes {
			if idx >= len(args) {
				continue
			}
			fieldRef, ok := args[idx].(string)
			if !ok {
				continue
			}
			normalized := normalizeTraceFilterField(fieldRef)
			if err := validateFieldSyntax(normalized, fmt.Sprintf("%s.%s[%d]", path, op, idx)); err != nil {
				return err
			}
			args[idx] = normalized
		}
	}
	return nil
}

func validateTraceQuantileFunction(function map[string]interface{}, path string) error {
	for _, name := range []string{"$quantile", "$quantile_exact"} {
		if err := telemetry.ValidateQuantileArgs(function, name, path); err != nil {
			return &tracePipelineError{
				category: traceCategoryInvalidField,
				path:     err.Path,
				msg:      err.Error(),
			}
		}
	}
	return nil
}
