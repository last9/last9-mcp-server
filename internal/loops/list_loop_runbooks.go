package loops

import (
	"context"
	"net/http"

	"last9-mcp/internal/last9api"
	apiloops "last9-mcp/internal/last9api/loops"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListLoopRunbooksArgs struct {
	Query string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matching id, name, slug, or summary"`
}

func NewListLoopRunbooksHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListLoopRunbooksArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ListLoopRunbooksArgs) (*mcp.CallToolResult, any, error) {
		items, err := apiloops.ListRunbooks(ctx, last9api.NewClient(client, cfg), args.Query)
		if err != nil {
			if apiloops.IsNotEnabled(err) {
				return utils.ToolErrorResult(err.Error()), nil, nil
			}
			return nil, nil, err
		}
		return jsonResult(map[string]any{"runbooks": withLoopLinks(cfg, items), "count": len(items)}, loopsIndexLink(cfg)), nil, nil
	}
}
