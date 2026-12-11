package logs

import (
	"context"
	"net/http"

	"last9-mcp/internal/last9api"
)

const pathPhysicalIndexSettings = "/logs_settings/physical_indexes"

type PhysicalIndex struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type listPhysicalIndexesResponse struct {
	Properties []PhysicalIndex `json:"properties"`
}

// ListPhysicalIndexes calls GET /logs_settings/physical_indexes.
func ListPhysicalIndexes(ctx context.Context, c *last9api.Client) ([]PhysicalIndex, error) {
	var resp listPhysicalIndexesResponse
	req := last9api.Request{Method: http.MethodGet, Path: pathPhysicalIndexSettings}
	if err := c.Do(ctx, "physical index settings", req, &resp, last9api.WithRegionQuery(), last9api.WithRequiredBody()); err != nil {
		return nil, err
	}
	return resp.Properties, nil
}
