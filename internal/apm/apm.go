package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"golang.org/x/sync/errgroup"
)

// firstNonEmpty returns the first non-empty string, enabling canonical-wins
// resolution between a canonical param and its alias.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

type apiPromInstantResp []struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}

// Input structs for MCP SDK handlers

type ServiceDependencyGraphArgs struct {
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start, default end minus lookback"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end, default start plus lookback or now"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, default 60). Ignored with both bounds."`
	Env             string  `json:"env,omitempty" jsonschema:"Exact env or ^name$. Empty or .* means all. For regex use get_service_summary."`
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Service to inspect"`
}

func resolveTimeRange(startTimeISO, endTimeISO string, lookbackMinutes float64) (int64, int64, error) {
	params := map[string]interface{}{}
	if startTimeISO != "" {
		params["start_time_iso"] = startTimeISO
	}
	if endTimeISO != "" {
		params["end_time_iso"] = endTimeISO
	}
	if lookbackMinutes != 0 {
		params["lookback_minutes"] = lookbackMinutes
	}

	startTime, endTime, err := utils.GetTimeRange(params, utils.DefaultLookbackMinutes)
	if err != nil {
		return 0, 0, err
	}

	return startTime.Unix(), endTime.Unix(), nil
}

type TimeSeriesPoint struct {
	Timestamp uint64  `json:"timestamp"`
	Value     float64 `json:"value"`
}

type TimeSeries struct {
	Metric map[string]string `json:"metric"`
	Values []TimeSeriesPoint `json:"values"`
}

type PromRangeResponse struct {
	Metric map[string]string `json:"metric"`
	Values [][]any           `json:"values"`
}

type PromInstantResponse struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value" jsonschema:"Pair of Unix timestamp in seconds and sample value"`
}

func parsePromTimeSeries(respBody []byte) ([]TimeSeries, error) {
	var promResp []PromRangeResponse
	var resp []TimeSeries
	if err := json.Unmarshal(respBody, &promResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal Prometheus response: %w", err)
	}
	// Convert Prometheus response to TimeSeries format
	for _, r := range promResp {
		series := TimeSeries{
			Metric: r.Metric,
			Values: make([]TimeSeriesPoint, 0, len(r.Values)),
		}
		for _, v := range r.Values {
			if len(v) != 2 {
				return nil, fmt.Errorf("invalid value format in Prometheus response: %v", v)
			}
			if ts, ok := v[0].(float64); ok {
				if valStr, ok := v[1].(string); ok {
					val, err := strconv.ParseFloat(valStr, 64)
					if err != nil {
						return nil, fmt.Errorf("failed to parse value: %w", err)
					}
					point := TimeSeriesPoint{
						Timestamp: uint64(ts),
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
		resp = append(resp, series)
	}
	return resp, nil
}

// resolveDatasourceCfg returns a copy of cfg with Prometheus credentials overridden
// to those of the named datasource. If datasourceName is empty the original cfg is
// returned unchanged. Returns an error when the name is non-empty but not found.
func resolveDatasourceCfg(cfg models.Config, datasourceName string) (models.Config, error) {
	if datasourceName == "" {
		return cfg, nil
	}
	ds, ok := cfg.ResolveDatasource(datasourceName)
	if !ok {
		return cfg, fmt.Errorf("datasource %q not found", datasourceName)
	}
	if ds.ReadURL == "" || ds.Username == "" || ds.Password == "" || ds.Region == "" {
		return cfg, fmt.Errorf("datasource %q is missing required Prometheus configuration", datasourceName)
	}
	cfg.PrometheusReadURL = ds.ReadURL
	cfg.PrometheusUsername = ds.Username
	cfg.PrometheusPassword = ds.Password
	cfg.Region = ds.Region
	cfg.ClusterID = ds.ClusterID
	return cfg, nil
}

func promErr(resp *http.Response, op string) error {
	return utils.NewUpstreamHTTPError(resp, op)
}

const (
	// Cap per-call fanout so all independent ops-summary/dep-graph queries run
	// in one round-trip while bounding goroutines and upstream burst pressure.
	promInstantQueryLimit = 12
	maxPromDrainBytes     = 64 << 10
)

type promInstantFetcher struct {
	client  *http.Client
	cfg     models.Config
	op      string
	endTime int64
}

func (f promInstantFetcher) fetch(ctx context.Context, query string) (apiPromInstantResp, error) {
	httpResp, err := utils.MakePromInstantAPIQuery(ctx, f.client, query, f.endTime, f.cfg)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, maxPromDrainBytes))
		_ = httpResp.Body.Close()
	}()
	if httpResp.StatusCode != http.StatusOK {
		return nil, promErr(httpResp, f.op)
	}
	var parsed apiPromInstantResp
	if err := json.NewDecoder(httpResp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("failed to decode Prometheus response: %w", err)
	}
	return parsed, nil
}

func (f promInstantFetcher) fetchAll(ctx context.Context, queries []string) ([]apiPromInstantResp, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	results := make([]apiPromInstantResp, len(queries))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(promInstantQueryLimit)
	for i, query := range queries {
		g.Go(func() error {
			resp, err := f.fetch(gctx, query)
			if err != nil {
				return err
			}
			results[i] = resp
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return results, nil
}
