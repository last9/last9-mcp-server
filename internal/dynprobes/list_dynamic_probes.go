package dynprobes

import (
	"context"
	"net/http"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListDynamicProbesArgs struct{}

func NewListDynamicProbesHandler(client *http.Client, cfg models.Config) mcp.ToolHandlerFor[ListDynamicProbesArgs, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, _ ListDynamicProbesArgs) (*mcp.CallToolResult, any, error) {
		api, err := newAPIClient(client, cfg)
		if err != nil {
			return errResult(err), nil, nil
		}
		data, _, err := api.do(ctx, http.MethodGet, "/debug/probes", nil)
		if err != nil {
			return errResult(err), nil, nil
		}
		return jsonTextResult(data), nil, nil
	}
}
