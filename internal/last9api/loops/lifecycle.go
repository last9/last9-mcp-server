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
type UpdateLifecycleInput struct {
	Status     *string `json:"status,omitempty"`
	Enabled    *bool   `json:"enabled,omitempty"`
	ActionMode *string `json:"action_mode,omitempty"`
	Version    int64   `json:"version"`
}

// UpdateLoopLifecycle calls PATCH /loops/{id}.
func UpdateLoopLifecycle(ctx context.Context, c *last9api.Client, id string, in UpdateLifecycleInput) (*Summary, error) {
	const op = "update loop lifecycle"
	path := fmt.Sprintf(pathLoopByID, url.PathEscape(id))
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPatch, Path: path, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	var w wireLoop
	if json.Unmarshal(raw, &w) != nil || w.ID == "" {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain the loop"))
	}
	summary := w.toSummary()
	return &summary, nil
}
