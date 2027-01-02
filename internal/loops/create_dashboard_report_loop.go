package loops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	apidashboards "last9-mcp/internal/last9api/dashboards"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const dashboardReportTemplate = "daily-last9-dashboard-report"

type CreateDashboardReportLoopArgs struct {
	Params          map[string]any `json:"params,omitempty" jsonschema:"Template field overrides for daily-last9-dashboard-report (exact names from list_loop_templates); never invent Slack channels or recipients"`
	Name            string         `json:"name,omitempty" jsonschema:"Optional loop display name"`
	ClientRequestID string         `json:"client_request_id,omitempty" jsonschema:"Optional idempotency key; reuse only to retry this create. Omit if the API rejects it"`
}

func NewCreateDashboardReportLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateDashboardReportLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateDashboardReportLoopArgs) (*mcp.CallToolResult, any, error) {
		// Block only on a definitive 400/404 so a draft never points at a missing
		// dashboard; other read failures (403, 5xx) leave validation to the Loops API.
		if dashID := dashboardIDFromParams(args.Params); dashID != "" && strings.TrimSpace(cfg.Region) != "" {
			if _, err := apidashboards.GetDashboard(ctx, last9api.NewClient(client, cfg), dashID); err != nil {
				var upstream *utils.UpstreamHTTPError
				if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusNotFound || upstream.StatusCode == http.StatusBadRequest) {
					return utils.ToolErrorResult(fmt.Sprintf("dashboard %q not found or invalid; call list_dashboards to find a valid dashboard ID", dashID)), nil, nil
				}
			}
		}
		return createLoop(ctx, client, cfg, CreateLoopArgs{
			TemplateSlug:    dashboardReportTemplate,
			Params:          args.Params,
			Name:            args.Name,
			ClientRequestID: args.ClientRequestID,
		})
	}
}

func dashboardIDFromParams(params map[string]any) string {
	for _, key := range []string{"dashboardId", "dashboard_id"} {
		if raw, ok := params[key].(string); ok {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}
