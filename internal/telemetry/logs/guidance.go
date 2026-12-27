package logs

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"last9-mcp/internal/utils"
)

func setDefaultWindowEmptyGuidance(result map[string]interface{}, subject string, minutes int) {
	guidance, ok := result["l9_guidance"].(map[string]any)
	if !ok {
		return
	}
	message, _ := guidance["message"].(string)
	if !strings.HasPrefix(message, "No logs found") {
		return
	}
	guidance["message"] = fmt.Sprintf("No matches in the last %d minutes (default window) for %s", minutes, subject)
}

type getLogsGuidanceContext struct {
	startMs        int64
	endMs          int64
	effectiveLimit int
	maxLimit       int
}

type logTruncationState struct {
	returned       int
	totalMatching  int
	effectiveLimit int
}

// addGetLogsGuidance reports whether the line result was truncated, so the
// summary can say so even when its guidance is dropped for size.
func addGetLogsGuidance(result map[string]interface{}, args GetLogsArgs, guidance getLogsGuidanceContext) (truncated bool) {
	kind, items, err := extractResultItems(result)
	if err != nil {
		return false
	}
	// Aggregate rows carry no log lines, so emptiness follows the pipeline sent, not the response's resultType label.
	lines := kind == "streams" && !utils.PipelineHasAggregateStage(args.LogjsonQuery)
	if len(items) == 0 || (lines && countLogEntriesInResultItems(items) == 0) {
		result["l9_guidance"] = utils.EmptyResultGuidanceMap("logs", logsGuidanceOptions(args, guidance.startMs, guidance.endMs))
		return false
	}
	returned := countLogEntriesInResultItems(items)
	totalMatching := logTotalMatching(result)
	if lines && isLogResultTruncated(result, logTruncationState{
		returned:       returned,
		totalMatching:  totalMatching,
		effectiveLimit: guidance.effectiveLimit,
	}) {
		opts := utils.TruncatedResultOptions{
			Subject:  "logs",
			Returned: returned,
			Total:    totalMatching,
			MaxLimit: guidance.maxLimit,
		}
		result["l9_guidance"] = map[string]any{
			"message": utils.TruncatedResultAdvice(opts),
		}
		return true
	}
	return false
}

func addGetLogsAggregateGuidance(result map[string]interface{}, guidance utils.TruncatedResultOptions) {
	l9Result, _ := result["l9_result"].(map[string]interface{})
	if l9Result == nil {
		return
	}
	if partial, _ := l9Result["partial"].(bool); !partial {
		return
	}
	l9Result["hint"] = utils.TruncatedResultAdvice(guidance)
}

const unfilteredServiceLogsHint = "unfiltered log sample; for what is new or changed use get_emerging_log_patterns, or get_log_patterns for a single-window overview"

func serviceLogsIsUnfiltered(args GetServiceLogsArgs) bool {
	return len(normalizeServiceLogsFilters(args.SeverityFilters)) == 0 &&
		len(normalizeServiceLogsFilters(args.BodyFilters)) == 0 &&
		strings.TrimSpace(args.HTTPStatusCode) == "" &&
		strings.TrimSpace(args.HTTPStatusClass) == "" &&
		len(args.AttributeFilters) == 0
}

func addServiceLogsGuidance(response *ServiceLogsResponse, args GetServiceLogsArgs, limit int) {
	opts := utils.ResultGuidanceOptions{
		Window: logWindowPhrase(
			parseServiceLogTime(response.StartTime), parseServiceLogTime(response.EndTime),
			args.StartTimeISO != "" || args.EndTimeISO != "",
		),
		ServiceName: args.ServiceName,
		Environment: args.Env,
		AdditionalChecks: []string{
			"inspect available fields with `get_log_attributes_for_pipeline`",
			"verify the index param if one was supplied",
		},
	}
	if response.Count == 0 {
		response.Hint = utils.EmptyResultAdvice("logs", opts)
		if response.WindowSource == "default" {
			response.Hint = fmt.Sprintf("No matches in the last %d minutes (default window). Try: %s", response.WindowMinutes, utils.NumberedActions([]string{
				"set lookback_minutes or start_time_iso/end_time_iso to search the intended window",
				"inspect available fields with `get_log_attributes_for_pipeline`",
			}))
		}
		if response.HTTPStatusField != "" && strings.TrimSpace(args.HTTPStatusField) == "" {
			response.Hint += fmt.Sprintf(" The HTTP status field %s was auto-selected; override it with http_status_field if needed. If the status is inside a JSON-string attribute, use get_logs with a parse stage.", response.HTTPStatusField)
		}
		return
	}
	switch {
	case response.TotalMatchingLines != nil && *response.TotalMatchingLines > response.Count:
		response.Hint = utils.TruncatedResultAdvice(utils.TruncatedResultOptions{
			Subject:  "logs",
			Returned: response.Count,
			Total:    *response.TotalMatchingLines,
			MaxLimit: utils.LogSearchMaxSampleSize,
		})
	case response.LogsTruncated != nil && *response.LogsTruncated:
		response.Hint = utils.TruncatedResultAdvice(utils.TruncatedResultOptions{
			Subject:  "logs",
			Returned: response.Count,
			MaxLimit: utils.LogSearchMaxSampleSize,
		})
	case response.coverageStatus == "partial" || (limit > 0 && response.Count >= limit):
		response.Hint = utils.TruncatedResultAdvice(utils.TruncatedResultOptions{
			Subject:  "logs",
			Returned: response.Count,
			MaxLimit: utils.LogSearchMaxSampleSize,
		})
	}
	response.Hint = withUnfilteredServiceLogsHint(response.Hint, args)
}

func withUnfilteredServiceLogsHint(hint string, args GetServiceLogsArgs) string {
	if !serviceLogsIsUnfiltered(args) {
		return hint
	}
	return strings.TrimSpace(hint + " " + unfilteredServiceLogsHint)
}

// logWindowPhrase names a window anchored by a caller-supplied boundary by its
// UTC bounds; "last 5m" would misdescribe a historical interval as recent.
func logWindowPhrase(start, end time.Time, explicit bool) string {
	if !explicit {
		return utils.WindowFromRange(start, end)
	}
	return fmt.Sprintf("the range %s to %s", start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano))
}

func logsGuidanceOptions(args GetLogsArgs, startMs, endMs int64) utils.ResultGuidanceOptions {
	return utils.ResultGuidanceOptions{
		Window: logWindowPhrase(
			time.UnixMilli(startMs), time.UnixMilli(endMs),
			args.StartTimeISO != "" || args.EndTimeISO != "",
		),
		ServiceName: utils.FindStringFilter(args.LogjsonQuery, "ServiceName", "service_name", "service"),
		Environment: utils.FindStringFilter(
			args.LogjsonQuery,
			"resources['deployment.environment']",
			"resources['deployment_environment']",
			"env",
		),
		AdditionalChecks: []string{
			"inspect available fields with `get_log_attributes_for_pipeline`",
			"verify the index param if one was supplied",
		},
	}
}

func parseServiceLogTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func isLogResultTruncated(result map[string]interface{}, state logTruncationState) bool {
	if logsTruncated, _ := result["logs_truncated"].(bool); logsTruncated {
		return true
	}
	if state.totalMatching > state.returned {
		return true
	}
	return state.effectiveLimit > 0 && state.returned >= state.effectiveLimit
}

func logTotalMatching(result map[string]interface{}) int {
	switch value := result["total_matching_lines"].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		n, _ := value.Int64()
		return int(n)
	default:
		return 0
	}
}
