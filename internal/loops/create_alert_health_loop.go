package loops

import (
	"context"
	"net/http"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const alertHealthTemplate = "daily-last9-alert-health-summary"

type CreateAlertHealthLoopArgs struct {
	Params          map[string]any `json:"params,omitempty" jsonschema:"Template field overrides for daily-last9-alert-health-summary (exact names from list_loop_templates); never invent Slack channels or recipients"`
	Name            string         `json:"name,omitempty" jsonschema:"Optional loop display name"`
	ClientRequestID string         `json:"client_request_id,omitempty" jsonschema:"Optional idempotency key; reuse only to retry this create. Omit if the API rejects it"`
}

func NewCreateAlertHealthLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateAlertHealthLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateAlertHealthLoopArgs) (*mcp.CallToolResult, any, error) {
		return createLoop(ctx, client, cfg, CreateLoopArgs{
			TemplateSlug:    alertHealthTemplate,
			Params:          args.Params,
			Name:            args.Name,
			ClientRequestID: args.ClientRequestID,
		})
	}
}
