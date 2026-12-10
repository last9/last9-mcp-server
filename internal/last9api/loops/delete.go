package loops

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"last9-mcp/internal/last9api"
)

// DeleteLoop calls DELETE /loops/loops/{id}.
func DeleteLoop(ctx context.Context, c *last9api.Client, id string) error {
	path := fmt.Sprintf(pathLoopByID, url.PathEscape(id))
	return mapError(c.Do(ctx, "delete loop", last9api.Request{Method: http.MethodDelete, Path: path}, nil))
}
