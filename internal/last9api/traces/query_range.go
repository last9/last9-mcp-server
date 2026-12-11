package traces

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"last9-mcp/internal/last9api"
)

const pathQueryRange = "/cat/api/traces/v2/query_range/json"

const opQueryRange = "trace data query"

type QueryRangeInput struct {
	Pipeline any
	StartMs  int64
	EndMs    int64
	Limit    int
}

// QueryRange calls POST /cat/api/traces/v2/query_range/json.
func QueryRange(ctx context.Context, c *last9api.Client, in QueryRangeInput) ([]byte, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	q := url.Values{}
	q.Set("direction", "backward")
	q.Set("start", strconv.FormatInt(in.StartMs/1000, 10))
	q.Set("end", strconv.FormatInt(in.EndMs/1000, 10))
	q.Set("limit", strconv.Itoa(limit))
	q.Set("order", "Timestamp")
	var body []byte
	req := last9api.Request{
		Method: http.MethodPost,
		Path:   pathQueryRange,
		Body:   map[string]any{"pipeline": in.Pipeline},
	}
	err := c.Do(ctx, opQueryRange, req, &body, last9api.WithQuery(q), last9api.WithRegionQuery())
	return body, err
}
