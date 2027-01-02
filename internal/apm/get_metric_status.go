package apm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GetMetricStatusArgs struct {
	Metric        string  `json:"metric" jsonschema:"(Required) Metric or PromQL selector"`
	WindowMinutes float64 `json:"window_minutes" jsonschema:"(Required) Minutes (min 1). Cover several emission intervals."`
	Datasource    string  `json:"datasource,omitempty" jsonschema:"Omit for default. Near misses use the closest match, reported separately."`
}

type GetMetricStatusResult struct {
	Live                 bool    `json:"live"`
	SeriesCount          int     `json:"series_count"`
	LastSampleAgeSeconds float64 `json:"last_sample_age_seconds"`
	// Null, never 0, when the window holds too few samples to infer a cadence.
	InferredIntervalSeconds *float64 `json:"inferred_interval_seconds"`
	SuggestedWindow         string   `json:"suggested_window"`
	Note                    string   `json:"note,omitempty"`
}

func NewGetMetricStatusHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetMetricStatusArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetMetricStatusArgs) (*mcp.CallToolResult, any, error) {
		if err := validateGetMetricStatusArgs(args); err != nil {
			return nil, nil, err
		}
		choice, err := chooseDatasource(cfg, args.Datasource)
		if err != nil {
			return nil, nil, err
		}
		if choice.candidates != nil {
			return ambiguousDatasourceResult(args.Datasource, choice), nil, nil
		}
		endTime := utils.Now().UTC().Unix()
		probe := metricStatusRequest{Args: args, EndTime: endTime}
		status, err := computeGetMetricStatus(ctx, client, choice.cfg, probe)
		if err != nil {
			return nil, nil, err
		}
		note := ""
		if !status.Live {
			resolved, resolveErr := resolveEmptyMetric(ctx, client, choice.cfg, metricNameScope{query: args.Metric, start: endTime - int64(args.WindowMinutes*60), end: endTime})
			if resolveErr != nil {
				return nil, nil, resolveErr
			}
			if resolved.refusal != nil {
				return withDatasourceNote(resolved.refusal, choice.note), nil, nil
			}
			if resolved.query != args.Metric {
				probe.Args.Metric = resolved.query
				status, err = computeGetMetricStatus(ctx, client, choice.cfg, probe)
				if err != nil {
					return nil, nil, err
				}
				note = resolved.note
			}
		}
		// HTML escaping would show the note's <fragment> placeholder as <fragment>.
		var payload bytes.Buffer
		enc := json.NewEncoder(&payload)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(status); err != nil {
			return nil, nil, fmt.Errorf("failed to marshal get_metric_status response: %w", err)
		}
		startTime := endTime - int64(math.Round(args.WindowMinutes*60))
		res := withDatasourceNote(withDatasourceNote(&mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSuffix(payload.String(), "\n")}},
		}, choice.note), note)
		return withMetricsLink(res, choice.cfg, metricsLink{
			StartSec: startTime,
			EndSec:   endTime,
			Query:    metricSelector(strings.TrimSpace(probe.Args.Metric)),
		}), nil, nil
	}
}

func validateGetMetricStatusArgs(args GetMetricStatusArgs) error {
	if strings.TrimSpace(args.Metric) == "" {
		return fmt.Errorf("metric is required")
	}
	if args.WindowMinutes < 1 {
		return fmt.Errorf("window_minutes must be at least 1")
	}
	return nil
}

// metricStatusRequest is one get_metric_status evaluation: the tool arguments
// and the end time every probe (and the result link) shares.
type metricStatusRequest struct {
	Args    GetMetricStatusArgs
	EndTime int64
}

func computeGetMetricStatus(ctx context.Context, client *http.Client, queryCfg models.Config, req metricStatusRequest) (GetMetricStatusResult, error) {
	args, endTime := req.Args, req.EndTime
	metric := strings.TrimSpace(args.Metric)
	dur := promDurationFromMinutes(args.WindowMinutes)
	sel := metricSelector(metric)

	countQuery := fmt.Sprintf("count(last_over_time(%s[%s]))", sel, dur)
	seriesCount, err := queryInstantScalar(ctx, client, queryCfg, countQuery, endTime)
	if err != nil {
		return GetMetricStatusResult{}, err
	}
	if seriesCount <= 0 {
		return GetMetricStatusResult{
			Live:        false,
			SeriesCount: 0,
			Note:        fmt.Sprintf("No series matched `%s` in the last %s: either it emits less often than that (widen `window_minutes`) or the name is wrong (check it with `prometheus_label_values`, label `__name__`, `match_query` such as `{__name__=~\".*<fragment>.*\"}`).", sel, dur),
		}, nil
	}

	ageQuery := fmt.Sprintf("time() - timestamp(%s[%s])", sel, dur)
	var (
		ages     []float64
		interval *float64
	)
	err = utils.RunOrdered(ctx,
		func(ctx context.Context) error {
			var err error
			ages, _, err = queryInstantValues(ctx, client, queryCfg, ageQuery, endTime)
			return err
		},
		func(ctx context.Context) error {
			var err error
			interval, err = inferIntervalSeconds(ctx, client, queryCfg, sel, dur, endTime)
			return err
		},
	)
	if err != nil {
		return GetMetricStatusResult{}, err
	}
	lastAge := minPositiveOrZero(ages)

	status := GetMetricStatusResult{
		Live:                    true,
		SeriesCount:             int(math.Round(seriesCount)),
		LastSampleAgeSeconds:    lastAge,
		InferredIntervalSeconds: interval,
	}
	if interval == nil {
		status.SuggestedWindow = suggestWindow(lastAge, 0)
		status.Note = fmt.Sprintf("Too few samples in the last %s to infer cadence, so inferred_interval_seconds is null; widen `window_minutes` to cover several emissions.", dur)
	} else {
		status.SuggestedWindow = suggestWindow(lastAge, *interval)
	}
	return status, nil
}

func metricSelector(metric string) string {
	if strings.ContainsAny(metric, "{}()") {
		return metric
	}
	return fmt.Sprintf(`{__name__="%s"}`, utils.EscapePromQLLabel(metric))
}

func promDurationFromMinutes(minutes float64) string {
	if minutes <= 0 {
		return "1m"
	}
	if minutes == math.Trunc(minutes) {
		m := int64(minutes)
		if m%(24*60) == 0 {
			return fmt.Sprintf("%dd", m/(24*60))
		}
		if m%60 == 0 {
			return fmt.Sprintf("%dh", m/60)
		}
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%sm", strconv.FormatFloat(minutes, 'f', -1, 64))
}

func queryInstantScalar(ctx context.Context, client *http.Client, cfg models.Config, query string, endTime int64) (float64, error) {
	vals, complete, err := queryInstantValues(ctx, client, cfg, query, endTime)
	if err != nil {
		return 0, err
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	// Discarded samples cannot establish absence, even alongside a valid zero.
	if sum <= 0 && !complete {
		return 0, fmt.Errorf("metric count response contains invalid samples; cannot establish absence")
	}
	return sum, nil
}

func queryInstantValues(ctx context.Context, client *http.Client, cfg models.Config, query string, endTime int64) ([]float64, bool, error) {
	series, err := prom.QueryInstant(ctx, last9api.NewClient(client, cfg), prom.QueryInstantInput{
		Datasource: prom.Datasource{ReadURL: cfg.PrometheusReadURL, Username: cfg.PrometheusUsername, Password: cfg.PrometheusPassword},
		Query:      query,
		Timestamp:  endTime,
	})
	if err != nil {
		return nil, false, err
	}
	complete := true
	out := make([]float64, 0, len(series))
	for _, s := range series {
		v, err := parsePromInstantValue(s.Value)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			complete = false
			continue
		}
		out = append(out, v)
	}
	return out, complete, nil
}

func inferIntervalSeconds(ctx context.Context, client *http.Client, cfg models.Config, sel, dur string, endTime int64) (*float64, error) {
	vals, _, err := queryInstantValues(ctx, client, cfg, fmt.Sprintf("scrape_interval(%s[%s])", sel, dur), endTime)
	if err != nil {
		return nil, err
	}
	median := medianFloat(vals)
	if median <= 0 {
		return nil, nil
	}
	return &median, nil
}

func medianFloat(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[mid-1] + sorted[mid]) / 2
	}
	return sorted[mid]
}

func minPositiveOrZero(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	min := vals[0]
	for _, v := range vals[1:] {
		if v < min {
			min = v
		}
	}
	if min < 0 {
		return 0
	}
	return min
}

// High-cadence metrics keep Grafana's $__interval; slow emitters need a window
// that exceeds cadence (~3× max(age, interval)) so last_over_time does not go blank
// between samples — including right after a fresh emission when age ≪ cadence.
func suggestWindow(lastSampleAgeSeconds, inferredIntervalSeconds float64) string {
	const liveCadenceSeconds = 5 * 60
	if inferredIntervalSeconds > 0 && inferredIntervalSeconds <= liveCadenceSeconds {
		return "$__interval"
	}
	if inferredIntervalSeconds <= 0 && lastSampleAgeSeconds > 0 && lastSampleAgeSeconds <= liveCadenceSeconds {
		return "$__interval"
	}
	basis := math.Max(lastSampleAgeSeconds, inferredIntervalSeconds)
	if basis <= 0 {
		return "$__interval"
	}
	return formatSuggestedDuration(math.Ceil(basis * 3))
}

func formatSuggestedDuration(seconds float64) string {
	sec := int64(math.Round(seconds))
	if sec < 1 {
		sec = 1
	}
	day := int64(24 * 60 * 60)
	hour := int64(60 * 60)
	minute := int64(60)
	if sec%day == 0 {
		return fmt.Sprintf("%dd", sec/day)
	}
	if sec >= day {
		days := int64(math.Ceil(float64(sec) / float64(day)))
		return fmt.Sprintf("%dd", days)
	}
	if sec%hour == 0 {
		return fmt.Sprintf("%dh", sec/hour)
	}
	if sec >= hour {
		hours := int64(math.Ceil(float64(sec) / float64(hour)))
		return fmt.Sprintf("%dh", hours)
	}
	if sec%minute == 0 {
		return fmt.Sprintf("%dm", sec/minute)
	}
	mins := int64(math.Ceil(float64(sec) / float64(minute)))
	return fmt.Sprintf("%dm", mins)
}
