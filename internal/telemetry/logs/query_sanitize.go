package logs

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"last9-mcp/internal/otelids"
	"last9-mcp/internal/telemetry"
	"last9-mcp/internal/utils"
)

var (
	logAttributeFieldRefPattern    = regexp.MustCompile(`^attributes\['[^'\[\]\\]+'\]$`)
	logResourceFieldRefPattern     = regexp.MustCompile(`^resources\['[^'\[\]\\]+'\]$`)
	logRawAttributeFieldRefPattern = regexp.MustCompile(`^LogAttributes\['([^'\[\]\\]+)'\]$`)
	logRawResourceFieldRefPattern  = regexp.MustCompile(`^ResourceAttributes\['([^'\[\]\\]+)'\]$`)
	logKubernetesAliasPattern      = regexp.MustCompile(`^k8s(?:\.[A-Za-z0-9_/-]+)+$`)
	logSimpleFieldRefPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

var logFilterFieldOperators = map[string]int{
	"$contains":          0,
	"$containsWords":     0,
	"$eq":                0,
	"$gt":                0,
	"$gte":               0,
	"$icontains":         0,
	"$icontainsWords":    0,
	"$ieq":               0,
	"$ineq":              0,
	"$inotcontains":      0,
	"$inotcontainsWords": 0,
	"$inotregex":         0,
	"$iregex":            0,
	"$lt":                0,
	"$lte":               0,
	"$neq":               0,
	"$notcontains":       0,
	"$notcontainsWords":  0,
	"$notnull":           0,
	"$notregex":          0,
	"$regex":             0,
}

var logFilterLogicalOperators = map[string]struct{}{
	"$and": {},
	"$or":  {},
	"$not": {},
}

type logStageAliases struct {
	all              map[string]struct{}
	aggregateOutputs map[string]struct{}
}

type logFieldOperator struct {
	name          string
	fieldArgIndex int
	path          string
}

var logAggregateFieldArgIndexes = map[string][]int{
	"$avg":      {0},
	"$max":      {0},
	"$min":      {0},
	"$quantile": {1},
	"$sum":      {0},
	"$uniq":     {0},
}

const maxInFilterValues = 50

func sanitizeLogJSONQuery(stages []map[string]interface{}) ([]map[string]interface{}, error) {
	return sanitizeLogJSONQueryPrefixed(stages, "logjson_query")
}

func sanitizeLogJSONQueryPrefixed(stages []map[string]interface{}, pathPrefix string) ([]map[string]interface{}, error) {
	if pathPrefix == "" {
		pathPrefix = "logjson_query"
	}
	sanitized := make([]map[string]interface{}, 0, len(stages))

	for stageIndex, stage := range stages {
		sanitizedStage := make(map[string]interface{}, len(stage))
		stagePath := fmt.Sprintf("%s[%d]", pathPrefix, stageIndex)
		aliases := logStageAliases{
			all:              telemetry.CollectStageAliases(stages, stageIndex),
			aggregateOutputs: telemetry.CollectAggregateOutputAliases(stages, stageIndex),
		}

		for key, value := range stage {
			var (
				sanitizedValue interface{}
				err            error
			)

			switch key {
			case "query":
				sanitizedValue, err = sanitizeLogCondition(value, stagePath+".query", aliases)
			case "aggregates":
				sanitizedValue, err = sanitizeLogAggregates(value, stagePath+".aggregates", aliases.all)
			case "function":
				sanitizedValue, err = sanitizeLogFunction(value, stagePath+".function", aliases.all)
			case "groupby":
				sanitizedValue, err = sanitizeLogGroupBy(value, stagePath+".groupby", aliases.all)
			default:
				sanitizedValue = value
			}
			if err != nil {
				return nil, err
			}

			sanitizedStage[key] = sanitizedValue
		}

		// Default missing or blank parse "field" to "Body" on the rebuilt copy so
		// the API always receives a value without mutating the caller's original map.
		if stageType, _ := sanitizedStage["type"].(string); stageType == "parse" {
			if field, _ := sanitizedStage["field"].(string); strings.TrimSpace(field) == "" {
				sanitizedStage["field"] = "Body"
			}
			if parser, _ := sanitizedStage["parser"].(string); parser == "regexp" {
				labels, _ := sanitizedStage["labels"].(map[string]interface{})
				pattern, _ := sanitizedStage["pattern"].(string)
				if isRedundantRegexpLabels(labels, pattern) {
					delete(sanitizedStage, "labels")
				}
			}
		}

		sanitized = append(sanitized, sanitizedStage)
	}

	return sanitized, nil
}

func sanitizeLogCondition(value interface{}, path string, aliases logStageAliases) (interface{}, error) {
	switch typed := value.(type) {
	case []interface{}:
		sanitized := make([]interface{}, len(typed))
		for index, item := range typed {
			next, err := sanitizeLogCondition(item, fmt.Sprintf("%s[%d]", path, index), aliases)
			if err != nil {
				return nil, err
			}
			sanitized[index] = next
		}
		return sanitized, nil
	case map[string]interface{}:
		normalized, err := telemetry.ValidateAndNormalizeFilterMap(typed, false)
		if err != nil {
			return nil, newLogValidationError(LogValidationInvalidField, path, err.Error())
		}
		if hasInOrNinKey(normalized) && len(normalized) > 1 {
			return expandSiblingLogInCondition(normalized, path, aliases)
		}
		sanitized := make(map[string]interface{}, len(normalized))
		for key, item := range normalized {
			if key == "$in" || key == "$nin" {
				expandedKey, expandedVal, err := expandLogInCondition(key, item, path+"."+key, aliases)
				if err != nil {
					return nil, err
				}
				sanitized[expandedKey] = expandedVal
				continue
			}
			fieldArgIndex, isFieldOperator := logFilterFieldOperators[key]
			if isFieldOperator {
				next, err := sanitizeLogFieldOperatorArgs(item, logFieldOperator{
					name:          key,
					fieldArgIndex: fieldArgIndex,
					path:          path + "." + key,
				}, aliases)
				if err != nil {
					return nil, err
				}
				sanitized[key] = next
				continue
			}

			if _, isLogicalOperator := logFilterLogicalOperators[key]; !isLogicalOperator {
				return nil, newLogValidationError(
					LogValidationInvalidField,
					path,
					fmt.Sprintf(
						"invalid filter condition key %q at %s: keys must be operators ($eq, $neq, $ieq, $ineq, $gt, $gte, $lt, $lte, $contains, $notcontains, $icontains, $inotcontains, $containsWords, $notcontainsWords, $icontainsWords, $inotcontainsWords, $regex, $notregex, $iregex, $inotregex, $notnull) or logical operators ($and, $or, $not); use the form {\"$eq\": [field, value]} — for example {\"$eq\": [\"ServiceName\", \"checkout\"]} — and call get_log_attributes if you need the exact field name",
						key,
						path,
					),
				)
			}

			if key == "$and" || key == "$or" {
				arr, ok := item.([]interface{})
				if !ok || len(arr) == 0 {
					return nil, newLogValidationError(
						LogValidationInvalidField,
						path+"."+key,
						fmt.Sprintf(
							"empty %s condition at %s: %s must be a non-empty array of filter conditions — remove the empty %s or add at least one condition like {\"$eq\": [\"ServiceName\", \"checkout\"]}",
							key, path+"."+key, key, key,
						),
					)
				}
			}

			// Normalize map-form {"$not": {…}} to the documented single-element
			// array form {"$not": [condition]} (logjson.md) so downstream
			// inspectors see one canonical shape.
			if key == "$not" {
				switch notVal := item.(type) {
				case map[string]interface{}:
					if len(notVal) == 0 {
						return nil, newLogValidationError(
							LogValidationInvalidField,
							path+"."+key,
							fmt.Sprintf("empty $not condition at %s: $not must contain a non-empty filter condition", path+"."+key),
						)
					}
					item = []interface{}{notVal}
				case []interface{}:
					if len(notVal) == 0 {
						return nil, newLogValidationError(
							LogValidationInvalidField,
							path+"."+key,
							fmt.Sprintf("empty $not condition at %s: $not must be a non-empty array of filter conditions", path+"."+key),
						)
					}
				default:
					return nil, newLogValidationError(
						LogValidationInvalidField,
						path+"."+key,
						fmt.Sprintf("invalid $not condition at %s: expected a condition object or non-empty array, got %T", path+"."+key, item),
					)
				}
			}
			next, err := sanitizeLogCondition(item, path+"."+key, aliases)
			if err != nil {
				return nil, err
			}
			sanitized[key] = next
		}
		return sanitized, nil
	default:
		return value, nil
	}
}

func hasInOrNinKey(m map[string]interface{}) bool {
	_, hasIn := m["$in"]
	_, hasNin := m["$nin"]
	return hasIn || hasNin
}

func expandSiblingLogInCondition(typed map[string]interface{}, path string, aliases logStageAliases) (map[string]interface{}, error) {
	keys := make([]string, 0, len(typed))
	for k := range typed {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	entries := make([]interface{}, 0, len(keys))
	for _, key := range keys {
		if key == "$in" || key == "$nin" {
			expandedKey, expandedVal, err := expandLogInCondition(key, typed[key], path+"."+key, aliases)
			if err != nil {
				return nil, err
			}
			entries = append(entries, map[string]interface{}{expandedKey: expandedVal})
			continue
		}
		sanitizedChild, err := sanitizeLogCondition(map[string]interface{}{key: typed[key]}, path, aliases)
		if err != nil {
			return nil, err
		}
		entries = append(entries, sanitizedChild)
	}
	return map[string]interface{}{"$and": entries}, nil
}

func expandLogInCondition(operator string, raw interface{}, path string, aliases logStageAliases) (string, interface{}, error) {
	inShapeErr := func(detailPath string) error {
		return newLogValidationError(
			LogValidationInvalidField,
			detailPath,
			fmt.Sprintf("invalid %s filter at %s: expected [field, [value1, value2, ...]] with 1 to %d scalar values, or write explicit $or/$and with $eq/$neq", operator, detailPath, maxInFilterValues),
		)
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
	if !ok || len(values) == 0 || len(values) > maxInFilterValues {
		return "", nil, inShapeErr(path)
	}

	eqOp, combiner := "$eq", "$or"
	if operator == "$nin" {
		eqOp, combiner = "$neq", "$and"
	}
	branches := make([]interface{}, 0, len(values))
	for i, v := range values {
		elemPath := fmt.Sprintf("%s[1][%d]", path, i)
		switch v.(type) {
		case nil, map[string]interface{}, []interface{}:
			return "", nil, inShapeErr(elemPath)
		}
		sanitizedArgs, err := sanitizeLogFieldOperatorArgs([]interface{}{field, v}, logFieldOperator{
			name:          eqOp,
			fieldArgIndex: 0,
			path:          elemPath,
		}, aliases)
		if err != nil {
			return "", nil, err
		}
		if len(values) == 1 {
			return eqOp, sanitizedArgs, nil
		}
		branches = append(branches, map[string]interface{}{eqOp: sanitizedArgs})
	}
	return combiner, branches, nil
}

func sanitizeLogFieldOperatorArgs(value interface{}, operator logFieldOperator, aliases logStageAliases) (interface{}, error) {
	args, ok := value.([]interface{})
	if !ok {
		return nil, newLogValidationError(
			LogValidationInvalidField,
			operator.path,
			fmt.Sprintf(
				"invalid arguments for field operator at %s: expected an array like [field, value], got %T — use the form {\"$eq\": [\"ServiceName\", \"checkout\"]}",
				operator.path,
				value,
			),
		)
	}

	sanitized := append([]interface{}(nil), args...)
	if operator.fieldArgIndex >= len(sanitized) {
		return sanitized, nil
	}

	fieldRef, ok := sanitized[operator.fieldArgIndex].(string)
	if !ok {
		return sanitized, nil
	}
	fieldPath := fmt.Sprintf("%s[%d]", operator.path, operator.fieldArgIndex)
	next, err := sanitizeStageFieldRef(fieldRef, fieldPath, aliases.all)
	if err != nil {
		return nil, err
	}
	if operator.name == "$notnull" {
		if _, ok := aliases.aggregateOutputs[next]; ok {
			return nil, newLogValidationError(
				LogValidationInvalidField,
				fieldPath,
				fmt.Sprintf("aggregate output %q is never null at %s; remove the redundant $notnull filter", next, fieldPath),
			)
		}
	}
	sanitized[operator.fieldArgIndex] = next

	// last9/api logjson requires comparison values as strings. JSON numbers/bools
	// from model tool calls (e.g. 500 instead of "500") produce opaque
	// "invalid JSON pipeline" 400s — coerce in place.
	valueIndex := operator.fieldArgIndex + 1
	if valueIndex < len(sanitized) {
		coerced, err := coerceLogFilterValueToString(sanitized[valueIndex], fmt.Sprintf("%s[%d]", operator.path, valueIndex))
		if err != nil {
			return nil, err
		}
		normalized, err := normalizeLogOTelID(operator.name, next, coerced, fmt.Sprintf("%s[%d]", operator.path, valueIndex))
		if err != nil {
			return nil, err
		}
		if err := checkLogRegexArg(operator.name, normalized, fmt.Sprintf("%s[%d]", operator.path, valueIndex)); err != nil {
			return nil, err
		}
		if e := telemetry.CheckNumericComparison(telemetry.Comparison{Operator: operator.name, Field: next, Value: normalized, Path: fmt.Sprintf("%s[%d]", operator.path, valueIndex)}); e != nil {
			return nil, newLogValidationError(LogValidationInvalidField, e.Path, e.Message)
		}
		sanitized[valueIndex] = normalized
	}
	return sanitized, nil
}

func checkLogRegexArg(operator string, value interface{}, path string) error {
	pattern, ok := value.(string)
	if !ok || !utils.IsRegexFilterOperator(operator) {
		return nil
	}
	if err := utils.CheckPipelineRegex(pattern, path); err != nil {
		return newLogValidationError(LogValidationInvalidField, path, err.Error())
	}
	return nil
}

// Unvalidated, a malformed ID on these fields returns an empty result set with
// no error, which reads to the model as "no logs for this trace".
var logIDEqualityOperators = map[string]struct{}{
	"$eq":   {},
	"$ieq":  {},
	"$ineq": {},
	"$neq":  {},
}

func normalizeLogOTelID(operator, fieldRef, value, path string) (string, error) {
	if _, isEquality := logIDEqualityOperators[operator]; !isEquality {
		return value, nil
	}
	// An empty operand is the existence idiom {"$neq": [field, ""]}, not an ID.
	if value == "" {
		return value, nil
	}

	var (
		normalized string
		err        error
	)
	switch fieldRef {
	case "TraceId":
		normalized, err = otelids.NormalizeTraceID(value)
	default:
		return value, nil
	}
	if err != nil {
		message := err.Error()
		var idErr *otelids.Error
		if errors.As(err, &idErr) {
			slog.Warn("tool input rejected", "tool", "logs", "category", idErr.Category)
			if idErr.Category == otelids.CategorySpanIDAsTraceID {
				message += `; logs keep span IDs in an attribute: {"$eq":["attributes['span_id']","<span id>"]}`
			}
		}
		return "", newLogValidationError(LogValidationInvalidField, path, message)
	}
	return normalized, nil
}

func coerceLogFilterValueToString(value interface{}, path string) (string, error) {
	switch typed := value.(type) {
	case string:
		return typed, nil
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10), nil
		}
		return strconv.FormatFloat(typed, 'g', -1, 64), nil
	case float32:
		f := float64(typed)
		if f == float64(int64(f)) {
			return strconv.FormatInt(int64(f), 10), nil
		}
		return strconv.FormatFloat(f, 'g', -1, 32), nil
	case int:
		return strconv.Itoa(typed), nil
	case int64:
		return strconv.FormatInt(typed, 10), nil
	case int32:
		return strconv.FormatInt(int64(typed), 10), nil
	case json.Number:
		return typed.String(), nil
	case bool:
		return strconv.FormatBool(typed), nil
	case nil:
		return "", nil
	default:
		return "", newLogValidationError(
			LogValidationInvalidField,
			path,
			fmt.Sprintf(
				"invalid filter value at %s: expected a string (got %T %#v) — use {\"$eq\":[\"attributes['status_code']\",\"500\"]} with a string value",
				path, value, value,
			),
		)
	}
}

func sanitizeLogAggregates(value interface{}, path string, aliases map[string]struct{}) (interface{}, error) {
	aggregates, ok := value.([]interface{})
	if !ok {
		return value, nil
	}

	sanitized := make([]interface{}, len(aggregates))
	for index, aggregate := range aggregates {
		aggregateMap, ok := aggregate.(map[string]interface{})
		if !ok {
			sanitized[index] = aggregate
			continue
		}

		sanitizedAggregate := make(map[string]interface{}, len(aggregateMap))
		for key, item := range aggregateMap {
			if key == "function" {
				next, err := sanitizeLogFunction(item, fmt.Sprintf("%s[%d].function", path, index), aliases)
				if err != nil {
					return nil, err
				}
				sanitizedAggregate[key] = next
				continue
			}
			sanitizedAggregate[key] = item
		}
		sanitized[index] = sanitizedAggregate
	}

	return sanitized, nil
}

func sanitizeLogFunction(value interface{}, path string, aliases map[string]struct{}) (interface{}, error) {
	functionMap, ok := value.(map[string]interface{})
	if !ok {
		return value, nil
	}
	if err := telemetry.ValidateAggregateAliases(functionMap); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	sanitized := make(map[string]interface{}, len(functionMap))
	for operator, rawArgs := range functionMap {
		args, ok := rawArgs.([]interface{})
		if !ok {
			sanitized[operator] = rawArgs
			continue
		}

		operator = telemetry.CanonicalAggregateOperator(operator, args)
		_, hasResult := aliases["__result__"]
		sanitizedArgs := telemetry.DefaultResultOperand(operator, append([]interface{}(nil), args...), hasResult)
		if field, i, ok := telemetry.AggregateFieldArg(operator, sanitizedArgs); ok {
			next, err := sanitizeStageFieldRef(field, fmt.Sprintf("%s.%s[%d]", path, operator, i), aliases)
			if err != nil {
				return nil, err
			}
			sanitizedArgs[i] = next
		}

		sanitized[operator] = sanitizedArgs
	}

	return sanitized, nil
}

func sanitizeLogGroupBy(value interface{}, path string, aliases map[string]struct{}) (interface{}, error) {
	groupBy, ok := value.(map[string]interface{})
	if !ok {
		return value, nil
	}

	sanitized := make(map[string]interface{}, len(groupBy))
	originalBySanitized := make(map[string]string, len(groupBy))
	for fieldRef, alias := range groupBy {
		next, err := sanitizeStageFieldRef(fieldRef, path+"."+fieldRef, aliases)
		if err != nil {
			return nil, err
		}

		if previous, exists := originalBySanitized[next]; exists {
			return nil, newLogValidationError(
				LogValidationInvalidField,
				path,
				fmt.Sprintf(
					"groupby collision at %s: %q and %q both normalize to %q",
					path,
					previous,
					fieldRef,
					next,
				),
			)
		}

		originalBySanitized[next] = fieldRef
		sanitized[next] = alias
	}

	return sanitized, nil
}

func sanitizeLogFieldRef(fieldRef, path string) (string, error) {
	trimmed := telemetry.UnwrapQuotedFieldRef(fieldRef)
	if trimmed == "" {
		return fieldRef, nil
	}

	if m := logRawAttributeFieldRefPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		return fmt.Sprintf("attributes['%s']", m[1]), nil
	}
	if m := logRawResourceFieldRefPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		return fmt.Sprintf("resources['%s']", m[1]), nil
	}

	switch {
	case trimmed == "service.name":
		return "ServiceName", nil
	case strings.HasPrefix(trimmed, `attributes["`) || strings.HasPrefix(trimmed, `resources["`):
		corrected := strings.ReplaceAll(trimmed, `"`, "'")
		return "", newLogValidationError(
			LogValidationInvalidField,
			path,
			fmt.Sprintf(
				"invalid log field reference %q at %s: use single quotes — %q; call get_log_attributes if you need the exact field name",
				trimmed, path, corrected,
			),
		)
	case logKubernetesAliasPattern.MatchString(trimmed):
		return fmt.Sprintf("resources['%s']", trimmed), nil
	case isCanonicalLogFieldRef(trimmed):
		return trimmed, nil
	case isTraceOnlyLogField(trimmed):
		return "", newLogValidationError(
			LogValidationWrongDomainField,
			path,
			fmt.Sprintf(
				"invalid log field reference %q at %s: %q is a trace-only field and is not valid in logs — use ServiceName, SeverityText, Body, attributes['…'] (span IDs: attributes['span_id']), or resources['…']; call get_log_attributes if you need the exact field name",
				trimmed, path, trimmed,
			),
		)
	case strings.HasPrefix(trimmed, "resource_"):
		stripped := trimmed[len("resource_"):]
		return "", newLogValidationError(
			LogValidationInvalidField,
			path,
			fmt.Sprintf(
				"invalid log field reference %q at %s: use resources['%s'] instead of the flat resource_ prefix; call get_log_attributes if you need the exact field name",
				trimmed, path, stripped,
			),
		)
	case logSimpleFieldRefPattern.MatchString(trimmed):
		// Bare single-token names (e.g. community_member_id) look plausible but
		// are invalid unless they are a known top-level log field. Fail closed with
		// the attributes['…'] form so models can self-correct (ENG-1410).
		return "", newLogValidationError(
			LogValidationInvalidField,
			path,
			fmt.Sprintf(
				"invalid log field reference %q at %s: never emit bare field names (dotted or single-token) — use attributes['%s'] or resources['%s']; only %s may be bare; call get_log_attributes if you need the exact field name",
				trimmed, path, trimmed, trimmed, strings.Join(canonicalLogFields, ", "),
			),
		)
	default:
		return "", newLogValidationError(
			LogValidationInvalidField,
			path,
			fmt.Sprintf(
				"invalid log field reference %q at %s: use ServiceName, attributes['field'], or resources['field']; call get_log_attributes if you need the exact field name",
				trimmed,
				path,
			),
		)
	}
}

// canonicalLogFields are the top-level log columns referenced bare; every
// other field must be wrapped in attributes['…'] or resources['…'].
var canonicalLogFields = []string{
	"ServiceName", "Body", "SeverityText", "Timestamp", "TraceId",
}

func isCanonicalLogFieldRef(fieldRef string) bool {
	return slices.Contains(canonicalLogFields, fieldRef) ||
		logAttributeFieldRefPattern.MatchString(fieldRef) ||
		logResourceFieldRefPattern.MatchString(fieldRef)
}

func isTraceOnlyLogField(fieldRef string) bool {
	_, ok := traceOnlyLogFields[fieldRef]
	return ok
}

// sanitizeStageFieldRef accepts output names from the closest aggregate.
// Trace-only names are rejected before this helper runs.
func sanitizeStageFieldRef(fieldRef, path string, aliases map[string]struct{}) (string, error) {
	trimmed := strings.TrimSpace(fieldRef)
	if _, ok := aliases[trimmed]; ok || telemetry.IsMapFieldRef(trimmed) {
		return trimmed, nil
	}
	return sanitizeLogFieldRef(trimmed, path)
}
