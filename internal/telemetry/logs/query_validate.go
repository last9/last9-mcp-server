package logs

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"last9-mcp/internal/telemetry"
	"last9-mcp/internal/utils"
)

// namedCapturePattern extracts (?P<name>…) groups from a regexp parse pattern.
var namedCapturePattern = regexp.MustCompile(`\(\?P<([^>]+)>`)

// validNamedCaptureName is the Go regexp named-group alphabet (no `$`, hyphens, etc.).
var validNamedCaptureName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var positionalRegexpLabel = regexp.MustCompile(`^\$[1-9][0-9]*$`)

var quotedJSONParseKey = regexp.MustCompile("^`[A-Za-z0-9_@][A-Za-z0-9_.@/-]*`$")

// Validation error categories for fail-closed log pipeline checks.
// Stable strings — safe for metrics labels; never include customer payloads.
const (
	LogValidationUnknownStageType = "unknown_stage_type"
	LogValidationUnknownStageKey  = "unknown_stage_key"
	LogValidationMissingRequired  = "missing_required"
	LogValidationInvalidField     = "invalid_field"
	LogValidationWrongDomainField = "wrong_domain_field"
)

// LogPipelineValidationError is a fail-closed validation failure with a stable
// category + JSON path for metrics and model self-correction.
type LogPipelineValidationError struct {
	Category string
	Path     string
	Message  string
}

func (e *LogPipelineValidationError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func newLogValidationError(category, path, message string) error {
	return &LogPipelineValidationError{
		Category: category,
		Path:     path,
		Message:  message,
	}
}

// traceOnlyLogFields are span fields the logs API cannot filter on (zero rows,
// or HTTP 400 for SpanId; span IDs are attributes['span_id']). TraceId is not
// one: it is the log↔trace correlation column.
var traceOnlyLogFields = map[string]struct{}{
	"SpanKind":     {},
	"StatusCode":   {},
	"Duration":     {},
	"SpanName":     {},
	"SpanId":       {},
	"ParentSpanId": {},
}

// validParserValues are the accepted values for the parse stage "parser" key.
var validParserValues = map[string]struct{}{
	"json":   {},
	"logfmt": {},
	"regexp": {},
}

// allowedStageKeys lists the permitted top-level keys for each stage type.
// Any key not in the set is rejected so wrong-name mistakes are caught
// (e.g. window_minutes on window_aggregate, or format on parse).
var allowedStageKeys = map[string]map[string]struct{}{
	"filter": {
		"type":  {},
		"query": {},
	},
	"parse": {
		"type":    {},
		"parser":  {},
		"field":   {},
		"pattern": {},
		"labels":  {},
	},
	"aggregate": {
		"type":       {},
		"aggregates": {},
		"groupby":    {},
	},
	"window_aggregate": {
		"type":     {},
		"function": {},
		"as":       {},
		"window":   {},
		"groupby":  {},
	},
}

// prepareLogJSONQuery validates then sanitizes a logjson pipeline, then
// normalizes bare top-level filter queries into $and (traces parity).
// It is the single entry point for both get_logs and
// get_log_attributes_for_pipeline before any HTTP call is made.
// pathPrefix is used in error messages — "logjson_query" for get_logs,
// "pipeline" for get_log_attributes_for_pipeline — including sanitize failures.
func prepareLogJSONQuery(stages []map[string]interface{}, pathPrefix string) ([]map[string]interface{}, error) {
	if pathPrefix == "" {
		pathPrefix = "logjson_query"
	}

	// Validate structure first, then sanitize field refs (which also defaults
	// missing parse "field" to "Body" on rebuilt copies), then $and-wrap. The
	// ordered semantic pass intentionally runs last so aliases are canonical.
	if err := validateLogJSONQuery(stages, pathPrefix); err != nil {
		return nil, err
	}

	sanitized, err := sanitizeLogJSONQueryPrefixed(stages, pathPrefix)
	if err != nil {
		return nil, err
	}

	for _, stage := range sanitized {
		if stageType, _ := stage["type"].(string); stageType == "filter" {
			if query, ok := stage["query"]; ok {
				stage["query"] = wrapTopLevelLogFilterQuery(query)
			}
		}
	}
	if err := validateAggregateNumericDataflow(sanitized, pathPrefix); err != nil {
		return nil, err
	}

	return sanitized, nil
}

// wrapTopLevelLogFilterQuery ensures the top-level filter query is wrapped in a
// logical operator. Already-$and/$or/$not queries pass through; bare field
// operators are wrapped in $and (deterministic key order).
func wrapTopLevelLogFilterQuery(query interface{}) interface{} {
	queryMap, ok := query.(map[string]interface{})
	if !ok || len(queryMap) == 0 {
		return query
	}

	if len(queryMap) == 1 {
		for key := range queryMap {
			if _, isLogical := logFilterLogicalOperators[key]; isLogical {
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

// validateLogJSONQuery performs structural validation before the HTTP fan-out.
// Stage ordering (filter → parse → aggregate/window_aggregate) is documented in
// the whale description and logjson reference but is not enforced here (MVP).
func validateLogJSONQuery(stages []map[string]interface{}, pathPrefix string) error {
	hasResult := false
	for i, stage := range stages {
		stagePath := fmt.Sprintf("%s[%d]", pathPrefix, i)

		stageType, _ := stage["type"].(string)
		if stageType == "" {
			return newLogValidationError(
				LogValidationMissingRequired,
				stagePath,
				fmt.Sprintf("missing or non-string \"type\" at %s — each stage must set type to filter|parse|aggregate|window_aggregate", stagePath),
			)
		}

		allowed, ok := allowedStageKeys[stageType]
		if !ok {
			return newLogValidationError(
				LogValidationUnknownStageType,
				stagePath,
				fmt.Sprintf("unknown stage type %q at %s — valid types are filter, parse, aggregate, window_aggregate", stageType, stagePath),
			)
		}

		// Reject any key not in the allowlist for this stage type.
		for key := range stage {
			if _, ok := allowed[key]; !ok {
				msg := fmt.Sprintf(
					"unknown key %q on %s stage at %s — allowed keys: %s",
					key, stageType, stagePath, stageKeyList(allowed),
				)
				if stageType == "window_aggregate" {
					msg += `; common mistake: window_aggregate uses "function"+"as"+"window" not "aggregates" or "window_minutes"`
				}
				if stageType == "parse" && key == "format" {
					msg += `; use "parser": "json"|"logfmt"|"regexp" (never "format")`
				}
				if stageType == "filter" && key == "conditions" {
					msg += `; use "query" not "conditions"`
				}
				if stageType == "aggregate" && key == "aggs" {
					msg += `; use "aggregates" (plural), not "aggs" or "aggregations"`
				}
				return newLogValidationError(LogValidationUnknownStageKey, stagePath+"."+key, msg)
			}
		}

		switch stageType {
		case "parse":
			if err := validateParseStage(stage, stagePath); err != nil {
				return err
			}
		case "window_aggregate":
			if err := validateWindowAggregateStage(stage, stagePath, hasResult); err != nil {
				return err
			}
			if err := validateGroupByForTraceFields(stage, stagePath); err != nil {
				return err
			}
			hasResult = logStageEmitsResult(stage, stageType)
		case "aggregate":
			if err := validateAggregateStage(stage, stagePath, hasResult); err != nil {
				return err
			}
			hasResult = logStageEmitsResult(stage, stageType)
		case "filter":
			if err := validateFilterStage(stage, stagePath); err != nil {
				return err
			}
		}
	}
	return nil
}

func logStageEmitsResult(stage map[string]interface{}, stageType string) bool {
	if stageType == "window_aggregate" {
		if stage["as"] == "__result__" {
			return true
		}
		groupBy, _ := stage["groupby"].(map[string]interface{})
		for _, alias := range groupBy {
			if alias == "__result__" {
				return true
			}
		}
		return false
	}
	if stageType != "aggregate" {
		return false
	}
	aggregates, _ := stage["aggregates"].([]interface{})
	for _, raw := range aggregates {
		entry, _ := raw.(map[string]interface{})
		if entry["as"] == "__result__" {
			return true
		}
	}
	groupBy, _ := stage["groupby"].(map[string]interface{})
	for _, alias := range groupBy {
		if alias == "__result__" {
			return true
		}
	}
	return false
}

// String-backed fields become numeric-safe only after a canonical regex that
// follows the last parse able to produce them. A groupby alias, __result__
// included, takes its source's type, never that of a same-named built-in.
func validateAggregateNumericDataflow(stages []map[string]interface{}, pathPrefix string) error {
	numericSafeFields := make(map[string]struct{})
	groupedAliases := make(map[string]struct{})
	stringBackedAliases := make(map[string]struct{})
	builtInStringAliases := make(map[string]struct{})
	aggregateOutputs := make(map[string]struct{})

	for stageIndex, stage := range stages {
		stagePath := fmt.Sprintf("%s[%d]", pathPrefix, stageIndex)
		stageType, _ := stage["type"].(string)

		switch stageType {
		case "filter":
			fields := make(map[string]struct{})
			collectMandatoryCanonicalNumericRegexFields(stage["query"], fields)
			for field := range fields {
				numericSafeFields[field] = struct{}{}
			}
			continue
		case "parse":
			invalidateParsedNumericFields(stage, numericSafeFields)
			continue
		}

		checkFunction := func(function map[string]interface{}, functionPath string) error {
			for name, raw := range function {
				baseName := strings.TrimSuffix(name, "_over_time")
				if baseName == "$count" || baseName == "$rate" || baseName == "$uniq" {
					continue
				}
				rawArgs, _ := raw.([]interface{})
				field, fieldIndex, ok := telemetry.AggregateFieldArg(name, rawArgs)
				if !ok {
					continue
				}
				fieldPath := fmt.Sprintf("%s.%s[%d]", functionPath, name, fieldIndex)
				if _, isOutput := aggregateOutputs[field]; isOutput {
					continue
				}
				if wrapped := wrappedLogFieldName(field); wrapped != "" {
					if _, isOutput := aggregateOutputs[wrapped]; isOutput {
						return newLogValidationError(LogValidationInvalidField, fieldPath, fmt.Sprintf("aggregate output %q must be referenced as %q, not %q", wrapped, wrapped, field))
					}
				}
				_, isStringBackedAlias := stringBackedAliases[field]
				_, isBuiltInStringAlias := builtInStringAliases[field]
				_, isGrouped := groupedAliases[field]
				if !isStringBackedAlias && (isGrouped || !isStringBackedLogField(field)) {
					continue
				}
				if baseName != "$quantile" && baseName != "$quantile_exact" {
					if !isGrouped && isBuiltInStringLogField(field) {
						return newLogValidationError(LogValidationInvalidField, fieldPath, fmt.Sprintf("%s field %q at %s is a built-in string field and cannot be used by a numeric aggregate; use a numeric attribute or parsed numeric field instead", name, field, fieldPath))
					}
					if !isStringBackedAlias {
						continue
					}
					return newLogValidationError(LogValidationInvalidField, fieldPath, fmt.Sprintf("%s field %q at %s is a string-backed groupby output and cannot be used by a numeric aggregate", name, field, fieldPath))
				}
				if isBuiltInStringAlias || (!isGrouped && isBuiltInStringLogField(field)) {
					return newLogValidationError(
						LogValidationInvalidField,
						functionPath+"."+name+"[1]",
						fmt.Sprintf("%s field %q at %s is a built-in string field and cannot be aggregated as a quantile; use a numeric attribute or parsed numeric field instead", name, field, functionPath+"."+name+"[1]"),
					)
				}
				if _, ok := numericSafeFields[field]; ok {
					continue
				}
				return newLogValidationError(
					LogValidationInvalidField,
					functionPath+"."+name+"[1]",
					fmt.Sprintf(
						"%s field %q at %s requires a preceding numeric $regex after the last parse that can produce it; use the canonical anchored numeric $regex shown: {\"$regex\":[%q,\"^[0-9]+(?:\\\\.[0-9]+)?$\"]}",
						name, field, functionPath+"."+name+"[1]", field,
					),
				)
			}
			return nil
		}

		switch stageType {
		case "window_aggregate":
			if function, ok := stage["function"].(map[string]interface{}); ok {
				if err := checkFunction(function, stagePath+".function"); err != nil {
					return err
				}
			}
		case "aggregate":
			aggregates, _ := stage["aggregates"].([]interface{})
			for aggregateIndex, rawAggregate := range aggregates {
				aggregate, ok := rawAggregate.(map[string]interface{})
				if !ok {
					continue
				}
				function, ok := aggregate["function"].(map[string]interface{})
				if !ok {
					continue
				}
				functionPath := fmt.Sprintf("%s.aggregates[%d].function", stagePath, aggregateIndex)
				if err := checkFunction(function, functionPath); err != nil {
					return err
				}
			}
		}

		nextGroupedAliases := make(map[string]struct{})
		nextStringBackedAliases := make(map[string]struct{})
		nextBuiltInStringAliases := make(map[string]struct{})
		nextNumericSafeFields := make(map[string]struct{})
		groupBy, _ := stage["groupby"].(map[string]interface{})
		for field, rawAlias := range groupBy {
			alias, _ := rawAlias.(string)
			nextGroupedAliases[alias] = struct{}{}
			if _, isOutput := aggregateOutputs[field]; isOutput {
				continue
			}
			_, isStringBackedAlias := stringBackedAliases[field]
			_, isGrouped := groupedAliases[field]
			if isStringBackedAlias || (!isGrouped && isStringBackedLogField(field)) {
				nextStringBackedAliases[alias] = struct{}{}
				_, isBuiltInStringAlias := builtInStringAliases[field]
				if isBuiltInStringAlias || (!isGrouped && isBuiltInStringLogField(field)) {
					nextBuiltInStringAliases[alias] = struct{}{}
				}
				if _, safe := numericSafeFields[field]; safe {
					nextNumericSafeFields[alias] = struct{}{}
				}
			}
		}
		groupedAliases = nextGroupedAliases
		stringBackedAliases = nextStringBackedAliases
		builtInStringAliases = nextBuiltInStringAliases
		numericSafeFields = nextNumericSafeFields
		aggregateOutputs = telemetry.CollectAggregateOutputAliases(stages, stageIndex+1)
	}

	return nil
}

func wrappedLogFieldName(field string) string {
	for _, prefix := range []string{"attributes['", "resources['"} {
		if strings.HasPrefix(field, prefix) && strings.HasSuffix(field, "']") {
			return strings.TrimSuffix(strings.TrimPrefix(field, prefix), "']")
		}
	}
	return ""
}

func isStringBackedLogField(field string) bool {
	return isBuiltInStringLogField(field) || strings.HasPrefix(field, "attributes['") || strings.HasPrefix(field, "resources['")
}

func isBuiltInStringLogField(field string) bool {
	return field == "Body" || field == "ServiceName" || field == "SeverityText"
}

func invalidateParsedNumericFields(stage map[string]interface{}, numericSafeFields map[string]struct{}) {
	parser, _ := stage["parser"].(string)
	labels, labelsDeclared := stage["labels"].(map[string]interface{})

	if (parser == "json" || parser == "logfmt") && (!labelsDeclared || len(labels) == 0) {
		for field := range numericSafeFields {
			if strings.HasPrefix(field, "attributes['") {
				delete(numericSafeFields, field)
			}
		}
		return
	}

	for source, rawAlias := range labels {
		delete(numericSafeFields, attributeFieldRef(source))
		if alias, ok := rawAlias.(string); ok {
			delete(numericSafeFields, attributeFieldRef(alias))
		}
	}
	if parser == "regexp" {
		pattern, _ := stage["pattern"].(string)
		for _, match := range namedCapturePattern.FindAllStringSubmatch(pattern, -1) {
			delete(numericSafeFields, attributeFieldRef(match[1]))
		}
	}
}

func attributeFieldRef(name string) string {
	return fmt.Sprintf("attributes['%s']", name)
}

// collectMandatoryCanonicalNumericRegexFields records only positive canonical
// regex conditions that every matching row must satisfy. A regex beneath $or
// or $not is not a numeric guard; nested $and conditions remain mandatory.
func collectMandatoryCanonicalNumericRegexFields(node interface{}, fields map[string]struct{}) {
	switch typed := node.(type) {
	case map[string]interface{}:
		for operator, raw := range typed {
			if operator == "$regex" {
				args, ok := raw.([]interface{})
				if !ok || len(args) != 2 {
					continue
				}
				field, fieldOK := args[0].(string)
				pattern, patternOK := args[1].(string)
				if fieldOK && patternOK && isCanonicalNumericRegex(pattern) {
					fields[field] = struct{}{}
				}
				continue
			}
			if operator == "$and" {
				collectMandatoryCanonicalNumericRegexFields(raw, fields)
			}
		}
	case []interface{}:
		for _, item := range typed {
			collectMandatoryCanonicalNumericRegexFields(item, fields)
		}
	}
}

func isCanonicalNumericRegex(pattern string) bool {
	pattern = strings.TrimSpace(pattern)
	// Deliberately accept only these canonical anchored shapes. Equivalent exotic
	// forms are rejected so alternation, literals, or broad classes cannot bypass
	// the numeric guard.
	switch pattern {
	case `^[0-9]+$`,
		`^[0-9]+(?:\.[0-9]+)?$`,
		`^-?[0-9]+$`,
		`^-?[0-9]+(?:\.[0-9]+)?$`,
		`^[+-]?[0-9]+$`,
		`^[+-]?[0-9]+(?:\.[0-9]+)?$`:
		return true
	default:
		return false
	}
}

func validateParseStage(stage map[string]interface{}, stagePath string) error {
	parser, _ := stage["parser"].(string)
	if parser == "" {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".parser",
			fmt.Sprintf("parse stage at %s missing required \"parser\" key — use \"parser\": \"json\"|\"logfmt\"|\"regexp\" (never \"format\")", stagePath),
		)
	}
	if _, ok := validParserValues[parser]; !ok {
		return newLogValidationError(
			LogValidationInvalidField,
			stagePath+".parser",
			fmt.Sprintf("invalid parser %q at %s — must be one of: json, logfmt, regexp (never \"format\")", parser, stagePath),
		)
	}

	labels, hasLabels := stage["labels"].(map[string]interface{})
	if hasLabels && parser != "regexp" {
		for labelKey := range labels {
			if parser == "json" {
				if quotedJSONParseKey.MatchString(labelKey) {
					continue
				}
				if strings.HasPrefix(labelKey, "@") && quotedJSONParseKey.MatchString("`"+labelKey+"`") {
					return newLogValidationError(LogValidationInvalidField, stagePath+".labels."+labelKey,
						fmt.Sprintf("JSON parse source key %q at %s starts with @; enclose the source key in backticks as %q", labelKey, stagePath+".labels", "`"+labelKey+"`"))
				}
				if strings.ContainsAny(labelKey, "-/") && quotedJSONParseKey.MatchString("`"+labelKey+"`") {
					return newLogValidationError(LogValidationInvalidField, stagePath+".labels."+labelKey,
						fmt.Sprintf("JSON parse source key %q at %s contains special characters; enclose the source key in backticks as %q", labelKey, stagePath+".labels", "`"+labelKey+"`"))
				}
			}
			if !safeBodyKeyPattern.MatchString(labelKey) {
				return newLogValidationError(
					LogValidationInvalidField,
					stagePath+".labels."+labelKey,
					fmt.Sprintf(
						"parse labels key %q at %s is invalid — use a safe key (letters/digits/underscore/dot/@/-); never \"$merchant\" or keys with spaces, quotes, or backslashes",
						labelKey, stagePath+".labels",
					),
				)
			}
		}
	}

	if parser == "regexp" {
		pattern, _ := stage["pattern"].(string)
		if strings.TrimSpace(pattern) == "" {
			return newLogValidationError(
				LogValidationMissingRequired,
				stagePath+".pattern",
				fmt.Sprintf("regexp parse stage at %s missing required \"pattern\" with named captures like (?P<level>ERROR|WARN)", stagePath),
			)
		}
		if err := utils.CheckPipelineRegex(pattern, stagePath+".pattern"); err != nil {
			return newLogValidationError(LogValidationInvalidField, stagePath+".pattern", err.Error())
		}
		if err := validateRegexpNamedCaptures(pattern, stagePath+".pattern"); err != nil {
			return err
		}
		if hasLabels {
			return validateRegexpParseLabels(labels, pattern, stagePath+".labels")
		}
	}
	return nil
}

// The regexp parser only accepts 1-based capture group numbers ("$1") as label
// keys. Bare keys that merely repeat a named capture are allowed because the
// sanitizer drops them.
func validateRegexpParseLabels(labels map[string]interface{}, pattern, path string) error {
	if isRedundantRegexpLabels(labels, pattern) {
		return nil
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !positionalRegexpLabel.MatchString(key) {
			return newLogValidationError(
				LogValidationInvalidField,
				path+"."+key,
				fmt.Sprintf(
					"regexp parse labels key %q at %s must be a capture group number starting at $1 (e.g. \"$1\") — or omit labels: each (?P<name>…) capture is already available as attributes['name']; rename the capture group instead of aliasing it",
					key, path,
				),
			)
		}
	}
	return nil
}

func isRedundantRegexpLabels(labels map[string]interface{}, pattern string) bool {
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

func validateRegexpNamedCaptures(pattern, path string) error {
	matches := namedCapturePattern.FindAllStringSubmatch(pattern, -1)
	if len(matches) == 0 {
		return newLogValidationError(
			LogValidationInvalidField,
			path,
			fmt.Sprintf("regexp pattern at %s has no named captures — use (?P<name>…) groups (name must match [A-Za-z_][A-Za-z0-9_]*)", path),
		)
	}
	for _, m := range matches {
		name := m[1]
		if !validNamedCaptureName.MatchString(name) {
			return newLogValidationError(
				LogValidationInvalidField,
				path,
				fmt.Sprintf(
					"invalid regexp named capture %q at %s — Go named groups must match [A-Za-z_][A-Za-z0-9_]* (got (?P<%s>…); never include \"$\"). Example: (?P<merchant>\\\\S+)",
					name, path, name,
				),
			)
		}
	}
	return nil
}

func validateGroupByForTraceFields(stage map[string]interface{}, stagePath string) error {
	raw, ok := stage["groupby"]
	if !ok || raw == nil {
		return nil
	}
	groupBy, ok := raw.(map[string]interface{})
	if !ok {
		return newLogValidationError(
			LogValidationInvalidField,
			stagePath+".groupby",
			fmt.Sprintf(
				"groupby at %s must be an object like {\"ServiceName\":\"service\"}, not %T",
				stagePath+".groupby", raw,
			),
		)
	}
	for fieldRef := range groupBy {
		if _, isTraceOnly := traceOnlyLogFields[fieldRef]; isTraceOnly {
			return newLogValidationError(
				LogValidationWrongDomainField,
				stagePath+".groupby."+fieldRef,
				fmt.Sprintf(
					"groupby at %s uses trace-only field %q — not valid in logs; use ServiceName, SeverityText, attributes['…'], or resources['…']",
					stagePath+".groupby", fieldRef,
				),
			)
		}
	}
	return nil
}

func validateWindowAggregateStage(stage map[string]interface{}, stagePath string, hasResult bool) error {
	fn := stage["function"]
	if fn == nil {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".function",
			fmt.Sprintf("window_aggregate at %s missing required \"function\" key — example: {\"function\":{\"$count\":[]},\"as\":\"errors\",\"window\":[\"1\",\"minutes\"]}", stagePath),
		)
	}
	fnMap, ok := fn.(map[string]interface{})
	if !ok {
		return newLogValidationError(
			LogValidationInvalidField,
			stagePath+".function",
			fmt.Sprintf("window_aggregate at %s: \"function\" must be an object like {\"$count\":[]}, not a string — got %T", stagePath, fn),
		)
	}
	if err := validateAggregateFunction(fnMap, stagePath+".function", hasResult); err != nil {
		return err
	}

	as, _ := stage["as"].(string)
	if as == "" {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".as",
			fmt.Sprintf("window_aggregate at %s missing required \"as\" key (output field name) — example: \"as\":\"errors\"", stagePath),
		)
	}
	if e := telemetry.ValidateAggregateAlias(as, stagePath+".as"); e != nil {
		return newLogValidationError(LogValidationInvalidField, e.Path, e.Message)
	}

	rawWindow := stage["window"]
	if rawWindow == nil {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".window",
			fmt.Sprintf("window_aggregate at %s missing required \"window\" key — example: \"window\":[\"1\",\"minutes\"]", stagePath),
		)
	}
	window, ok := rawWindow.([]interface{})
	gotLen := 0
	if ok {
		gotLen = len(window)
	}
	if !ok || gotLen != 2 {
		return newLogValidationError(
			LogValidationInvalidField,
			stagePath+".window",
			fmt.Sprintf("window_aggregate at %s: \"window\" must be an array of exactly 2 elements [duration, unit] — example: [\"1\",\"minutes\"]; got %T len=%d", stagePath, rawWindow, gotLen),
		)
	}
	return nil
}

// validateFilterStageForTraceFields rejects top-level log filter conditions
// that reference trace-only fields (SpanKind, StatusCode, etc.) that are
// meaningless in the log context and always produce zero results.
func validateFilterStageForTraceFields(stage map[string]interface{}, stagePath string) error {
	query, ok := stage["query"].(map[string]interface{})
	if !ok {
		return nil
	}
	return walkFilterForTraceFields(query, stagePath+".query")
}

func walkFilterForTraceFields(node interface{}, path string) error {
	switch typed := node.(type) {
	case map[string]interface{}:
		for key, val := range typed {
			switch key {
			case "$and", "$or", "$not":
				if err := walkFilterForTraceFields(val, path+"."+key); err != nil {
					return err
				}
			default:
				args, ok := val.([]interface{})
				if !ok || len(args) == 0 {
					continue
				}
				fieldRef, _ := args[0].(string)
				if fieldRef == "" {
					continue
				}
				if strings.Contains(fieldRef, "'") || strings.Contains(fieldRef, "[") {
					continue
				}
				if _, isTraceOnly := traceOnlyLogFields[fieldRef]; isTraceOnly {
					return newLogValidationError(
						LogValidationWrongDomainField,
						path+"."+key,
						fmt.Sprintf(
							"log filter at %s references trace-only field %q — this field does not exist in logs and will match nothing; "+
								"use SeverityText for severity, Body for message content, attributes['span_id'] for span IDs, or call get_log_attributes to discover the correct log field",
							path+"."+key, fieldRef,
						),
					)
				}
			}
		}
	case []interface{}:
		for i, item := range typed {
			if err := walkFilterForTraceFields(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateFilterStage checks that a filter stage has a non-nil "query" key
// that is a condition object (map), then delegates trace-field checks.
func validateFilterStage(stage map[string]interface{}, stagePath string) error {
	if stage["query"] == nil {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".query",
			fmt.Sprintf(
				"filter stage at %s missing required \"query\" key — use \"query\" not \"conditions\"",
				stagePath,
			),
		)
	}
	if _, ok := stage["query"].(map[string]interface{}); !ok {
		return newLogValidationError(
			LogValidationInvalidField,
			stagePath+".query",
			fmt.Sprintf(
				"filter stage at %s: \"query\" must be a condition object (NOT SQL / not a string) — example: {\"query\":{\"$and\":[{\"$eq\":[\"SeverityText\",\"ERROR\"]}]}}",
				stagePath,
			),
		)
	}
	return validateFilterStageForTraceFields(stage, stagePath)
}

// allowedAggregateItemKeys are the only keys permitted inside each aggregates[] item.
var allowedAggregateItemKeys = map[string]struct{}{
	"function": {},
	"as":       {},
}

// validateAggregateStage checks that "aggregates" is a non-empty array of valid
// items (each with "function" and "as"), then delegates groupby checks.
func validateAggregateStage(stage map[string]interface{}, stagePath string, hasResult bool) error {
	rawAggs := stage["aggregates"]
	if rawAggs == nil {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".aggregates",
			fmt.Sprintf(
				"aggregate stage at %s missing required \"aggregates\" key — use \"aggregates\" (plural), not \"aggs\" or \"aggregations\"",
				stagePath,
			),
		)
	}
	aggs, ok := rawAggs.([]interface{})
	if !ok || len(aggs) == 0 {
		return newLogValidationError(
			LogValidationMissingRequired,
			stagePath+".aggregates",
			fmt.Sprintf(
				"aggregate stage at %s: \"aggregates\" must be a non-empty array — use \"aggregates\" (plural), not \"aggs\" or \"aggregations\"",
				stagePath,
			),
		)
	}

	for i, rawItem := range aggs {
		itemPath := fmt.Sprintf("%s.aggregates[%d]", stagePath, i)
		itemMap, ok := rawItem.(map[string]interface{})
		if !ok {
			return newLogValidationError(
				LogValidationInvalidField,
				itemPath,
				fmt.Sprintf(
					"aggregates item at %s must be an object like {\"function\":{\"$count\":[]},\"as\":\"count\"}, not %T",
					itemPath, rawItem,
				),
			)
		}

		// Reject unknown keys in each item.
		for key := range itemMap {
			if _, ok := allowedAggregateItemKeys[key]; !ok {
				msg := fmt.Sprintf(
					"unknown key %q in aggregates item at %s — allowed keys are \"function\" and \"as\"",
					key, itemPath,
				)
				if key == "alias" {
					msg += `; use "as", not "alias"`
				}
				return newLogValidationError(LogValidationUnknownStageKey, itemPath+"."+key, msg)
			}
		}

		// Require "function" as an object.
		fn := itemMap["function"]
		if fn == nil {
			return newLogValidationError(
				LogValidationMissingRequired,
				itemPath+".function",
				fmt.Sprintf(
					"aggregates item at %s missing required \"function\" key — example: {\"function\":{\"$count\":[]},\"as\":\"count\"}",
					itemPath,
				),
			)
		}
		fnMap, ok := fn.(map[string]interface{})
		if !ok {
			return newLogValidationError(
				LogValidationInvalidField,
				itemPath+".function",
				fmt.Sprintf(
					"aggregates item at %s: \"function\" must be an object like {\"$count\":[]}, not a %T",
					itemPath, fn,
				),
			)
		}
		if err := validateAggregateFunction(fnMap, itemPath+".function", hasResult); err != nil {
			return err
		}

		// Require "as" as a non-empty string.
		as, _ := itemMap["as"].(string)
		if strings.TrimSpace(as) == "" {
			return newLogValidationError(
				LogValidationMissingRequired,
				itemPath+".as",
				fmt.Sprintf(
					"aggregates item at %s missing required \"as\" key (output field name) — use \"as\", not \"alias\"",
					itemPath,
				),
			)
		}
		if e := telemetry.ValidateAggregateAlias(as, itemPath+".as"); e != nil {
			return newLogValidationError(LogValidationInvalidField, e.Path, e.Message)
		}
	}

	return validateGroupByForTraceFields(stage, stagePath)
}

func validateAggregateFunction(function map[string]interface{}, path string, hasResult bool) error {
	if err := telemetry.ValidateAggregateAliases(function); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	validationFunction := make(map[string]interface{}, len(function))
	for name, rawArgs := range function {
		canonical := name
		if args, ok := rawArgs.([]interface{}); ok {
			canonical = telemetry.CanonicalAggregateOperator(name, args)
		}
		validationFunction[canonical] = rawArgs
	}
	if hasResult {
		for name, rawArgs := range validationFunction {
			if strings.TrimSuffix(name, "_over_time") != "$quantile_exact" {
				continue
			}
			if args, ok := rawArgs.([]interface{}); ok {
				validationFunction[name] = telemetry.DefaultQuantileExactField(args, true)
			}
			break
		}
	}
	if e := telemetry.ValidateAggregateFunction(validationFunction, path); e != nil {
		return newLogValidationError(LogValidationInvalidField, e.Path, e.Message)
	}
	return nil
}

func stageKeyList(allowed map[string]struct{}) string {
	keys := make([]string, 0, len(allowed))
	for k := range allowed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}
