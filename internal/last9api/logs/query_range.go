package logs

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const pathQueryRange = "/logs/api/v2/query_range/json"

type QueryRangeInput struct {
	Pipeline any
	StartMs  int64
	EndMs    int64
	Limit    int
	Index    string
}

type QueryRangeOption func(*queryRangeOptions)

type queryRangeOptions struct{ propagateDeadline bool }

func WithDeadlinePropagation() QueryRangeOption {
	return func(o *queryRangeOptions) { o.propagateDeadline = true }
}

// QueryRange calls POST /logs/api/v2/query_range/json.
func QueryRange(ctx context.Context, c *last9api.Client, in QueryRangeInput, options ...QueryRangeOption) (*http.Response, error) {
	index, err := utils.NormalizeLogIndex(in.Index)
	if err != nil {
		return nil, err
	}
	q := url.Values{
		"direction": {"backward"},
		"start":     {strconv.FormatInt(in.StartMs/1000, 10)},
		"end":       {strconv.FormatInt(in.EndMs/1000, 10)},
	}
	if in.Limit > 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	if index != "" {
		q.Set("index", index)
	}
	req := last9api.Request{Method: http.MethodPost, Path: pathQueryRange, Body: map[string]any{"pipeline": in.Pipeline}}
	opts := []last9api.Option{
		last9api.WithQuery(q), last9api.WithRegionQuery(),
		last9api.WithTransportErrorPrefix("HTTP request failed"),
	}
	var endpointOptions queryRangeOptions
	for _, option := range options {
		option(&endpointOptions)
	}
	if endpointOptions.propagateDeadline {
		opts = append(opts, last9api.WithDeadlineHeader(constants.LogToolTimeoutBudget))
	}
	return c.DoResponse(ctx, "logs query", req, opts...)
}
