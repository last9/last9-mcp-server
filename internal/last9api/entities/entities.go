package entities

import (
	"context"
	"net/http"

	"last9-mcp/internal/last9api"
)

const pathEntities = "/entities"

type CreateEntityInput struct {
	Name         string `json:"name"`
	EntityClass  string `json:"entity_class"`
	DataSourceID string `json:"data_source_id,omitempty"`
}

type CreateEntityResponse struct {
	ID string `json:"id"`
}

// CreateEntity calls POST /entities.
func CreateEntity(ctx context.Context, c *last9api.Client, in CreateEntityInput) (CreateEntityResponse, error) {
	var out CreateEntityResponse
	if err := c.Do(ctx, "create entity", last9api.Request{Method: http.MethodPost, Path: pathEntities, Body: in}, &out); err != nil {
		return CreateEntityResponse{}, err
	}
	return out, nil
}
