package loops

import (
	"context"
	"net/http"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const alertInvestigationTemplate = "investigate-last9-alert"

type CreateAlertInvestigationLoopArgs struct {
	Params          map[string]any `json:"params,omitempty" jsonschema:"Template field overrides for investigate-last9-alert (exact names from list_loop_templates); never invent Slack channels or recipients"`
	Name            string         `json:"name,omitempty" jsonschema:"Optional loop display name"`
	ClientRequestID string         `json:"client_request_id,omitempty" jsonschema:"Optional idempotency key; reuse only to retry this create. Omit if the API rejects it"`
}

func NewCreateAlertInvestigationLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateAlertInvestigationLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateAlertInvestigationLoopArgs) (*mcp.CallToolResult, any, error) {
		return createLoop(ctx, client, cfg, CreateLoopArgs{
			TemplateSlug:    alertInvestigationTemplate,
			Params:          args.Params,
			Name:            args.Name,
			ClientRequestID: args.ClientRequestID,
		})
	}
}
