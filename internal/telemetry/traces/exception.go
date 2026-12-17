package traces

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var promQLRegexSpecialChars = regexp.MustCompile(`[.\-+*?^$()|\[\]{}\\/]`)

type promInstantResponse []struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}

type exceptionAggregate struct {
	ExceptionType         string
	ServiceName           string
	SpanName              string
	SpanKind              string
	DeploymentEnvironment string
	Count                 float64
	SeriesKey             string
}

type ExceptionRow struct {
	Fingerprint           string  `json:"fingerprint"`
	ExceptionID           string  `json:"exception_id"`
	URL                   string  `json:"url"`
	ServiceName           string  `json:"service_name"`
	SpanName              string  `json:"span_name"`
	ExceptionType         string  `json:"exception_type"`
	DeploymentEnvironment string  `json:"deployment_environment"`
	SpanKind              string  `json:"span_kind"`
	Count                 float64 `json:"count" jsonschema:"Exception occurrences in the query window"`
	FirstSeen             string  `json:"first_seen,omitempty" jsonschema:"First occurrence time in RFC3339 seconds"`
	LastSeen              string  `json:"last_seen,omitempty" jsonschema:"Last occurrence time in RFC3339 seconds"`
	FirstSeenLocal        string  `json:"first_seen_local,omitempty"`
	LastSeenLocal         string  `json:"last_seen_local,omitempty"`
}

type ExceptionsResult struct {
	Exceptions     []ExceptionRow    `json:"exceptions"`
	Count          int               `json:"count"`
	MatchedCount   int               `json:"matched_count"`
	StartTime      string            `json:"start_time" jsonschema:"Query start time in RFC3339 nanoseconds"`
	EndTime        string            `json:"end_time" jsonschema:"Query end time in RFC3339 nanoseconds"`
	StartTimeLocal string            `json:"start_time_local,omitempty"`
	EndTimeLocal   string            `json:"end_time_local,omitempty"`
	L9Time         map[string]string `json:"l9_time,omitempty"`
	Hint           string            `json:"hint,omitempty"`
}

// GetExceptionsArgs defines the input structure for getting exceptions
type GetExceptionsArgs struct {
	Limit           float64 `json:"limit,omitempty" jsonschema:"Maximum number of exceptions to return (optional, default: 20)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Number of minutes to look back from current time (default: 60, minimum: 1)"`
	StartTimeISO    *string `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339/ISO8601 format (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339/ISO8601 format (e.g. 2026-02-09T16:04:05Z)"`
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Filter exceptions by service name (e.g. api-service)"`
	SpanName        *string `json:"span_name,omitempty" jsonschema:"Filter exceptions by span name (e.g. user_service)"`
	Env             string  `json:"env,omitempty" jsonschema:"Environment to filter exceptions by (e.g. production, staging)"`
}

// ExceptionsQueryResult holds parsed exception aggregates and window bounds.
type ExceptionsQueryResult struct {
	Exceptions   []ExceptionRow
	MatchedCount int
	StartTime    time.Time
	EndTime      time.Time
	ToolError    *mcp.CallToolResult
}

// QueryExceptions fetches and ranks exceptions for the given filter args.
func QueryExceptions(ctx context.Context, client *http.Client, cfg models.Config, args GetExceptionsArgs) (ExceptionsQueryResult, error) {
	limit := 20
	if args.Limit >= 1 {
		limit = int(args.Limit)
	}
	if limit <= 0 {
		limit = 20
	}

	lookbackMinutes := 60
	if args.LookbackMinutes != 0 {
		lookbackMinutes = int(args.LookbackMinutes)
	}

	arguments := make(map[string]interface{})
	if args.StartTimeISO != nil {
		arguments["start_time_iso"] = *args.StartTimeISO
	}
	if args.EndTimeISO != "" {
		arguments["end_time_iso"] = args.EndTimeISO
	}

	startTime, endTime, err := utils.GetTimeRange(arguments, lookbackMinutes)
	if err != nil {
		return ExceptionsQueryResult{}, err
	}
	if err := validateExceptionSeenWindow(startTime, endTime); err != nil {
		return ExceptionsQueryResult{}, err
	}
	startTime, endTime, err = normalizeExceptionWindow(startTime, endTime)
	if err != nil {
		return ExceptionsQueryResult{}, err
	}

	startMs := startTime.UnixMilli()
	endMs := endTime.UnixMilli()

	baseFilter := buildExceptionBaseFilter(args)
	durationSeconds := int64(endTime.Sub(startTime) / time.Second)
	exceptionsQuery := buildExceptionsPromQL(baseFilter, fmt.Sprintf("%ds", durationSeconds))

	seenCtx, cancelSeen := context.WithCancel(ctx)
	defer cancelSeen()
	seenResult := make(chan map[string]exceptionSeen, 1)
	go func() {
		seen, err := fetchExceptionSeen(seenCtx, client, cfg, exceptionSeenQuery{BaseFilter: baseFilter, Start: startTime, End: endTime})
		if err != nil {
			slog.Warn("get_exceptions: first_seen/last_seen omitted", "error", err)
		}
		seenResult <- seen
	}()

	// Frontend parity: exceptions list is fetched from prom_query_instant over trace_*_count.
	resp, err := utils.MakePromInstantAPIQuery(ctx, client, exceptionsQuery, endTime.Unix(), cfg)
	if err != nil {
		return ExceptionsQueryResult{ToolError: traceToolErrorResult(newTraceTransportError(err))}, newTraceTransportError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		traceErr := newTraceHTTPError(resp)
		return ExceptionsQueryResult{ToolError: traceToolErrorResult(traceErr)}, traceErr
	}

	var instantSeries promInstantResponse
	if err := json.NewDecoder(resp.Body).Decode(&instantSeries); err != nil {
		traceErr := newTraceInvalidResponseError(err)
		return ExceptionsQueryResult{ToolError: traceToolErrorResult(traceErr)}, traceErr
	}

	aggregates := make([]exceptionAggregate, 0, len(instantSeries))
	for _, point := range instantSeries {
		exceptionType := orDefault(point.Metric["exception_type"], exceptionUnknownLabel)
		serviceName := orDefault(point.Metric["service_name"], exceptionUnknownLabel)
		spanName := orDefault(point.Metric["span_name"], exceptionUnknownLabel)
		spanKind := orDefault(point.Metric["span_kind"], "UNKNOWN")

		var count float64
		if len(point.Value) > 1 {
			count = parsePromNumber(point.Value[1])
		}

		deploymentEnvironment := point.Metric["env"]
		if deploymentEnvironment == "" {
			deploymentEnvironment = args.Env
		}

		aggregates = append(aggregates, exceptionAggregate{
			ExceptionType:         exceptionType,
			ServiceName:           serviceName,
			SpanName:              spanName,
			SpanKind:              spanKind,
			DeploymentEnvironment: deploymentEnvironment,
			Count:                 count,
			SeriesKey:             exceptionSeriesKey(point.Metric),
		})
	}

	sort.SliceStable(aggregates, func(i, j int) bool {
		if aggregates[i].Count == aggregates[j].Count {
			return aggregates[i].ExceptionType < aggregates[j].ExceptionType
		}
		return aggregates[i].Count > aggregates[j].Count
	})

	matchedCount := len(aggregates)
	if len(aggregates) > limit {
		aggregates = aggregates[:limit]
	}

	dlBuilder := deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID)
	isAllEnvs := args.Env == ""
	seenByKey := <-seenResult

	rows := make([]ExceptionRow, 0, len(aggregates))
	for _, exceptionData := range aggregates {
		identity := identifyException(exceptionData, isAllEnvs)
		row := ExceptionRow{
			Fingerprint:           identity.Fingerprint,
			ExceptionID:           identity.ID,
			URL:                   dlBuilder.BuildExceptionLink(startMs, endMs, exceptionLinkRow(exceptionData)),
			ServiceName:           exceptionData.ServiceName,
			SpanName:              exceptionData.SpanName,
			ExceptionType:         exceptionData.ExceptionType,
			DeploymentEnvironment: exceptionData.DeploymentEnvironment,
			SpanKind:              exceptionData.SpanKind,
			Count:                 exceptionData.Count,
		}
		if seen, ok := seenByKey[exceptionData.SeriesKey]; ok {
			row.FirstSeen = seen.First.Truncate(time.Second).Format(time.RFC3339)
			row.LastSeen = seen.Last.Truncate(time.Second).Format(time.RFC3339)
		}
		rows = append(rows, row)
	}

	return ExceptionsQueryResult{
		Exceptions:   rows,
		MatchedCount: matchedCount,
		StartTime:    startTime,
		EndTime:      endTime,
	}, nil
}

// NewGetExceptionsHandler creates a handler for getting exceptions
func NewGetExceptionsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetExceptionsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetExceptionsArgs) (*mcp.CallToolResult, any, error) {
		queried, err := QueryExceptions(ctx, client, cfg, args)
		if queried.ToolError != nil {
			return queried.ToolError, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}

		startTime := queried.StartTime
		endTime := queried.EndTime
		startMs := startTime.UnixMilli()
		endMs := endTime.UnixMilli()
		matchedCount := queried.MatchedCount
		dlBuilder := deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID)

		exceptions := make([]map[string]interface{}, 0, len(queried.Exceptions))
		for _, item := range queried.Exceptions {
			row := map[string]interface{}{
				"fingerprint":            item.Fingerprint,
				"exception_id":           item.ExceptionID,
				"url":                    item.URL,
				"service_name":           item.ServiceName,
				"span_name":              item.SpanName,
				"exception_type":         item.ExceptionType,
				"deployment_environment": item.DeploymentEnvironment,
				"span_kind":              item.SpanKind,
				"count":                  item.Count,
			}
			if item.FirstSeen != "" {
				row["first_seen"] = item.FirstSeen
				row["last_seen"] = item.LastSeen
				if firstSeen, parseErr := time.Parse(time.RFC3339, item.FirstSeen); parseErr == nil {
					if lastSeen, parseErr := time.Parse(time.RFC3339, item.LastSeen); parseErr == nil {
						if local := utils.ProjectedTime(req, firstSeen); local != "" {
							row["first_seen_local"] = local
							row["last_seen_local"] = utils.ProjectedTime(req, lastSeen)
						}
					}
				}
			}
			exceptions = append(exceptions, row)
		}

		// Format response
		responseData := map[string]interface{}{
			"exceptions":    exceptions,
			"count":         len(exceptions),
			"matched_count": matchedCount,
			"start_time":    startTime.Format(time.RFC3339Nano),
			"end_time":      endTime.Format(time.RFC3339Nano),
		}
		if local := utils.ProjectedTime(req, startTime); local != "" {
			responseData["start_time_local"] = local
			responseData["end_time_local"] = utils.ProjectedTime(req, endTime)
			responseData["l9_time"] = utils.TimeProjectionMetadata(req, startTime)
		}
		if len(exceptions) == 0 {
			responseData["hint"] = exceptionEmptyAdvice(args, startTime, endTime)
		} else if matchedCount > len(exceptions) {
			responseData["hint"] = utils.TruncatedResultAdvice(utils.TruncatedResultOptions{
				Subject:  "exceptions",
				Returned: len(exceptions),
				Total:    matchedCount,
			})
		}

		jsonData, err := json.Marshal(responseData)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		// Build deep link URL
		dashboardURL := dlBuilder.BuildExceptionsLink(deeplink.ExceptionsLinkOptions{
			FromMs:      startMs,
			ToMs:        endMs,
			ServiceName: args.ServiceName,
			Env:         args.Env,
		})
		var meta mcp.Meta
		if dashboardURL != "" {
			meta = deeplink.ToMeta(dashboardURL)
		}

		return &mcp.CallToolResult{
			Meta: meta,
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(jsonData),
				},
			},
		}, nil, nil
	}
}

func normalizeExceptionWindow(start, end time.Time) (time.Time, time.Time, error) {
	normalizedStart := start.Truncate(time.Second)
	if normalizedStart.Before(start) {
		normalizedStart = normalizedStart.Add(time.Second)
	}
	end = end.Truncate(time.Second)
	if !end.After(normalizedStart) {
		return time.Time{}, time.Time{}, fmt.Errorf("exception query window must contain at least one whole second")
	}
	return normalizedStart, end, nil
}

func buildExceptionBaseFilter(args GetExceptionsArgs) string {
	matchers := make([]string, 0, 3)

	if args.ServiceName != "" {
		matchers = append(matchers, fmt.Sprintf("service_name=~'%s'", escapePromQLLabelValue(args.ServiceName)))
	}

	if args.SpanName != nil && *args.SpanName != "" {
		matchers = append(matchers, fmt.Sprintf("span_name=~'%s'", escapePromQLLabelValue(*args.SpanName)))
	}

	if args.Env != "" {
		matchers = append(matchers, fmt.Sprintf("env=~'%s'", escapePromQLLabelValue(args.Env)))
	}

	return strings.Join(matchers, ", ")
}

func buildExceptionsPromQL(baseFilter string, rangeSelector string) string {
	selector := baseFilter
	if selector != "" {
		selector += ", "
	}
	selector += "exception_type!=''"

	return fmt.Sprintf(`
		sum by (exception_type, service_name, span_name, span_kind, env) (
			sum_over_time(trace_endpoint_count{%s}[%s])
		) or
		sum by (exception_type, service_name, span_name, span_kind, env) (
			sum_over_time(trace_client_count{%s}[%s])
		) or
		sum by (exception_type, service_name, span_name, span_kind, env) (
			sum_over_time(trace_internal_count{%s}[%s])
		)
	`, selector, rangeSelector, selector, rangeSelector, selector, rangeSelector)
}

func parsePromNumber(raw any) float64 {
	switch value := raw.(type) {
	case float64:
		return value
	case float32:
		return float64(value)
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case json.Number:
		f, err := value.Float64()
		if err == nil {
			return f
		}
	case string:
		f, err := strconv.ParseFloat(value, 64)
		if err == nil {
			return f
		}
	}

	return 0
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func escapePromQLLabelValue(value string) string {
	if value == "" {
		return value
	}

	var out string
	if promQLRegexSpecialChars.MatchString(value) {
		promQLEscaped := promQLRegexSpecialChars.ReplaceAllStringFunc(value, func(match string) string {
			return `\` + match
		})

		// Match the frontend builder: the query is serialized to JSON before it
		// reaches the API, so existing backslashes must be doubled here.
		// PromQL-string unescaping consumes one backslash layer, so regex
		// escapes emit two backslashes on the wire (e.g. \\- -> \- in RE2).
		out = strings.ReplaceAll(promQLEscaped, `\`, `\\`)
	} else {
		out = value
	}

	// Single quote is the matcher delimiter, not a regex special char. It must
	// emit exactly one backslash on the wire (\' -> '), so escape it AFTER the
	// doubling step above so the inserted backslash is not doubled. Doing it
	// before (or routing ' through the regex class) would yield \\', which the
	// Prometheus parser rejects.
	return strings.ReplaceAll(out, "'", `\'`)
}
