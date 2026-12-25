package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
)

// last9-api mounts the Automations proxy at /loops and forwards the rest to
// Automations /api/v1/*, so the Loops collection is /loops/loops.
const pathLoops = "/loops/loops"

// ListLoops calls GET /loops/loops.
func ListLoops(ctx context.Context, c *last9api.Client, query string) ([]Summary, error) {
	const op = "list loops"
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodGet, Path: pathLoops}, &raw, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	items, err := decodeSummaries(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return filterSummaries(items, query), nil
}

// ListRunbooks calls GET /loops/loops?runbooks=true and keeps loops whose
// runbook is enabled, filtered by id, name, slug, or summary. The opt-in check
// is repeated here because a backend that ignores ?runbooks=true returns every loop.
func ListRunbooks(ctx context.Context, c *last9api.Client, query string) ([]Summary, error) {
	const op = "list loop runbooks"
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodGet, Path: pathLoops + "?runbooks=true"}, &raw, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	items, err := decodeSummaries(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]Summary, 0, len(items))
	for _, item := range items {
		if item.Runbook == nil || !item.Runbook.Enabled {
			continue
		}
		if q == "" ||
			strings.Contains(strings.ToLower(item.ID), q) ||
			strings.Contains(strings.ToLower(item.Name), q) ||
			strings.Contains(strings.ToLower(item.Runbook.Slug), q) ||
			strings.Contains(strings.ToLower(item.Runbook.Summary), q) {
			out = append(out, item)
		}
	}
	return out, nil
}
