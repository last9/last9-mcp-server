package loops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

// UpdateLifecycleInput is the PATCH body; nil fields are left unchanged.
// Wire names match automations (camelCase); expectedVersion is required for behavioural changes.
type UpdateLifecycleInput struct {
	Status          *string `json:"status,omitempty"`
	Enabled         *bool   `json:"enabled,omitempty"`
	ActionMode      *string `json:"actionMode,omitempty"`
	ExpectedVersion int64   `json:"expectedVersion"`
}

// UpdateLoopLifecycle calls PATCH /loops/loops/{id}, then re-reads the loop.
func UpdateLoopLifecycle(ctx context.Context, c *last9api.Client, id string, in UpdateLifecycleInput) (*Detail, error) {
	const op = "update loop lifecycle"
	path := fmt.Sprintf(pathLoopByID, url.PathEscape(id))
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPatch, Path: path, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	raw = unwrapObject(raw, "loop", "automation")
	var ack struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &ack) != nil || ack.ID == "" {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain the loop"))
	}
	detail, err := GetLoop(ctx, c, id)
	if err != nil {
		return nil, utils.MarkUnusableWriteResponse(fmt.Errorf("%s: updated loop but re-read failed: %w", op, err))
	}
	return detail, nil
}
