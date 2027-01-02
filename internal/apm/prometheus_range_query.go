package apm

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type PromqlRangeQueryArgs struct {
	Query           string    `json:"query" jsonschema:"(Required) PromQL query to execute"`
	StartTimeISO    string    `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start or use lookback_minutes"`
	EndTimeISO      string    `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end, default now"`
	LookbackMinutes float64   `json:"lookback_minutes,omitempty" jsonschema:"Relative minutes (min 1, default 60)"`
	Step            RangeStep `json:"step,omitempty" jsonschema:"Seconds between returned samples; omitted or 0 uses the default resolution."`
	Datasource      string    `json:"datasource,omitempty" jsonschema:"Datasource name; omitted uses the default, a near miss its closest match (named in a second content block)."`
}

type MetricChartResult struct {
	Query        string       `json:"query"`
	StartTime    int64        `json:"start_time"`
	EndTime      int64        `json:"end_time"`
	Timezone     string       `json:"timezone,omitempty"`
	Unit         string       `json:"unit,omitempty"`
	Series       []TimeSeries `json:"series"`
	ReferenceURL string       `json:"reference_url,omitempty"`
}

func NewPromqlRangeQueryHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, PromqlRangeQueryArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args PromqlRangeQueryArgs) (*mcp.CallToolResult, any, error) {
		query := args.Query
		if query == "" {
			return nil, nil, fmt.Errorf("query is required")
		}

		startTimeParam, endTimeParam, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
		if err != nil {
			return nil, nil, err
		}
		window := endTimeParam - startTimeParam
		if err := validateRangeStep(int64(args.Step), window); err != nil {
			return nil, nil, err
		}

		choice, err := chooseDatasource(cfg, args.Datasource)
		if err != nil {
			return nil, nil, err
		}
		if choice.candidates != nil {
			return ambiguousDatasourceResult(args.Datasource, choice), []PromRangeResponse{}, nil
		}
		input := prom.QueryInput{
			Datasource: promDatasource(choice.cfg),
			Query:      query,
			Timestamp:  float64(endTimeParam),
			Window:     float64(window),
			Step:       int64(args.Step),
		}
		api := last9api.NewClient(client, choice.cfg)
		raw, err := prom.Query(ctx, api, input)
		note := ""
		if err == nil && emptyPromResult(raw) {
			resolved, resolveErr := resolveEmptyMetric(ctx, client, choice.cfg, metricNameScope{query: query, start: startTimeParam, end: endTimeParam})
			if resolveErr != nil {
				return nil, nil, resolveErr
			}
			if resolved.refusal != nil {
				return withDatasourceNote(resolved.refusal, choice.note), []PromRangeResponse{}, nil
			}
			if resolved.query != query {
				input.Query = resolved.query
				query = resolved.query
				raw, err = prom.Query(ctx, api, input)
				note = resolved.note
			}
		}
		res, out, err := promToolResult(raw, err, choice.note)
		if res != nil {
			res = withDatasourceNote(res, note)
		}
		res = withMetricsLink(res, choice.cfg, metricsLink{StartSec: startTimeParam, EndSec: endTimeParam, Query: query})
		if err == nil && res != nil && !res.IsError {
			if series, parseErr := parsePromTimeSeries(raw); parseErr == nil {
				plotted := finiteTimeSeries(series)
				chart := MetricChartResult{Query: query, StartTime: startTimeParam, EndTime: endTimeParam, Unit: sharedUnit(plotted), Series: plotted}
				if req != nil && req.Params != nil {
					chart.Timezone, _ = req.Params.Meta["last9/client-timezone"].(string)
				}
				if referenceURL, ok := res.Meta["reference_url"].(string); ok {
					chart.ReferenceURL = absoluteReferenceURL(choice.cfg.APIBaseURL, referenceURL)
				}
				res.StructuredContent = chart
			}
		}
		return res, out, err
	}
}

func absoluteReferenceURL(apiBaseURL, referenceURL string) string {
	parsed, err := url.Parse(referenceURL)
	if err != nil {
		return ""
	}
	base, err := url.Parse(apiBaseURL)
	if err != nil || base.Host == "" {
		return ""
	}
	parsed.Scheme = "https"
	parsed.Host = base.Host
	return parsed.String()
}

func finiteTimeSeries(series []TimeSeries) []TimeSeries {
	result := make([]TimeSeries, len(series))
	for i, item := range series {
		result[i] = TimeSeries{Metric: item.Metric, Values: make([]TimeSeriesPoint, 0, len(item.Values))}
		for _, point := range item.Values {
			if !math.IsNaN(point.Value) && !math.IsInf(point.Value, 0) {
				result[i].Values = append(result[i].Values, point)
			}
		}
	}
	return result
}

// sharedUnit returns the unit label every series with points agrees on, or ""
// when units differ or one is missing, since one query can mix measurements.
func sharedUnit(series []TimeSeries) string {
	unit, seen := "", false
	for _, item := range series {
		if len(item.Values) == 0 {
			continue
		}
		if seen && item.Metric["unit"] != unit {
			return ""
		}
		unit, seen = item.Metric["unit"], true
	}
	return unit
}

// Prometheus rejects a range query resolving to more than 11,000 points per series.
const promRangeMaxPoints = 11000

func validateRangeStep(step, window int64) error {
	switch {
	case step == 0:
		return nil
	case step < 0:
		return fmt.Errorf("step must be a positive number of seconds, or 0/omitted for the default resolution; got %d", step)
	case step > window:
		return fmt.Errorf("step %ds must be at most the %ds query window; lower step or widen the window", step, window)
	case window/step > promRangeMaxPoints:
		minStep := (window + promRangeMaxPoints - 1) / promRangeMaxPoints
		return fmt.Errorf("step %ds over a %ds window exceeds %d points per series; set step to at least %d seconds or narrow the window", step, window, promRangeMaxPoints, minStep)
	}
	return nil
}
