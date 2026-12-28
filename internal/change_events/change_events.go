package change_events

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TimeSeriesPoint represents a single data point in a time series
type TimeSeriesPoint struct {
	Timestamp      float64 `json:"timestamp"`
	Value          float64 `json:"value"`
	TimestampLocal string  `json:"timestamp_local,omitempty"`
}

// TimeSeries represents a time series with metric labels and values
type TimeSeries struct {
	Summary        string            `json:"summary,omitempty"`
	SummaryMissing bool              `json:"summary_missing,omitempty"`
	ChangeComment  string            `json:"change_comment,omitempty"`
	Metric         map[string]string `json:"metric"`
	Values         []TimeSeriesPoint `json:"values"`
}

// ExtractSummary returns the first non-empty human-readable summary attribute
// in precedence order: summary, title, commit_message.
func ExtractSummary(metric map[string]string) string {
	for _, key := range []string{"summary", "title", "commit_message"} {
		if value := strings.TrimSpace(metric[key]); value != "" {
			return value
		}
	}
	return ""
}

// ExtractChangeComment returns the first non-empty comment/reason attribute
// in precedence order: change_comment, comment.
func ExtractChangeComment(metric map[string]string) string {
	for _, key := range []string{"change_comment", "comment"} {
		if value := strings.TrimSpace(metric[key]); value != "" {
			return value
		}
	}
	return ""
}

type apiPromRangeResp []struct {
	Metric map[string]string `json:"metric"`
	Values [][]any           `json:"values"`
}

// GetChangeEventsArgs represents the input arguments for the get_change_events tool
type GetChangeEventsArgs struct {
	StartTimeISO    string `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start"`
	EndTimeISO      string `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end"`
	LookbackMinutes *int   `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, default 60)"`
	ServiceName     string `json:"service_name,omitempty" jsonschema:"Service name filter (optional)"`
	Env             string `json:"env,omitempty" jsonschema:"Environment filter (optional)"`
	EventName       string `json:"event_name,omitempty" jsonschema:"Exact match from available_event_names"`
}

// ChangeEventsQueryResult holds parsed change events and window metadata.
type ChangeEventsQueryResult struct {
	AvailableEventNames []string
	ChangeEvents        []TimeSeries
	StartTime           time.Time
	EndTime             time.Time
	Selectors           []string
}

// QueryChangeEvents fetches and parses change events for the given filter args.
func QueryChangeEvents(ctx context.Context, client *http.Client, cfg models.Config, args GetChangeEventsArgs) (ChangeEventsQueryResult, error) {
	if args.LookbackMinutes != nil && *args.LookbackMinutes < 1 {
		return ChangeEventsQueryResult{}, fmt.Errorf("lookback_minutes must be at least 1, got %d", *args.LookbackMinutes)
	}
	timeParams := map[string]interface{}{}
	if args.LookbackMinutes != nil {
		timeParams["lookback_minutes"] = *args.LookbackMinutes
	}
	if args.StartTimeISO != "" {
		timeParams["start_time_iso"] = args.StartTimeISO
	}
	if args.EndTimeISO != "" {
		timeParams["end_time_iso"] = args.EndTimeISO
	}

	startTime, endTime, err := utils.GetTimeRange(timeParams, utils.DefaultLookbackMinutes)
	if err != nil {
		return ChangeEventsQueryResult{}, err
	}
	startTimeParam := startTime.Unix()
	endTimeParam := endTime.Unix()

	api := last9api.NewClient(client, cfg)
	datasource := prom.Datasource{ReadURL: cfg.PrometheusReadURL, Username: cfg.PrometheusUsername, Password: cfg.PrometheusPassword}
	// The instant transport uses whole seconds. Cover both endpoints, then
	// discard any fringe samples outside the caller's precise bounds.
	evaluation := endTimeParam
	if endTime.Nanosecond() != 0 {
		evaluation++
	}
	queryEvents := func(selector string) ([]TimeSeries, error) {
		raw, err := prom.QueryInstantRaw(ctx, api, prom.QueryInstantInput{
			Datasource: datasource, Query: fmt.Sprintf("%s[%ds]", selector, evaluation-startTimeParam+1), Timestamp: evaluation,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to query change events: %w", err)
		}
		series, err := parseChangeEventsTimeSeries(raw, startTime, endTime)
		if err != nil {
			return nil, fmt.Errorf("failed to parse change events: %w", err)
		}
		return series, nil
	}

	selectors := changeEventSelectors(args)
	changeEvents := []TimeSeries{}
	for _, selector := range selectors {
		series, err := queryEvents(selector)
		if err != nil {
			return ChangeEventsQueryResult{}, err
		}
		changeEvents = append(changeEvents, series...)
	}
	return ChangeEventsQueryResult{
		AvailableEventNames: eventNames(changeEvents),
		ChangeEvents:        changeEvents,
		StartTime:           startTime,
		EndTime:             endTime,
		Selectors:           selectors,
	}, nil
}

func NewGetChangeEventsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetChangeEventsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetChangeEventsArgs) (*mcp.CallToolResult, any, error) {
		queried, err := QueryChangeEvents(ctx, client, cfg, args)
		if err != nil {
			return nil, nil, err
		}
		startTime := queried.StartTime
		endTime := queried.EndTime
		startTimeParam := startTime.Unix()
		endTimeParam := endTime.Unix()
		changeEvents := queried.ChangeEvents
		availableEventNames := queried.AvailableEventNames
		selectors := queried.Selectors

		result := map[string]any{
			"available_event_names": availableEventNames,
			"change_events":         changeEvents,
			"count":                 len(changeEvents),
			"time_range": map[string]any{
				"start": startTime.Format(time.RFC3339Nano),
				"end":   endTime.Format(time.RFC3339Nano),
			},
		}
		if local := utils.ProjectedTime(req, startTime); local != "" {
			result["time_range"].(map[string]any)["start_local"] = local
			result["time_range"].(map[string]any)["end_local"] = utils.ProjectedTime(req, endTime)
			result["l9_time"] = utils.TimeProjectionMetadata(req, startTime)
			for i := range changeEvents {
				for j := range changeEvents[i].Values {
					seconds, fraction := math.Modf(changeEvents[i].Values[j].Timestamp)
					instant := time.Unix(int64(seconds), int64(math.Round(fraction*float64(time.Second))))
					changeEvents[i].Values[j].TimestampLocal = utils.ProjectedTime(req, instant)
				}
			}
		}

		// Format the response as JSON
		resultJSON, err := json.Marshal(result)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal result: %w", err)
		}
		if len(resultJSON) > maxChangeEventsResponseBytes {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
				"Change events matched %d series and exceed the %d-byte response limit; narrow the time range or add service_name, env, or event_name. Do not retry the same request unchanged.",
				len(changeEvents), maxChangeEventsResponseBytes,
			)}}}, nil, nil
		}

		// The dashboard has no page that lists change events for a time range
		// (changeboards need a board id), so link the exact query in the
		// Metrics explorer: it lists each event series with its labels.
		dashboardURL := deeplink.NewBuilderForConfig(cfg).BuildMetricsLink(startTimeParam*1000, endTimeParam*1000, strings.Join(selectors, " or "))
		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(resultJSON),
				},
			},
		}, nil, nil
	}
}

const maxChangeEventsResponseBytes = 30000

func eventNames(events []TimeSeries) []string {
	names := make(map[string]struct{})
	for _, event := range events {
		if name := event.Metric["event_name"]; name != "" {
			names[name] = struct{}{}
		}
	}
	result := make([]string, 0, len(names))
	for name := range names {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

const (
	changeEventsMetric           = "last9_change_events"
	excludeBackupEvents          = `event_name!~"cold_storage_logs_backup|cold_storage_logs_backup_endtime|cold_storage_logs_backup_time_taken_in_sec|manual_rehydration_event"`
	excludeScheduledSearchEvents = `l9_event_name!~"last9_scheduled_search"`
)

func changeEventSelectors(args GetChangeEventsArgs) []string {
	matchers := []string{excludeBackupEvents, excludeScheduledSearchEvents}
	matchers = addFilter(matchers, "deployment_environment", args.Env)
	matchers = addFilter(matchers, "event_name", args.EventName)
	base := changeEventsMetric + "{" + strings.Join(matchers, ",")
	if args.ServiceName == "" {
		return []string{base + "}"}
	}
	quoted := `"` + utils.EscapePromQLLabel(args.ServiceName) + `"`
	return []string{base + ",service_name=" + quoted + "}", base + `,service_name="",service=` + quoted + "}"}
}

func addFilter(matchers []string, label, value string) []string {
	if value == "" {
		return matchers
	}
	return append(matchers, fmt.Sprintf(`%s="%s"`, label, utils.EscapePromQLLabel(value)))
}

// parseChangeEventsTimeSeries converts Prometheus response to TimeSeries format
func parseChangeEventsTimeSeries(respBody []byte, start, end time.Time) ([]TimeSeries, error) {
	var promResp apiPromRangeResp
	var resp []TimeSeries

	if err := json.Unmarshal(respBody, &promResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal Prometheus response: %w", err)
	}

	if promResp == nil {
		return nil, fmt.Errorf("missing sample matrix")
	}
	for _, r := range promResp {
		summary := ExtractSummary(r.Metric)
		series := TimeSeries{
			Summary:        summary,
			SummaryMissing: summary == "",
			ChangeComment:  ExtractChangeComment(r.Metric),
			Metric:         r.Metric,
			Values:         make([]TimeSeriesPoint, 0, len(r.Values)),
		}

		if r.Values == nil {
			return nil, fmt.Errorf("expected a matrix with sample values")
		}
		for _, v := range r.Values {
			if len(v) != 2 {
				return nil, fmt.Errorf("invalid value format in Prometheus response: %v", v)
			}

			if ts, ok := v[0].(float64); ok {
				sampleTime := time.UnixMilli(int64(math.Round(ts * 1000)))
				if sampleTime.Before(start) || sampleTime.After(end) {
					continue
				}
				if valStr, ok := v[1].(string); ok {
					val, err := strconv.ParseFloat(valStr, 64)
					if err != nil {
						return nil, fmt.Errorf("failed to parse value: %w", err)
					}

					point := TimeSeriesPoint{
						Timestamp: ts,
						Value:     val,
					}
					series.Values = append(series.Values, point)
				} else {
					return nil, fmt.Errorf("invalid value type in Prometheus response: %T", v[1])
				}
			} else {
				return nil, fmt.Errorf("invalid timestamp type in Prometheus response: %T", v[0])
			}
		}
		if len(series.Values) > 0 {
			resp = append(resp, series)
		}
	}

	return resp, nil
}
