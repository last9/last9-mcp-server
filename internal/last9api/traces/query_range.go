package traces

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"last9-mcp/internal/last9api"
)

const pathQueryRange = "/cat/api/traces/v2/query_range/json"

const opQueryRange = "trace query"

type QueryRangeInput struct {
	Pipeline any
	// Unix seconds.
	Start, End int64
	Limit      int
	// Zero leaves the response unbounded.
	MaxResponseBytes int64
}

// QueryRangeRow is one result item: Metric holds an aggregate row's values,
// and a filter-only pipeline's span rows are kept whole in Raw.
type QueryRangeRow struct {
	Metric map[string]any
	Raw    json.RawMessage
}

func (r *QueryRangeRow) UnmarshalJSON(b []byte) error {
	r.Raw = append(json.RawMessage(nil), b...)
	var agg struct {
		Metric map[string]any `json:"metric"`
	}
	if err := json.Unmarshal(b, &agg); err != nil {
		return err
	}
	r.Metric = agg.Metric
	return nil
}

// QueryRange calls POST /cat/api/traces/v2/query_range/json.
func QueryRange(ctx context.Context, c *last9api.Client, in QueryRangeInput) ([]QueryRangeRow, error) {
	q := url.Values{}
	q.Set("direction", "backward")
	q.Set("start", strconv.FormatInt(in.Start, 10))
	q.Set("end", strconv.FormatInt(in.End, 10))
	q.Set("limit", strconv.Itoa(in.Limit))
	q.Set("order", "Timestamp")
	opts := []last9api.Option{last9api.WithQuery(q), last9api.WithRegionQuery(), last9api.WithRequiredBody()}
	if in.MaxResponseBytes > 0 {
		opts = append(opts, last9api.WithMaxResponseBytes(in.MaxResponseBytes))
	}
	var resp struct {
		Data *struct {
			Result []QueryRangeRow `json:"result"`
		} `json:"data"`
	}
	req := last9api.Request{Method: http.MethodPost, Path: pathQueryRange, Body: map[string]any{"pipeline": in.Pipeline}}
	if err := c.Do(ctx, opQueryRange, req, &resp, opts...); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return nil, errors.New(opQueryRange + ": response missing data")
	}
	return resp.Data.Result, nil
}
