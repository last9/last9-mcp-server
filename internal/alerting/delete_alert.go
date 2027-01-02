package alerting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/entities"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type DeleteAlertArgs struct {
	EntityID string `json:"entity_id" jsonschema:"(Required) Alert group/entity UUID that owns the rule"`
	ID       string `json:"id" jsonschema:"(Required) Alert rule UUID returned by get_alert_config"`
}

func NewDeleteAlertHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, DeleteAlertArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args DeleteAlertArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.EntityID) == "" {
			return utils.ToolErrorResult("entity_id is required"), nil, nil
		}
		if err := validateAlertRuleID(args.ID); err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}
		ctx, cancel := newAlertWriteContext(ctx)
		defer cancel()
		api := last9api.NewClient(client, cfg)
		lookupCtx, cancelLookup := newAlertWriteLookupContext(ctx)
		_, refusal, err := requireRuleInGroup(lookupCtx, api, args.EntityID, args.ID)
		cancelLookup()
		if refusal != nil || err != nil {
			if err != nil {
				if result, lookupErr := alertWriteLookupResult("delete_alert", lookupCtx, err); result != nil {
					return result, nil, lookupErr
				}
			}
			return refusal, nil, err
		}
		body, err := entities.DeleteAlertRule(ctx, api,
			entities.AlertRuleInput{EntityID: args.EntityID, RuleID: args.ID})
		if err != nil {
			var apiErr *utils.UpstreamHTTPError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
				return utils.ToolErrorResult("deleting an alert rule requires a delete-scope token; a write-scope token cannot delete, and nothing was deleted"), nil, nil
			}
			return nil, nil, withUpstreamBody(err)
		}
		if len(body) == 0 {
			body = []byte(fmt.Sprintf(`{"deleted":true,"id":%q}`, args.ID))
		}
		return alertRuleTargetMutationResult(cfg, body, deeplink.AlertRuleReference{
			GroupID: args.EntityID,
		}), nil, nil
	}
}
