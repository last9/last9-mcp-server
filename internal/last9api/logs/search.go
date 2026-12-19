package logs

import (
	"context"
	"net/http"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const pathSearch = "/logs/query"

const MaxSearchSampleSize = 5000

type SearchInput struct {
	Pipeline  any
	StartMs   int64
	EndMs     int64
	Limit     int
	Index     string
	Direction string
}

// Search calls POST /logs/query.
func Search(ctx context.Context, c *last9api.Client, op string, in SearchInput) (*http.Response, error) {
	index, err := utils.NormalizeLogIndex(in.Index)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"region": c.Region(), "start": in.StartMs / 1000, "end": in.EndMs / 1000, "pipeline": in.Pipeline,
	}
	if index != "" {
		body["index"] = index
	}
	if in.Direction != "" {
		body["direction"] = in.Direction
	}
	if in.Limit > 0 {
		body["limit"] = min(in.Limit, MaxSearchSampleSize)
	}
	return c.DoResponse(ctx, op, last9api.Request{Method: http.MethodPost, Path: pathSearch, Body: body},
		last9api.WithDeadlineHeader(constants.LogToolTimeoutBudget),
		last9api.WithTransportErrorPrefix("HTTP request failed"))
}
