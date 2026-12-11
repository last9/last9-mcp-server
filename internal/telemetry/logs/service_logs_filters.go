package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

var (
	httpStatusClassPattern = regexp.MustCompile(`(?i)^([1-5])xx$`)
	httpStatusCodePattern  = regexp.MustCompile(`^[1-5][0-9]{2}$`)
)

const maxHTTPStatusCandidates = 8

type httpStatusDiscoveryWindow struct {
	requestedStart time.Time
	startSec       int64
	endSec         int64
}

func validateServiceLogsStructuredFilters(args GetServiceLogsArgs) error {
	for i, filter := range args.AttributeFilters {
		if _, err := compileServiceLogAttributeField(filter.Field, fmt.Sprintf("attribute_filters[%d].field", i)); err != nil {
			return err
		}
	}
	class := strings.TrimSpace(args.HTTPStatusClass)
	code := strings.TrimSpace(args.HTTPStatusCode)
	if class == "" && code == "" && strings.TrimSpace(args.HTTPStatusField) != "" {
		return fmt.Errorf("http_status_field requires http_status_class or http_status_code")
	}
	if class != "" && !httpStatusClassPattern.MatchString(class) {
		return fmt.Errorf("invalid http_status_class %q: use 2xx, 3xx, 4xx, or 5xx", class)
	}
	if code != "" && !httpStatusCodePattern.MatchString(code) {
		return fmt.Errorf("invalid http_status_code %q: use a 3-digit HTTP status such as 500 or 401", code)
	}
	if field := strings.TrimSpace(args.HTTPStatusField); field != "" {
		if _, err := compileServiceLogAttributeField(field, "http_status_field"); err != nil {
			return err
		}
	}
	return nil
}

func compileServiceLogsStructuredFilters(ctx context.Context, client *http.Client, cfg models.Config, args GetServiceLogsArgs, startTime, endTime time.Time, index string) ([]map[string]interface{}, []map[string]interface{}, string, error) {
	extra := make([]map[string]interface{}, 0, len(args.AttributeFilters)+1)
	for i, filter := range args.AttributeFilters {
		field, err := compileServiceLogAttributeField(filter.Field, fmt.Sprintf("attribute_filters[%d].field", i))
		if err != nil {
			return nil, nil, "", err
		}
		extra = append(extra, map[string]interface{}{
			"$eq": []interface{}{field, filter.Value},
		})
	}

	class := strings.TrimSpace(args.HTTPStatusClass)
	code := strings.TrimSpace(args.HTTPStatusCode)
	if class == "" && code == "" {
		if strings.TrimSpace(args.HTTPStatusField) != "" {
			return nil, nil, "", fmt.Errorf("http_status_field requires http_status_class or http_status_code")
		}
		return extra, nil, "", nil
	}

	if class != "" && !httpStatusClassPattern.MatchString(class) {
		return nil, nil, "", fmt.Errorf("invalid http_status_class %q: use 2xx, 3xx, 4xx, or 5xx", class)
	}
	if code != "" && !httpStatusCodePattern.MatchString(code) {
		return nil, nil, "", fmt.Errorf("invalid http_status_code %q: use a 3-digit HTTP status such as 500 or 401", code)
	}

	explicitField := strings.TrimSpace(args.HTTPStatusField)
	var (
		statusField string
		parseStages []map[string]interface{}
		err         error
	)
	if explicitField != "" {
		statusField, err = compileServiceLogAttributeField(explicitField, "http_status_field")
		if err != nil {
			return nil, nil, "", err
		}
	} else {
		statusField, parseStages, err = resolveHTTPStatusField(ctx, client, cfg, args, startTime, endTime, index)
		if err != nil {
			return nil, nil, "", err
		}
	}

	cond, err := httpStatusCondition(statusField, class, code)
	if err != nil {
		return nil, nil, "", err
	}
	extra = append(extra, cond)
	return extra, parseStages, statusField, nil
}

func compileServiceLogAttributeField(field, path string) (string, error) {
	trimmed := strings.TrimSpace(field)
	// get_service_logs accepts a short attribute name and wraps it; fail-closed
	// sanitize then checks the bracket form. Leave resource_ / trace-only / quoted
	// syntax for sanitize to reject with its existing tips.
	if logSimpleFieldRefPattern.MatchString(trimmed) &&
		!isCanonicalLogFieldRef(trimmed) &&
		!isTraceOnlyLogField(trimmed) &&
		!strings.HasPrefix(trimmed, "resource_") {
		trimmed = fmt.Sprintf("attributes['%s']", trimmed)
	}
	next, err := sanitizeLogFieldRef(trimmed, path)
	if err != nil {
		return "", err
	}
	if next == "" {
		return "", fmt.Errorf("invalid log field reference %q at %s: use ServiceName, attributes['field'], or resources['field']", field, path)
	}
	if isCanonicalLogFieldRef(next) {
		return next, nil
	}
	return "", fmt.Errorf("invalid log field reference %q at %s: use ServiceName, attributes['field'], or resources['field']", field, path)
}

func httpStatusCondition(field, class, code string) (map[string]interface{}, error) {
	if httpStatusCodePattern.MatchString(code) {
		return map[string]interface{}{
			"$eq": []interface{}{field, code},
		}, nil
	}
	parts := httpStatusClassPattern.FindStringSubmatch(class)
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid http_status_class %q: use 2xx, 3xx, 4xx, or 5xx", class)
	}
	return map[string]interface{}{
		"$regex": []interface{}{field, "^" + parts[1]},
	}, nil
}

func resolveHTTPStatusField(ctx context.Context, client *http.Client, cfg models.Config, args GetServiceLogsArgs, startTime, endTime time.Time, index string) (string, []map[string]interface{}, error) {
	pipeline := buildServiceLogsQuery(args.ServiceName, nil, nil)
	if args.Env != "" {
		pipeline = addServiceLogsEnvFilter(pipeline, args.Env)
	}
	validatedPipeline, err := prepareLogJSONQuery(pipeline, "pipeline")
	if err != nil {
		return "", nil, err
	}

	startSec := startTime.Unix()
	endSec := endTime.Unix()
	maxWindowSeconds := int64(utils.MaxLogAttributeLookbackMinutes * 60)
	if endSec-startSec > maxWindowSeconds {
		startSec = endSec - maxWindowSeconds
	}

	queryParams := url.Values{}
	queryParams.Set("region", cfg.Region)
	queryParams.Set("start", fmt.Sprintf("%d", startSec))
	queryParams.Set("end", fmt.Sprintf("%d", endSec))
	if index != "" {
		queryParams.Set("index", index)
	}

	attrs, err := discoverLogAttributes(ctx, client, cfg, validatedPipeline, startSec, endSec, index, queryParams)
	if err != nil {
		return "", nil, fmt.Errorf("failed to discover HTTP status field: %w", err)
	}

	matches := make([]LogAttribute, 0)
	for _, attr := range attrs {
		if isHTTPStatusLikeAttribute(attr) {
			matches = append(matches, attr)
		}
	}

	if len(matches) == 0 {
		return "", nil, noHTTPStatusFieldError(httpStatusDiscoveryWindow{
			requestedStart: startTime,
			startSec:       startSec,
			endSec:         endSec,
		}, nil)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return httpStatusAttributeRank(matches[i]) < httpStatusAttributeRank(matches[j])
	})
	matches, uncheckedRanks := boundHTTPStatusCandidates(matches, maxHTTPStatusCandidates)

	verified := make([]LogAttribute, 0, len(matches))
	rejected := make([]string, 0, len(matches))
	for _, attr := range matches {
		query := append(cloneLogJSONQuery(validatedPipeline), parseStagesFromAttributeHint(attr)...)
		result, queryErr := executeLogJSONQuery(ctx, client, cfg, outcomeAggregatePipeline(query, attr.FilterField), startSec*1000, endSec*1000, 100, index)
		if queryErr != nil {
			return "", nil, fmt.Errorf("failed to fetch service logs: %w", queryErr)
		}
		counts := outcomeCounts(result)
		if !predominantlyHTTPStatusCodes(counts) {
			rejected = append(rejected, fmt.Sprintf("%s (values matching the exact three-digit 100-599 HTTP status shape were not a majority; sentinel or other values may be present)", attr.FilterField))
			continue
		}
		verified = append(verified, attr)
	}
	if len(verified) == 0 {
		if len(uncheckedRanks) > 0 {
			return "", nil, httpStatusCandidateLimitError(uncheckedRanks)
		}
		return "", nil, noHTTPStatusFieldError(httpStatusDiscoveryWindow{
			requestedStart: startTime,
			startSec:       startSec,
			endSec:         endSec,
		}, rejected)
	}

	bestRank := httpStatusAttributeRank(verified[0])
	best := []LogAttribute{verified[0]}
	for _, attr := range verified[1:] {
		rank := httpStatusAttributeRank(attr)
		if rank < bestRank {
			bestRank, best = rank, []LogAttribute{attr}
		} else if rank == bestRank {
			best = append(best, attr)
		}
	}
	for rank := range uncheckedRanks {
		if rank <= bestRank {
			return "", nil, httpStatusCandidateLimitError(uncheckedRanks)
		}
	}
	if len(best) > 1 {
		names := make([]string, 0, len(matches))
		for _, attr := range best {
			names = append(names, attr.FilterField)
		}
		return "", nil, fmt.Errorf("multiple HTTP status fields found (%s); pass http_status_field with the filter_field to use", strings.Join(names, ", "))
	}

	return best[0].FilterField, parseStagesFromAttributeHint(best[0]), nil
}

func boundHTTPStatusCandidates(matches []LogAttribute, limit int) ([]LogAttribute, map[int]int) {
	if len(matches) <= limit {
		return matches, nil
	}
	selected := append([]LogAttribute(nil), matches[:limit]...)
	rankCounts := make(map[int]int, limit)
	for _, attr := range selected {
		rankCounts[httpStatusAttributeRank(attr)]++
	}
	for _, attr := range matches[limit:] {
		rank := httpStatusAttributeRank(attr)
		if rankCounts[rank] > 0 {
			continue
		}
		for i := len(selected) - 1; i >= 0; i-- {
			replacedRank := httpStatusAttributeRank(selected[i])
			if rankCounts[replacedRank] > 1 {
				selected[i] = attr
				rankCounts[replacedRank]--
				rankCounts[rank]++
				break
			}
		}
	}
	selectedFields := make(map[string]int, len(selected))
	for _, attr := range selected {
		selectedFields[attr.FilterField]++
	}
	uncheckedRanks := make(map[int]int)
	for _, attr := range matches {
		if selectedFields[attr.FilterField] > 0 {
			selectedFields[attr.FilterField]--
			continue
		}
		uncheckedRanks[httpStatusAttributeRank(attr)]++
	}
	return selected, uncheckedRanks
}

func httpStatusCandidateLimitError(uncheckedRanks map[int]int) error {
	unchecked := 0
	for _, count := range uncheckedRanks {
		unchecked += count
	}
	return fmt.Errorf("HTTP status field discovery reached the %d-candidate verification limit with %d candidate(s) unchecked; pass http_status_field with the filter_field to use", maxHTTPStatusCandidates, unchecked)
}

func predominantlyHTTPStatusCodes(counts map[string]int64) bool {
	var valid, invalid int64
	for value, count := range counts {
		if count <= 0 {
			return false
		}
		if value == "" {
			continue
		}
		if httpStatusCodePattern.MatchString(value) {
			if valid > math.MaxInt64-count {
				return false
			}
			valid += count
			continue
		}
		if invalid > math.MaxInt64-count {
			return false
		}
		invalid += count
	}
	return valid > invalid
}

func httpStatusAttributeRank(attr LogAttribute) int {
	combined := strings.ToLower(attr.Name + " " + attr.FilterField)
	if strings.Contains(combined, "http") && strings.Contains(combined, "status") {
		return 0
	}
	return 1
}

func noHTTPStatusFieldError(window httpStatusDiscoveryWindow, rejected []string) error {
	coverage := ""
	if window.startSec > window.requestedStart.Unix() {
		coverage = " Earlier logs in the requested window were not checked."
	}
	rejection := ""
	if len(rejected) > 0 {
		rejection = " Rejected candidates: " + strings.Join(rejected, ", ") + "."
	}
	return fmt.Errorf("no HTTP status field found during discovery from %s to %s.%s%s If you know the structured field, pass http_status_field to bypass value verification. Sentinel values can cause auto-discovery to reject a candidate when HTTP status codes are not the majority. Otherwise inspect a small raw sample from the relevant interval with the same service, environment and index, then parse the status from Body if present",
		time.Unix(window.startSec, 0).UTC().Format(time.RFC3339), time.Unix(window.endSec, 0).UTC().Format(time.RFC3339), coverage, rejection)
}

func isHTTPStatusLikeAttribute(attr LogAttribute) bool {
	n := strings.ToLower(attr.Name)
	f := strings.ToLower(attr.FilterField)
	combined := n + " " + f
	if strings.Contains(combined, "grpc") {
		return false
	}
	if strings.Contains(n, "http") && strings.Contains(n, "status") {
		return true
	}
	if strings.Contains(f, "http") && strings.Contains(f, "status") {
		return true
	}
	base := httpStatusAttributeBase(attr.Name)
	if base == "" {
		base = httpStatusAttributeBase(attr.FilterField)
	}
	switch base {
	case "status_code", "statuscode", "status":
		return true
	default:
		return false
	}
}

func httpStatusAttributeBase(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "attributes['")
	s = strings.TrimPrefix(s, "resources['")
	s = strings.TrimSuffix(s, "']")
	return strings.ReplaceAll(s, "-", "_")
}

func parseStagesFromAttributeHint(attr LogAttribute) []map[string]interface{} {
	if attr.Source != "body" || strings.TrimSpace(attr.Hint) == "" {
		return nil
	}
	var stages []map[string]interface{}
	if err := json.Unmarshal([]byte(attr.Hint), &stages); err != nil {
		return nil
	}
	out := make([]map[string]interface{}, 0, 1)
	for _, stage := range stages {
		if stageType, _ := stage["type"].(string); stageType == "parse" {
			out = append(out, stage)
		}
	}
	return out
}

func applyServiceLogsStructuredFilters(query []map[string]interface{}, extra []map[string]interface{}, parseStages []map[string]interface{}) ([]map[string]interface{}, error) {
	if len(extra) == 0 && len(parseStages) == 0 {
		return query, nil
	}
	if len(query) == 0 {
		return nil, fmt.Errorf("internal error: service log query is missing the service filter; cannot apply status/attribute filters")
	}

	out := make([]map[string]interface{}, len(query))
	for i, stage := range query {
		out[i] = mapsClone(stage)
	}

	if len(parseStages) == 0 {
		filterStage := mapsClone(out[0])
		queryMap, ok := filterStage["query"].(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("internal error: service log query filter is missing query; cannot apply status/attribute filters")
		}
		clonedQuery := mapsClone(queryMap)
		andConditions, ok := clonedQuery["$and"].([]interface{})
		if !ok {
			return nil, fmt.Errorf("internal error: service log query filter is missing $and; cannot apply status/attribute filters")
		}
		clonedConditions := append([]interface{}(nil), andConditions...)
		for _, cond := range extra {
			clonedConditions = append(clonedConditions, cond)
		}
		clonedQuery["$and"] = clonedConditions
		filterStage["query"] = clonedQuery
		out[0] = filterStage
		return out, nil
	}

	out = append(out, parseStages...)
	if len(extra) > 0 {
		conds := make([]interface{}, 0, len(extra))
		for _, cond := range extra {
			conds = append(conds, cond)
		}
		out = append(out, map[string]interface{}{
			"type": "filter",
			"query": map[string]interface{}{
				"$and": conds,
			},
		})
	}
	return out, nil
}
