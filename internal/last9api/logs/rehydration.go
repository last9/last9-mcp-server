package logs

import (
	"context"
	"net/http"

	"last9-mcp/internal/last9api"
)

const pathRehydration = "/logs_settings/rehydration"

type RehydrationIndex struct {
	ID        string `json:"id"`
	BlockName string `json:"block_name"`
	Status    string `json:"status"`
}

type listRehydrationIndexesResponse struct {
	Properties []RehydrationIndex `json:"properties"`
}

// ListRehydrationIndexes calls GET /logs_settings/rehydration.
func ListRehydrationIndexes(ctx context.Context, c *last9api.Client) ([]RehydrationIndex, error) {
	var resp listRehydrationIndexesResponse
	req := last9api.Request{Method: http.MethodGet, Path: pathRehydration}
	if err := c.Do(ctx, "rehydration index settings", req, &resp, last9api.WithRegionQuery(), last9api.WithRequiredBody()); err != nil {
		return nil, err
	}
	return resp.Properties, nil
}
